//go:build linux

package web

import (
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentHistoryBindsExactWriterContinuity(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("1", 32), InstanceID: strings.Repeat("a", 32)}
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Owner: owner, Directory: ownerlaunch.JournalFileID{Inode: 1}, Journal: ownerlaunch.JournalFileID{Inode: 2},
		Sequence: 11, End: 1220, SHA256: strings.Repeat("2", 64),
	}, Lock: ownerlaunch.JournalFileID{Inode: 3}}
	second := seal
	second.Owner.InstanceID = strings.Repeat("b", 32)
	final := second
	final.Owner.InstanceID = strings.Repeat("c", 32)
	final.Sequence, final.End, final.SHA256 = 24, 2680, strings.Repeat("3", 64)
	first := sessionview.Receipt{RequestID: strings.Repeat("4", 32), Status: sessionview.Committed, Sequence: 2, Event: "input_received"}
	for _, kind := range []string{"live", "stopped", "wrong input", "replaced predecessor", "wrong stop",
		"fork live", "fork stopped", "fork stray input", "fork wrong child", "fork wrong stop"} {
		t.Run(kind, func(t *testing.T) {
			writers := sessionlaunch.WriterContinuity{Owner: final.Owner, FirstOwner: owner, FirstInput: first, Incoming: &second,
				Intervals: []sessionlaunch.WriterInterval{{Owner: owner, Outgoing: &seal},
					{Owner: second.Owner, Incoming: &seal, Outgoing: &second}, {Owner: final.Owner, Incoming: &second}},
			}
			var stopped *ownerlaunch.StoppedJournalSnapshot
			if kind == "stopped" || strings.HasSuffix(kind, "stop") || kind == "fork stopped" {
				writers.Intervals[2].Outgoing = &final
				stop := final
				if strings.HasSuffix(kind, "wrong stop") {
					stop.Lock.Inode++
				}
				stopped = &stop
			}
			if kind == "wrong input" {
				writers.FirstInput.Sequence++
			}
			if kind == "replaced predecessor" {
				wrong := seal
				wrong.SHA256 = strings.Repeat("5", 64)
				writers.Intervals[1].Incoming = &wrong
			}
			var proof *history.ProtectedContinuity
			var err error
			if strings.HasPrefix(kind, "fork ") {
				writers.ForkOrigin = sessionlaunch.ForkWriterOrigin{Child: owner.SessionID,
					Operation: strings.Repeat("6", 32), SeedSHA256: strings.Repeat("7", 64)}
				if kind != "fork stray input" {
					writers.FirstInput = sessionview.Receipt{}
				}
				if kind == "fork wrong child" {
					writers.ForkOrigin.Child = strings.Repeat("8", 32)
				}
				proof, err = snajpagentProtectedForkContinuity(writers, final.Owner, stopped)
			} else {
				proof, err = snajpagentProtectedContinuity(writers, final.Owner, first.Sequence, first.RequestID, stopped)
			}
			switch kind {
			case "live", "stopped", "fork live", "fork stopped":
				if err != nil || proof == nil || proof.Issuer(8, final.Owner) != owner || proof.Issuer(12, final.Owner) != final.Owner {
					t.Fatalf("expected the original and current issuer around an unchanged cut: %v", err)
				}
			default:
				if err == nil || proof != nil {
					t.Fatalf("changed proof was accepted: %v", err)
				}
			}
		})
	}
}

func TestSnajpagentMemberPagesRetainTheExactSessionGrant(t *testing.T) {
	scope := SnajpagentReceiptScope{
		WorkspaceName: "fixture", Workspace: t.TempDir(), UserStateRoot: t.TempDir(), Slug: "example",
	}
	session := agentbackend.SessionRef{Workspace: scope.Workspace, Slug: scope.Slug, Incarnation: strings.Repeat("1", 64)}
	audience := snajpagentHistoryAudience{receipt: scope, policyRevision: "fixture",
		handle: agentbackend.ExecutionHandle{Generation: strings.Repeat("a", 32), Conversation: agentbackend.ConversationRef{
			Backend: snajpagentNewBackend, Session: session, Member: "lead", Incarnation: strings.Repeat("2", 64),
		}},
	}
	runtime := snajpagentHistoryRuntime{
		services: SnajpagentHistoryServices{protected: &snajpagentProtectedHistoryServices{}},
		grants:   make(map[SnajpagentReceiptScope]*snajpagentHistoryGrant),
	}
	defer runtime.close()
	active := runtime.replaceHistoryGrant(&audience)
	for range 2 {
		if got := runtime.memberHistoryGrant(scope, session, audience.handle.Generation, false); active == nil || got != active || got.helpers != active.helpers {
			t.Fatal("an independently admitted live page lost its warm pool")
		}
	}
	audience.archived = true
	archived := runtime.replaceHistoryGrant(&audience)
	if got := runtime.memberHistoryGrant(scope, session, audience.handle.Generation, true); archived == nil || got != archived || archived.helpers == active.helpers {
		t.Fatal("an archived page did not have its own session pool")
	}
	if active.ctx.Err() == nil || runtime.memberHistoryGrant(scope, session, audience.handle.Generation, false) != nil {
		t.Fatal("the archive retained the live member paging grant")
	}
	oldInstance := audience.handle.Generation
	audience.archived, audience.handle.Generation = false, strings.Repeat("b", 32)
	resumed := runtime.replaceHistoryGrant(&audience)
	if got := runtime.memberHistoryGrant(scope, session, audience.handle.Generation, false); resumed == nil || got != resumed ||
		archived.ctx.Err() == nil || runtime.memberHistoryGrant(scope, session, oldInstance, true) != nil {
		t.Fatal("the successor did not replace the archived member paging grant")
	}
}
