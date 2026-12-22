//go:build linux

package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestPairedCodexDaybreakPeerThroughProjection(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "viewer.sock")
	listen, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listen.Close()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	current := true
	selection := &portalServingSelection{executable: "/proc/self/exe", check: func() error {
		if !current {
			return errPortalServingSelection
		}
		return nil
	}}
	allow := pairedCodexDaybreakPeerPolicy(selection, "fixture")
	if allow == nil {
		t.Fatal("could not identify the fixture executable")
	}
	if proof := operatorConnectionProof(conn, allow); proof != nil {
		t.Fatal("an arbitrary peer using the same executable passed the workspace unit check")
	}

	// Supply the fixture unit name without opening a service. Keep the actual
	// kernel peer, executable, user, live PID and mount namespace checks.
	uid := os.Geteuid()
	group := fmt.Sprintf("/user.slice/user-%d.slice/user@%d.service/app.slice/workspace-portal@fixture.service", uid, uid)
	proof := operatorConnectionProof(conn, func(peer operatorPeer) bool {
		peer.cgroup = group
		return allow(peer)
	})
	if proof == nil || proof(t.Context()) != nil {
		t.Fatal("matching viewer proof failed")
	}
	group = filepath.Join(filepath.Dir(group), "workspace-portal@crossed.service")
	if proof(t.Context()) == nil {
		t.Fatal("a crossed workspace survived the projection boundary")
	}
	group = filepath.Join(filepath.Dir(group), "workspace-portal@fixture.service")
	current = false
	if proof(t.Context()) == nil {
		t.Fatal("a stale selection survived the projection boundary")
	}
}
