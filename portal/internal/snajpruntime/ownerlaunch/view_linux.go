//go:build linux

package ownerlaunch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// MatchesManagedAuthDirectory compares the current private directory with
// the identity observed on an authenticated native owner. The contents may
// change when that owner renews its enrollment.
func MatchesManagedAuthDirectory(path string, identity sessionview.ManagedAuthDirectory) bool {
	var stat unix.Stat_t
	return identity.Inode != 0 && unix.Lstat(path, &stat) == nil &&
		stat.Mode&unix.S_IFMT == unix.S_IFDIR && stat.Mode&0077 == 0 &&
		stat.Uid == uint32(os.Geteuid()) && uint64(stat.Dev) == identity.Device && stat.Ino == identity.Inode
}

// ConnectView returns the attested client and a check for subsequent use of
// that same connection. The caller admits the paths, owner and current cgroup
// and closes the client. A changed socket pathname cannot redirect it.
func ConnectView(ctx context.Context, dotdir, executable string, owner Owner, cgroup string) (*sessionview.Client, func(context.Context) error, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !filepath.IsAbs(dotdir) || filepath.Clean(dotdir) != dotdir ||
		!filepath.IsAbs(executable) || filepath.Clean(executable) != executable ||
		cgroup == "/" || !filepath.IsAbs(cgroup) || filepath.Clean(cgroup) != cgroup {
		return nil, nil, sessionview.ErrIdentity
	}
	if err := verifyOwnerBoot(owner); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(dotdir, "sessions", owner.SessionID)
	expected := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	client, peer, err := sessionview.DialWithPeer(ctx, filepath.Join(dir, "view.sock"), expected)
	if err != nil {
		return nil, nil, err
	}
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if peer.PID != owner.PID || peer.UID != uint32(os.Geteuid()) {
			return sessionview.ErrIdentity
		}
		if err := verifyOwnerBoot(owner); err != nil {
			return err
		}
		group, err := workerCgroup(peer.PID)
		if err != nil {
			return err
		}
		if group != cgroup {
			return fmt.Errorf("%w: native owner cgroup changed", sessionview.ErrIdentity)
		}
		if err := verifyLiveWriter(dir, executable, owner); err != nil {
			return err
		}
		return ctx.Err()
	}
	if err := check(ctx); err != nil {
		_ = client.Close()
		return nil, nil, err
	}
	return client, check, nil
}
