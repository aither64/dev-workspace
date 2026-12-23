package ownerlaunch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// AttachmentFile identifies an upload already checked by the portal's
// payload custody proof. Identity refers to the same regular file opened
// for verification, rather than a path supplied by a browser.
type AttachmentFile struct {
	Path          string
	Device, Inode uint64
	Size          int64
}

// VerifyAttachmentVisibility joins verified uploads to the original owner's
// mount namespace without launching a helper or reading file contents. The
// caller supplies the attested peer check from the held observation or
// mutation connection and keeps its upload and destination exclusions.
func VerifyAttachmentVisibility(ctx context.Context, owner Owner, files []AttachmentFile, recheck func(context.Context) error) error {
	held := func() error { return fmt.Errorf("native owner attachment visibility is unavailable") }
	uid := os.Geteuid()
	if uid == 0 || owner.PID <= 0 || len(files) == 0 || len(files) > 100 || recheck == nil {
		return held()
	}
	if err := recheck(ctx); err != nil {
		return err
	}
	// The kernel's root link refers to the exact attested peer process. It
	// can lead to different files from the portal's own filesystem view.
	root, err := unix.Open(fmt.Sprintf("/proc/%d/root", owner.PID), unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return held()
	}
	defer unix.Close(root)
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if file.Path == "/" || !filepath.IsAbs(file.Path) || filepath.Clean(file.Path) != file.Path ||
			file.Inode == 0 || file.Size < 0 {
			return held()
		}
		fd, err := unix.Openat2(root, file.Path, &unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC | unix.O_NOFOLLOW,
			Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS,
		})
		if err != nil {
			return held()
		}
		var info unix.Stat_t
		err = unix.Fstat(fd, &info)
		closeErr := unix.Close(fd)
		if err != nil || closeErr != nil || info.Dev != file.Device || info.Ino != file.Inode ||
			info.Size != file.Size || info.Uid != uint32(uid) || info.Mode != unix.S_IFREG|0400 {
			return held()
		}
	}
	return recheck(ctx)
}
