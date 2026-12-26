package history

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestLeadPageWaitsOutsideAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := NewHelperPool()
		defer pool.Close()
		start := func() func() {
			release, err := pool.StartLeadPage(t.Context(), "1")
			if err != nil {
				t.Errorf("start: %v", err)
				return func() {}
			}
			return release
		}
		release := start()
		acquired := make(chan func(), 1)
		go func() { acquired <- start() }()
		assertWaiting := func() {
			t.Helper()
			synctest.Wait()
			select {
			case <-acquired:
				t.Fatal("a fresh page entered a reserved reader")
			default:
			}
		}
		assertWaiting()
		member := helperMember{protected: true, name: "lead"}
		slot := &helperSlot{ctx: t.Context(), cancel: func() {}}
		pool.slots[member] = slot
		source := &helperSource{member: member, pool: pool}
		step := beginFixtureReadStep(t, pool, "1", [32]byte{1})
		progress := publishFixtureProgress(t, source.nextReadStep(slot, step, readStepCursor{}))
		release()
		assertWaiting()
		finish, err := pool.StartLeadPage(t.Context(), progress.Continuation)
		if err != nil {
			t.Fatal(err)
		}
		resume := beginFixtureReadStep(t, pool, progress.Continuation, [32]byte{1})
		if err := pool.consumeReadStep(source, slot, resume); err != nil {
			t.Fatal(err)
		}
		// Strict coverage refusal retires the child before opening the
		// public fallback. The waiting tab must not take its place.
		pool.retire(member, slot)
		assertWaiting()
		member.display = true
		public := &helperSlot{ctx: t.Context(), cancel: func() {}}
		pool.slots[member] = public
		fallback := &helperSource{member: member, pool: pool}
		next := publishFixtureProgress(t, fallback.nextReadStep(public, resume.PublicFallback(), readStepCursor{}))
		finish()
		assertWaiting()
		next.Discard()
		(<-acquired)()
		if pool.pageReaders != 0 || pool.pageActive != 0 || len(pool.running) != 0 {
			t.Fatal("reader leaked or started a child")
		}
	})
}

func TestLeadPageExpiryAndUnrelatedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := NewHelperPool()
		defer pool.Close()
		for _, member := range []helperMember{
			{protected: true, name: "lead", room: true}, {protected: true, name: "lead", objective: true},
			{protected: true, name: "member", display: true},
		} {
			pool.slots[member] = &helperSlot{step: &readStepCursor{timer: time.NewTimer(time.Hour)}, cancel: func() {}}
		}
		member := helperMember{protected: true, name: "lead", display: true}
		slot := &helperSlot{ctx: t.Context(), cancel: func() {}}
		pool.slots[member] = slot
		source := &helperSource{member: member, pool: pool}
		step := beginFixtureReadStep(t, pool, "1", [32]byte{1})
		publishFixtureProgress(t, source.nextReadStep(slot, step, readStepCursor{}))
		before := time.Now()
		release, err := pool.StartLeadPage(t.Context(), "1")
		if err != nil {
			t.Fatal(err)
		}
		release()
		if time.Since(before) != pool.timeout {
			t.Fatal("wait did not match the existing expiry")
		}
	})
}

func TestLeadPageCancellationAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := NewHelperPool()
		release, err := pool.StartLeadPage(t.Context(), "1")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, maxReadsPerHelper)
		for i := 1; i < maxReadsPerHelper; i++ {
			c := t.Context()
			if i == 1 {
				c = ctx
			}
			go func() { _, err := pool.StartLeadPage(c, "1"); done <- err }()
		}
		synctest.Wait()
		if _, err := pool.StartLeadPage(t.Context(), "1"); !errors.Is(err, ErrHelperUnavailable) {
			t.Fatalf("overflow: %v", err)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled: %v", err)
		}
		pool.Close()
		for i := 2; i < maxReadsPerHelper; i++ {
			if err := <-done; !errors.Is(err, ErrSourceLost) {
				t.Fatalf("closed: %v", err)
			}
		}
	})
}
