package web

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestSnajpagentOrdinaryHistoryInventory(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 1, StartTicks: 1, BootID: "12345678-2222-4222-8222-123456789012"}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "2026-12-17-fixture", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: owner.SessionID,
	}
	initialID, initialText := strings.Repeat("9", 32), "Synthetic initial input"
	lead := &snajpagentHistoryLead{
		audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref}, receiptSHA256: strings.Repeat("c", 64)},
		custody: sessionlaunch.LeadCustody{Owner: owner, Phase: sessionlaunch.InputProved,
			Input: sessionview.Receipt{RequestID: initialID, Status: sessionview.Committed, Event: "input_received", Sequence: 3},
			Spec:  sessionlaunch.Spec{InitialOperationID: initialID}},
		receipt: snajpagentCreationReceipt{ReceiptID: strings.Repeat("d", 64), Request: snajpagentNewRequest{
			Kind: "new", InitialInput: snajpagentInitialInput{Text: initialText, WireSHA256: planDigest(initialText)},
		}},
	}
	lead.originalBinding.Revision = 3
	newDelivery := func(ordinary bool, id string, cut uint64) snajpagentDirectDelivery {
		return snajpagentDirectDelivery{
			key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
				Member: ref.Member, Conversation: ref.Incarnation, ExternalID: id},
			access: snajpagentDirectAccess{Owner: owner},
			admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
				ExpectedReceiptSHA256: lead.audience.receiptSHA256},
			intent: snajpagentDirectIntent{Ordinary: ordinary, Recipient: ref, BrowserID: id, Text: "Synthetic input",
				Selection: strings.Repeat("a", 64), Frontier: sessionview.DirectWatermark{
					Sequence: cut, End: cut * 50, SHA256: strings.Repeat("e", 64),
				}},
		}
	}
	t.Run("earlier only exact unresolved Direct", func(t *testing.T) {
		ctx := t.Context()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(root, ref.Session.Workspace)), 0700); err != nil {
			t.Fatal(err)
		}
		store, err := inputdelivery.ProvisionManaged(ctx, root, inputdelivery.ManagedProvisionScope{
			WorkspaceName: "fixture", Workspace: ref.Session.Workspace, StoreVersion: 2,
		}, func(_ context.Context, run func() error) error { return run() },
			func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close(context.WithoutCancel(ctx))
		admit := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
		save := func(delivery snajpagentDirectDelivery, id string) inputdelivery.ManagedAttempt {
			t.Helper()
			row := delivery.reservation(id, 7)
			if won, err := store.CAS(ctx, nil, row, admit); err != nil || !won {
				t.Fatalf("reserve synthetic Direct: won=%t error=%v", won, err)
			}
			issued := row
			issued.InputIssued = true
			if won, err := store.CAS(ctx, &row, issued, admit); err != nil || !won {
				t.Fatalf("issue synthetic Direct: won=%t error=%v", won, err)
			}
			return issued
		}
		delivery := newDelivery(false, "11111111-2222-4222-8222-123456789012", 125)
		bound := history.Watermark(delivery.intent.Frontier)
		issued := save(delivery, strings.Repeat("1", 32))
		census, err := readSnajpagentEarlierDeliveries(ctx, lead, bound, store)
		if err != nil || census.digest == ([32]byte{}) || census.frontier != (history.Watermark{}) {
			t.Fatalf("exact same-cut Direct held: %v", err)
		}
		current, err := store.Claimed(ctx, *issued.Claim)
		if err != nil || !reflect.DeepEqual(current, issued) {
			t.Fatal("read changed the unproved attempt")
		}
		if checkSnajpagentClippedHistorySend(ctx, lead, bound, store) == nil {
			t.Fatal("earlier-only exception reached the action fence")
		}
		for _, different := range []history.Watermark{
			{Sequence: bound.Sequence - 1, End: bound.End - 50, SHA256: bound.SHA256},
			{Sequence: bound.Sequence + 1, End: bound.End + 50, SHA256: bound.SHA256},
			{Sequence: bound.Sequence, End: bound.End + 1, SHA256: bound.SHA256},
			{Sequence: bound.Sequence, End: bound.End, SHA256: strings.Repeat("f", 64)},
		} {
			if _, err := readSnajpagentEarlierDeliveries(ctx, lead, different, store); err == nil {
				t.Fatalf("unsupported live cut %+v accepted", different)
			}
		}
		live := history.Watermark{Sequence: bound.Sequence + 25, End: bound.End + 1024, SHA256: strings.Repeat("c", 64)}
		provisional, err := readSnajpagentEarlierDeliveries(ctx, lead, live, store)
		if err != nil || provisional.digest != census.digest || provisional.frontier != bound {
			t.Fatalf("older Direct was not retained provisionally: %v", err)
		}
		if err := checkSnajpagentClippedHistorySend(ctx, lead, live, store); err == nil {
			t.Fatal("older provisional claim escaped the unchanged Send fence")
		}
		prefix := history.Watermark{Sequence: 110, End: 5500, SHA256: strings.Repeat("b", 64)}
		grant := &snajpagentHistoryGrant{scope: "fixture", audience: lead.audience}
		snapshot := ownerlaunch.JournalSnapshot{Owner: owner}
		key := func(w history.Watermark, rows snajpagentEarlierDeliveryCensus) [32]byte {
			t.Helper()
			got, err := snajpagentEarlierPageKey([32]byte{1}, grant, lead, snapshot, ownerlaunch.JournalFileID{Inode: 3},
				prefix, w, rows)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		advanced := live
		advanced.Sequence++
		advanced.End += 50
		advanced.SHA256 = strings.Repeat("a", 64)
		changed := provisional
		changed.digest[0]++
		if key(live, provisional) == key(advanced, provisional) || key(live, provisional) == key(live, changed) {
			t.Fatal("older cursor was not fenced by live cut and census")
		}
		if key(live, census) != key(advanced, census) {
			t.Fatal("the legacy Earlier cursor stopped supporting verified growth")
		}
		inputs, _, err := readSnajpagentPublicInputsWithFiles(ctx, lead, prefix, store, nil,
			make(map[uint64]inputdelivery.ManagedAttempt), true)
		if err != nil || len(inputs) != 0 {
			t.Fatal("a provisional claim supplied a prefix input")
		}
		conflicting := issued
		conflicting.Key.Kind, conflicting.Intent.Mode = inputdelivery.ManagedComposer, inputdelivery.ManagedComposer
		conflicting.Intent.ComposerAction, conflicting.Intent.TurnID = inputdelivery.ComposerSteer, strings.Repeat("3", 32)
		conflicting.Claim = &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: strings.Repeat("4", 32)}
		conflicting.InputIssued = false
		if won, err := store.CAS(ctx, nil, conflicting, admit); won || !errors.Is(err, inputdelivery.ErrConflict) {
			t.Fatalf("store must reject a crossed Composer key: won=%t error=%v", won, err)
		}
		for _, other := range []snajpagentDirectDelivery{
			newDelivery(true, delivery.key.ExternalID, bound.Sequence),
			func() snajpagentDirectDelivery {
				withFile := delivery
				withFile.intent.Files = &snajpagentDirectFiles{PrivateInputSHA256: strings.Repeat("f", 64), IDs: []string{"fixture-file"}}
				return withFile
			}(),
		} {
			row := other.reservation(issued.Claim.RequestID, 7)
			row.InputIssued = true
			if snajpagentEarlierPendingDirect(lead, bound, row) {
				t.Fatal("file or ordinary input joined the exception")
			}
		}
		req, err := delivery.directRequest(issued, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		if err != nil {
			t.Fatal(err)
		}
		settled := issued
		settled.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{Request: req, Status: sessionview.Rejected, Scoped: true}, req)
		if err != nil {
			t.Fatal(err)
		}
		if won, err := store.CAS(ctx, &issued, settled, admit); err != nil || !won {
			t.Fatalf("settle synthetic Direct: won=%t error=%v", won, err)
		}
		if fresh, err := readSnajpagentEarlierDeliveries(ctx, lead, bound, store); err != nil || fresh == census {
			t.Fatalf("publication census missed a changed input: %v", err)
		}
		second := newDelivery(false, "22222222-2222-4222-8222-123456789012", bound.Sequence)
		third := newDelivery(false, "33333333-2222-4222-8222-123456789012", bound.Sequence)
		save(second, strings.Repeat("2", 32))
		save(third, strings.Repeat("3", 32))
		if _, err := readSnajpagentEarlierDeliveries(ctx, lead, bound, store); err == nil {
			t.Fatal("two unresolved issues must hold")
		}
	})
	for _, tc := range []struct {
		name, event       string
		status            sessionview.ReceiptStatus
		seq               uint64
		crossed, wantHold bool
		badIntent         bool
	}{
		{name: "next input then Direct", status: sessionview.Committed, event: "input_received", seq: 126},
		{name: "crossed process", status: sessionview.Committed, event: "input_received", seq: 126, crossed: true, wantHold: true},
		{name: "off frontier", status: sessionview.Committed, event: "input_received", seq: 127, wantHold: true},
		{name: "raced steering", status: sessionview.Committed, event: "steering_added", seq: 127, wantHold: true},
		{name: "raced queue", status: sessionview.Committed, event: "future_turn_queued", seq: 127, wantHold: true},
		{name: "unsettled", status: sessionview.Pending, wantHold: true},
		{name: "lost initial reply", wantHold: true},
		{name: "crossed intent incarnation", status: sessionview.Pending, wantHold: true, badIntent: true},
		{name: "discarded", status: sessionview.Discarded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedPath(root, ref.Session.Workspace)), 0700); err != nil {
				t.Fatal(err)
			}
			store, err := inputdelivery.CreateManaged(ctx, root, ref.Session.Workspace, func(_ context.Context, run func() error) error { return run() })
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(context.WithoutCancel(ctx))
			save := func(row inputdelivery.ManagedAttempt, proof inputdelivery.ManagedInputProof) {
				t.Helper()
				issued, settled := row, row
				issued.InputIssued, settled.InputIssued, settled.InputProof = true, true, proof
				admit := func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }
				for _, step := range []struct {
					prior *inputdelivery.ManagedAttempt
					next  inputdelivery.ManagedAttempt
				}{{nil, row}, {&row, issued}, {&issued, settled}} {
					if step.prior == &issued && proof.State == "" {
						break
					}
					if won, err := store.CAS(ctx, step.prior, step.next, admit); err != nil || !won {
						t.Fatalf("save typed fixture: won=%t error=%v", won, err)
					}
				}
			}
			delivery := newDelivery(true, "11111111-2222-4222-8222-123456789012", 125)
			if tc.crossed {
				delivery.access.Owner.StartTicks++
			}
			row := delivery.reservation(strings.Repeat("1", 32), 7)
			if tc.badIntent {
				row.Intent.Incarnation = strings.Repeat("f", 64)
			}
			var proof inputdelivery.ManagedInputProof
			if tc.status != "" {
				proof, err = snajpagentOrdinaryInputProof(row, sessionview.Receipt{
					RequestID: row.Claim.RequestID, Status: tc.status, Event: tc.event, Sequence: tc.seq,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			save(row, proof)
			var earlierFiles *snajpagentDirectFiles
			if tc.name == "raced queue" {
				earlier := newDelivery(true, "33333333-2222-4222-8222-123456789012", 120)
				issued := earlier.reservation(strings.Repeat("3", 32), 6)
				queued, err := snajpagentOrdinaryInputProof(issued, sessionview.Receipt{
					RequestID: issued.Claim.RequestID, Status: sessionview.Committed, Event: "future_turn_queued", Sequence: 121,
				})
				if err != nil {
					t.Fatal(err)
				}
				save(issued, queued)
				attached := newDelivery(false, "44444444-2222-4222-8222-123456789012", 100)
				earlierFiles = &snajpagentDirectFiles{PrivateInputSHA256: strings.Repeat("a", 64),
					CaptionSHA256: strings.Repeat("b", 64), IDs: []string{"fixture-file-one", "fixture-file-two"}}
				attached.intent.Files = earlierFiles
				fileRow := attached.reservation(strings.Repeat("4", 32), 5)
				request, err := attached.directRequest(fileRow, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
				if err != nil {
					t.Fatal(err)
				}
				fileProof, err := snajpagentDirectProof(sessionview.DirectReceipt{Request: request, Status: sessionview.Committed,
					Scoped: true, Sequence: 101, Event: "input_received"}, request)
				if err != nil {
					t.Fatal(err)
				}
				save(fileRow, fileProof)
			}
			cut := history.Watermark{Sequence: 131, End: 6800, SHA256: strings.Repeat("d", 64)}
			recovery := &snajpagentPublicInputRecovery{}
			limit, err := readSnajpagentOrdinaryHistoryLimit(ctx, lead, cut, store, recovery)
			if tc.crossed || tc.badIntent {
				if err == nil || len(recovery.proofs) != 0 {
					t.Fatal("crossed ordinary claim was admitted for History")
				}
			} else if err != nil {
				t.Fatalf("ordinary History limit: %v", err)
			}
			if tc.wantHold && !tc.crossed && !tc.badIntent {
				pending := tc.status == "" || tc.status == sessionview.Pending
				atCut := history.Watermark(row.Intent.Frontier)
				check, tracked := recovery.proofs[*row.Claim]
				wantBound, wantFiles := atCut, 0
				if earlierFiles != nil {
					wantBound = history.Watermark(newDelivery(true, "33333333-2222-4222-8222-123456789012", 120).intent.Frontier)
					wantFiles = 1
				}
				if limit.bound != wantBound || limit.pending != pending || !tracked {
					t.Fatal("advancing ordinary effect did not retain the earliest exact pre-issue prefix and claim")
				}
				files := make(map[uint64]inputdelivery.ManagedAttempt)
				inputs, digest, err := readSnajpagentPublicInputsWithFiles(ctx, lead, limit.bound, store, nil, files, false)
				if err != nil || len(inputs) != wantFiles || len(files) != wantFiles || digest == "" ||
					earlierFiles != nil && inputs[101].privateSHA256 != earlierFiles.PrivateInputSHA256 {
					t.Fatalf("ordinary evidence entered the earlier prefix or displaced its file inventory: %v", err)
				}
				current, err := store.Claimed(ctx, *row.Claim)
				if err != nil || !check.matches(current) {
					t.Fatalf("original claim did not recheck: %v", err)
				}
				if pending {
					sameCut := &snajpagentPublicInputRecovery{}
					inputs, _, err := readSnajpagentPublicInputs(ctx, lead, atCut, store, sameCut)
					if err != nil || len(inputs) != 0 || len(sameCut.proofs) != 1 {
						t.Fatal("same-cut pending ordinary claim failed to fence the offer")
					}
					accepted := current
					accepted.InputProof, err = snajpagentOrdinaryInputProof(current, sessionview.Receipt{
						RequestID: current.Claim.RequestID, Status: sessionview.Committed, Event: "input_received", Sequence: 126,
					})
					if err != nil || !check.matches(accepted) {
						t.Fatal("same-row receipt settlement invalidated the retry proof")
					}
					changed := accepted
					changed.Intent.ControllerGeneration++
					if check.matches(changed) {
						t.Fatal("retry accepted a changed claim")
					}
					changed = accepted
					changed.InputProof.RequestID = strings.Repeat("b", 32)
					if check.matches(changed) {
						t.Fatal("retry accepted a crossed receipt")
					}
					if won, err := store.CAS(ctx, &current, accepted, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !won {
						t.Fatalf("settle exact fixture by original claim: %v", err)
					}
					fresh := &snajpagentPublicInputRecovery{}
					limit, err := readSnajpagentOrdinaryHistoryLimit(ctx, lead, cut, store, fresh)
					if err != nil || limit.bound != cut || limit.pending || len(fresh.proofs) != 0 {
						t.Fatal("the real next input did not release the Hold on a fresh read")
					}
					settled, _, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil)
					if err != nil || len(settled) != 1 || !settled[126].ordinary {
						t.Fatalf("settled ordinary input lost its exact History inventory: %v", err)
					}
					return
				}

				display := snajpagentOpenedPublicHistory{clipped: true,
					checkInputs: func(context.Context) error {
						t.Error("display proof was used for live Send eligibility")
						return sessionlaunch.ErrHeld
					},
					checkLiveInputs: func(ctx context.Context) error {
						return checkSnajpagentClippedHistorySend(ctx, lead, cut, store)
					},
				}
				if err := display.checkSend(ctx); err != nil {
					t.Fatalf("settled race withheld independent Direct at the live cut: %v", err)
				}
				inflight := newDelivery(false, "55555555-2222-4222-8222-123456789012", cut.Sequence)
				inflight.intent.Frontier = sessionview.DirectWatermark(cut)
				issued := inflight.reservation(strings.Repeat("5", 32), 8)
				save(issued, inputdelivery.ManagedInputProof{})
				if err := display.checkSend(ctx); err == nil {
					t.Fatal("unresolved Direct at the live cut did not fence the offer")
				}
			}

			if tc.wantHold {
				if got, _, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil); err == nil || len(got) != 0 {
					t.Fatal("unproved ordinary input entered the inventory")
				}
				return
			}
			if tc.status == sessionview.Discarded {
				if got, _, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil); err != nil || len(got) != 0 {
					t.Fatalf("discarded no-effect receipt changed History: %v", err)
				}
				return
			}
			later := newDelivery(false, "22222222-2222-4222-8222-123456789012", 130)
			direct := later.reservation(strings.Repeat("2", 32), 8)
			request, err := later.directRequest(direct, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
			if err != nil {
				t.Fatal(err)
			}
			directProof, err := snajpagentDirectProof(sessionview.DirectReceipt{
				Request: request, Status: sessionview.Committed, Scoped: true, Sequence: 131, Event: "input_received",
			}, request)
			if err != nil {
				t.Fatal(err)
			}
			save(direct, directProof)
			inputs, digest, err := readSnajpagentPublicInputs(ctx, lead, cut, store, nil)
			want := planDigest(fmt.Sprintf("3:%s\n126:6250:%s:%s\n131:6500:%s:%s\n", planDigest(initialText),
				row.Intent.Frontier.SHA256, row.Intent.TextSHA256, direct.Intent.Frontier.SHA256, direct.Intent.TextSHA256))
			if err != nil || digest != want || len(inputs) != 2 || !inputs[126].ordinary || inputs[131].ordinary {
				t.Fatalf("ordinary and later Direct inventory did not compose: %v", err)
			}
			masked := history.Row{ID: "event/126/input_received", Role: "user", Text: "<redacted:secret>",
				Input: history.ProtectedTurnInput{Sequence: 126}}
			source := snajpagentPublicHistorySource{store: store, lead: lead, inputs: inputs, initialSequence: 3,
				Source: protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
					return history.NativePage{Target: ref, Watermark: req.Watermark, Rows: []history.Row{masked}}, nil
				})}
			for _, before := range []uint64{132, 130} {
				got, err := source.ReadHistoryPage(ctx, history.PageRequest{Target: ref, Watermark: cut, Before: before})
				if err != nil || len(got.Rows) != 1 || got.Rows[0].ID != masked.ID || got.Rows[0].Text != masked.Text {
					t.Fatalf("masked input at before=%d did not survive recheck: %v", before, err)
				}
			}
		})
	}
}

func TestSnajpagentOrdinaryHistoryOfferSkipsCompletedIdleCuts(t *testing.T) {
	fixture := newSnajpagentDirectFixture(t)
	server := fixture.server
	ctx := t.Context()
	owner, ref := fixture.claim.Owner, fixture.claim.Recipient
	installed := &SnajpagentNewServices{RetainedPairedWriter: &SnajpagentPairedWriter{PackageRoot: t.TempDir()}}
	server.config.SnajpagentNew = installed
	server.snajpagentHistory = &snajpagentHistoryRuntime{services: SnajpagentHistoryServices{
		protected: &snajpagentProtectedHistoryServices{storeVersion: 1},
	}}
	binding := session.BackendBinding{
		Revision: 3, State: "ready", Backend: ref.Backend, Workspace: ref.Session.Workspace,
		Slug: ref.Session.Slug, SessionIncarnation: ref.Session.Incarnation,
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: ref.Incarnation, NativeID: ref.NativeID, State: "ready"}},
	}
	lead := &snajpagentHistoryLead{
		binding: binding, originalBinding: binding,
		audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref},
			lookupSend: true, receiptSHA256: strings.Repeat("c", 64),
			receipt: SnajpagentReceiptScope{Workspace: ref.Session.Workspace}},
		custody: sessionlaunch.LeadCustody{Owner: owner, Phase: sessionlaunch.InputProved,
			Spec: sessionlaunch.Spec{
				Worker:     supervisor.WorkerRequest{Action: supervisor.WorkerStart, NativeTeamFallback: true},
				Descriptor: supervisor.Descriptor{AppStorePath: installed.RetainedPairedWriter.PackageRoot},
			}},
		receipt: snajpagentCreationReceipt{Schema: snajpagentTeamNewReceiptSchema, ReceiptID: strings.Repeat("d", 64),
			Request: snajpagentNewRequest{Kind: "new", Profile: providerconfig.Gateway,
				Team: &snajpagentNewTeam{Preset: teamruntime.Preset{ID: "delegated"}}}},
	}
	grant := &snajpagentHistoryGrant{audience: lead.audience}
	if !server.snajpagentOrdinarySendScope(lead) {
		t.Fatal("fixture is outside retained ordinary Send scope")
	}
	delivery := snajpagentDirectDelivery{key: fixture.key(), intent: fixture.intent, access: snajpagentDirectAccess{Owner: owner},
		admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID, ExpectedReceiptSHA256: lead.audience.receiptSHA256}}
	row := delivery.reservation(fixture.claim.RequestID, 7)
	request, err := delivery.directRequest(row, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	proof, err := snajpagentDirectProof(sessionview.DirectReceipt{
		Request: request, Status: sessionview.Committed, Scoped: true,
		Event: "input_received", Sequence: request.Watermark.Sequence + 1,
	}, request)
	if err != nil {
		t.Fatal(err)
	}
	err = fixture.withManagedStore(ctx, true, func(_ *os.File, store *inputdelivery.ManagedStore) error {
		issued, settled := row, row
		issued.InputIssued, settled.InputIssued, settled.InputProof = true, true, proof
		for _, step := range []struct {
			prior *inputdelivery.ManagedAttempt
			next  inputdelivery.ManagedAttempt
		}{{nil, row}, {&row, issued}, {&issued, settled}} {
			if won, err := store.CAS(ctx, step.prior, step.next, func(context.Context, inputdelivery.ManagedAttempt) error { return nil }); !won || err != nil {
				t.Fatalf("seed retained Direct: won=%t err=%v", won, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var proofChecks int
	installed.CheckOperator = func(context.Context) error {
		// Count entry to the native proof after all five admission scans.
		// This fixture has no native owner and must stop before any exchange.
		proofChecks++
		return sessionlaunch.ErrHeld
	}
	cut := history.Watermark{Sequence: 124, End: 4096, SHA256: strings.Repeat("e", 64)}
	pinned := snajpagentPinnedHistory{bound: cut, snapshot: ownerlaunch.JournalSnapshot{Owner: owner}}
	turn, response := strings.Repeat("a", 32), strings.Repeat("b", 32)
	state := sessionview.State{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256,
		LastCompleted: sessionview.CompletedResponseRoute{Turn: turn, Response: response, Sequence: 121}}
	timing := snajpagentHistoryTiming{owner: owner, bound: cut,
		turn: history.TurnTiming{TurnID: turn, StartedAtMS: 100, CompletedAtMS: 200}}
	page := backend.TranscriptPage{Transcript: backend.Transcript{
		Entries: []backend.TranscriptEntry{{ItemID: response + "/0", TurnID: turn, TurnStatus: "completed"}},
	}}
	offer := func(state sessionview.State, timing *snajpagentHistoryTiming, page *backend.TranscriptPage) {
		t.Helper()
		if got := server.snajpagentOrdinaryHistoryOffer(ctx, grant, lead, pinned, strings.Repeat("d", 64), state, timing, page); got != "" {
			t.Fatal("negative test fixture returned ordinary authority")
		}
	}
	for range 4 {
		offer(state, &timing, &page)
		public := timing
		public.displayFinalID = response + "/0"
		offer(state, &public, &backend.TranscriptPage{})
	}
	if proofChecks != 0 {
		t.Fatalf("eight completed Newest reads reached terminal proof %d times", proofChecks)
	}

	wrongDigest := timing
	wrongDigest.bound.SHA256 = strings.Repeat("0", 64)
	offer(state, &wrongDigest, &page) // Equal sequence and length do not establish the same cut.
	pinned.bound = history.Watermark{Sequence: 130, End: 4600, SHA256: strings.Repeat("f", 64)}
	state.Sequence, state.End, state.SHA256 = pinned.bound.Sequence, pinned.bound.End, pinned.bound.SHA256
	offer(state, &timing, &page) // An older or clipped page cannot exclude failure at the live cut.
	timing.bound = pinned.bound
	timing.turn.TurnID = strings.Repeat("c", 32)
	timing.displayFinalID = response + "/0"
	offer(state, &timing, &page) // A prior successful response can precede this closed failed turn.
	state.LastCompleted.Turn, state.LastCompleted.Response = timing.turn.TurnID, strings.Repeat("e", 32)
	offer(state, &timing, &page) // A completed cycle in the failed turn still cannot exclude failure.
	if proofChecks != 4 {
		t.Fatalf("four ambiguous Newest reads reached terminal proof %d times", proofChecks)
	}

	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: t.TempDir()}
	lead.custody.Spec.Descriptor.AppStorePath = installed.PairedWriter.PackageRoot
	if server.snajpagentOrdinarySendScope(lead) {
		t.Fatal("the current primary gained retained ordinary Send scope")
	}
	installed.FailedDirectReaderMode = func(string, string) history.FailedDirectProofMode {
		t.Error("ordinary Send tried to use the primary's private lookup")
		return history.FailedDirectBound
	}
	offer(state, &timing, &page)
	op := &snajpagentWebDirect{server: server, grant: grant, lead: lead}
	if _, err := op.proveOrdinary(ctx, snajpagentDirectPin{journal: new(ownerlaunch.JournalPin)}, nil); !errors.Is(err, sessionlaunch.ErrHeld) || proofChecks != 4 {
		t.Fatalf("primary gained ordinary POST admission or offer: %v, %d checks", err, proofChecks)
	}
}

func TestSnajpagentOrdinaryHistoryOfferHeaders(t *testing.T) {
	direct := strings.Repeat("d", 64)
	ordinary := snajpagentOrdinarySendFrontier([32]byte{1}, direct)
	if ordinary == direct || !messageDigestPattern.MatchString(ordinary) || snajpagentOrdinarySendFrontier([32]byte{1}, "") != "" {
		t.Fatal("ordinary intent did not use a distinct signing purpose")
	}
	for _, afterWrite := range []bool{false, true} {
		w := &snajpagentHistoryTransport{ResponseWriter: httptest.NewRecorder()}
		var scopeChecks, actionChecks int
		w.checkPublication = func(context.Context) error { scopeChecks++; return nil }
		bindSnajpagentOrdinaryHistoryOffer(w, ordinary, func(context.Context) error {
			actionChecks++
			if actionChecks == 1 {
				return nil
			}
			return sessionlaunch.ErrHeld
		})
		if err := w.checkPublication(t.Context()); err != nil || w.Header().Get(snajpagentSendFrontierHeader) != ordinary ||
			w.Header().Get(snajpagentOrdinarySendHeader) != "1" {
			t.Fatalf("proved ordinary header pair: %v", err)
		}
		w.wrote = afterWrite
		err := w.checkPublication(t.Context())
		if scopeChecks != 2 || afterWrite && !errors.Is(err, sessionlaunch.ErrHeld) ||
			!afterWrite && (err != nil || w.Header().Get(snajpagentSendFrontierHeader) != "" || w.Header().Get(snajpagentOrdinarySendHeader) != "") {
			t.Fatalf("ordinary action authority loss after write=%t: %v", afterWrite, err)
		}
	}
}

func TestSnajpagentFailedDirectMatchesIndependentClaim(t *testing.T) {
	session := strings.Repeat("a", 32)
	input := snajpagentOrdinaryFailedDirect{Sequence: 7,
		Predecessor: history.Watermark{Sequence: 6, End: 640, SHA256: strings.Repeat("d", 64)},
		WireSHA256:  strings.Repeat("e", 64), RequestID: strings.Repeat("b", 32), InstanceID: strings.Repeat("c", 32)}
	claim := inputdelivery.ManagedClaim{SessionID: session, RequestID: input.RequestID, InstanceID: input.InstanceID}
	prior := snajpagentPublicInput{claim: claim, predecessor: inputdelivery.ManagedFrontier(input.Predecessor), textSHA256: input.WireSHA256}
	if !prior.matchesFailedDirect(session, input) {
		t.Fatal("exact saved Direct and inventory disagree")
	}
	for name, change := range map[string]func(*snajpagentPublicInput){
		"crossed request":  func(row *snajpagentPublicInput) { row.claim.RequestID = strings.Repeat("3", 32) },
		"crossed producer": func(row *snajpagentPublicInput) { row.claim.InstanceID = strings.Repeat("4", 32) },
		"crossed session":  func(row *snajpagentPublicInput) { row.claim.SessionID = strings.Repeat("5", 32) },
		"crossed frontier": func(row *snajpagentPublicInput) { row.predecessor.End++ },
		"crossed wire":     func(row *snajpagentPublicInput) { row.textSHA256 = strings.Repeat("6", 64) },
		"steering":         func(row *snajpagentPublicInput) { row.steerTurn = strings.Repeat("7", 32) },
		"attached":         func(row *snajpagentPublicInput) { row.privateSHA256 = strings.Repeat("8", 64) },
		"ordinary":         func(row *snajpagentPublicInput) { row.ordinary = true },
	} {
		t.Run(name, func(t *testing.T) {
			crossed := prior
			change(&crossed)
			if crossed.matchesFailedDirect(session, input) {
				t.Fatal("changed independent inventory qualified the failed Direct")
			}
		})
	}
}
