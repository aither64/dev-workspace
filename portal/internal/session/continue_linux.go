package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ContinueCompletedWork runs under the ready worker's runtime lock after
// accepting fresh input. Normally only the small lifecycle header is needed.
func ContinueCompletedWork(workspace, slug, incarnation string) error {
	if !ValidSlug(slug) {
		return fs.ErrInvalid
	}
	dir := filepath.Join("work", slug)
	path := filepath.Join(dir, "state.md")
	file, err := openConfined(workspace, path, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	var header [64]byte
	n, err := file.Read(header[:])
	if err != nil {
		return err
	}
	match := lifecyclePattern.FindSubmatch(header[:n])
	if match == nil || string(match[1]) != "complete" {
		return nil
	}

	// Use the same common directory as the CLI, including linked worktrees.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "git", "-C", workspace, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir").Output()
	if err != nil {
		return err
	}
	top, common, ok := strings.Cut(strings.TrimSuffix(string(output), "\n"), "\n")
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil || !ok || top != root || !filepath.IsAbs(common) {
		return fs.ErrInvalid
	}
	git, err := os.Open(common)
	if err != nil {
		return err
	}
	defer git.Close()
	lock, err := openOwnedLock(int(git.Fd()), "dev-session-tracking.lock", true)
	if err != nil {
		return err
	}
	defer lock.Close()
	deadline := time.Now().Add(time.Second)
	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if err != unix.EWOULDBLOCK || time.Now().After(deadline) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}

	current, err := FindSnajpagentTracking(workspace, slug)
	if err != nil {
		return err
	}
	if current.Archived || current.Root != "work" || current.Lifecycle != "complete" ||
		current.ArchiveOperationID != "" || current.FinalizedAt != "" || current.Creation.State != "ready" ||
		current.Backend == nil || current.Backend.SessionIncarnation != incarnation {
		return nil
	}
	if pending, err := PendingLifecycle(workspace, slug); err != nil || pending != "" {
		return fs.ErrPermission
	}

	parent, err := openConfined(workspace, dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer parent.Close()
	fd := int(parent.Fd())
	data, info, err := readContinuationState(fd)
	if err != nil {
		return err
	}
	match = lifecyclePattern.FindSubmatch(data)
	if match == nil || string(match[1]) != "complete" {
		return fs.ErrInvalid
	}
	name := ".continue-" + rand.Text()
	tmp, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	out := os.NewFile(uintptr(tmp), name)
	defer unix.Unlinkat(fd, name, 0)
	defer out.Close()
	if _, err := out.Write(bytes.Replace(data, match[1], []byte("active"), 1)); err != nil {
		return err
	}
	if err := out.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	// Editors may replace state.md without participating in the tracking lock.
	latest, after, err := readContinuationState(fd)
	if err != nil || !os.SameFile(info, after) || info.Mode() != after.Mode() || !bytes.Equal(data, latest) {
		return fs.ErrInvalid
	}
	if err := unix.Renameat(fd, name, fd, "state.md"); err != nil {
		return err
	}
	return parent.Sync()
}

func readContinuationState(dir int) ([]byte, fs.FileInfo, error) {
	fd, err := unix.Openat(dir, "state.md", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	file := os.NewFile(uintptr(fd), "state.md")
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > TrackingMaxSize {
		return nil, nil, fs.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, TrackingMaxSize+1))
	if err != nil || len(data) > TrackingMaxSize {
		return nil, nil, fs.ErrInvalid
	}
	return data, info, nil
}
