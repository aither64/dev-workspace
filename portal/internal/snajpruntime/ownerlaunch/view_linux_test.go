//go:build linux

package ownerlaunch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestConnectViewKeepsAttestedClient(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	boot, err := currentBootID()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	dotdir := t.TempDir()
	dir := filepath.Join(dotdir, "sessions", observeSession)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, executable, "-test.run=^TestTerminalAttestationPeer$")
	child.Env = []string{"SNAJP_TERMINAL_FIXTURE_DIR=" + dir, "SNAJP_TERMINAL_FIXTURE_MODE=view"}
	child.Stderr = os.Stderr
	ready, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	fixtureSignal(t, ready)
	pid := int32(child.Process.Pid)
	_, start, err := identifyProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	want := Owner{SessionID: observeSession, InstanceID: observeInstance, BootID: boot, PID: pid, StartTicks: start}
	client, check, err := ConnectView(ctx, dotdir, executable, want, group)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if err := os.Rename(filepath.Join(dir, "view.sock"), filepath.Join(dir, "old.sock")); err != nil {
		t.Fatal(err)
	}
	listener := listenAttestationFixture(t, dir, "view.sock")
	done := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		hello := fixtureStateFrame(`{"type":"hello","version":1}`)
		if _, err := io.ReadFull(conn, make([]byte, len(hello))); err != nil {
			done <- err
			return
		}
		_, err = conn.Write(fixtureStateFrame(fmt.Sprintf(
			`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":["observe","control"]}`,
			observeSession, observeInstance)))
		done <- err
	}()

	if state, err := client.NextState(ctx); err != nil || state.Provider != "original" {
		t.Fatalf("same client state: %+v, %v", state, err)
	}
	if err := check(ctx); err != nil {
		t.Fatal(err)
	}
	if replacement, _, err := ConnectView(ctx, dotdir, executable, want, group); replacement != nil || !errors.Is(err, sessionview.ErrIdentity) {
		t.Fatalf("same-UID replacement peer was not rejected: %v, %v", replacement, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "lock"), filepath.Join(dir, "old-lock")); err != nil {
		t.Fatal(err)
	}
	if err := check(ctx); err == nil {
		t.Fatal("use check accepted missing writer lock")
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
}
