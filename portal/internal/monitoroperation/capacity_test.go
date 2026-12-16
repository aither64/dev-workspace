package monitoroperation

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
)

func TestCanceledUnsentReleasesOnlyUnsubmittedCapacity(t *testing.T) {
	ctx := context.Background()
	s, f, req, _ := operationFixture(t)
	f.lostBootstrap = true
	if _, err := s.Start(ctx, "lead", req); err == nil {
		t.Fatal("missing fault")
	}
	if _, err := s.Cancel(ctx, "lead", req.ID); err != nil {
		t.Fatal(err)
	}
	old, err := s.Status(ctx, "lead", req.ID)
	if err != nil || old.Launch.State != "canceled-unsent" || old.Launch.Receipt != nil {
		t.Fatal(old.Launch.State, err)
	}
	req.ID = strings.Repeat("3", 32)
	req.Source.InvocationID, f.opID, f.lostBootstrap = req.ID, req.ID, false
	if _, err := s.Start(ctx, "lead", req); err != nil {
		t.Fatal(err)
	}
	if f.sends != 1 {
		t.Fatalf("sent %d turns", f.sends)
	}
}

func TestMonitorCandidateCapacityRequiresColdIdentity(t *testing.T) {
	for _, fault := range []string{"hidden", "project"} {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			s, f, req, owner := operationFixture(t)
			f.metadataFault = fault
			op, err := s.Start(ctx, "lead", req)
			if err == nil || !op.Launch.CreateAttempted || op.Launch.ThreadID != f.thread || op.Launch.BootstrapAttempted {
				t.Fatalf("fixture failed to reach saved unproved candidate: %v", err)
			}
			s = reopen(t, s, f)
			revoked, err := s.Cancel(ctx, "lead", req.ID)
			if err != nil || revoked.CanceledAt == nil || revoked.Launch.State != "creating" || !operationActive(revoked) {
				t.Errorf("unverified candidate released capacity: %s (%v)", revoked.Launch.State, err)
			}
			s = reopen(t, s, f)
			view, err := s.Store.Inventory(ctx, owner.Slug, owner.RootThreadID)
			if err != nil || !slices.Contains(view.Unresolved, req.ID) {
				t.Errorf("candidate missing from unresolved inventory: %+v %v", view, err)
			}
			phase, err := s.AcknowledgeNative(ctx, revoked)
			if err != nil || phase.Phase != "cancelled_before_launch" || phase.SourceState != "not_launched" {
				t.Fatal("cancellation lost source suppression", phase.Submission, err)
			}
			if cmd, err := s.StartSource(ctx, req.ID, f.thread); err == nil || cmd != nil {
				t.Fatal("revoked candidate could run a source")
			}
			next := req
			next.ID, next.Source.InvocationID = strings.Repeat("3", 32), strings.Repeat("3", 32)
			if t.Failed() {
				return
			}
			if _, err := s.Start(ctx, "lead", next); !errors.Is(err, ErrCapacity) {
				t.Fatal("another operation was admitted before proof", err)
			}
			f.metadataFault, f.freshUtility = "missing-project", false
			s.Client = launchSaveFailureClient{LaunchClient: f}
			if got, err := s.Status(ctx, "lead", req.ID); err != nil || !operationActive(got) || f.materializationChecks != 0 {
				t.Fatal("omitted project released capacity without a proof capability", err)
			}
			s.Client = f
			if got, err := s.Status(ctx, "lead", req.ID); err != nil || !operationActive(got) || f.materializationChecks != 1 {
				t.Fatal("unproved missing project released capacity", err)
			}
			f.freshUtility = true
			proved, err := s.Status(ctx, "lead", req.ID)
			if err != nil || proved.Launch.State != "canceled-unsent" || f.materializationChecks != 2 {
				t.Fatal("positive fresh proof did not settle the candidate", err)
			}
			s = reopen(t, s, f)
			if f.creates != 1 || f.starts != 1 || f.bootstraps != 0 || f.activations != 0 || f.sends != 0 {
				t.Fatal("cold proof repeated a native effect")
			}
			f.opID = next.ID
			f.metadataFault = ""
			if _, err := s.Start(ctx, "lead", next); err != nil {
				t.Fatal("proved cancellation kept the slot charged", err)
			}
		})
	}
}

type candidateSaveFailureClient struct {
	LaunchClient
	hideStore func()
}

func (c candidateSaveFailureClient) ReadThreadMetadata(ctx context.Context, id string, excludeTurns bool) (codex.ThreadMetadata, error) {
	thread, err := c.LaunchClient.ReadThreadMetadata(ctx, id, excludeTurns)
	c.hideStore()
	return thread, err
}

func TestMonitorCandidateProofSaveFailureKeepsCharge(t *testing.T) {
	ctx := context.Background()
	s, f, req, _ := operationFixture(t)
	f.metadataFault = "hidden"
	if _, err := s.Start(ctx, "lead", req); err == nil {
		t.Fatal("expected metadata failure after creation")
	}
	if _, err := s.Cancel(ctx, "lead", req.ID); err != nil {
		t.Fatal(err)
	}
	dir := s.Store.directory
	f.metadataFault = ""
	s.Client = candidateSaveFailureClient{LaunchClient: f, hideStore: func() {
		if err := os.Rename(dir, dir+"-parked"); err != nil {
			t.Fatal(err)
		}
	}}
	proved, err := s.Status(ctx, "lead", req.ID)
	if restoreErr := os.Rename(dir+"-parked", dir); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if err != nil || !operationActive(proved) || proved.Launch.State != "creating" || proved.CanceledAt == nil {
		t.Fatalf("failed persistence published an unsent state: %s %v", proved.Launch.State, err)
	}
	s = reopen(t, s, f)
	s.Client = f
	saved, err := s.Status(ctx, "lead", req.ID)
	if err != nil || operationActive(saved) || saved.Launch.State != "canceled-unsent" || f.starts != 1 || f.bootstraps != 0 || f.sends != 0 {
		t.Fatal("original identity could not settle after storage recovered", err)
	}
}
