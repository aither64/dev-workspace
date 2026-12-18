package web

import (
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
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
