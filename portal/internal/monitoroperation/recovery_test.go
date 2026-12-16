package monitoroperation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reopen(t *testing.T, s *Service, f *launchFixtureClient) *Service {
	t.Helper()
	next := *s
	store, err := NewStore(s.Store.root, s.Store.workspace)
	if err != nil {
		t.Fatal(err)
	}
	next.Store, f.store = store, store
	return &next
}

func TestMonitorSubmissionRecoveryAfterLostReply(t *testing.T) {
	for _, stage := range []string{"project", "create", "bootstrap", "submit", "reply"} {
		t.Run(stage, func(t *testing.T) {
			ctx := context.Background()
			s, f, req, owner := operationFixture(t)
			req.Source.Argv = []string{"sh", "-c", `printf '%s\n' "$#" "$1" "$2" >> started`, "test", "", "$HOME; *"}
			f.lostProject = stage == "project"
			f.lostStart, f.hiddenThread = stage == "create", stage == "create"
			f.lostBootstrap = stage == "bootstrap"
			f.lostSend = stage == "submit"
			_, fault := s.StartManaged(ctx, "lead", req)
			if (fault == nil) != (stage == "reply") {
				t.Fatalf("fault not injected: %v", fault)
			}
			s = reopen(t, s, f)
			if fault != nil {
				saved, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, FailedStart: &req, Cause: fault})
				if err != nil || saved.(NativeStatus).ID != req.ID {
					t.Fatal("registration lost", err)
				}
			}
			status, err := s.Status(ctx, "lead", req.ID)
			if err != nil || status.ID != req.ID {
				t.Fatal(err)
			}
			inventory, err := s.Lookup(ctx, *owner, "lead", LookupRequest{})
			if err != nil || inventory.(LookupResult).Operations[req.ID].SourceState != "not_launched" {
				t.Fatal(inventory, err)
			}
			if f.sends > 1 || f.starts > 1 {
				t.Fatal("observation launched work")
			}
			f.lostProject, f.lostStart, f.hiddenThread, f.lostBootstrap, f.lostSend = false, false, false, false, false
			ack, err := s.StartManaged(ctx, "lead", req)
			if err != nil {
				t.Fatal(err)
			}
			op := ack.(NativeStatus)
			if op.Phase != "launched" || op.Launch.Receipt == nil || f.starts != 1 || f.sends != 1 {
				t.Fatal(op.Phase, f.starts, f.sends)
			}
			if _, err := s.StartSource(ctx, req.ID, "foreign"); err == nil {
				t.Fatal("foreign source caller")
			}
			cmd, err := s.StartSource(ctx, req.ID, op.Launch.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			s = reopen(t, s, f)
			if _, err := s.StartSource(ctx, req.ID, op.Launch.ThreadID); err == nil {
				t.Fatal("second process authorized")
			}
			got, err := os.ReadFile(filepath.Join(req.Source.Cwd, "started"))
			if err != nil || string(got) != "2\n\n$HOME; *\n" {
				t.Fatal("source count or argv changed", string(got), err)
			}
			if _, err := s.Cancel(ctx, "lead", req.ID); err != nil {
				t.Fatal(err)
			}
			s = reopen(t, s, f)
			saved, err := s.StartManaged(ctx, "lead", req)
			if err != nil {
				t.Fatal(err)
			}
			final := saved.(NativeStatus)
			if final.Phase != "cancelled" || final.SourceState != "launched" || final.CanceledAt == nil || !operationActive(final.Operation) || f.sends != 1 {
				t.Fatal("lost accepted source or capacity", final.Submission)
			}
			list, err := s.Lookup(ctx, *owner, "lead", LookupRequest{})
			if err != nil || list.(LookupResult).Operations[req.ID] != final.Submission {
				t.Fatal(list, err)
			}
		})
	}
}

func TestMonitorMissingIDAndDelayedStart(t *testing.T) {
	ctx := context.Background()
	s, f, req, owner := operationFixture(t)
	for _, cancel := range []bool{false, true} {
		result, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, Cancel: cancel})
		if err != nil || result.(LookupResult).Phase != "not_found" {
			t.Fatal(result, err)
		}
	}
	s = reopen(t, s, f)
	_, err := s.StartManaged(ctx, "lead", req)
	if !errors.Is(err, errCanceledID) || f.starts != 0 {
		t.Fatal("delayed start escaped cancel", err)
	}
	result, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, FailedStart: &req, Cause: err})
	if err != nil || result.(LookupResult).Reason != "cancelled_before_registration" {
		t.Fatal(result, err)
	}
	if _, err := s.Lookup(ctx, *owner, "foreign", LookupRequest{}); err == nil {
		t.Fatal("foreign lead")
	}
	path, _ := s.Store.path(req.ID)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, Cancel: true}); err == nil {
		t.Fatal("corrupt state reported absent")
	}
}

func TestMonitorCancelBeforeSourceAndCapacityRefusal(t *testing.T) {
	ctx := context.Background()
	s, f, req, owner := operationFixture(t)
	op, err := s.Start(ctx, "lead", req)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := s.Cancel(ctx, "lead", op.ID)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := s.AcknowledgeNative(ctx, revoked)
	if err != nil || ack.Phase != "cancelled_before_launch" || ack.Launch.Receipt == nil {
		t.Fatal(ack.Phase, err)
	}
	s = reopen(t, s, f)
	if _, err := s.StartSource(ctx, req.ID, op.Launch.ThreadID); err == nil {
		t.Fatal("canceled source ran")
	}
	req.ID = strings.Repeat("3", 32)
	req.Source.InvocationID = req.ID
	_, err = s.StartManaged(ctx, "lead", req)
	if !errors.Is(err, ErrCapacity) {
		t.Fatal("canceled running turn released its slot", err)
	}
	result, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, FailedStart: &req, Cause: err})
	if err != nil || result.(LookupResult).Phase != "not_registered" || result.(LookupResult).Reason != "capacity_full" {
		t.Fatal(result, err)
	}
}

func TestMonitorSourceInterruptedAndFailedStart(t *testing.T) {
	for _, state := range []string{"launching", "failed_to_start"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			s, f, req, _ := operationFixture(t)
			req.Source.Argv = []string{"/absent/nonexistent-program"}
			op, err := s.Start(ctx, "lead", req)
			if err != nil {
				t.Fatal(err)
			}
			if state == "launching" {
				path, _ := s.Store.path(req.ID)
				if err := s.Store.writeRecord(path+".source", []byte(op.RequestDigest+" launching")); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.StartSource(ctx, req.ID, op.Launch.ThreadID); err == nil {
				t.Fatal("absent executable ran")
			}
			s = reopen(t, s, f)
			ack, err := s.StartManaged(ctx, "lead", req)
			if err != nil || ack.(NativeStatus).SourceState != state {
				t.Fatal(state, err)
			}
			if _, err := s.StartSource(ctx, req.ID, op.Launch.ThreadID); !errors.Is(err, errSourceAttempted) {
				t.Fatal(err)
			}
		})
	}
}

func TestMonitorLeadSummaryReadsOnlyOneInventory(t *testing.T) {
	ctx := context.Background()
	s, _, req, owner := operationFixture(t)
	if _, err := s.Start(ctx, "lead", req); err != nil {
		t.Fatal(err)
	}
	before := s.Store.RecordReads()
	for i := 0; i < 2; i++ {
		result, err := s.Lookup(ctx, *owner, "lead", LookupRequest{})
		if err != nil || len(result.(LookupResult).Operations) != 1 {
			t.Fatal(err)
		}
	}
	if delta := s.Store.RecordReads() - before; delta != 2 {
		t.Fatalf("two status calls read %d bodies", delta)
	}
}

func TestMonitorLookupRegistrationWonAdmission(t *testing.T) {
	ctx := context.Background()
	s, f, req, owner := operationFixture(t)
	if _, err := s.StartManaged(ctx, "lead", req); err != nil {
		t.Fatal(err)
	}
	for _, cancel := range []bool{false, true} {
		got, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, Cancel: cancel})
		if err != nil {
			t.Fatal(err)
		}
		status := got.(NativeStatus)
		if status.ID != req.ID || (status.CanceledAt != nil) != cancel || status.Launch.Receipt == nil || f.sends != 1 {
			t.Fatal(status.Submission)
		}
	}
}

func TestMonitorUtilityArrivesBeforeLeadRecoversLostSubmission(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		ctx := context.Background()
		s, f, req, _ := operationFixture(t)
		req.Source.Argv = []string{"sh", "-c", "echo started >> count"}
		f.lostSend = true
		if _, err := s.StartManaged(ctx, "lead", req); err == nil {
			t.Fatal("expected a lost submission reply")
		}
		s = reopen(t, s, f)
		f.accepted = accepted
		cmd, err := s.StartSource(ctx, req.ID, f.thread)
		path := filepath.Join(req.Source.Cwd, "count")
		if !accepted {
			if cmd != nil || err == nil {
				t.Fatal("started without an acceptance receipt")
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unconfirmed command ran", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		if f.durable().Launch.Receipt == nil {
			t.Fatal("launcher did not persist the original turn receipt")
		}
		s = reopen(t, s, f)
		ack, err := s.StartManaged(ctx, "lead", req)
		if err != nil || ack.(NativeStatus).SourceState != "launched" || f.sends != 1 {
			t.Fatal("retry lost the launched source", err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "started\n" {
			t.Fatal("unexpected process count", string(got), err)
		}
	}
}

func TestMonitorEmptyInventoryAndScopedCancellation(t *testing.T) {
	ctx := context.Background()
	s, f, req, owner := operationFixture(t)
	got, err := s.Lookup(ctx, *owner, "lead", LookupRequest{})
	if err != nil || got.(LookupResult).Phase != "inventory" || got.(LookupResult).Operations == nil {
		t.Fatal(got, err)
	}
	if _, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, Cancel: true}); err != nil {
		t.Fatal(err)
	}
	owner.OriginTurnID, owner.SocketEpoch = "later", "reconnected"
	if _, err := s.StartManaged(ctx, "lead", req); !errors.Is(err, errCanceledID) {
		t.Fatal("cancellation lost across reconnect", err)
	}
	owner.RootThreadID, owner.Incarnation = "another-lead", "another-session"
	if _, err := s.StartManaged(ctx, "another-lead", req); err != nil || f.sends != 1 {
		t.Fatal("foreign cancellation affected registration", err)
	}
}

func TestMonitorCancelDuringUncertainUtilitySubmission(t *testing.T) {
	ctx := context.Background()
	s, f, req, _ := operationFixture(t)
	f.lostSend = true
	if _, err := s.StartManaged(ctx, "lead", req); err == nil {
		t.Fatal("expected a lost submission reply")
	}
	s.Client = nil
	op, err := s.Cancel(ctx, "lead", req.ID)
	if err != nil || op.Launch.State != "submitting" || !operationActive(op) {
		t.Fatal("lost utility uncertainty", err)
	}
	status, err := s.AcknowledgeNative(ctx, op)
	if err != nil || status.Phase != "cancelled_before_launch" || status.SourceState != "not_launched" {
		t.Fatal(status.Submission, err)
	}
	s.Client = f
	if _, err := s.StartSource(ctx, req.ID, f.thread); err == nil {
		t.Fatal("delayed utility ran a canceled source")
	}
}
