//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const nginxOperatorCgroup = "/system.slice/nginx.service"

var errOperatorPeer = errors.New("workspace operator peer is unavailable")

type operatorPeer struct {
	unix.Ucred
	identity, cgroup string
}

func readOperatorPeer(conn *net.UnixConn, accept func(operatorPeer) bool) (operatorPeer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return operatorPeer{}, errOperatorPeer
	}
	var credential *unix.Ucred
	pidfd := -1
	if err := raw.Control(func(fd uintptr) {
		credential, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if credential != nil && credential.Pid > 0 {
			// The connected peer's pidfd avoids attributing a recycled PID to
			// the original socket. Unsupported kernels leave admission closed.
			if file, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD); err == nil {
				pidfd = file
				unix.CloseOnExec(pidfd)
			}
		}
	}); err != nil || credential == nil || pidfd < 0 {
		return operatorPeer{}, errOperatorPeer
	}
	defer unix.Close(pidfd)
	live := func() bool {
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}, 0)
		return err == nil && ready == 0
	}
	if !live() {
		return operatorPeer{}, errOperatorPeer
	}
	pid := int(credential.Pid)
	identity, err := processIdentity(pid)
	if err != nil {
		return operatorPeer{}, errOperatorPeer
	}
	group, err := processCgroup(pid)
	if err != nil || !canonicalAbsolutePath(group) {
		return operatorPeer{}, errOperatorPeer
	}
	peer := operatorPeer{Ucred: *credential, identity: identity, cgroup: group}
	if !accept(peer) {
		return operatorPeer{}, errOperatorPeer
	}
	if current, err := processCgroup(pid); err != nil || current != group || !live() {
		return operatorPeer{}, errOperatorPeer
	}
	return peer, nil
}

func workspaceOperatorConnection(allow func(operatorPeer) bool) func(context.Context, net.Conn) context.Context {

	return func(ctx context.Context, conn net.Conn) context.Context {
		verify := operatorConnectionProof(conn, allow)
		if verify == nil {
			return ctx
		}
		return portalweb.WithWorkspaceOperator(ctx, verify)
	}
}

func operatorConnectionProof(conn net.Conn, allow func(operatorPeer) bool) func(context.Context) error {
	_, verify := operatorConnectionPeerProof(conn, allow)
	return verify
}

func operatorConnectionPeerProof(conn net.Conn, allow func(operatorPeer) bool) (operatorPeer, func(context.Context) error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return operatorPeer{}, nil
	}
	// The kernel peer is anchored across requests. Guarded effects recheck it.
	peer, err := readOperatorPeer(unixConn, allow)
	if err != nil {
		return operatorPeer{}, nil
	}
	return peer, func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		current, err := readOperatorPeer(unixConn, allow)
		if err != nil || current != peer {
			return errOperatorPeer
		}
		return nil
	}
}

func nginxOperatorConnection() func(context.Context, net.Conn) context.Context {
	return workspaceOperatorConnection(func(peer operatorPeer) bool { return peer.cgroup == nginxOperatorCgroup })
}

// Production has one nginx ingress. Keeping this restriction on the serving
// listener stops an ordinary local client from borrowing the router's unit.
func authenticatedWorkspaceRouter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if portalweb.RequireWorkspaceOperator(r.Context()) != nil {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func installedPortalOperatorConnection(options serveOptions) func(context.Context, net.Conn) context.Context {
	group, err := processCgroup(os.Getpid())
	if err != nil || !installedPortalGroup(group, options.workspaceName) {
		return nil
	}
	executable := filepath.Join(options.packageRoot, "bin", "workspace-portal")
	router := portalRouterGroup(group)
	serving := executable
	if selection := options.serving; selection != nil {
		serving = selection.executable
	}
	allow := portalOperatorPolicy(serving, executable, router, uint32(os.Geteuid()))
	if allow == nil {
		return nil
	}
	selection := options.serving
	ordinary := func(peer operatorPeer) bool {
		return (selection == nil || selection.check() == nil) && allow(peer)
	}
	var rosterPeer func(net.Conn) func(context.Context, portalweb.CommunicationLeadOrigin) error
	if selection != nil {
		rosterPeer = communicationLeadConnection(executable, uint32(os.Geteuid()), selection.check)
	}
	var primaryOperator func(operatorPeer) bool
	var primaryLead func(net.Conn) func(context.Context, portalweb.CommunicationLeadOrigin) error
	if selection != nil && selection.freshManagedNew && selection.declaredPrimary != "" {
		primary := filepath.Join(selection.primaryPackage(), "bin", "workspace-portal")
		primaryLead = communicationLeadConnection(primary, uint32(os.Geteuid()), selection.check)
		primaryOperator = portalOperatorPolicy(serving, primary, "", uint32(os.Geteuid()))
	}
	var own func(operatorPeer) bool
	var reportPeer func(net.Conn) func(context.Context, portalweb.CommunicationLeadOrigin) error
	if selection != nil && selection.hasSeparatePrimary() && selection.freshManagedNew {
		own = portalOperatorPolicy(serving, serving, "", uint32(os.Geteuid()))
		if own == nil {
			return nil
		}
		reportPeer = communicationLeadConnection(serving, uint32(os.Geteuid()), selection.check)
	}
	return func(ctx context.Context, conn net.Conn) context.Context {
		if peer, verify := operatorConnectionPeerProof(conn, ordinary); verify != nil {
			ctx = portalweb.WithWorkspaceOperator(ctx, verify)
			if peer.cgroup == router {
				ctx = portalweb.WithCommunicationSettings(ctx)
			}
			return ctx
		}
		if primaryLead != nil {
			if verify := primaryLead(conn); verify != nil {
				return portalweb.WithManagedTeamRosterPeer(ctx, verify)
			}
		}
		if primaryOperator != nil {
			if verify := operatorConnectionProof(conn, func(peer operatorPeer) bool {
				return selection.check() == nil && primaryOperator(peer)
			}); verify != nil {
				return portalweb.WithTeamConfigureOperator(ctx, verify)
			}
		}
		if own != nil {
			if verify := operatorConnectionProof(conn, func(peer operatorPeer) bool {
				return selection.check() == nil && own(peer)
			}); verify != nil {
				return portalweb.WithManagedNewCLI(ctx, selection.primaryPackage(), verify)
			}
		}
		if reportPeer != nil {
			if verify := reportPeer(conn); verify != nil {
				return portalweb.WithCommunicationLeadPeer(ctx, verify)
			}
		}
		if rosterPeer != nil {
			if verify := rosterPeer(conn); verify != nil {
				return portalweb.WithManagedTeamRosterPeer(ctx, verify)
			}
		}
		return ctx
	}
}

// systemd puts instantiated units in a per-template slice by default.
// The non-instantiated router remains in app.slice.
func portalRouterGroup(group string) string {
	parent := filepath.Dir(group)
	if filepath.Base(parent) == `app-workspace\x2dportal.slice` && filepath.Base(filepath.Dir(parent)) == "app.slice" {
		parent = filepath.Dir(parent)
	}
	return filepath.Join(parent, "workspace-router.service")
}

func installedPortalGroup(group, workspace string) bool {
	uid := os.Geteuid()
	slice := fmt.Sprintf("/user.slice/user-%d.slice/user@%d.service/", uid, uid)
	return canonicalAbsolutePath(group) && strings.HasPrefix(group, slice) &&
		workspaceNamePattern.MatchString(workspace) && filepath.Base(group) == "workspace-portal@"+workspace+".service"
}

func portalOperatorPolicy(serving, original, router string, uid uint32) func(operatorPeer) bool {
	app, err := os.Stat(serving)
	peerApp, peerErr := os.Stat(original)
	self, selfErr := os.Stat("/proc/self/exe")
	hostMount, mountErr := os.Stat("/proc/self/ns/mnt")
	if err != nil || peerErr != nil || selfErr != nil || mountErr != nil || !os.SameFile(app, self) {
		return nil
	}
	return func(peer operatorPeer) bool {
		if peer.Uid != uid || isManagedOperatorPeerGroup(peer.cgroup) {
			return false
		}
		proc := fmt.Sprintf("/proc/%d", peer.Pid)
		binary, err := os.Stat(filepath.Join(proc, "exe"))
		if err != nil || !os.SameFile(binary, peerApp) {
			return false
		}
		if peer.cgroup == router {
			// This exact selected router has the nginx-only serving ingress.
			return true
		}
		mount, err := os.Stat(filepath.Join(proc, "ns", "mnt"))
		return err == nil && os.SameFile(mount, hostMount)
	}
}

func isManagedOperatorPeerGroup(group string) bool {
	for component := range strings.SplitSeq(group, "/") {
		if (strings.HasPrefix(component, "workspace-snajpagent-session@") || strings.HasPrefix(component, "workspace-pi-session@")) &&
			strings.HasSuffix(component, ".service") {
			return true
		}
	}
	return false
}
