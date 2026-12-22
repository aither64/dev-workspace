//go:build linux

package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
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

	executable, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	current := true
	selection := &portalServingSelection{executable: executable, check: func() error {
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

func TestPairedCodexDaybreakDeduplicatedViewer(t *testing.T) {
	executable, err := os.Readlink("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	// The package fixture must share the executable's filesystem for hard links.
	root, err := os.MkdirTemp(filepath.Dir(executable), "daybreak-viewers-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	viewer := func(name string, offer bool) string {
		t.Helper()
		pkg := filepath.Join(root, name)
		binary := filepath.Join(pkg, "bin", "workspace-portal")
		marker := filepath.Join(pkg, "share", "dev-workspace", "daybreak-starting-preset.json")
		for _, path := range []string{binary, marker} {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Link(executable, binary); err != nil {
			t.Fatal(err)
		}
		data := fmt.Appendf(nil, "{\"schema\":2,\"model\":\"gpt-6-sol\",\"codexPolicy\":\"blue-v2\",\"offerCodex\":%t}\n", offer)
		if err := os.WriteFile(marker, data, 0600); err != nil {
			t.Fatal(err)
		}
		policy, err := teamruntime.LoadDaybreakStartingPolicy(pkg)
		if err != nil || policy.OffersBlue() != offer || policy.CodexPolicy != teamruntime.DaybreakBluePreset {
			t.Fatalf("unexpected %s policy: %v", name, err)
		}
		return binary
	}
	offer := viewer("offer", true)
	withdraw := viewer("withdraw", false)
	info, err := os.Stat(offer)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := os.Stat(withdraw); err != nil || !os.SameFile(info, other) {
		t.Fatal("viewer binaries must share one inode", err)
	}
	socket := filepath.Join(t.TempDir(), "viewer.sock")
	for _, serving := range []string{offer, withdraw} {
		t.Run(filepath.Base(filepath.Dir(filepath.Dir(serving))), func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), serving, "-test.run=^TestDaybreakViewerSocketFixture$")
			cmd.Env = append(os.Environ(), "DAYBREAK_TEST_VIEWER_SOCKET="+socket)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stdin.Close()
				if err := cmd.Wait(); err != nil {
					t.Error(err)
				}
			}()
			if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("viewer fixture did not listen: %q, %v", line, err)
			}
			conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			uid := os.Geteuid()
			group := fmt.Sprintf("/user.slice/user-%d.slice/user@%d.service/app.slice/workspace-portal@fixture.service", uid, uid)
			for _, caller := range []string{offer, withdraw} {
				selection := &portalServingSelection{executable: caller, check: func() error { return nil }}
				allow := pairedCodexDaybreakPeerPolicy(selection, "fixture")
				proof := operatorConnectionProof(conn, func(peer operatorPeer) bool {
					peer.cgroup = group
					return allow(peer)
				})
				if (proof != nil) != (serving == caller) {
					t.Errorf("viewer at %s checked by %s: unexpected peer match", serving, caller)
				}
			}
		})
	}
}

func TestDaybreakViewerSocketFixture(t *testing.T) {
	socket := os.Getenv("DAYBREAK_TEST_VIEWER_SOCKET")
	if socket == "" {
		return
	}
	listen, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listen.Close()
	fmt.Println("ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
