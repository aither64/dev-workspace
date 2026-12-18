package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func TestSnajpagentMemberDirectEvidence(t *testing.T) {
	root := agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "2026-12-18-member",
		Incarnation: strings.Repeat("a", 64)}
	issuer := ownerlaunch.Owner{SessionID: strings.Repeat("b", 32), InstanceID: strings.Repeat("c", 32),
		BootID: "6c3244e2-d0ce-4a5b-9819-d84bdd0dab87", PID: 146, StartTicks: 10}
	target := agentbackend.ConversationRef{Session: root, Backend: snajpagentNewBackend,
		Member: "implementer0", Incarnation: strings.Repeat("d", 64), NativeID: issuer.SessionID}
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: root, Member: target.Member,
		Conversation: target.Incarnation, ExternalID: "c18020bb-e140-4cc7-a236-2f8bd3d54e02"}
	admission := SnajpagentReceiptAdmission{ExpectedReceiptID: strings.Repeat("e", 64), ExpectedReceiptSHA256: strings.Repeat("f", 64)}
	delivery := snajpagentDirectDelivery{key: key, access: snajpagentDirectAccess{Owner: issuer}, admission: admission,
		bindingRevision: 7, intent: snajpagentDirectIntent{Recipient: target, Selection: strings.Repeat("1", 64),
			BrowserID: key.ExternalID, Text: "Synthetic selected member message",
			Frontier: sessionview.DirectWatermark{Sequence: 4, End: 560, SHA256: strings.Repeat("2", 64)}}}
	row := delivery.reservation(strings.Repeat("3", 32), 1)
	row.InputIssued = true
	native, err := delivery.directRequest(row, sessionview.Identity{SessionID: issuer.SessionID, InstanceID: issuer.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	row.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{Request: native, Scoped: true,
		Status: sessionview.Committed, Sequence: 5, Event: "input_received"}, native)
	if err != nil || row.Validate(root.Workspace) != nil {
		t.Fatalf("member attempt failed validation: %v", err)
	}
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Owner: issuer, Sequence: 7, End: 880, SHA256: strings.Repeat("4", 64)}}
	writers := sessionlaunch.WriterContinuity{Owner: issuer, FirstOwner: issuer,
		Startup: &sessionview.StartupAnchor{Sequence: 1, End: 192, SHA256: strings.Repeat("5", 64), ContextSHA256: strings.Repeat("6", 64)},
		Intervals: []sessionlaunch.WriterInterval{{Owner: issuer, FromRevision: 5,
			Binding: session.BackendBinding{Revision: 7}, Outgoing: &seal}}}
	if got, ok := snajpagentMemberDirectInterval(row, writers, 7); !ok || got.Owner != issuer {
		t.Fatal("committed member input did not join its sealed journal")
	}
	if got, err := snajpagentMemberDirectReceipt(row, target, issuer, admission); err != nil || got.Request != native || got.Sequence != 5 {
		t.Fatalf("member receipt did not reproduce its original native request: %v", err)
	}
	sibling := target
	sibling.Member = "implementer1"
	if _, err := snajpagentMemberDirectReceipt(row, sibling, issuer, admission); err == nil {
		t.Fatal("member receipt admitted for a sibling")
	}
	changed := issuer
	changed.StartTicks++
	if _, err := snajpagentMemberDirectReceipt(row, target, changed, admission); err == nil {
		t.Fatal("member receipt admitted under a changed birth")
	}
	if _, ok := snajpagentMemberDirectInterval(row, writers, 4); ok {
		t.Fatal("member event admitted beyond the frozen cut")
	}
	row.Intent.BindingRevision = 8
	if _, ok := snajpagentMemberDirectInterval(row, writers, 7); ok {
		t.Fatal("member receipt admitted across a changed binding")
	}
}

func TestSnajpagentMemberDirectHoldsRetainedWriter(t *testing.T) {
	ctx := t.Context()
	f := retainedFullComposerFixture(t)
	installed := f.server.config.SnajpagentNew
	installed.HoldPairedQueue = true
	scope := f.audience.receipt
	transition, err := os.OpenFile(filepath.Join(scope.UserStateRoot, "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	runtime, err := session.LockRuntimeSharedContext(ctx, f.config.AuthorityDir, scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	lock, err := runtime.DuplicateForChild()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	writeChecks := 0
	deletionEpoch, err := session.CompletedRemovalHistory(scope.Workspace, scope.Slug, scope.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	admission := SnajpagentReceiptAdmission{DeletionHistorySHA256: deletionEpoch}
	admit := func(ctx context.Context, _ SnajpagentReceiptScope) (SnajpagentReceiptAdmission, error) {
		return admission, ctx.Err()
	}
	retained, err := openAdmittedSnajpagentReceipt(ctx, scope, admit)
	if err != nil {
		t.Fatal(err)
	}
	retained.directory.Close()
	admission.ExpectedReceiptID = retained.receipt.ReceiptID
	admission.ExpectedReceiptSHA256 = retained.facts.ReceiptSHA256
	member := teamruntime.SnajpagentRosterMember{Selection: teamruntime.MemberSpec{Address: "implementer0"}}
	team := &SnajpagentTeamScope{transition: transition, runtime: lock, admit: admit,
		Roster: &teamruntime.SnajpagentRoster{Members: []teamruntime.SnajpagentRosterMember{member}, RoomIRC: &teamruntime.SnajpagentIRCRoom{}},
		config: SnajpagentTeamConfig{Scope: scope, AuthorityDir: f.config.AuthorityDir,
			PackageRoot: installed.PairedWriter.PackageRoot, Check: func(ctx context.Context, _ *os.File, write bool) error {
				if write {
					writeChecks++
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}},
	}
	team.Custody.Spec.Descriptor.AppStorePath = installed.PairedWriter.PackageRoot
	team.Custody.Binding.Revision = 7
	store, err := team.Delivery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.WithoutCancel(ctx))
	proof := teamruntime.SnajpagentReadyMember{Caller: teamruntime.SnajpagentTeamCaller{
		Session: f.audience.handle.Conversation.Session, Member: member.Selection.Address, Incarnation: strings.Repeat("d", 64),
	}}
	proof.Worker.Owner = f.host.owner
	op := &snajpagentMemberDirect{server: f.server, team: team, proof: proof}
	if offer := f.server.snajpagentMemberDirectOffer(ctx, team, proof, nil, sessionview.State{}, "scope"); offer != "" {
		t.Fatal("retained member published a Send offer")
	}
	id := "c18020bb-e140-4cc7-a236-2f8bd3d54e02"
	request := backend.SendRequest{ClientUserMessageID: id, Message: "Synthetic selected member message"}
	ref := snajpagentMemberDirectRef(proof)
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: id}
	staleOffer := f.server.snajpagentMemberDirectSelection(team, proof, "scope", sessionview.State{})
	for _, selector := range []string{strings.Repeat("1", 64), staleOffer} {
		op.request.selection = selector
		if got, err := op.deliver(ctx, request); err != nil || got.Outcome != backend.NotSubmitted {
			t.Fatalf("fresh request reached write admission: %v, %v", got.Outcome, err)
		}
		if _, err := store.Load(ctx, key); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("held member request reserved an attempt: %v", err)
		}
	}
	installed.HoldPairedQueue = false
	installed.RetainedPairedWriter = &SnajpagentPairedWriter{PackageRoot: team.config.PackageRoot}
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: "/qualified-writer"}
	if got, err := op.deliver(ctx, request); err != nil || got.Outcome != backend.NotSubmitted {
		t.Fatalf("own-writer serving released the retained member: %v, %v", got.Outcome, err)
	}
	team.Custody.Spec.Descriptor.AppStorePath, team.config.PackageRoot = installed.PairedWriter.PackageRoot, installed.PairedWriter.PackageRoot
	if writeChecks != 0 {
		t.Fatal("retained member reached fresh write admission")
	}
	if _, err := op.deliver(ctx, request); err == nil || writeChecks != 1 {
		t.Fatalf("qualified writer did not reach its existing write admission: %d, %v", writeChecks, err)
	}
	team.Custody.Spec.Descriptor.AppStorePath, team.config.PackageRoot = installed.RetainedPairedWriter.PackageRoot, installed.RetainedPairedWriter.PackageRoot
	original := snajpagentDirectDelivery{key: key, access: snajpagentDirectAccess{Owner: proof.Worker.Owner},
		admission: admission, bindingRevision: team.Custody.Binding.Revision,
		intent: snajpagentDirectIntent{Recipient: ref, BrowserID: id, Text: request.Message, Selection: op.request.selection,
			Frontier: sessionview.DirectWatermark{Sequence: 4, End: 560, SHA256: strings.Repeat("2", 64)}}}
	row := original.reservation(strings.Repeat("3", 32), 1)
	if won, err := store.CAS(ctx, nil, row, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !won {
		t.Fatalf("save existing unissued attempt: %v, %v", won, err)
	}
	request.Retry = true
	if got, err := op.deliver(ctx, request); err != nil || got.Outcome != backend.NotSubmitted {
		t.Fatalf("lookup of existing member attempt was held: %v, %v", got.Outcome, err)
	}
	op.request.selection = strings.Repeat("4", 64)
	if _, err := op.deliver(ctx, request); err == nil {
		t.Fatal("lookup reused an existing attempt under a different offer")
	}
	if got, err := store.Load(ctx, key); err != nil || got.Claim == nil || *got.Claim != *row.Claim || got.InputIssued {
		t.Fatalf("lookup changed the saved claim: %v", err)
	}
}
