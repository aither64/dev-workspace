//go:build linux

package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func TestWorkspaceOperatorUnixProof(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	pidfd, err := unix.GetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	if err == unix.ENOPROTOOPT {
		t.Skip("kernel has no connected-peer pidfd")
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = unix.Close(pidfd)
	duplicate, err := unix.Dup(fds[0])
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(duplicate), "fixture-operator")
	conn, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	group, err := processCgroup(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	policy := portalOperatorPolicy("/proc/self/exe", "/proc/self/exe", filepath.Join(filepath.Dir(group), "workspace-router.service"), uint32(os.Geteuid()))
	if policy == nil {
		t.Fatal("could not establish fixture executable and mount identity")
	}
	var bound operatorPeer
	permitted := true
	ctx := workspaceOperatorConnection(func(peer operatorPeer) bool {
		bound = peer
		return permitted && policy(peer)
	})(t.Context(), conn)
	if err := portalweb.RequireWorkspaceOperator(ctx); err != nil || bound.Pid != int32(os.Getpid()) || bound.cgroup != group {
		t.Fatalf("ordinary same-executable local forwarder lacked live kernel proof: %v", err)
	}
	worker := bound
	worker.cgroup = "/system.slice/workspace-snajpagent-session@fixture.service"
	if policy(worker) {
		t.Fatal("writer unit passed as a local operator")
	}
	worker.cgroup = "/system.slice/workspace-pi-session@fixture.service"
	if policy(worker) {
		t.Fatal("Pi worker unit passed as a local operator")
	}
	worker = bound
	worker.Uid++
	if policy(worker) {
		t.Fatal("different effective UID passed as a local operator")
	}
	if err := portalweb.RequireWorkspaceOperator(nginxOperatorConnection()(t.Context(), conn)); err == nil {
		t.Fatal("ordinary local client borrowed nginx provenance")
	}
	permitted = false
	if err := portalweb.RequireWorkspaceOperator(ctx); err == nil {
		t.Fatal("retained context survived peer withdrawal")
	}
	permitted = true
	_ = conn.Close()
	if err := portalweb.RequireWorkspaceOperator(ctx); err == nil {
		t.Fatal("closed connection retained operator authority")
	}
}

func TestWorkspaceOperatorRouterIngress(t *testing.T) {
	upstreamRequests := 0
	handler := authenticatedWorkspaceRouter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/2026-12-13-example/" || r.Host != "workspace.example" {
			t.Fatal("guard changed the ordinary routed request")
		}
		upstreamRequests++
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequest(http.MethodGet, "https://workspace.example/2026-12-13-example/", nil)
	r.Header.Set("Origin", "https://workspace.example")
	r.Header.Set("X-Workspace-Team-Scope", "scope")
	r.Header.Set("X-Forwarded-User", "operator")
	unproved := httptest.NewRecorder()
	handler.ServeHTTP(unproved, r)
	if unproved.Code != http.StatusNotFound || upstreamRequests != 0 {
		t.Fatal("caller-supplied headers reached the router upstream")
	}
	proved := httptest.NewRecorder()
	ctx := portalweb.WithWorkspaceOperator(t.Context(), func(context.Context) error { return nil })
	handler.ServeHTTP(proved, r.WithContext(ctx))
	if proved.Code != http.StatusNoContent || upstreamRequests != 1 {
		t.Fatal("ordinary routed request failed after ingress admission")
	}
}

func TestPortalOperatorSeparatesServingAndOriginalPeerInodes(t *testing.T) {
	const peerFixture = "WORKSPACE_PORTAL_OPERATOR_TEST_PEER"
	if os.Getenv(peerFixture) == "1" {
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Copy the actual executable so the peer has a distinct inode. A PATH
	// wrapper could run another executable and invalidate the positive control.
	source, err := os.Open("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	original := filepath.Join(t.TempDir(), "original-router")
	image, err := os.OpenFile(original, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(image, source)
	if closeErr := image.Close(); copyErr != nil || closeErr != nil {
		t.Fatal(copyErr, closeErr)
	}
	child := exec.CommandContext(t.Context(), original, "-test.run=^TestPortalOperatorSeparatesServingAndOriginalPeerInodes$")
	child.Env = append(os.Environ(), peerFixture+"=1")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = stdin.Close()
		if err := child.Wait(); err != nil {
			t.Error(err)
		}
	}()
	const router = "/user.slice/workspace-router.service"
	uid := uint32(os.Geteuid())
	policy := portalOperatorPolicy("/proc/self/exe", original, router, uid)
	if policy == nil {
		t.Fatal("distinct installed executables refused")
	}
	trusted := operatorPeer{Ucred: unix.Ucred{Pid: int32(child.Process.Pid), Uid: uid}, cgroup: router}
	if !policy(trusted) {
		t.Fatal("original router executable refused")
	}
	trusted.Pid = int32(os.Getpid())
	if policy(trusted) || portalOperatorPolicy(original, "/proc/self/exe", router, uid) != nil {
		t.Fatal("serving executable could inherit original peer identity")
	}
}

func TestWorkspaceOperatorRouterGroup(t *testing.T) {
	const app = "/user.slice/user-1000.slice/user@1000.service/app.slice/"
	const unit = "workspace-portal@fixture.service"
	for _, dir := range []string{"", `app-workspace\x2dportal.slice/`} {
		if got := portalRouterGroup(app + dir + unit); got != app+"workspace-router.service" {
			t.Fatal(got)
		}
	}
	if portalRouterGroup(app+"other.slice/"+unit) == app+"workspace-router.service" {
		t.Fatal("unrelated parent granted router privileges")
	}
}
