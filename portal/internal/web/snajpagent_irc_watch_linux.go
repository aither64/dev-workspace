//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const ircAuthorityEvents = unix.IN_ATTRIB | unix.IN_MODIFY | unix.IN_CREATE |
	unix.IN_DELETE | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_UNMOUNT

const ircAuthorityInterval = 500 * time.Millisecond

// One watch belongs to one pair. Parents observe replacement of files and
// symlink hops, including a change reverted before the next authority read.
type ircAuthorityWatch struct {
	fd    int
	names map[int32]map[string]bool
	mu    sync.Mutex
	lost  bool
}

func watchIRCAuthority(paths []string) (*ircAuthorityWatch, error) {
	if len(paths) == 0 {
		return nil, teamruntime.ErrSnajpagentTeamHeld
	}
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, err
	}
	watch := &ircAuthorityWatch{fd: fd, names: make(map[int32]map[string]bool)}
	for _, path := range paths {
		if err := watch.add(path); err != nil {
			unix.Close(fd)
			return nil, err
		}
	}
	return watch, nil
}

func (w *ircAuthorityWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lost = true
	_ = unix.Close(w.fd)
}

func (w *ircAuthorityWatch) add(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	parent := "/"
	remaining := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for steps := 0; len(remaining) != 0; steps++ {
		if steps == 128 || len(w.names) == 128 {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		name := remaining[0]
		remaining = remaining[1:]
		descriptor, err := unix.InotifyAddWatch(w.fd, parent, ircAuthorityEvents|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
		if err != nil {
			return err
		}
		names := w.names[int32(descriptor)]
		if names == nil {
			names = make(map[string]bool)
			w.names[int32(descriptor)] = names
		}
		names[name] = true
		current := filepath.Join(parent, name)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			// The next creation of this exact component invalidates admission.
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			parent = current
			continue
		}
		target, err := os.Readlink(current)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(parent, target)
		}
		resolved := filepath.Join(target, filepath.Join(remaining...))
		parent = "/"
		remaining = strings.FieldsFunc(resolved, func(ch rune) bool { return ch == '/' })
	}
	return nil
}

// Drain is also called synchronously at the offer/activation boundary. Once
// loss is observed, another reader cannot turn a drained queue into consent.
func (w *ircAuthorityWatch) drain() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lost {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	var buffer [16 * 1024]byte
	for range 8 {
		count, err := unix.Read(w.fd, buffer[:])
		if errors.Is(err, unix.EAGAIN) {
			return nil
		}
		if err != nil || count <= 0 || w.changed(buffer[:count]) {
			break
		}
	}
	w.lost = true
	return teamruntime.ErrSnajpagentTeamHeld
}

func (w *ircAuthorityWatch) changed(events []byte) bool {
	for len(events) >= unix.SizeofInotifyEvent {
		wd := int32(binary.NativeEndian.Uint32(events))
		mask := binary.NativeEndian.Uint32(events[4:])
		length := binary.NativeEndian.Uint32(events[12:])
		events = events[unix.SizeofInotifyEvent:]
		names, known := w.names[wd]
		if uint64(length) > uint64(len(events)) || !known || mask&(unix.IN_Q_OVERFLOW|unix.IN_IGNORED|unix.IN_UNMOUNT|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 || length == 0 {
			return true
		}
		name, _, terminated := bytes.Cut(events[:length], []byte{0})
		if !terminated || names[string(name)] {
			return true
		}
		events = events[length:]
	}
	return len(events) != 0
}

type retryIRCTransition func(acquire func() error, recheck func(context.Context) error) error

func (w *ircAuthorityWatch) wait(ctx context.Context, recheck func(context.Context, retryIRCTransition) error) error {
	next := time.Now().Add(ircAuthorityInterval)
	wake, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		return err
	}
	defer unix.Close(wake)
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		var value [8]byte
		binary.NativeEndian.PutUint64(value[:], 1)
		_, _ = unix.Write(wake, value[:])
		close(closed)
	})
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}, {Fd: int32(wake), Events: unix.POLLIN}}
	retryTransition := func(acquire func() error, recheck func(context.Context) error) error {
		return w.retryTransition(ctx, fds, acquire, recheck)
	}
	for ctx.Err() == nil {
		wait := max(0, time.Until(next))
		_, err := unix.Poll(fds, int((wait+time.Millisecond-1)/time.Millisecond))
		if !errors.Is(err, unix.EINTR) && (err != nil || fds[0].Revents & ^int16(unix.POLLIN) != 0) {
			return teamruntime.ErrSnajpagentTeamHeld
		}
		if err := w.drain(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Unrelated events can wake every poll without changing authority.
		// Recheck on the original schedule after draining those events.
		if time.Now().Before(next) {
			continue
		}
		if err := recheck(ctx, retryTransition); err != nil {
			return err
		}
		next = time.Now().Add(ircAuthorityInterval)
	}
	return ctx.Err()
}

// Keep listening for invalidation and cancellation while retrying the same
// nonblocking lock. Events and repeated contention share one deadline.
func (w *ircAuthorityWatch) retryTransition(ctx context.Context, fds []unix.PollFd,
	acquire func() error, recheck func(context.Context) error,
) error {
	const spacing = 25 * time.Millisecond
	now := time.Now()
	end, next := now.Add(ircAuthorityInterval), now.Add(spacing)
	for ctx.Err() == nil {
		wait := max(0, min(time.Until(next), time.Until(end)))
		_, err := unix.Poll(fds, int((wait+time.Millisecond-1)/time.Millisecond))
		if !errors.Is(err, unix.EINTR) {
			if err != nil || fds[0].Revents & ^int16(unix.POLLIN) != 0 {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			if err := w.drain(); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		now = time.Now()
		if !now.Before(end) {
			return unix.EWOULDBLOCK
		}
		if now.Before(next) {
			continue
		}
		err = acquire()
		if err == nil {
			recheckCtx, cancel := context.WithDeadline(ctx, end)
			defer cancel()
			err := recheck(recheckCtx)
			return errors.Join(err, w.drain(), recheckCtx.Err())
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return err
		}
		next = now.Add(spacing)
	}
	return ctx.Err()
}
