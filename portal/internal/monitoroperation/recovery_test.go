package monitoroperation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
)

func predecessorSubmitting(t *testing.T, argv ...string) (*Service, *launchFixtureClient, StartRequest, Operation) {
	t.Helper()
	return predecessorLaunch(t, "submitting", nil, argv...)
}

func predecessorLaunch(t *testing.T, state string, prepare func(*Operation), argv ...string) (*Service, *launchFixtureClient, StartRequest, Operation) {
	t.Helper()
	ctx := context.Background()
	s, f, req, owner := operationFixture(t)
	if len(argv) != 0 {
		req.Source.Argv = argv
	}
	owner.RuntimeSchema, owner.LeadThreadID, owner.Provider = 4, "lead-override", "pool"
	s.ResolveLead = func(_ context.Context, caller string) (Owner, error) {
		if caller != owner.LeadThreadID {
			return Owner{}, errors.New("wrong lead")
		}
		return *owner, nil
	}
	policy, err := s.Policy(ctx, *owner)
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{Schema: Schema, ID: req.ID, Workspace: s.Store.workspace, Owner: *owner,
		Brief: req.Brief, Source: req.Source, RequestDigest: digest(req), UtilityPolicy: policy, CreatedAt: time.Now().UTC()}
	op.Launch = initialLaunch(op, s.Store.sourceCommand(op))
	f.project, f.thread, f.nativeProvider = derivedID(req.ID, "project"), "old-utility", "openai"
	op.Launch.ProjectID, op.Launch.ThreadID = f.project, f.thread
	op.Launch.CreateAttempted, op.Launch.BootstrapAttempted = true, true
	op.Launch.BootstrapMarker, op.Launch.State = bootstrapMarker(op), state
	if state == "submitting" {
		op.Launch.ActivatedEpoch = owner.SocketEpoch
	}
	if prepare != nil {
		prepare(&op)
	}
	if _, err := s.Store.reserve(ctx, op); err != nil {
		t.Fatal(err)
	}
	s.LaunchSocket = owner.Socket
	return reopen(t, s, f), f, req, op
}

func TestMonitorRevokedPredecessorBootstrapReleasesProvedCapacity(t *testing.T) {
	ctx := context.Background()
	s, f, req, op := predecessorLaunch(t, "bootstrapping", nil)
	s.Client = &revokedBootstrapVerifier{launchFixtureClient: f, original: op}
	if err := reserveAlongsideBootstrap(ctx, s, req, op); !errors.Is(err, ErrCapacity) {
		t.Fatal("original bootstrap did not hold the only slot", err)
	}
	revoked, err := s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	s = reopen(t, s, f)
	retained, err := s.Store.Get(ctx, op.ID)
	if err != nil || revoked.CanceledAt == nil || retained.CanceledAt == nil || retained.Launch.State != "canceled-unsent" ||
		operationActive(retained) || f.verifies != 1 {
		t.Fatalf("revocation persisted=%t, launch state=%s, charged=%t, marker checks=%d, error=%v",
			retained.CanceledAt != nil, retained.Launch.State, operationActive(retained), f.verifies, err)
	}
	if err := reserveAlongsideBootstrap(ctx, s, req, op); err != nil {
		t.Fatal("proved revoked bootstrap did not free the slot", err)
	}
	assertBootstrapDisposalHasNoEffects(t, s, f, retained)
}

func reserveAlongsideBootstrap(ctx context.Context, s *Service, req StartRequest, next Operation) error {
	next.ID = strings.Repeat("3", 32)
	req.ID, req.Source.InvocationID = next.ID, next.ID
	next.Source, next.RequestDigest = req.Source, digest(req)
	next.Launch = initialLaunch(next, s.Store.sourceCommand(next))
	_, err := s.Store.reserve(ctx, next)
	return err
}

type revokedBootstrapVerifier struct {
	*launchFixtureClient
	original Operation
	onProof  func()
}

func (f *revokedBootstrapVerifier) ListThreads(context.Context, codex.ThreadListOptions) ([]codex.ThreadMetadata, *string, error) {
	f.t.Fatal("revoked bootstrap attempted discovery")
	return nil, nil, nil
}

func (f *revokedBootstrapVerifier) VerifyHeadlessBootstrap(ctx context.Context, thread, cwd, project, marker string) error {
	op := f.original
	saved := f.durable()
	if saved.CanceledAt == nil || thread != op.Launch.ThreadID || cwd != filepath.Join(op.Workspace, "work", op.Owner.Slug) ||
		project != op.Launch.ProjectID || marker != bootstrapMarker(op) {
		f.t.Fatal("bootstrap verification lacked durable revocation or used different identities")
	}
	err := f.launchFixtureClient.VerifyHeadlessBootstrap(ctx, thread, cwd, project, marker)
	if f.onProof != nil && err == nil {
		f.onProof()
	}
	return err
}

func assertBootstrapDisposalHasNoEffects(t *testing.T, s *Service, f *launchFixtureClient, op Operation) {
	t.Helper()
	selection, err := s.Store.Work(context.Background())
	if err != nil || len(selection.Operations) != 0 || f.creates != 0 || f.starts != 0 || f.bootstraps != 0 ||
		f.activations != 0 || f.reconciles != 0 || f.sends != 0 || op.Launch.Receipt != nil {
		t.Fatal("cold bootstrap disposal scheduled passive or execution work", err)
	}
}

func TestMonitorRevokedPredecessorBootstrapWaitsForExactMarker(t *testing.T) {
	ctx := context.Background()
	s, f, req, op := predecessorLaunch(t, "bootstrapping", nil)
	s.Client = &revokedBootstrapVerifier{launchFixtureClient: f, original: op}
	if _, err := s.Start(ctx, op.Owner.LeadTarget(), req); err == nil {
		t.Fatal("same-ID retry relaxed the utility provider")
	}
	held, err := s.Status(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || held.CanceledAt != nil || !operationActive(held) || f.verifies != 0 {
		t.Fatal("non-revoked utility received disposal proof", err)
	}
	f.missingBootstrap = true
	held, err = s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || held.CanceledAt == nil || !operationActive(held) || f.verifies != 1 {
		t.Fatal("missing native marker did not retain the revoked preparation", err)
	}
	s = reopen(t, s, f)
	if err := reserveAlongsideBootstrap(ctx, s, req, op); !errors.Is(err, ErrCapacity) {
		t.Fatal("unproved revoked bootstrap released capacity", err)
	}
	f.missingBootstrap = false
	proved, err := s.Status(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || proved.CanceledAt == nil || operationActive(proved) || proved.Launch.State != "canceled-unsent" || f.verifies != 2 {
		t.Fatal("later exact marker did not settle the revoked preparation", err)
	}
	s = reopen(t, s, f)
	if err := reserveAlongsideBootstrap(ctx, s, req, op); err != nil {
		t.Fatal("late exact proof did not release capacity", err)
	}
	assertBootstrapDisposalHasNoEffects(t, s, f, proved)
}

func TestMonitorRevokedPredecessorBootstrapRejectsConflictingEvidence(t *testing.T) {
	for _, fault := range []string{"saved-marker", "project", "missing-project", "fork", "lead-id", "socket", "activated", "disposition", "source"} {
		t.Run(fault, func(t *testing.T) {
			ctx := context.Background()
			s, f, _, op := predecessorLaunch(t, "bootstrapping", func(op *Operation) {
				switch fault {
				case "saved-marker":
					op.Launch.BootstrapMarker = "marker for another utility"
				case "activated":
					op.Launch.ActivatedEpoch = op.Owner.SocketEpoch
				case "lead-id":
					op.Launch.ThreadID = op.Owner.LeadTarget()
					op.Launch.BootstrapMarker = bootstrapMarker(*op)
				case "disposition":
					op.Disposition = "archiving"
				}
			})
			s.Client = &revokedBootstrapVerifier{launchFixtureClient: f, original: op}
			switch fault {
			case "project", "missing-project", "fork":
				f.metadataFault = fault
			case "socket":
				s.LaunchSocket = op.Workspace + "/other.sock"
			case "source":
				path, _ := s.Store.path(op.ID)
				if err := s.Store.writeRecord(path+".source", []byte(op.RequestDigest+" launching")); err != nil {
					t.Fatal(err)
				}
			}
			var held Operation
			var err error
			if fault == "disposition" {
				held, err = s.Status(ctx, op.Owner.LeadTarget(), op.ID)
			} else {
				held, err = s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
			}
			if err != nil || (held.CanceledAt != nil) != (fault != "disposition") ||
				held.Launch.State != "bootstrapping" || !operationActive(held) || f.verifies != 0 {
				t.Fatal("conflicting evidence received disposal proof or released capacity", err)
			}
			assertBootstrapDisposalHasNoEffects(t, s, f, held)
		})
	}
}

func TestMonitorRevokedPredecessorBootstrapDoesNotApplyExpiredProof(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, f, _, op := predecessorLaunch(t, "bootstrapping", nil)
	s.Client = &revokedBootstrapVerifier{launchFixtureClient: f, original: op, onProof: cancel}
	held, err := s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || held.CanceledAt == nil || held.Launch.State != "bootstrapping" || !operationActive(held) || f.verifies != 1 {
		t.Fatal("expired proof did not retain the charged revocation", err)
	}
	assertBootstrapDisposalHasNoEffects(t, s, f, held)
}

func TestMonitorPredecessorSourceRequiresDurableAcceptance(t *testing.T) {
	ctx := context.Background()
	s, f, req, op := predecessorSubmitting(t, "sh", "-c", "printf 'once\n' >> source-count")
	f.accepted = true
	if cmd, err := s.StartSource(ctx, op.ID, op.Launch.ThreadID); err == nil || cmd != nil || f.reconciles != 0 {
		t.Fatal("source caller was allowed to use cold provider compatibility", err)
	}
	accepted, err := s.Status(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || accepted.Launch.Receipt == nil {
		t.Fatal("independent cold proof did not recover exact acceptance", err)
	}
	path := filepath.Join(req.Source.Cwd, "source-count")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("receipt recovery executed the source", err)
	}
	s = reopen(t, s, f)
	cmd, err := s.StartSource(ctx, op.ID, op.Launch.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if cmd, err := s.StartSource(ctx, op.ID, op.Launch.ThreadID); !errors.Is(err, errSourceAttempted) || cmd != nil {
		t.Fatal("durable original receipt permitted duplicate source execution", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "once\n" {
		t.Fatalf("unexpected source execution count: %q, %v", data, err)
	}
}

func TestMonitorPredecessorProviderColdRecovery(t *testing.T) {
	ctx := context.Background()
	s, f, req, op := predecessorSubmitting(t)
	status, err := s.Status(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || status.Launch.State != "unsubmitted" || f.verifies != 1 || f.reconciles != 1 || !operationActive(status) {
		t.Fatalf("cold predecessor receipt returned %s with marker/ledger count %d/%d (%v)", status.Launch.State, f.verifies, f.reconciles, err)
	}
	if _, err := s.Start(ctx, op.Owner.LeadTarget(), req); err == nil {
		t.Fatal("provider mismatch conferred execution authority")
	}
	s = reopen(t, s, f)
	revoked, err := s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || operationActive(revoked) || revoked.Launch.State != "canceled-unsent" || revoked.CanceledAt == nil {
		t.Fatal("proved unwritten and revoked preparation stayed charged", err)
	}
	if f.starts != 0 || f.bootstraps != 0 || f.activations != 0 || f.sends != 0 {
		t.Fatal("predecessor recovery repeated a native effect")
	}
}

func TestMonitorPredecessorProviderPassiveRecovery(t *testing.T) {
	ctx := context.Background()
	s, f, _, op := predecessorSubmitting(t)
	f.accepted, f.hiddenReceipt = true, true
	revoked, err := s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
	if err != nil || revoked.CanceledAt == nil || !operationActive(revoked) || revoked.Launch.Receipt != nil {
		t.Fatal("cancellation lost unresolved submission or revocation", err)
	}
	s = reopen(t, s, f)
	for _, invalid := range []codex.SendReceipt{
		{ClientUserMessageID: op.Launch.MessageID, QueuedSubmissionID: "queued"},
		{ClientUserMessageID: op.Launch.MessageID, TurnID: "steered", Steered: true},
		{ClientUserMessageID: "other-message", TurnID: "wrong"},
	} {
		f.hiddenReceipt, f.receiptOverride = false, &invalid
		delivery := DeliveryService{Store: s.Store, LockSession: s.LockSession, LaunchSocket: op.Owner.Socket,
			Observer: &terminalFixture{}, LaunchProof: func(ctx context.Context, request LaunchReceiptRequest) (LaunchReceiptResult, error) {
				return LookupLaunchReceipt(ctx, f, request)
			}}
		if err := delivery.Observe(ctx, op.ID); err == nil {
			t.Fatal("conflicting receipt was applied", invalid)
		}
		got, err := s.Store.Get(ctx, op.ID)
		if err != nil || got.Launch.State != "submitting" || !operationActive(got) || got.Launch.Receipt != nil {
			t.Fatal("conflicting evidence settled an unknown submission", err)
		}
	}
	f.receiptOverride = nil
	observer := &terminalFixture{}
	delivery := DeliveryService{Store: s.Store, LockSession: s.LockSession, LaunchSocket: op.Owner.Socket,
		Observer: observer, LaunchProof: func(ctx context.Context, request LaunchReceiptRequest) (LaunchReceiptResult, error) {
			return LookupLaunchReceipt(ctx, f, request)
		}}
	if err := delivery.Observe(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.Store.Get(ctx, op.ID)
	if err != nil || got.CanceledAt == nil || got.Launch.State != "running" || got.Launch.Receipt == nil ||
		got.Launch.Receipt.TurnID != "utility-turn" || !operationActive(got) || observer.calls != 1 {
		t.Fatal("accepted predecessor receipt did not rejoin observation", err)
	}
	if cmd, err := s.StartSource(ctx, op.ID, op.Launch.ThreadID); err == nil || cmd != nil {
		t.Fatal("accepted receipt bypassed durable revocation")
	}
	if f.starts != 0 || f.bootstraps != 0 || f.activations != 0 || f.sends != 0 {
		t.Fatal("passive recovery ran native launch effects")
	}
}

func TestMonitorPredecessorProviderCannotProveDifferentIdentity(t *testing.T) {
	ctx := context.Background()
	for _, fault := range []string{"project", "fork", "hidden", "missing-project", "marker", "socket", "schema3"} {
		t.Run(fault, func(t *testing.T) {
			s, f, _, op := predecessorSubmitting(t)
			switch fault {
			case "marker":
				f.missingBootstrap = true
			case "socket":
				s.LaunchSocket = op.Workspace + "/other.sock"
			case "schema3":
				request, err := launchReceiptRequest(op)
				if err != nil {
					t.Fatal(err)
				}
				request.Owner.RuntimeSchema = 3
				if _, err := LookupLaunchReceipt(ctx, f, request); err == nil || f.reconciles != 0 {
					t.Fatal("schema-4 predecessor exception reached a schema-3 lookup", err)
				}
				return
			default:
				f.metadataFault = fault
			}
			revoked, err := s.Cancel(ctx, op.Owner.LeadTarget(), op.ID)
			if err != nil || revoked.CanceledAt == nil || revoked.Launch.State != "submitting" || !operationActive(revoked) || f.reconciles != 0 {
				t.Fatal("unproved predecessor identity crossed the ledger boundary", err)
			}
		})
	}
}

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
			f.lostSend, f.hiddenReceipt = stage == "submit", stage == "submit"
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
			f.lostProject, f.lostStart, f.hiddenThread, f.lostBootstrap, f.lostSend, f.hiddenReceipt = false, false, false, false, false, false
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
		f.lostSend, f.hiddenReceipt = true, true
		if _, err := s.StartManaged(ctx, "lead", req); err == nil {
			t.Fatal("expected a lost submission reply")
		}
		s = reopen(t, s, f)
		f.accepted, f.hiddenReceipt = accepted, false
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
	f.lostSend, f.hiddenReceipt = true, true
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

func TestMonitorDefiniteNoWriteCanRetryExactIDOrCancel(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		ctx := context.Background()
		s, f, req, owner := operationFixture(t)
		f.refuseSend = true
		_, err := s.StartManaged(ctx, "lead", req)
		if err == nil {
			t.Fatal("unwritten refusal unexpectedly launched")
		}
		result, err := s.Lookup(ctx, *owner, "lead", LookupRequest{ID: req.ID, FailedStart: &req, Cause: err})
		if err != nil {
			t.Fatal(err)
		}
		saved := result.(NativeStatus)
		if saved.Phase != "registered" || saved.Launch.State != "unsubmitted" || saved.Launch.Receipt != nil ||
			saved.Launch.Detail == "" || strings.Contains(saved.Launch.Detail, "private output") || f.reconciles != 0 {
			t.Fatalf("wrong proven-unwritten projection: %+v", saved.Submission)
		}
		selection, err := s.Store.Work(ctx)
		if err != nil || len(selection.Operations) != 0 {
			t.Fatalf("worker scheduled a settled preparation: %+v %v", selection, err)
		}
		s = reopen(t, s, f)
		if cancel {
			op, err := s.Cancel(ctx, "lead", req.ID)
			if err != nil || op.Launch.State != "canceled-unsent" || operationActive(op) || f.sends != 1 {
				t.Fatalf("exact cancellation did not uncharge the unsent preparation: %v", err)
			}
			continue
		}
		f.refuseSend = false
		accepted, err := s.StartManaged(ctx, "lead", req)
		if err != nil {
			t.Fatal(err)
		}
		op := accepted.(NativeStatus)
		if op.Phase != "launched" || op.Launch.MessageID != saved.Launch.MessageID || op.Launch.ThreadID != saved.Launch.ThreadID ||
			f.creates != 1 || f.starts != 1 || f.bootstraps != 1 || f.sends != 2 {
			t.Fatal("explicit retry did not reuse the original preparation")
		}
	}
}

func TestMonitorUnprovedBootstrapRemainsChargedAfterCancel(t *testing.T) {
	ctx := context.Background()
	s, f, req, _ := operationFixture(t)
	f.lostBootstrap, f.missingBootstrap = true, true
	saved, err := s.Start(ctx, "lead", req)
	if err == nil || !saved.Launch.BootstrapAttempted || saved.Launch.ThreadID == "" || saved.Launch.Detail == "" {
		t.Fatalf("bootstrap failure lost its precise identity: %v", err)
	}
	s = reopen(t, s, f)
	op, err := s.Cancel(ctx, "lead", req.ID)
	if err != nil || op.CanceledAt == nil || op.Launch.State != "bootstrapping" || !operationActive(op) {
		t.Fatalf("unproved bootstrap stopped holding capacity: %v", err)
	}
	if f.bootstraps != 1 || f.starts != 1 || f.sends != 0 {
		t.Fatal("recovery repeated native preparation")
	}
}

type launchSaveFailureClient struct {
	LaunchClient
	afterSend func()
}

func (c launchSaveFailureClient) SendWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	receipt, err := c.LaunchClient.SendWithOptions(ctx, thread, text, id, action, options)
	c.afterSend()
	return receipt, err
}

func TestMonitorFailedReceiptSaveReturnsDurableIntent(t *testing.T) {
	ctx := context.Background()
	s, f, req, _ := operationFixture(t)
	dir := s.Store.directory
	parked := dir + "-parked"
	s.Client = launchSaveFailureClient{LaunchClient: f, afterSend: func() {
		if err := os.Rename(dir, parked); err != nil {
			t.Fatal(err)
		}
	}}
	op, err := s.Start(ctx, "lead", req)
	if restoreErr := os.Rename(parked, dir); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if err == nil || op.Launch.State != "submitting" || op.Launch.Receipt != nil || op.Launch.ThreadID != f.thread {
		t.Fatalf("returned an unwritten acknowledgement: %+v %v", op.Launch, err)
	}
	s = reopen(t, s, f)
	s.Client = f
	got, err := s.StartManaged(ctx, "lead", req)
	if err != nil || got.(NativeStatus).Phase != "launched" || f.sends != 1 || f.starts != 1 || f.bootstraps != 1 {
		t.Fatalf("exact retry did not recover the one accepted assignment: %v", err)
	}
}

func TestMonitorLostReplyRecoversAlreadyVisibleAcceptance(t *testing.T) {
	s, f, req, _ := operationFixture(t)
	f.lostSend = true
	got, err := s.StartManaged(context.Background(), "lead", req)
	if err != nil || got.(NativeStatus).Phase != "launched" || f.sends != 1 || f.reconciles != 1 {
		t.Fatalf("lost response hid an available receipt: %v", err)
	}
}
