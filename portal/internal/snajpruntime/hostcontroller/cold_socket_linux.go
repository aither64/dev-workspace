package hostcontroller

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// prepareColdStart runs under the managed caller's existing launch exclusion.
// The privileged helper still owns the final host gate and the single issue.
func (c *Controller) prepareColdStart(ctx context.Context, cold ColdObservation) error {
	return c.prepareStoppedStart(ctx, cold.Predecessor.InstanceID, func(ctx context.Context) error {
		fresh, err := c.InspectCold(ctx, cold.Predecessor)
		if err != nil {
			return err
		}
		if fresh != cold {
			return fmt.Errorf("%w: cold predecessor changed before socket cleanup", ErrUnavailable)
		}
		return nil
	})
}

func (c *Controller) prepareStoppedStart(ctx context.Context, instance string, proveStopped func(context.Context) error) error {
	const socket = "control.sock"
	path := filepath.Join(c.stateRoot, "instances", instance)
	if err := canonicalDirectory(path, true); err != nil {
		return err
	}
	dir, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dir)

	uid := uint32(os.Geteuid())
	var parent, before unix.Stat_t
	if err := unix.Fstat(dir, &parent); err != nil {
		return err
	}
	if parent.Uid != uid || parent.Mode != unix.S_IFDIR|0o700 {
		return fmt.Errorf("%w: stopped instance directory", ErrIdentity)
	}
	if err := unix.Fstatat(dir, socket, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return c.checkStartAdmission(ctx)
		}
		return err
	}
	if before.Uid != uid || before.Mode != unix.S_IFSOCK|0o600 || before.Nlink != 1 {
		return fmt.Errorf("%w: stopped supervisor socket", ErrIdentity)
	}

	if err := proveStopped(ctx); err != nil {
		return err
	}
	if err := c.checkStartAdmission(ctx); err != nil {
		return err
	}

	probeCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	address := fmt.Sprintf("/proc/self/fd/%d/%s", dir, socket)
	conn, err := (&net.Dialer{}).DialContext(probeCtx, "unix", address)
	if conn != nil {
		_ = conn.Close()
		return fmt.Errorf("%w: supervisor socket has a listener", ErrUnavailable)
	}
	if probeCtx.Err() != nil || !errors.Is(err, unix.ECONNREFUSED) {
		return fmt.Errorf("%w: stale supervisor socket unproved", ErrUnavailable)
	}
	if err := c.checkStartAdmission(ctx); err != nil {
		return err
	}

	var namedParent, namedSocket unix.Stat_t
	if unix.Lstat(path, &namedParent) != nil || namedParent.Dev != parent.Dev ||
		namedParent.Ino != parent.Ino || namedParent.Mode != parent.Mode || namedParent.Uid != uid ||
		unix.Fstatat(dir, socket, &namedSocket, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		namedSocket.Dev != before.Dev || namedSocket.Ino != before.Ino || namedSocket.Ctim != before.Ctim ||
		namedSocket.Mode != before.Mode || namedSocket.Uid != uid || namedSocket.Nlink != 1 {
		return fmt.Errorf("%w: cold supervisor socket name changed", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Unlinkat(dir, socket, 0); err != nil {
		return err
	}
	if err := unix.Fsync(dir); err != nil {
		return err
	}
	if err := unix.Fstatat(dir, socket, &namedSocket, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("%w: supervisor socket appeared before start", ErrUnavailable)
	}
	return ctx.Err()
}
