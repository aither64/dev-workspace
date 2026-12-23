package ownerlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestDiscoverStoppedJournalLocksBeforeReadingEOF(t *testing.T) {
	want, stop := stoppedJournalFixture(t)
	stop()
	path := filepath.Join(want.Dotdir, "sessions", want.Owner.SessionID, "lock")
	competing, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer competing.Close()
	lock := func() error {
		return unix.FcntlFlock(competing.Fd(), unix.F_OFD_SETLK, &unix.Flock_t{Type: unix.F_WRLCK})
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	read := func(_ context.Context, sample StoppedJournalSnapshot) (sessionview.DirectWatermark, error) {
		if sample.Owner != want.Owner || sample.Directory != want.Directory || sample.Lock != want.Lock || sample.Journal != want.Journal || sample.End != 0 {
			t.Fatalf("discovery got the wrong original file identities: %+v", sample)
		}
		if err := lock(); !errors.Is(err, unix.EAGAIN) {
			t.Fatalf("discovery did not exclude a writer: %v", err)
		}
		return sessionview.DirectWatermark{Sequence: want.Sequence, End: want.End, SHA256: want.SHA256}, nil
	}
	pin, got, err := DiscoverStoppedJournal(t.Context(), want.Owner, want.Dotdir, want.Executable, check, read)
	if err != nil || got != want {
		t.Fatalf("discover exact stopped frontier: %+v %v", got, err)
	}
	if err := pin.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	pin.Close()
	if err := lock(); err != nil {
		t.Fatalf("close did not release stopped exclusion: %v", err)
	}
	if _, _, err := DiscoverStoppedJournal(t.Context(), want.Owner, want.Dotdir, want.Executable, check, read); err == nil {
		t.Fatal("competing writer was accepted")
	}
}

func TestDiscoverReleasedStoppedJournalKeepsBothLockNames(t *testing.T) {
	want, stop := stoppedJournalFixture(t)
	stop()
	ctx := t.Context()
	dir := filepath.Join(want.Dotdir, "sessions", want.Owner.SessionID)
	lock, alias := filepath.Join(dir, "lock"), filepath.Join(dir, recoveryLockName)
	check := func(ctx context.Context) error { return ctx.Err() }
	reads := 0
	read := func(_ context.Context, got StoppedJournalSnapshot) (sessionview.DirectWatermark, error) {
		reads++
		if got.Owner != want.Owner || got.Directory != want.Directory || got.Lock != want.Lock || got.Journal != want.Journal {
			t.Fatal("released discovery substituted an original file identity")
		}
		return sessionview.DirectWatermark{Sequence: want.Sequence, End: want.End, SHA256: want.SHA256}, nil
	}
	if _, _, err := DiscoverReleasedStoppedJournal(ctx, want.Owner, want.Dotdir, want.Executable, check, read); err == nil || reads != 0 {
		t.Fatalf("missing alias reached native EOF: reads=%d err=%v", reads, err)
	}
	if err := os.Link(lock, alias); err != nil {
		t.Fatal(err)
	}
	pin, got, err := DiscoverReleasedStoppedJournal(ctx, want.Owner, want.Dotdir, want.Executable, check, read)
	if err != nil || got != want || reads != 1 {
		t.Fatalf("existing recovery lock pair was not retained: reads=%d err=%v", reads, err)
	}
	defer pin.Close()
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := pin.Recheck(ctx); err == nil {
		t.Fatal("withdrawn recovery alias left the stopped pin usable")
	}
}
