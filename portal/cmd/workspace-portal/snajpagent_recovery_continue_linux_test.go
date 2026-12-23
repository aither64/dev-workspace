package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestSnajpagentRecoveryContinuePins(t *testing.T) {
	value := "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
	args := []string{"--operation-id", value, "--reservation-sha256", value, "--holder-sha256", value, "--stopped-sha256", value}
	pins, err := parseSnajpagentRecoveryContinue(args)
	if err != nil || pins.inspectIssued || pins.operation != value || pins.holder != value || pins.reservation != value || pins.stopped != value {
		t.Fatalf("read exact pins: %v", err)
	}
	inspect, err := parseSnajpagentRecoveryContinue(append([]string{"--inspect-issued"}, args...))
	pins.inspectIssued = true
	if err != nil || inspect != pins {
		t.Fatalf("read exact inspection pins: %v", err)
	}
	for _, bad := range [][]string{
		{"--inspect-issued"},
		append([]string{"--inspect-issued", "--inspect-issued"}, args...),
		append(append([]string(nil), args...), "--inspect-issued"),
	} {
		if _, err := parseSnajpagentRecoveryContinue(bad); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatal("accepted an unbound or repeated inspection selector")
		}
	}
	for i, wrong := range []string{"--directory", "/wrong", "--operation-id", "invalid", "--fd", "3"} {
		bad := append([]string(nil), args...)
		bad[i+2] = wrong
		if _, err := parseSnajpagentRecoveryContinue(bad); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("accepted crossed pin %d", i)
		}
	}
}

// The private fixture prepares only disposable files and the actual
// custodian. No installed supervisor or native worker is invoked here.
func TestSnajpagentRecoveryBorrowCustodian(t *testing.T) {
	path := os.Getenv("P43_RECOVERY_CUSTODIAN_FIXTURE")
	if path == "" {
		t.Skip("requires disposable custodian fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		State       string
		Authority   string
		Operation   string
		Reservation string
		Holder      string
		Stopped     string
		Observation supervisor.Observation
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	auth := snajpagentNewAuthority{WorkspaceName: "fixture", WorkspaceRoot: "/modeled/workspace"}
	paths := snajpagentTeamPaths{UserStateRoot: f.State, AuthorityDir: f.Authority}
	pins := snajpagentRecoveryContinuePins{operation: f.Operation, reservation: f.Reservation, holder: f.Holder, stopped: f.Stopped}
	altered := pins
	altered.stopped = f.Holder
	if b, err := openSnajpagentRecoveryBorrow(auth, paths, altered); !errors.Is(err, sessionlaunch.ErrHeld) {
		if b != nil {
			b.close()
		}
		t.Fatalf("crossed stopped digest accepted: %v", err)
	}
	b, err := openSnajpagentRecoveryBorrow(auth, paths, pins)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if err := b.take(t.Context()); err != nil {
		t.Fatalf("same-process borrow: %v", err)
	}
	if b.generation == 0 || !b.checkLocks() {
		t.Fatal("missing generation or exact retained flocks")
	}
	for _, fd := range b.files {
		if flags, err := unix.FcntlInt(fd.Fd(), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatal("borrowed fd is inheritable")
		}
	}
	other, err := openSnajpagentRecoveryBorrow(auth, paths, pins)
	if err != nil {
		t.Fatal(err)
	}
	defer other.close()
	if err := other.take(t.Context()); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("second borrower accepted: %v", err)
	}
	changed := f.Observation
	changed.InvocationID = b.stopped.Predecessor.InvocationID
	if _, err := b.bindObservation(t.Context(), changed); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("crossed observation accepted: %v", err)
	}
	first, err := b.bindObservation(t.Context(), f.Observation)
	if err != nil || !snajpagentArchiveID.MatchString(first) {
		t.Fatalf("bind exact successor: %v", err)
	}
	if same, err := b.bindObservation(t.Context(), f.Observation); err != nil || same != first {
		t.Fatalf("bind same observation: %v", err)
	}
	// The exact file exists, but this borrower cannot attest an earlier
	// successful sync and bind. Same-generation retry must hold.
	b.observation = ""
	if _, err := b.bindObservation(t.Context(), f.Observation); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("existing unsynced observation accepted: %v", err)
	}
	b.observation = first
	if _, err := b.finishProposal(t.Context(), recoveryfinish.Binding{}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("interrupted finish proposed success: %v", err)
	}
	if os.Getenv("P43_RECOVERY_INTERRUPT_FIXTURE") == "1" {
		fmt.Println("bound disposable successor")
		var input [1]byte
		_, _ = os.Stdin.Read(input[:])
		t.Fatal("interrupt fixture returned without killing the borrower")
	}
	runtime, err := os.Open(filepath.Join(paths.AuthorityDir, b.slug+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := unix.Flock(int(runtime.Fd()), unix.LOCK_SH|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("a separate runtime acquisition entered the held window: %v", err)
	}
}
