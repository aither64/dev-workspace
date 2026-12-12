//go:build linux

package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// ConnectTerminal returns the exact owner's connected terminal stream before
// sending any terminal protocol bytes. The caller admits the paths and retained
// owner and supplies the cgroup of the freshly verified supervisor invocation.
// The caller owns the returned connection and hands off that connection itself.
func ConnectTerminal(ctx context.Context, dotdir, executable string, expected Owner, controlGroup string) (*net.UnixConn, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := verifyOwnerBoot(expected); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(dotdir) || filepath.Clean(dotdir) != dotdir ||
		!filepath.IsAbs(executable) || filepath.Clean(executable) != executable ||
		controlGroup == "/" || !filepath.IsAbs(controlGroup) || filepath.Clean(controlGroup) != controlGroup {
		return nil, fmt.Errorf("%w: terminal attestation requires absolute clean paths and a non-root cgroup", sessionview.ErrIdentity)
	}

	sessionDir := filepath.Join(dotdir, "sessions", expected.SessionID)
	view, peer, err := sessionview.DialWithPeer(ctx, filepath.Join(sessionDir, "view.sock"),
		sessionview.Identity{SessionID: expected.SessionID, InstanceID: expected.InstanceID})
	if err != nil {
		return nil, err
	}
	defer view.Close()
	if peer.PID != expected.PID || peer.UID != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("%w: native view peer changed", sessionview.ErrIdentity)
	}

	// This is the connection the adopter uses. A later socket replacement
	// cannot redirect it, and STATUS would consume it.
	terminal, err := dialTerminal(ctx, sessionDir, peer.PID)
	if err != nil {
		return nil, err
	}
	attested := false
	defer func() {
		if !attested {
			_ = terminal.Close()
		}
	}()
	group, err := workerCgroup(peer.PID)
	if err != nil {
		return nil, err
	}
	if group != controlGroup {
		return nil, fmt.Errorf("%w: native owner cgroup changed", sessionview.ErrIdentity)
	}
	if err := verifyLiveWriter(sessionDir, executable, expected); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	attested = true
	return terminal, nil
}

func workerCgroup(pid int32) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return "", fmt.Errorf("read native owner cgroup: %w", err)
	}
	for row := range strings.SplitSeq(string(data), "\n") {
		if group, ok := strings.CutPrefix(row, "0::"); ok {
			return group, nil
		}
	}
	return "", errors.New("native owner cgroup v2 membership is unavailable")
}
