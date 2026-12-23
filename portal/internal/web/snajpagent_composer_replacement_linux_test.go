package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentDurableComposerReplacementStatus(t *testing.T) {
	for _, test := range []string{"sealed", "crossed writer", "outside seal", "crossed receipt"} {
		t.Run(test, func(t *testing.T) { testComposerReplacementStatus(t, test) })
	}
}

func testComposerReplacementStatus(t *testing.T, test string) {
	t.Helper()
	peer := newSnajpagentCompositionPeer()
	peer.launchAppStorePath = "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	f := newProtectedDirectHTTPFixtureWithPeer(t, false, peer)
	archive := newArchiveFixtureForHistory(t, f.protectedHistoryFixture, 2)
	archive.stopped.Executable = filepath.Join(peer.launchAppStorePath, "bin", "snajpagent")
	f.reopenPaired(t, GatewayTurnsWrite)
	configureDurableComposerRoute(f)
	f.server.config.SnajpagentNew.PairedWriter.PackageRoot = peer.launchAppStorePath
	f.server.config.SnajpagentNew.PairedWriter.Check = context.Context.Err
	ctx := t.Context()
	lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	dest := durableComposerFixtureDestination(lead)
	owner := lead.custody.Owner
	settings := savedSnajpagentComposerSelection(lead.selection)
	lead.release()
	const steerID = "45454545-4545-4545-8545-454545454545"
	const pendingID = "35353535-3535-4535-8535-353535353535"
	receipts := []struct {
		id   string
		mode inputdelivery.ManagedIntakeMode
	}{
		{directHTTPBrowserID, inputdelivery.ManagedIntakeQueue},
		{steerID, inputdelivery.ManagedIntakeSteer},
	}
	path := "/codex/conversations/" + f.audience.receipt.Slug + "/deliveries"
	landing := func() string {
		t.Helper()
		w := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
		if w.Code != http.StatusOK || grant == nil {
			t.Fatalf("durable landing status: %d", w.Code)
		}
		return grant.scope
	}
	oldScope := landing()

	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := store.InitializeIntake(ctx); err != nil {
			return err
		}
		for i, receipt := range receipts {
			sequence := f.initialSeq + uint64(2+i)
			prior, issuer := dest, owner
			if i == 0 {
				switch test {
				case "crossed writer":
					issuer.StartTicks++
				case "outside seal":
					sequence = archive.stopped.Sequence + 1
				case "crossed receipt":
					prior.ReceiptSHA256 = planDigest("another creation receipt")
				}
			}
			if err := seedComposerReplacementReceipt(ctx, store, prior, issuer, settings, receipt.id, receipt.mode, sequence, i == 0); err != nil {
				return err
			}
		}
		return nil
	})
	replaceComposerFixtureLead(t, f, archive)
	current, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatalf("reopened replacement: %v", err)
	}
	if current.custody.Owner != f.host.owner {
		t.Fatal("reader did not select the successor")
	}
	current.release()
	scope := landing()
	if scope == oldScope {
		t.Fatal("replacement reused the original browser grant")
	}

	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		ref := dest.Handle.Conversation
		key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: pendingID}
		dest.OwnerInstance, dest.Handle.Generation = f.host.owner.InstanceID, f.host.owner.InstanceID
		request := inputdelivery.ManagedIntakeRequest{Mode: inputdelivery.ManagedIntakeQueue, Message: directHTTPText, SelectionSHA256: planDigest("new offer")}
		_, err := store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
		return err
	})

	call := func(suffix string, sequence bool) *protectedHistoryResponse {
		return f.mountedRequest(t, path+suffix, scope, func(req *http.Request) {
			if sequence {
				req.Header.Set(snajpagentDeliveryReceiptsHeader, "queue-sequence")
			}
		})
	}
	if test != "sealed" {
		for _, suffix := range []string{"/" + directHTTPBrowserID, ""} {
			for _, modern := range []bool{false, true} {
				w := call(suffix, modern)
				if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "future_turn_queued") {
					t.Errorf("unproved old receipt published: HTTP %d %s", w.Code, w.Body)
				}
			}
		}
		if f.connects.Load() != 0 {
			t.Fatal("reading an unproved outcome contacted native")
		}
		return
	}
	for i, receipt := range receipts {
		w := call("/"+receipt.id, true)
		var out backend.DeliveryStatusV2
		wantEvent, wantTurn := "future_turn_queued", ""
		if receipt.mode == inputdelivery.ManagedIntakeSteer {
			wantEvent, wantTurn = "steering_added", strings.Repeat("a", 32)
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil ||
			out.ClientUserMessageID != receipt.id || out.Mode != backend.DeliveryMode(receipt.mode) || out.State != backend.DeliverySent ||
			out.Receipt == nil || out.Receipt.EventSequence != f.initialSeq+uint64(2+i) ||
			out.Receipt.EventKind != wantEvent || out.Receipt.TurnID != wantTurn || out.Receipt.QueueID != "" {
			t.Errorf("exact %s receipt lost its proof: HTTP %d %s", receipt.mode, w.Code, w.Body)
		}
	}
	for _, modern := range []bool{false, true} {
		w := call("", modern)
		want := []string{steerID, pendingID}
		if modern {
			want = append([]string{directHTTPBrowserID}, want...)
		}
		var out backend.DeliveryCollectionV2
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Entries) != len(want) ||
			out.Entries[len(want)-1].State != backend.DeliveryQueued {
			t.Errorf("collection with queue sequence=%t: HTTP %d %s", modern, w.Code, w.Body)
			continue
		}
		for i, id := range want {
			if out.Entries[i].ClientUserMessageID != id {
				t.Errorf("collection duplicated or reordered a receipt: %s", w.Body)
			}
		}
	}
	if w := f.mountedRequest(t, path+"/"+directHTTPBrowserID, oldScope, nil); w.Code < 400 || strings.Contains(w.Body.String(), "future_turn_queued") {
		t.Errorf("stale grant published a receipt: HTTP %d %s", w.Code, w.Body)
	}
	f.server.config.SnajpagentNew.CheckOperator = func(context.Context) error { return sessionlaunch.ErrHeld }
	if w := call("/"+directHTTPBrowserID, true); w.Code < 400 || strings.Contains(w.Body.String(), "future_turn_queued") {
		t.Errorf("revoked operator published a receipt: HTTP %d %s", w.Code, w.Body)
	}
	if f.connects.Load() != 0 {
		t.Fatal("reading saved outcomes contacted native")
	}
}

func seedComposerReplacementReceipt(ctx context.Context, store *inputdelivery.ManagedStore, dest inputdelivery.ManagedIntakeDestination,
	owner ownerlaunch.Owner, settings snajpagentSavedSelection, id string, mode inputdelivery.ManagedIntakeMode, sequence uint64, settle bool) error {
	ref := dest.Handle.Conversation
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: id}
	request := inputdelivery.ManagedIntakeRequest{Mode: mode, Message: directHTTPText, SelectionSHA256: planDigest("original offer")}
	event := "future_turn_queued"
	if mode == inputdelivery.ManagedIntakeSteer {
		request.TurnID, event = strings.Repeat("a", 32), "steering_added"
	}
	row, err := store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
	if err != nil {
		return err
	}
	attemptID := inputdelivery.ManagedIntakeAttemptID(row)
	detail, err := json.Marshal(snajpagentComposerDetail{Schema: 1, Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks,
		ReceiptID: dest.ReceiptID, ReceiptSHA256: dest.ReceiptSHA256, Settings: settings})
	if err != nil {
		return err
	}
	attempt := inputdelivery.ManagedAttempt{
		Schema: 1, InputIssued: true,
		Key:   inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ExternalID: attemptID},
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: fmt.Sprintf("%032x", sequence)},
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: snajpagentDurableComposerAction(mode, request.TurnID),
			Caller: ref.Member, Target: ref.Incarnation, Incarnation: ref.Incarnation, BindingRevision: dest.BindingRevision,
			Selection: request.SelectionSHA256, Operation: attemptID, Wire: request.Message, TurnID: request.TurnID, ControllerGeneration: 7,
			Frontier:   inputdelivery.ManagedFrontier{Sequence: sequence - 1, End: 100, SHA256: planDigest("frontier")},
			TextSHA256: inputdelivery.ManagedTextSHA256(request.Message), Detail: detail},
	}
	allow := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
	if won, err := store.IssueIntake(ctx, row, attempt, allow); err != nil || !won {
		return fmt.Errorf("link fixture: %v", err)
	}
	saved := attempt
	saved.InputProof, err = snajpagentComposerProof(attempt, snajpagentComposerReceipt{Receipt: sessionview.Receipt{
		RequestID: attempt.Claim.RequestID, Status: sessionview.Committed, Sequence: sequence, Event: event}})
	if err != nil {
		return err
	}
	if won, err := store.CAS(ctx, &attempt, saved, allow); err != nil || !won {
		return fmt.Errorf("retain fixture: %v", err)
	}
	if !settle {
		// Leave the accepted Steer linked to exercise HTTP before the
		// worker has published the already saved outcome to the intake.
		return nil
	}
	linked, err := store.LoadIntake(ctx, row.Key)
	if err != nil {
		return err
	}
	if won, err := store.ReconcileIntake(ctx, linked, 1); err != nil || !won {
		return fmt.Errorf("settle fixture: %v", err)
	}
	return nil
}

func replaceComposerFixtureLead(t *testing.T, f *protectedDirectHTTPFixture, fixture *archiveFixture) {
	t.Helper()
	scope := f.audience.receipt
	work := filepath.Join(scope.Workspace, "work", scope.Slug)
	manifest := readLeadRemovalFixture(t, filepath.Join(work, session.ManifestName))
	state := readLeadRemovalFixture(t, filepath.Join(work, "state.md"))
	record, _, _ := writeTerminalSnajpagentArchiveFixture(t, fixture, true)
	if err := os.Rename(filepath.Join(scope.Workspace, "archive", scope.Slug), work); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{session.ManifestName: manifest, "state.md": state} {
		if err := os.WriteFile(filepath.Join(work, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest, err := snajpagentArchiveDigest(record)
	if err != nil {
		t.Fatal(err)
	}
	original := fixture.lead
	cut, err := snajpagentManagedResumeCut(record, original.Spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	request, err := newSnajpagentManagedResume(planDigest("replacement"), original, record.Sample, cut)
	if err != nil {
		t.Fatal(err)
	}
	request.Archive = &sessionlaunch.ManagedResumeLink{ArchiveOperation: record.OperationID, ArchiveSHA256: digest}
	owner := original.Owner
	owner.InstanceID, owner.PID = strings.Repeat("d", 32), owner.PID+100
	host := compositionHostRequest(request.Spec.Descriptor)
	running := original.Running
	running.RequestRef, running.InvocationID = host, strings.Repeat("e", 32)
	ready := original.Supervisor
	ready.Descriptor, ready.InvocationID = request.Spec.Descriptor, running.InvocationID
	worker, err := supervisor.LeadStageRef(ready, request.Spec.Worker)
	if err != nil {
		t.Fatal(err)
	}
	resume := sessionlaunch.ManagedResumeRecord{Request: request, Phase: sessionlaunch.LeadProved,
		Host: &host, Running: &running, Supervisor: &ready, Worker: &worker, Owner: &owner}
	writeComposerFixtureResume(t, f.server, resume)
	controller := snajpagentContinuityController(scope)
	proved, err := controller.OpenLead(t.Context(), fixture.request.Creation, original.Binding,
		func(ctx context.Context, _ sessionlaunch.CreationRef) error { return ctx.Err() })
	if err != nil || proved.Owner != owner {
		t.Fatalf("fixture transfer could not be read: %v", err)
	}
	f.host.owner = owner
	f.server.snajpagentHistory.services.protected.host = composerReplacementHost{
		protectedHistoryHostFixture: f.host, previous: original.Owner,
	}
	f.host.inspect = func(ctx context.Context, _ int32, observed hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		observed.InvocationID = running.InvocationID
		return observed, ctx.Err()
	}
	f.audience.handle.Generation = owner.InstanceID
}

func writeComposerFixtureResume(t *testing.T, s *Server, resume sessionlaunch.ManagedResumeRecord) {
	t.Helper()
	scope := s.snajpagentHistoryScope(resume.Request.Spec.Descriptor.Slug)
	path := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace), "creation", scope.Slug+".json")
	before := readLeadRemovalFixture(t, path)
	if !bytes.HasPrefix(before, []byte(`{"schema":1,`)) || !bytes.HasSuffix(before, []byte("}\n")) {
		t.Fatal("original continuation is outside canonical schema")
	}
	body, err := json.Marshal(resume)
	if err != nil {
		t.Fatal(err)
	}
	after := bytes.Replace(before[:len(before)-2], []byte(`{"schema":1,`), []byte(`{"schema":4,`), 1)
	after = append(after, []byte(`,"resume":`)...)
	after = append(after, body...)
	after = append(after, '}', '\n')
	if err := os.WriteFile(path, after, 0600); err != nil {
		t.Fatal(err)
	}
}

type composerReplacementHost struct {
	*protectedHistoryHostFixture
	previous ownerlaunch.Owner
}

func (h composerReplacementHost) ExchangeWorker(ctx context.Context, fresh hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	reply, err := h.protectedHistoryHostFixture.ExchangeWorker(ctx, fresh, ready, uid, op, ref)
	if err == nil {
		reply.Receipt.PreviousOwner = h.previous
	}
	return reply, err
}
