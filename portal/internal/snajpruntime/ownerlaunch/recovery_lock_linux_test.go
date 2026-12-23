package ownerlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStoppedJournalRecoveryLockPair(t *testing.T) {
	want, stop := stoppedJournalFixture(t)
	stop()
	admitted := true
	check := func(ctx context.Context, actual StoppedJournalSnapshot) error {
		if !admitted || actual != want {
			return errJournalCustody
		}
		return ctx.Err()
	}
	directory := filepath.Join(want.Dotdir, "sessions", want.Owner.SessionID)
	lock := filepath.Join(directory, "lock")
	alias := filepath.Join(directory, recoveryLockName)
	open := func() *StoppedJournalPin {
		t.Helper()
		pin, err := OpenStoppedJournal(t.Context(), want, check)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pin.Close)
		return pin
	}
	pin := open()
	if _, err := pin.RecoverySnapshot(t.Context()); !errors.Is(err, errJournalCustody) {
		t.Fatalf("admitted a single-link recovery snapshot: %v", err)
	}
	admitted = false
	if err := pin.FenceLegacyWriters(t.Context()); !errors.Is(err, errJournalCustody) {
		t.Fatalf("withdrew stopped admission: %v", err)
	}
	if _, err := os.Lstat(alias); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refusal created a name: %v", err)
	}
	admitted = true
	if err := pin.FenceLegacyWriters(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pin.FenceLegacyWriters(t.Context()); err != nil {
		t.Fatalf("recheck the same link: %v", err)
	}
	if err := pin.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	pin.Close()
	pin = open()
	if actual, err := pin.RecoverySnapshot(t.Context()); err != nil || actual != want {
		t.Fatalf("exact stopped recovery snapshot: %v", err)
	}
	if err := pin.RequireRecoveryLockPair(t.Context()); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(directory, "extra")
	if err := os.Link(lock, extra); err != nil {
		t.Fatal(err)
	}
	if err := pin.Recheck(t.Context()); !errors.Is(err, errJournalCustody) {
		t.Fatalf("admitted a third link: %v", err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	// A restore which copies the empty files independently looks equivalent
	// by byte content while exposing the standard legacy lock as nlink 1.
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alias, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pin.RecoverySnapshot(t.Context()); !errors.Is(err, errJournalCustody) {
		t.Fatalf("admitted a split recovery snapshot: %v", err)
	}
	for _, recheck := range []func(context.Context) error{pin.Recheck, pin.RequireRecoveryLockPair, pin.FenceLegacyWriters} {
		if err := recheck(t.Context()); !errors.Is(err, errJournalCustody) {
			t.Fatalf("admitted split pair: %v", err)
		}
	}
	var restored unix.Stat_t
	if err := unix.Lstat(alias, &restored); err != nil || restored.Nlink != 1 || journalFileID(&restored) == want.Lock {
		t.Fatalf("refusal changed the restored name: %v", err)
	}
}
