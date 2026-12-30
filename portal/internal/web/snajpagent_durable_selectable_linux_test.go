package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentDurableSendSelectableSoloRestart(t *testing.T) {
	ctx := t.Context()
	peer := newSnajpagentCompositionPeer()
	peer.selectable = true
	menu := testSnajpagentSelectionMenu()
	menu.FallbackOriginalEffort = true
	menu.Fallback = &providerconfig.SubscriptionFallback{
		Model: providerconfig.Model{ID: "subscription-model"}, Daybreak: true,
	}
	var launch []byte
	var settings sessionview.PrimarySettings
	peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
		request := receipt.Request
		menu.Profiles[0].HostProvider = request.HostProvider
		menu.Profiles[0].Models = []providerconfig.LaunchModel{{ID: request.Model, Efforts: []string{request.Effort}}}
		menu.Initial = providerconfig.Selection{
			Profile: request.Profile, Model: providerconfig.Model{ID: request.Model, Effort: request.Effort},
		}
		receipt.Snajpagent.GoalPolicyV1 = true
		receipt.Snajpagent.OriginalEffortFallback = true
		receipt.Snajpagent.IRCControlVersion = 1
		var err error
		launch, err = prepareSnajpagentLeadConfig(selectableProviderConfig(menu), receipt.Snajpagent, &menu)
		if err != nil {
			t.Fatal(err)
		}
		receipt.Snajpagent.ConfigDigest = planDigest(string(launch))
		spec.Worker.ConfigDigest = receipt.Snajpagent.ConfigDigest
		spec.Worker.GoalPolicyV1, spec.Worker.IRCControl = true, true
		spec.Worker.ManagedNewV1, err = receipt.managedCommitment()
		if err != nil {
			t.Fatal(err)
		}
		settings = sessionview.PrimarySettings{Provider: string(request.Profile), Model: request.Model, Effort: request.Effort}
	}
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
	authDir := t.TempDir()
	defaultMenu := menu.Clone()
	defaultMenu.Fallback, defaultMenu.FallbackOriginalEffort = nil, false
	var operators atomic.Int32
	configure := func(installed *SnajpagentNewServices) {
		installed.AuthDirectory = authDir
		installed.SelectionMenu = &defaultMenu
		installed.OriginalEffortFallbackMenu = &menu
		installed.CheckProviderMenu = context.Context.Err
		installed.CheckOriginalEffortFallbackMenu = context.Context.Err
		installed.CheckOperator = func(context.Context) error {
			operators.Add(1)
			return sessionlaunch.ErrHeld
		}
		installed.PreviousPrimaryWriter = &SnajpagentPairedWriter{
			PackageRoot: f.config.PackageRoot, DurableDirectSnapshotReady: true, Check: context.Context.Err,
		}
	}
	reopen := func() {
		f.reopenPaired(t, GatewayTurnsWrite, configure)
		f.server.installedTeams = &agentteams.Installed{}
		f.server.config.SnajpagentNew.DurableSend = true
	}
	reopen()
	lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	writeProtectedHistoryWorkerLaunch(t, lead.custody, authDir, launch)
	custody, audience := lead.custody, lead.audience
	if !snajpagentCanSelectPrimary(custody.Spec.Worker) || custody.Spec.Worker.FixedPrimarySelection ||
		!custody.Spec.Worker.GoalPolicyV1 || !lead.receipt.Snajpagent.OriginalEffortFallback ||
		lead.receipt.Request.Team != nil || lead.selection.Selectable || lead.selectionLaunch != nil {
		t.Fatal("fixture did not reopen the unbound production selectable Solo launch")
	}
	t.Run("paired uploads", func(t *testing.T) {
		installed := f.server.config.SnajpagentNew
		original := f.server.config.PackageRoot
		writer := installed.PairedWriter
		defer func() { installed.PairedWriter = writer; f.server.config.PackageRoot = original }()
		f.server.config.PackageRoot = t.TempDir()
		pair := &SnajpagentPairedWriter{PackageRoot: custody.Spec.Descriptor.AppStorePath, CheckFileContinuity: context.Context.Err}
		installed.PairedWriter = pair
		if f.server.checkPairedSnajpagentDirectFiles(ctx, lead) == nil {
			t.Fatal("unqualified selectable writer admitted files")
		}
		pair.AllowsFreshDurableComposer = true
		if err := f.server.checkPairedSnajpagentDirectFiles(ctx, lead); err != nil {
			t.Fatalf("file grant on selectable Solo: %v", err)
		}
	})
	t.Run("active Composer selection", func(t *testing.T) {
		active := *lead
		state := sessionview.State{
			Active: true, ActiveTurnID: strings.Repeat("a", 32),
			Provider: settings.Provider, Model: settings.Model, Effort: settings.Effort,
			SettingsRevision: planDigest("active settings"),
			GoalPolicy:       sessionview.ManagedGoalPolicy{Selectable: true, Phase: sessionview.GoalPolicyActive},
		}
		selectCurrent := func() (snajpagentFrontierSelection, error) {
			return f.server.snajpagentComposerSelection(ctx, &active, state)
		}
		got, err := selectCurrent()
		if err != nil || !got.Selectable || got.CatalogRevision == "" || got.AuthorityRevision == "" || got.Model != settings.Model {
			t.Fatalf("active selectable Solo lost its Composer selection: %+v, %v", got, err)
		}
		state.Model = "outside-menu"
		if _, err := selectCurrent(); err == nil {
			t.Fatal("accepted changed model")
		}
		state.Model = settings.Model
		state.ProtectedDirectRevision = state.SettingsRevision
		if _, err := selectCurrent(); err == nil {
			t.Fatal("accepted idle revision on an active turn")
		}
		state.ProtectedDirectRevision = ""
		state.Active = false
		state.ActiveTurnID = ""
		if _, err := selectCurrent(); err == nil {
			t.Fatal("accepted idle Solo without Direct revision")
		}
	})
	ref := audience.handle.Conversation
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
	var queued inputdelivery.ManagedIntake
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := store.InitializeIntake(ctx); err != nil {
			return err
		}
		settingsDigest, policy, _, err := f.server.snajpagentDurableLeadFingerprints(ctx, lead, store)
		if err != nil {
			return err
		}
		dest := inputdelivery.ManagedIntakeDestination{
			Handle: audience.handle, ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: audience.receiptSHA256,
			BindingRevision: lead.originalBinding.Revision, DeletionEpoch: audience.deletionEpoch, OwnerInstance: custody.Owner.InstanceID,
			SettingsSHA256: settingsDigest, PolicySHA256: policy,
		}
		queued, err = store.AdmitIntake(ctx, key, dest, inputdelivery.ManagedIntakeRequest{
			Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText, SelectionSHA256: snajpagentDurableSendSelection(dest),
		}, context.Context.Err)
		return err
	})
	lead.release()

	wire := f.directFixture(directHTTPText)
	bound := wire.intent.Frontier
	revision := planDigest("fixture D selectable settings")
	const goalRevision = 1
	wire.intent.ProtectedDirectRevision = revision
	f.observeState = func(state *sessionview.State) {
		state.ManagedNewOffV1 = false
		state.Provider, state.Model, state.Effort = settings.Provider, settings.Model, settings.Effort
		state.GoalPolicy = sessionview.ManagedGoalPolicy{Selectable: true, Phase: sessionview.GoalPolicyActive}
		state.SettingsRevision, state.ProtectedDirectRevision = revision, revision
		state.ActiveGoals.GoalSetRevision = goalRevision
	}
	f.native.pin = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
		pinned, err := f.config.SnajpagentHistory.protected.open(ctx, nil, snajpagentProtectedSourceRequest{
			dotdir: dotdir, executable: executable, cgroup: group, owner: owner, ref: ref,
			initialID: f.initialID, initialSequence: f.initialSeq, paging: true,
		})
		if err != nil {
			return snajpagentDirectPin{}, err
		}
		state, err := pinned.observe(ctx)
		if err != nil {
			pinned.close()
			return snajpagentDirectPin{}, err
		}
		return snajpagentDirectPin{snapshot: pinned.snapshot, initial: state, observe: pinned.observe, close: pinned.close}, nil
	}
	var frames atomic.Int32
	var postLinkHold bool
	runPeer := func(w *initialInputWirePeer, timerBusy, attached bool) error {
		features := []string{"observe", "control", "receipts", sessionview.DirectSubmitCapability,
			sessionview.SelectPrimaryCapability, sessionview.SnapshotReadyCapability, sessionview.GoalReadCapability,
			sessionview.GoalPolicyCapability, sessionview.GoalMutateCapability}
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": custody.Owner.SessionID, "instance": custody.Owner.InstanceID, "features": features,
		}); err != nil {
			return err
		}
		if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
			"schema": 4, "seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256,
			"active": false, "active_turn_id": nil, "active_goal_count": 0, "goal_set_revision": goalRevision,
			"provider": settings.Provider, "model": settings.Model, "effort": settings.Effort, "service_tier": "",
			"settings_revision": revision, "protected_direct_revision": revision,
			sessionview.GoalPolicyMarker: initialInputFrame{"selectable": true, "policy_generation": 0, "enabled": false, "phase": "active"},
		}}); err != nil {
			return err
		}
		snapshot := initialInputFrame{"type": sessionview.SnapshotReadyCapability, "session": custody.Owner.SessionID,
			"instance": custody.Owner.InstanceID, "watermark": initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}}
		goalRequest := initialInputFrame{"type": snapshot["type"], "session": snapshot["session"], "instance": snapshot["instance"],
			"watermark": snapshot["watermark"], "goal_set_revision": goalRevision}
		if timerBusy {
			if err := w.exchange(goalRequest, initialInputFrame{"type": snapshot["type"], "status": "busy"}); err != nil {
				return err
			}
			return w.closed()
		}
		if err := w.exchange(goalRequest, initialInputFrame{"type": snapshot["type"], "status": "conflict"}); err != nil {
			return err
		}
		if err := w.exchange(snapshot, initialInputFrame{"type": snapshot["type"], "status": "ok",
			"session": snapshot["session"], "instance": snapshot["instance"], "watermark": initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}}); err != nil {
			return err
		}
		if attached {
			if err := w.exchange(initialInputFrame{"type": "reserve"},
				initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}); err != nil {
				return err
			}
			return w.closed()
		}
		if postLinkHold {
			if err := wire.bindWire(w); err != nil {
				return err
			}
			frame, err := w.read()
			id, _ := frame["id"].(string)
			if err != nil || len(frame) != 2 || frame["type"] != "receipt" || !snajpagentNativeID.MatchString(id) {
				return fmt.Errorf("D expected the exact pre-commit receipt miss: %v", err)
			}
			if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
				return err
			}
			return w.closed()
		}
		proved, err := acceptDurableWorkerDirect(w, wire)
		if err != nil {
			return err
		}
		frames.Add(1)
		if err := w.reply(proved.reply(sessionview.Committed, bound.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	f.native.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		if owner != custody.Owner || f.peer == nil {
			return nil, nil, sessionlaunch.ErrHeld
		}
		f.connects.Add(1)
		socket, done := startSnajpagentInitialInputPeer(t, f.peer)
		f.done = done
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, context.Context.Err, err
	}

	attempt := func() error {
		return f.server.withSnajpagentDurableHead(ctx, audience.receipt, queued,
			func(lead *snajpagentHistoryLead, store *inputdelivery.ManagedStore, current inputdelivery.ManagedIntake) error {
				return f.server.advanceSnajpagentDurableSend(ctx, lead, store, current)
			})
	}
	load := func() (row inputdelivery.ManagedIntake) {
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			var err error
			row, err = store.LoadIntake(ctx, key)
			return err
		})
		return row
	}
	assertUnissued := func() {
		t.Helper()
		row := load()
		if row.State != inputdelivery.ManagedIntakeQueued || row.Attempt != 0 || !row.Head ||
			row.Native != nil || row.Sequence != queued.Sequence || frames.Load() != 0 {
			t.Fatal("refusal changed the original unissued head")
		}
		queued = row
	}
	for _, held := range []struct{ timer, attached bool }{{timer: true}, {attached: true}} {
		f.peer = func(w *initialInputWirePeer) error { return runPeer(w, held.timer, held.attached) }
		before := f.connects.Load()
		err := attempt()
		expected := err == nil && held.timer || held.attached && errors.Is(err, sessionview.ErrControllerBusy)
		if !expected || f.connects.Load() != before+1 {
			t.Fatalf("selectable D failed before the expected native hold: worker=%v", err)
		}
		awaitInitialInputPeer(t, f.done)
		assertUnissued()
	}

	services := f.server.snajpagentHistory.services.protected
	savedMenu := services.selectionMenu
	connectionsBefore := f.connects.Load()
	services.selectionMenu = nil
	if err := attempt(); !errors.Is(err, sessionlaunch.ErrHeld) || f.connects.Load() != connectionsBefore {
		t.Fatalf("absent protected menu did not hold before native: %v", err)
	}
	services.selectionMenu = savedMenu
	assertUnissued()

	configPath := filepath.Join(custody.Spec.InstanceDirectory, "members", "lead", "config-"+custody.Spec.Worker.ID+".ini")
	if err := os.WriteFile(configPath, append(append([]byte(nil), launch...), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := attempt(); !errors.Is(err, sessionlaunch.ErrHeld) || f.connects.Load() != connectionsBefore {
		t.Fatalf("changed launch did not hold before native: %v", err)
	}
	if err := os.WriteFile(configPath, launch, 0600); err != nil {
		t.Fatal(err)
	}
	assertUnissued()

	// The D binder adds an Inspect. Hold the fourth check after the
	// acknowledged link, before the original frame can reach the writer.
	postLinkHold = true
	f.peer = func(w *initialInputWirePeer) error { return runPeer(w, false, false) }
	initialInspects := f.host.hostInspects.Load()
	f.host.inspect = func(ctx context.Context, call int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		if call-initialInspects == 4 {
			return fresh, sessionlaunch.ErrHeld
		}
		return fresh, ctx.Err()
	}
	if err := attempt(); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("D post-link hold did not reach the final check: %v", err)
	}
	awaitInitialInputPeer(t, f.done)
	requeued := load()
	if requeued.State != inputdelivery.ManagedIntakeQueued || requeued.Attempt != 1 || !requeued.Head ||
		requeued.Sequence != queued.Sequence || frames.Load() != 0 {
		t.Fatal("D did not retain the same queued head after proving no frame")
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		attempt, err := store.LoadIntakeAttempt(ctx, requeued)
		if err != nil || attempt.InputProof.State != inputdelivery.ManagedProofRefused || attempt.InputProof.Sequence != 0 {
			return fmt.Errorf("D lost the first private refusal: %v", err)
		}
		return nil
	})
	postLinkHold = false

	reopen()
	var wireErr atomic.Pointer[error]
	f.peer = func(w *initialInputWirePeer) error {
		err := runPeer(w, false, false)
		if err != nil {
			wireErr.Store(&err)
		}
		return err
	}
	f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		return fresh, waitDurableFixtureInspect(ctx)
	}
	inspectBefore := f.host.hostInspects.Load()
	if err := f.server.startSnajpagentDurableSend(ctx); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for {
		if err := wireErr.Load(); err != nil {
			t.Fatal(*err)
		}
		row := load()
		if row.State == inputdelivery.ManagedIntakeSent {
			if row.Attempt != 2 || row.Native == nil || *row.Native == *requeued.Native || row.Sequence != queued.Sequence || frames.Load() != 1 ||
				f.connects.Load() != 4 || operators.Load() != 0 {
				t.Fatal("restart did not deliver the original queue position exactly once without an operator")
			}
			if inspections := f.host.hostInspects.Load() - inspectBefore; inspections != 4 {
				t.Fatalf("selectable D owner checks = %d, want the binder, initial, pre-CAS and post-CAS checks", inspections)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				attempt, err := store.LoadIntakeAttempt(ctx, row)
				if err != nil || attempt.InputProof.State != inputdelivery.ManagedProofAccepted ||
					attempt.InputProof.Sequence != bound.Sequence+1 || attempt.Claim == nil || *attempt.Claim != *row.Native {
					return fmt.Errorf("missing exact native receipt: %v", err)
				}
				return nil
			})
			return
		}
		select {
		case <-wait.Done():
			t.Fatalf("released selectable D remained %s with attempt %d", row.State, row.Attempt)
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func TestSnajpagentDurableDirectTimerProof(t *testing.T) {
	for _, test := range []struct {
		name  string
		goal  string
		plain string
		want  error
	}{
		{name: "nonempty goal positive", goal: "ok"},
		{name: "empty goal positive", goal: "conflict", plain: "ok"},
		{name: "genuine timer hold", goal: "busy", want: errSnajpagentDirectTimerUnavailable},
		{name: "unavailable goal proof", goal: "unavailable", want: errSnajpagentDirectTimerUnavailable},
		{name: "invalid goal proof", goal: "invalid", want: errSnajpagentDirectTimerUnavailable},
		{name: "unsupported goal proof", want: errSnajpagentDirectTimerUnavailable},
		{name: "nonempty plain refusal", goal: "conflict", plain: "busy", want: errSnajpagentDirectTimerUnavailable},
		{name: "changed watermark", goal: "conflict", plain: "wrong-cut", want: sessionview.ErrProtocol},
		{name: "lost reply", goal: "lost", want: io.EOF},
		{name: "shared deadline", goal: "conflict", plain: "late", want: context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := sessionview.Identity{SessionID: strings.Repeat("3", 32), InstanceID: strings.Repeat("4", 32)}
			bound := sessionview.DirectWatermark{Sequence: 11, End: 4096, SHA256: planDigest("fixture D timer cut")}
			pin := snajpagentDirectPin{
				snapshot: ownerlaunch.JournalSnapshot{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256},
				initial:  sessionview.State{ActiveGoals: sessionview.ActiveGoals{Owner: id, GoalSetRevision: 7}},
			}
			kind := sessionview.SnapshotReadyCapability
			watermark := initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}
			plain := initialInputFrame{"type": kind, "session": id.SessionID, "instance": id.InstanceID, "watermark": watermark}
			goal := initialInputFrame{"type": kind, "session": id.SessionID, "instance": id.InstanceID,
				"watermark": watermark, "goal_set_revision": pin.initial.ActiveGoals.GoalSetRevision}
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				features := []string{"observe", kind}
				if test.goal != "" {
					features = append(features, sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability)
				}
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
					"type": "capabilities", "version": 1, "session": id.SessionID, "instance": id.InstanceID, "features": features,
				}); err != nil {
					return err
				}
				if test.goal == "" {
					return w.closed()
				}
				if err := w.expect(goal); err != nil || test.goal == "lost" {
					return err
				}
				goalReply := initialInputFrame{"type": kind, "status": test.goal}
				if test.goal == "ok" {
					for key, value := range goal {
						goalReply[key] = value
					}
				}
				if test.plain == "late" {
					time.Sleep(600 * time.Millisecond)
				}
				if err := w.reply(goalReply); err != nil {
					return err
				}
				if test.plain == "" {
					return w.closed()
				}
				if err := w.expect(plain); err != nil {
					return err
				}
				plainReply := initialInputFrame{"type": kind, "status": test.plain}
				switch test.plain {
				case "ok", "wrong-cut", "late":
					for key, value := range plain {
						plainReply[key] = value
					}
					plainReply["status"] = "ok"
					if test.plain == "wrong-cut" {
						plainReply["watermark"] = initialInputFrame{"seq": 12, "end": bound.End, "sha256": bound.SHA256}
					}
				}
				if test.plain == "late" {
					time.Sleep(600 * time.Millisecond)
					// The valid echo would still fit a reset second deadline.
					_ = w.reply(plainReply)
				} else if err := w.reply(plainReply); err != nil {
					return err
				}
				return w.closed()
			})
			client, err := sessionview.Dial(t.Context(), socket, id)
			if err != nil {
				t.Fatal(err)
			}
			err = (&Server{}).snajpagentDurableDirectTimerProof(t.Context(), client, pin, nil)
			_ = client.Close()
			awaitInitialInputPeer(t, done)
			expired := test.plain == "late" && errors.Is(err, os.ErrDeadlineExceeded)
			if !expired && !errors.Is(err, test.want) {
				t.Fatalf("snapshot proof = %v, want %v", err, test.want)
			}
		})
	}
}
