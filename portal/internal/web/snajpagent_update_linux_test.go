//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestSnajpagentUpdateSelectionKeepsOriginalWriterRoles(t *testing.T) {
	root := func(letter, role string) *SnajpagentPairedWriter {
		return &SnajpagentPairedWriter{PackageRoot: "/nix/store/" + strings.Repeat(letter, 32) + "-" + role}
	}
	installed := SnajpagentNewServices{
		PairedWriter: root("a", "new"), SavedRWriter: root("b", "r"), SavedNWriter: root("c", "n"),
		SavedPrimaryWriter: root("d", "h"), PreviousPrimaryWriter: root("e", "d"), UpdateWriter: root("f", "update"),
		SavedOrdinaryWriters: []*SnajpagentPairedWriter{root("g", "saved-s"), nil, root("h", "saved-ordinary")},
		CheckUpdate:          func(context.Context, string, string) error { return nil },
	}
	source, target := installed.SavedNWriter.PackageRoot, installed.UpdateWriter.PackageRoot
	if !installed.ordinaryUpdateSelection(source, target) {
		t.Fatal("distinct ordinary Update target held")
	}
	for _, writer := range []*SnajpagentPairedWriter{installed.PairedWriter, installed.SavedRWriter,
		installed.SavedPrimaryWriter, installed.PreviousPrimaryWriter} {
		if installed.ordinaryUpdateSelection(writer.PackageRoot, target) {
			t.Fatalf("ordinary Update selected unqualified source %q", writer.PackageRoot)
		}
	}
	for _, writer := range []*SnajpagentPairedWriter{installed.PairedWriter, installed.SavedRWriter, installed.SavedNWriter,
		installed.SavedPrimaryWriter, installed.PreviousPrimaryWriter} {
		crossed := installed
		crossed.UpdateWriter = writer
		if crossed.ordinaryUpdateSelection(source, writer.PackageRoot) {
			t.Fatalf("ordinary Update replaced retained writer %q", writer.PackageRoot)
		}
	}
	if installed.primaryPairedWriter(target) != installed.UpdateWriter {
		t.Fatal("distinct Update writer did not resolve by app")
	}
	for _, writer := range installed.SavedOrdinaryWriters {
		if writer == nil {
			continue
		}
		if installed.primaryPairedWriter(writer.PackageRoot) != writer {
			t.Errorf("saved ordinary writer did not resolve by app %q", writer.PackageRoot)
		}
		if installed.ordinaryUpdateSelection(writer.PackageRoot, target) {
			t.Errorf("ordinary Update admitted saved ordinary source %q", writer.PackageRoot)
		}
		crossed := installed
		crossed.UpdateWriter = writer
		if crossed.ordinaryUpdateSelection(source, writer.PackageRoot) {
			t.Errorf("ordinary Update admitted saved ordinary target %q", writer.PackageRoot)
		}
	}
	current := installed
	first, second := installed.SavedOrdinaryWriters[0].PackageRoot, installed.SavedOrdinaryWriters[2].PackageRoot
	current.UpdateSources = []string{first}
	if !current.ordinaryUpdateSelection(first, target) || current.ordinaryUpdateSelection(second, target) || current.ordinaryUpdateSelection(source, target) {
		t.Fatal("ordinary source qualification crossed package roles")
	}
	current.UpdateSources = []string{first, second, source}
	if !current.ordinaryUpdateSelection(second, target) || current.ordinaryUpdateSelection(source, target) {
		t.Fatal("Update source needs both the marker and a retained ordinary writer")
	}
	installed.CheckUpdate = nil
	if installed.ordinaryUpdateSelection(source, target) {
		t.Fatal("ordinary Update selected a pair without installed authority")
	}
}

func TestSnajpagentUpdateChecksRetainedLead(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seats    int
		revision uint64
		irc      uint8
	}{
		{name: "Solo", seats: 1, revision: 3, irc: 1},
		{name: "Full", seats: 8, revision: 17, irc: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var f *protectedDirectHTTPFixture
			if tc.seats == 1 {
				peer := newSnajpagentCompositionPeer()
				peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
					receipt.Request.Profile, receipt.Request.HostProvider = providerconfig.Subscription, "openai"
					receipt.Snajpagent.NativeDirect, receipt.Snajpagent.IRCControlVersion = true, 1
					spec.Worker = newSnajpagentLaunchSpec(*receipt, snajpagentNewRuntime{installedWeb: true}).Worker
				}
				f = newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
				f.reopenPaired(t, GatewayTurnsWrite)
				f.withStore(t, func(store *inputdelivery.ManagedStore) error { return store.InitializeIntake(ctx) })
			} else {
				f, _, _, _, _ = fullNewLeadRetirementFixtureWithTeam(t, 5)
			}
			s := f.server
			a, err := openSnajpagentTransferAdmission(ctx, f.audience.receipt, "", context.Context.Err)
			if err != nil {
				t.Fatal("retained Update admission:", err)
			}
			lead, err := a.openLead(ctx, a.original.Binding, false)
			if err != nil {
				t.Fatal("open current Update lead:", err)
			}
			version := s.config.SnajpagentNew.deliveryStoreVersion()
			if lead.Binding.Revision != tc.revision || len(lead.Binding.Conversations) != tc.seats ||
				a.receipt.Snajpagent.IRCControlVersion != tc.irc || version != 2 {
				t.Fatal("fixture did not retain the selected Update shape")
			}
			t.Run("intake", func(t *testing.T) {
				if err := s.checkSnajpagentUpdateIntake(ctx, a, lead); err != nil {
					t.Fatal("settled intake:", err)
				}
			})
			t.Run("cutoff blockers", func(t *testing.T) {
				if err := s.checkSnajpagentInterruptBlockers(ctx, a, lead, version); err != nil {
					t.Fatal("cutoff blockers:", err)
				}
			})
			t.Run("settled Stop", func(t *testing.T) {
				if got, err := snajpagentUpdateSettledStop(a, lead); err != nil || got != (stop.Settled{}) {
					t.Fatalf("no prior Stop: %v, %+v", err, got)
				}
				fixture := archiveFixture{
					protectedHistoryFixture: f.protectedHistoryFixture, lead: lead,
					bound: history.Watermark{Sequence: 16, End: 4096, SHA256: planDigest("idle cut")},
					state: sessionview.State{ActiveGoals: sessionview.ActiveGoals{
						Owner:           sessionview.Identity{SessionID: lead.Owner.SessionID, InstanceID: lead.Owner.InstanceID},
						GoalSetRevision: 2,
					}},
				}
				fixture.writeStop(t, stop.TurnInterrupted, nil)
				got, err := snajpagentUpdateSettledStop(a, lead)
				if err != nil || got.OperationID != strings.Repeat("b", 32) || got.FinalIdle != stop.Bound(fixture.bound) ||
					!s.snajpagentUpdateGoalStopUnchanged(a, lead, got) {
					t.Fatalf("original revision-3 Stop: %v, %+v", err, got)
				}
				crossed := lead
				crossed.Owner.InstanceID = strings.Repeat("f", 32)
				if s.snajpagentUpdateGoalStopUnchanged(a, crossed, got) {
					t.Fatal("matched a Stop issued to a different owner generation")
				}
			})
			seats, err := readSnajpagentRestartSeats(ctx, a, lead, version)
			if err != nil || len(seats) != tc.seats || seats[0].Owner != lead.Owner {
				t.Fatalf("restart seat census: %d seats, %v", len(seats), err)
			}
			for i, seat := range seats[1:] {
				row := lead.Binding.Conversations[i+1]
				ready := a.roster.Members[i].Ready
				if seat.SessionID != row.NativeID || seat.InstanceID != ready.InstanceID || seat.startup != *ready.Startup {
					t.Fatalf("restart seat %d did not match its saved owner and Startup", i+1)
				}
			}
			for _, tt := range []struct {
				name   string
				change func(*sessionlaunch.LeadCustody)
			}{
				{"crossed owner", func(c *sessionlaunch.LeadCustody) { c.Owner.SessionID = strings.Repeat("f", 32) }},
				{"crossed lead incarnation", func(c *sessionlaunch.LeadCustody) { c.Spec.LeadIncarnation = planDigest("other lead") }},
				{"crossed receipt", func(c *sessionlaunch.LeadCustody) { c.Binding.CreationReceiptID = planDigest("other receipt") }},
				{"crossed binding", func(c *sessionlaunch.LeadCustody) { c.Binding.Conversations[0].NativeID = strings.Repeat("e", 32) }},
			} {
				t.Run(tt.name, func(t *testing.T) {
					crossed := lead
					crossed.Binding.Conversations = slices.Clone(lead.Binding.Conversations)
					tt.change(&crossed)
					if err := s.checkSnajpagentUpdateIntake(ctx, a, crossed); !errors.Is(err, errSnajpagentRestartIntakeUnproved) {
						t.Fatalf("crossed intake scope: %v", err)
					}
					if err := s.checkSnajpagentInterruptBlockers(ctx, a, crossed, version); !errors.Is(err, sessionlaunch.ErrHeld) {
						t.Fatalf("crossed cutoff scope: %v", err)
					}
					if _, err := snajpagentUpdateSettledStop(a, crossed); !errors.Is(err, sessionlaunch.ErrHeld) {
						t.Fatalf("crossed Stop scope: %v", err)
					}
				})
			}
			handle := f.audience.handle
			ref := handle.Conversation
			key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
			dest := inputdelivery.ManagedIntakeDestination{
				Handle: handle, ReceiptID: a.receipt.ReceiptID, ReceiptSHA256: a.proof.ExpectedReceiptSHA256,
				BindingRevision: 3, DeletionEpoch: a.receipt.DeletionHistorySHA256, OwnerInstance: lead.Owner.InstanceID,
				SettingsSHA256: planDigest("settings"), PolicySHA256: planDigest("policy"),
			}
			request := inputdelivery.ManagedIntakeRequest{
				Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText, SelectionSHA256: planDigest("selection"),
			}
			var pending inputdelivery.ManagedIntake
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				pending, err = store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
				return err
			})
			if err := s.checkSnajpagentUpdateIntake(ctx, a, lead); !errors.Is(err, errSnajpagentRestartIntakeBusy) {
				t.Fatalf("pending intake: %v", err)
			}
			if err := s.checkSnajpagentInterruptBlockers(ctx, a, lead, version); !errors.Is(err, errSnajpagentRestartIntakeBusy) {
				t.Fatalf("pending cutoff: %v", err)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				if got, err := store.LoadIntake(ctx, key); err != nil || !reflect.DeepEqual(got, pending) {
					t.Fatalf("Update checks changed the pending row: %v", err)
				}
				return nil
			})
		})
	}
}

func TestSnajpagentUpdateVetoReadsWholeIncarnationWithoutEffects(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	ctx := t.Context()
	lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
	if err != nil {
		t.Fatal(err)
	}
	handle := lead.audience.handle
	ref, owner := handle.Conversation, lead.custody.Owner
	key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: directHTTPBrowserID}
	dest := inputdelivery.ManagedIntakeDestination{
		Handle: handle, ReceiptID: lead.receipt.ReceiptID, ReceiptSHA256: lead.audience.receiptSHA256,
		BindingRevision: lead.originalBinding.Revision, DeletionEpoch: lead.audience.deletionEpoch,
		OwnerInstance: owner.InstanceID, SettingsSHA256: planDigest("settings"), PolicySHA256: planDigest("policy"),
	}
	lead.release()
	request := inputdelivery.ManagedIntakeRequest{
		Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText, SelectionSHA256: planDigest("selection"),
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := proveSnajpagentUpdateIntake(ctx, store, ref.Session); !errors.Is(err, errSnajpagentRestartIntakeUnproved) {
			t.Fatalf("missing companion = %v", err)
		}
		if err := store.InitializeIntake(ctx); err != nil {
			return err
		}
		if err := proveSnajpagentUpdateIntake(ctx, store, ref.Session); err != nil {
			t.Fatalf("settled intake = %v", err)
		}
		head, err := store.AdmitIntake(ctx, key, dest, request, context.Context.Err)
		if err != nil || head.Attempt != 0 || !head.Head {
			t.Fatalf("expected queued original before any attempt: %v, %+v", err, head)
		}
		followerKey := key
		followerKey.ID = "11111111-2222-4333-8444-555555555555"
		follower, err := store.AdmitIntake(ctx, followerKey, dest, request, context.Context.Err)
		if err != nil || follower.Head || follower.Sequence <= head.Sequence {
			t.Fatalf("expected queued follower: %v, %+v", err, follower)
		}
		if err := proveSnajpagentUpdateIntake(ctx, store, ref.Session); !errors.Is(err, errSnajpagentRestartIntakeBusy) {
			t.Fatalf("unissued intake did not veto: %v", err)
		}
		other := ref.Session
		other.Incarnation = strings.Repeat("c", 64)
		if err := proveSnajpagentUpdateIntake(ctx, store, other); err != nil {
			t.Fatalf("another incarnation was blocked: %v", err)
		}
		for _, original := range []inputdelivery.ManagedIntake{head, follower} {
			saved, err := store.LoadIntake(ctx, original.Key)
			if err != nil || !reflect.DeepEqual(saved, original) {
				t.Fatalf("passive veto changed saved intake: %v, %+v", err, saved)
			}
		}
		wire := f.directFixture(directHTTPText)
		intent := snajpagentDirectIntent{Recipient: ref, BrowserID: inputdelivery.ManagedIntakeAttemptID(head),
			Text: request.Message, Selection: request.SelectionSHA256, Frontier: wire.intent.Frontier}
		delivery := snajpagentDirectDelivery{
			intent: intent, key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect,
				Session: key.Session, Member: key.Member, Conversation: key.Conversation, ExternalID: intent.BrowserID},
			access: snajpagentDirectAccess{Owner: owner}, bindingRevision: dest.BindingRevision,
			admission: SnajpagentReceiptAdmission{ExpectedReceiptID: dest.ReceiptID, ExpectedReceiptSHA256: dest.ReceiptSHA256},
		}
		attempt := delivery.reservation("9c2a91053b884692a2316ab1328d8e57", directFixtureGeneration-1)
		attempt.InputIssued = true
		if won, err := store.IssueIntake(ctx, head, attempt, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error {
			return ctx.Err()
		}); err != nil || !won {
			t.Fatalf("seed uncertain dispatch: won=%t, %v", won, err)
		}
		issued, err := store.LoadIntake(ctx, key)
		if err != nil || issued.State != inputdelivery.ManagedIntakeDispatching {
			t.Fatalf("expected unconfirmed issue: %v, %+v", err, issued)
		}
		if err := proveSnajpagentUpdateIntake(ctx, store, ref.Session); !errors.Is(err, errSnajpagentRestartIntakeBusy) {
			t.Fatalf("dispatching intake did not veto: %v", err)
		}
		if saved, err := store.LoadIntake(ctx, key); err != nil || !reflect.DeepEqual(saved, issued) {
			t.Fatalf("veto changed dispatching intake: %v, %+v", err, saved)
		}
		return nil
	})
}

func TestSnajpagentRestartGraceUsesOriginalDeadline(t *testing.T) {
	first := time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name        string
		elapsed     time.Duration
		quietAt     int
		wantSamples int
		wantElapsed time.Duration
	}{
		{name: "all seats finish", quietAt: 3, wantSamples: 3, wantElapsed: 10 * time.Second},
		{name: "busy throughout", wantSamples: 60, wantElapsed: 300 * time.Second},
		{name: "interrupted at 288", elapsed: 288 * time.Second, wantSamples: 3, wantElapsed: 300 * time.Second},
		{name: "retry after original deadline", elapsed: 310 * time.Second, wantElapsed: 310 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := first.Add(tt.elapsed)
			deadline, err := snajpagentRestartWaitUntil(first.Format(time.RFC3339Nano), now)
			if err != nil {
				t.Fatal(err)
			}
			samples := 0
			err = waitSnajpagentRestart(t.Context(), deadline, func() time.Time { return now },
				func(_ context.Context, delay time.Duration) error { now = now.Add(delay); return nil },
				func(context.Context) (bool, error) { samples++; return samples == tt.quietAt, nil })
			if err != nil || samples != tt.wantSamples || now.Sub(first) != tt.wantElapsed {
				t.Fatalf("wait = %v, samples %d, elapsed %s", err, samples, now.Sub(first))
			}
		})
	}
}

func TestSnajpagentRestartGraceDoesNotWaitPastSlowSample(t *testing.T) {
	now := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := waitSnajpagentRestart(ctx, now.Add(time.Second), func() time.Time { return now },
		func(context.Context, time.Duration) error { t.Fatal("deadline has already elapsed"); return nil },
		func(probe context.Context) (bool, error) {
			if deadline, ok := probe.Deadline(); !ok || deadline.After(now.Add(time.Second+100*time.Millisecond)) {
				t.Fatal("passive probe exceeded the remaining window")
			}
			now = now.Add(3 * time.Second)
			return false, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	err = waitSnajpagentRestart(ctx, now.Add(time.Second), func() time.Time { return now },
		func(context.Context, time.Duration) error { return nil },
		func(context.Context) (bool, error) { cancel(); return true, nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled grace returned %v", err)
	}
	err = waitSnajpagentRestart(t.Context(), now.Add(time.Second), func() time.Time { return now },
		func(context.Context, time.Duration) error {
			t.Fatal("unsupported writer entered the grace wait")
			return nil
		},
		func(context.Context) (bool, error) { return false, errSnajpagentRestartUnsupportedSeat })
	if !errors.Is(err, errSnajpagentRestartUnsupportedSeat) {
		t.Fatalf("capability refusal was lost: %v", err)
	}
}

func TestSnajpagentRestartGraceLateWorkReturnsToOriginalWindow(t *testing.T) {
	for _, tt := range []struct {
		name                               string
		failure, observed, authority, want error
		expired, expiresInProbe            bool
		probes                             int
	}{
		{name: "active during an expensive page", failure: ownerlaunch.ErrJournalBoundaryChanged, observed: sessionview.ErrSnapshotBusy, want: errSnajpagentRestartLateWork, probes: 1},
		{name: "frontier conflicts in final proof", failure: sessionview.ErrSnapshotConflict, observed: sessionview.ErrSnapshotConflict, want: errSnajpagentRestartLateWork, probes: 1},
		{name: "Queue moved during exclusive observation", observed: sessionview.ErrQueueChanged, want: errSnajpagentRestartLateWork, probes: 1},
		{name: "Queue moved before Stop and settled", failure: sessionview.ErrQueueChanged, want: errSnajpagentRestartLateWork, probes: 1},
		{name: "Queue moved then became occupied", failure: sessionview.ErrQueueChanged, observed: errSnajpagentRestartIntakeBusy, want: errSnajpagentRestartIntakeBusy, probes: 1},
		{name: "unknown Queue is held", failure: errSnajpagentRestartIntakeUnproved, want: errSnajpagentRestartIntakeUnproved},
		{name: "generic hold is independent", failure: sessionlaunch.ErrHeld, observed: sessionview.ErrSnapshotBusy, want: sessionlaunch.ErrHeld},
		{name: "missing capability", failure: ownerlaunch.ErrJournalBoundaryChanged, observed: errSnajpagentRestartUnsupportedSeat, want: errSnajpagentRestartUnsupportedSeat, probes: 1},
		{name: "lost peer", failure: ownerlaunch.ErrJournalBoundaryChanged, observed: sessionview.ErrIdentity, want: sessionview.ErrIdentity, probes: 1},
		{name: "lost authority", failure: ownerlaunch.ErrJournalBoundaryChanged, authority: sessionlaunch.ErrHeld, want: sessionlaunch.ErrHeld},
		{name: "already settled requires fresh full admission", failure: ownerlaunch.ErrJournalBoundaryChanged, want: ownerlaunch.ErrJournalBoundaryChanged, probes: 1},
		{name: "expired", expired: true, failure: ownerlaunch.ErrJournalBoundaryChanged, want: context.DeadlineExceeded},
		{name: "deadline during blocked preflight proof", expiresInProbe: true, failure: ownerlaunch.ErrJournalBoundaryChanged, observed: sessionview.ErrSnapshotBusy, want: context.DeadlineExceeded, probes: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			started := now.Add(-290 * time.Second)
			deadline, err := snajpagentRestartWaitUntil(started.Format(time.RFC3339Nano), now)
			if err != nil {
				t.Fatal(err)
			}
			if tt.expired {
				now = deadline
			}
			probes := 0
			clock := func() time.Time { return now }
			err = recheckSnajpagentRestartGrace(t.Context(), deadline, clock, func(ctx context.Context) error {
				probes++
				if until, ok := ctx.Deadline(); !ok || until.After(time.Now().Add(2*time.Second)) {
					t.Fatal("late-work probe exceeded the short exclusive proof budget")
				}
				if tt.expiresInProbe {
					now = deadline
				}
				return tt.observed
			}, func(context.Context) error { return tt.authority }, tt.failure)
			if probes != tt.probes || !errors.Is(err, tt.want) ||
				errors.Is(err, errSnajpagentRestartLateWork) != (tt.want == errSnajpagentRestartLateWork) {
				t.Fatalf("failed proof = %v, samples = %d", err, probes)
			}
			if tt.want == errSnajpagentRestartLateWork {
				samples := 0
				// The executor first waits one ordinary tick outside EX.
				now = now.Add(5 * time.Second)
				err = waitSnajpagentRestart(t.Context(), deadline, clock,
					func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil },
					func(context.Context) (bool, error) { samples++; return true, nil })
				if err != nil || samples != 1 || now.Sub(started) != 295*time.Second {
					t.Fatalf("re-entry changed the original deadline: %v, %d, %s", err, samples, now.Sub(started))
				}
			}
		})
	}
}

func TestSnajpagentRestartOutgoingSnapshotProof(t *testing.T) {
	for _, tt := range []struct {
		name                               string
		readiness, missing, active, expiry bool
		armed, moved, teamReplay           bool
		status                             string
		peer, want                         error
	}{
		{name: "busy Solo can be offered with capability"},
		{name: "qualified Solo early", readiness: true, status: "ok"},
		{name: "qualified Solo at expiry", readiness: true, expiry: true, want: context.DeadlineExceeded},
		{name: "armed Queue", armed: true, want: errSnajpagentRestartIntakeBusy},
		{name: "changed Queue watermark", moved: true, want: sessionview.ErrQueueChanged},
		{name: "armed Queue takes priority over movement", moved: true, armed: true, want: errSnajpagentRestartIntakeBusy},
		{name: "D/H automatic Startup", readiness: true, missing: true, want: errSnajpagentRestartUnsupportedSeat},
		{name: "D/H resumed", missing: true, want: errSnajpagentRestartUnsupportedSeat},
		{name: "pending live turn", readiness: true, active: true, want: sessionview.ErrSnapshotBusy},
		{name: "idle writer with unresolved Room delivery", readiness: true, status: "busy", want: sessionview.ErrSnapshotBusy},
		{name: "wrong peer with active state", readiness: true, active: true, peer: sessionview.ErrIdentity, want: sessionview.ErrIdentity},
		{name: "wrong peer with absent capability", missing: true, peer: sessionview.ErrIdentity, want: sessionview.ErrIdentity},
		{name: "team defers a missing projection to native replay", readiness: true, teamReplay: true, status: "unavailable"},
		{name: "team still refuses pending work", readiness: true, teamReplay: true, status: "busy", want: sessionview.ErrSnapshotBusy},
		{name: "team still refuses invalid frontier", readiness: true, teamReplay: true, status: "invalid", want: sessionview.ErrSnapshotInvalid},
		{name: "team still refuses crossed peer", readiness: true, teamReplay: true, status: "unavailable", peer: sessionview.ErrIdentity, want: sessionview.ErrIdentity},
		{name: "team still refuses changed cut", readiness: true, teamReplay: true, status: "conflict", want: sessionview.ErrSnapshotConflict},
		{name: "uncovered", readiness: true, status: "unavailable", want: sessionview.ErrSnapshotUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
			features := []string{"observe"}
			if !tt.missing {
				features = append(features, sessionview.SnapshotReadyCapability, sessionview.UpdateDrainCapability, sessionview.QueueReadCapability)
			}
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
					"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
				}); err != nil {
					return err
				}
				if !tt.missing && !tt.expiry {
					if err := replyRestartQueue(w, owner, tt.active, tt.armed, tt.moved); err != nil {
						return err
					}
				}
				if tt.status != "" {
					request := initialInputFrame{"type": "snapshot_ready", "session": owner.SessionID, "instance": owner.InstanceID,
						"watermark": initialInputFrame{"seq": 2, "end": 200, "sha256": strings.Repeat("f", 64)}}
					reply := initialInputFrame{"type": "snapshot_ready", "status": tt.status}
					if tt.status == "ok" {
						reply["session"], reply["instance"], reply["watermark"] = owner.SessionID, owner.InstanceID, request["watermark"]
					}
					if err := w.exchange(request, reply); err != nil {
						return err
					}
				}
				return w.closed()
			})
			client, err := sessionview.Dial(t.Context(), socket, owner)
			if err != nil {
				t.Fatal(err)
			}
			checks := 0
			observe := func(ctx context.Context) error {
				return observeSnajpagentRestartView(ctx, client, func(context.Context) error { checks++; return tt.peer }, tt.readiness, tt.teamReplay, nil, nil)
			}
			now := time.Now()
			deadline := now.Add(time.Second)
			if tt.expiry {
				deadline = now
			}
			if tt.status == "ok" || tt.expiry {
				err = recheckSnajpagentRestartGrace(t.Context(), deadline, func() time.Time { return now }, observe,
					func(context.Context) error { return nil }, nil)

			} else {
				err = observe(t.Context())
			}
			client.Close()
			awaitInitialInputPeer(t, done)
			if !errors.Is(err, tt.want) || checks != map[bool]int{false: 1}[tt.expiry] {
				t.Fatalf("outgoing proof = %v, peer checks = %d", err, checks)
			}
		})
	}
}

func replyRestartQueue(w *initialInputWirePeer, owner sessionview.Identity, active, armed, moved bool) error {
	if err := w.reply(snajpagentGoalState(0, active)); err != nil {
		return err
	}
	sequence, end := 2, 200
	if moved {
		sequence++
		end++
	}
	return w.exchange(initialInputFrame{"type": "queue_read", "session": owner.SessionID, "instance": owner.InstanceID, "after": 0},
		initialInputFrame{"type": "queue_page", "status": "ok", "session": owner.SessionID, "instance": owner.InstanceID,
			"watermark": initialInputFrame{"seq": sequence, "end": end, "sha256": strings.Repeat("f", 64)},
			"armed":     armed, "more": false, "entries": []initialInputFrame{}})
}

func TestSnajpagentUpdateCurrentRequiresOwnStop(t *testing.T) {
	f, _ := newRetainedForkArchiveFixture(t)
	prior := f.lead.Running.InvocationRef
	retained := sessionlifecycle.Retained{Binding: f.lead.Binding, Descriptor: f.lead.Spec.Descriptor, Invocation: prior}
	target, err := retained.Target()
	if err != nil {
		t.Fatal(err)
	}
	stopped := hostcontroller.HostObservation{InvocationRef: prior, Outcome: hostcontroller.Stopped}
	changed := stopped
	changed.InvocationID = strings.Repeat("b", 32)
	job := hostcontroller.HostObservation{InvocationRef: hostcontroller.InvocationRef{RequestRef: prior.RequestRef},
		Outcome: hostcontroller.Unknown, ErrorCode: "current_invocation_unproved"}
	for _, tt := range []struct {
		name                            string
		reboot, stopping, running, held bool
		probe                           hostcontroller.HostObservation
	}{
		{name: "fresh running invocation", running: true, probe: f.lead.Running},
		{name: "fresh unowned stop", held: true, probe: stopped},
		{name: "paused during exact job", stopping: true, probe: job},
		{name: "changed invocation", stopping: true, held: true, probe: changed},
		{name: "reboot with durable drain", stopping: true, reboot: true, probe: stopped},
		{name: "reboot without durable drain", stopping: true, reboot: true, held: true, probe: job},
		{name: "reboot before intent", reboot: true, held: true, probe: stopped},
	} {
		t.Run(tt.name, func(t *testing.T) {
			boot := prior.BootID
			if tt.reboot {
				boot = "0b62c89a-44ad-4faf-8825-eb1a72999e03"
			}
			running, err := snajpagentRestartCurrent(tt.probe, nil, target, tt.stopping, boot)
			if (err != nil) != tt.held || running != tt.running {
				t.Fatalf("running = %t, admission error = %v", running, err)
			}
		})
	}
}

func TestSnajpagentUpdateJoiningRequiresLinkedFullRoom(t *testing.T) {
	for _, tt := range []struct {
		name string
		full bool
		room snajpagentUpdateRoomPhase
		want [3]bool
	}{
		{"Solo never joins", false, snajpagentUpdateBeforeRoom, [3]bool{true, false, true}},
		{"Full starts held", true, snajpagentUpdateBeforeRoom, [3]bool{true, false, false}},
		{"Full Room can be joining on re-entry", true, snajpagentUpdateRoomPublished, [3]bool{true, true, true}},
		{"Full RUN requires a certified join", true, snajpagentUpdateRoomRunning, [3]bool{false, true, true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for i, status := range []sessionview.UpdateResumeStatus{
				sessionview.UpdateResumeHeld, sessionview.UpdateResumeJoining, sessionview.UpdateResumeReleased,
			} {
				if tt.room.admits(tt.full, status) != tt.want[i] {
					t.Fatalf("unexpected admission for %q", status)
				}
			}
		})
	}
}

func TestSnajpagentUpdateReleaseReconcilesPartialCohort(t *testing.T) {
	first := snajpagentUpdateSeat{}
	first.owner.InstanceID = "lead-instance"
	second := snajpagentUpdateSeat{}
	second.owner.InstanceID = "member-instance"
	seats := []snajpagentUpdateSeat{first, second}
	status := map[string]sessionview.UpdateResumeStatus{
		first.owner.InstanceID:  sessionview.UpdateResumeJoining,
		second.owner.InstanceID: sessionview.UpdateResumeJoining,
	}
	var issued []string
	failedRead, lostReply := true, true
	visit := func(_ context.Context, seat snajpagentUpdateSeat, issue bool) (sessionview.UpdateResumeStatus, error) {
		id := seat.owner.InstanceID
		if !issue {
			if id == second.owner.InstanceID && failedRead {
				return "", sessionlaunch.ErrHeld
			}
			return status[id], nil
		}
		if status[id] != sessionview.UpdateResumeJoining {
			t.Fatalf("replayed release for %q", id)
		}
		issued = append(issued, id)
		status[id] = sessionview.UpdateResumeReleased
		if lostReply {
			lostReply = false
			return "", context.DeadlineExceeded
		}
		return status[id], nil
	}
	if pending, err := readSnajpagentUpdateReleases(t.Context(), seats, visit); !errors.Is(err, sessionlaunch.ErrHeld) ||
		len(pending) != 0 || len(issued) != 0 {
		t.Fatalf("unproved member returned release work: %v, %v, %v", pending, issued, err)
	}
	failedRead = false
	pending, err := readSnajpagentUpdateReleases(t.Context(), seats, visit)
	if err != nil || len(pending) != 2 {
		t.Fatalf("held cohort missing: %v, %v", pending, err)
	}
	if err := releaseSnajpagentUpdateSeats(t.Context(), pending, visit); err == nil || len(issued) != 1 {
		t.Fatalf("continued past missing release proof: %v, %v", issued, err)
	}
	pending, err = readSnajpagentUpdateReleases(t.Context(), seats, visit)
	if err != nil || len(pending) != 1 || pending[0].owner != second.owner {
		t.Fatalf("retry was not limited to the remaining owner: %v, %v", pending, err)
	}
	if err := releaseSnajpagentUpdateSeats(t.Context(), pending, visit); err != nil || len(issued) != 2 {
		t.Fatalf("held owner did not complete: %v, %v", issued, err)
	}
	if pending, err := readSnajpagentUpdateReleases(t.Context(), seats, visit); err != nil || len(pending) != 0 {
		t.Fatalf("passive completion refused the two released owners: %v, %v", pending, err)
	}
}

func TestSnajpagentUpdateTargetKeepsExactPredecessorRoom(t *testing.T) {
	f := newArchiveFixture(t)
	a := &snajpagentColdAdmission{proof: f.admitted}
	enabled := &teamruntime.SnajpagentRoster{
		Revision: 7,
		RoomIRC:  &teamruntime.SnajpagentIRCRoom{State: "enabled", Endpoint: "team/fixture", Generation: "fixture"},
	}
	target := "/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-restart-target"
	id := snajpagentUpdateTargetID(a, f.lead, enabled, target)
	closing := *enabled
	room := *closing.RoomIRC
	room.State, closing.RoomIRC = "closing", &room
	if snajpagentUpdateTargetID(a, f.lead, &closing, target) == id {
		t.Fatal("a disconnected Room reused a joined restart selection")
	}
	frozen, err := snajpagentUpdateEnabledRoster(&closing)
	if err != nil || snajpagentUpdateTargetID(a, f.lead, frozen, target) != id || closing.RoomIRC.State != "closing" {
		t.Fatalf("exact shutdown transition changed the request: %v", err)
	}
	for _, mutate := range []func(*sessionlaunch.LeadCustody, *teamruntime.SnajpagentRoster){
		func(lead *sessionlaunch.LeadCustody, _ *teamruntime.SnajpagentRoster) {
			lead.Running.InvocationID = strings.Repeat("c", 32)
		},
		func(lead *sessionlaunch.LeadCustody, _ *teamruntime.SnajpagentRoster) {
			lead.Owner.InstanceID = strings.Repeat("d", 32)
		},
		func(_ *sessionlaunch.LeadCustody, roster *teamruntime.SnajpagentRoster) { roster.Revision++ },
		func(_ *sessionlaunch.LeadCustody, roster *teamruntime.SnajpagentRoster) {
			roster.RoomIRC.Generation = "other"
		},
	} {
		prior, cohort, grant := f.lead, *frozen, *frozen.RoomIRC
		cohort.RoomIRC = &grant
		mutate(&prior, &cohort)
		if snajpagentUpdateTargetID(a, prior, &cohort, target) == id {
			t.Fatal("a different invocation or cohort kept the confirmed target")
		}
	}
	if snajpagentUpdateTargetID(a, f.lead, frozen, target+"-other") == id {
		t.Fatal("a different target package kept the confirmed target")
	}
}

func TestSnajpagentUpdateStopCutRejectsQueueAndFileDrift(t *testing.T) {
	f := newArchiveFixture(t)
	source := snajpagentColdSource{
		UpdateOperationID: planDigest("operation"), UpdateTargetID: planDigest("target"),
		Update: &sessionlaunch.ManagedUpdateResumeSource{
			Cut: sessionlaunch.ManagedResumeCutProof{Lead: sessionlaunch.SealedResumeWriter{Journal: f.stopped}},
		},
	}
	want := snajpagentUpdateAdmissionSHA256(source.UpdateTargetID, source.UpdateOperationID, source.Update.Predecessor,
		[]ownerlaunch.StoppedJournalSnapshot{f.stopped})
	if snajpagentUpdateSourceAdmissionSHA256(source) != want {
		t.Fatal("exact stopped cut did not reprove the admission")
	}
	for _, drift := range []func(*ownerlaunch.StoppedJournalSnapshot){
		func(cut *ownerlaunch.StoppedJournalSnapshot) {
			cut.Sequence++
			cut.End++
			cut.SHA256 = planDigest("changed native FIFO")
		},
		func(cut *ownerlaunch.StoppedJournalSnapshot) { cut.Journal.Inode++ },
		func(cut *ownerlaunch.StoppedJournalSnapshot) { cut.Lock.Inode++ },
	} {
		drifted := f.stopped
		drift(&drifted)
		source.Update.Cut.Lead.Journal = drifted
		if snajpagentUpdateSourceAdmissionSHA256(source) == want {
			t.Fatal("changed Queue frontier or file identity matched the durable Stop cut")
		}
	}
	source.Update.Cut.Lead.Journal = f.stopped
	source.Update.Predecessor.InvocationID = strings.Repeat("d", 32)
	if snajpagentUpdateSourceAdmissionSHA256(source) == want {
		t.Fatal("a different invocation matched the durable Stop cut")
	}
}

func TestSnajpagentUpdateGoalPolicyOnlyRestoresInertPreference(t *testing.T) {
	for _, tt := range []struct {
		state   sessionview.ManagedGoalPolicy
		enabled bool
		action  sessionview.GoalAction
	}{
		{state: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld}, enabled: true, action: sessionview.GoalHoldPolicy},
		{state: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld, Generation: 1, Enabled: true}, enabled: true, action: sessionview.GoalInstall},
		{state: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyInstalled, Generation: 1}, action: sessionview.GoalActivate},
		{state: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyInstalled, Generation: 1}, enabled: true},
		{state: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Generation: 1}},
	} {
		if got := snajpagentUpdateGoalPolicyAction(tt.state, tt.enabled); got != tt.action {
			t.Fatalf("restore action = %q, want %q", got, tt.action)
		}
	}
}

func TestSnajpagentUpdateSourceIsSeparateFromCold(t *testing.T) {
	f := newArchiveFixture(t)
	src := f.worker.Host.Descriptor.AppStorePath
	scope := f.audience.receipt
	record := snajpagentColdSource{
		Schema: 2, Session: f.request.Creation.Session, ReceiptID: f.admitted.ExpectedReceiptID,
		ReceiptSHA256: f.admitted.ExpectedReceiptSHA256, DeliveriesSHA256: planDigest("fixture deliveries"),
		UpdateOperationID: planDigest("update operation"), UpdateTargetID: planDigest("exact target"),
		Update: &sessionlaunch.ManagedUpdateResumeSource{
			Predecessor: f.lead.Running.InvocationRef, SourceApp: src,
			TargetApp: "/nix/store/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-restart-target",
			Cut: sessionlaunch.ManagedResumeCutProof{BindingRevision: f.lead.Binding.Revision,
				BindingSHA256: inputdelivery.Digest(f.lead.Binding), OriginSequence: f.lead.Input.Sequence,
				OriginOperation: f.lead.Input.RequestID,
				Lead:            sessionlaunch.SealedResumeWriter{Worker: f.worker, Journal: f.stopped, ReadySHA256: inputdelivery.Digest(f.lead)}},
		},
	}
	ctx := t.Context()
	link, err := publishSnajpagentColdSource(ctx, scope, record)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readSnajpagentUpdateSource(ctx, scope, sessionlaunch.ManagedUpdateResumeLink{
		OperationID: link.OperationID, SourceSHA256: link.SourceSHA256,
	})
	if err != nil || !reflect.DeepEqual(got, *record.Update) {
		t.Fatalf("exact Update source did not reopen: %v", err)
	}
	if _, err := readSnajpagentColdSource(ctx, scope, link); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("ordinary Cold accepted an Update source: %v", err)
	}
	if _, err := readSnajpagentTransferSource(ctx, scope, link.OperationID, planDigest("other source"), true); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("Update accepted a different digest: %v", err)
	}
	changed := record
	changed.UpdateTargetID = planDigest("different target")
	if _, err := publishSnajpagentColdSource(ctx, scope, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("Update changed the immutable source: %v", err)
	}
	changed = record
	changed.Source.Host.Predecessor = record.Update.Predecessor
	if _, err := publishSnajpagentColdSource(ctx, scope, changed); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("Update accepted simultaneous Cold evidence: %v", err)
	}
}

func TestSnajpagentColdSourcePreservesOriginalEncoding(t *testing.T) {
	record := snajpagentColdSource{
		Schema: 1, Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "fixture"},
		Source: sessionlaunch.ManagedColdResumeSource{Host: hostcontroller.ColdObservation{CurrentBootID: "different"}},
	}
	record.cut().BindingRevision = 3
	if record.Source.Cut.BindingRevision != 3 {
		t.Fatal("Cold cut was written to a copy")
	}
	legacy := struct {
		Schema           int                                   `json:"schema"`
		Session          agentbackend.SessionRef               `json:"session"`
		ReceiptID        string                                `json:"receipt_id"`
		ReceiptSHA256    string                                `json:"receipt_sha256"`
		Source           sessionlaunch.ManagedColdResumeSource `json:"source"`
		DeliveriesSHA256 string                                `json:"deliveries_sha256"`
	}{Schema: record.Schema, Session: record.Session, Source: record.Source}
	want, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	got, err := record.encode()
	if err != nil || !bytes.Equal(got, append(want, '\n')) {
		t.Fatalf("legacy Cold source bytes changed: %v", err)
	}
}

func TestSnajpagentRestartDrainCohort(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		quietAt    int
		wantSample int
		wantSec    int
	}{
		{name: "busy seat settles with all reservations retained", quietAt: 3, wantSample: 3, wantSec: 10},
		{name: "busy seat uses original deadline after reconnect", wantSample: 3, wantSec: 300},
		{name: "legacy cohort reserves no seat", mode: "legacy"},
		{name: "mixed capabilities reserve no seat", mode: "mixed"},
		{name: "partial reservation closes successful seats", mode: "partial"},
		{name: "lost recheck prevents admission", mode: "exit", quietAt: 1, wantSample: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const size = 3
			operationID := strings.Repeat("d", 32)
			var seats []snajpagentRestartSeat
			var peers []<-chan error
			for i := range size {
				identity := sessionview.Identity{SessionID: strings.Repeat(string(rune('a'+i)), 32), InstanceID: strings.Repeat("e", 32)}
				capable := tc.mode != "legacy" && !(tc.mode == "mixed" && i == size-1)
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					features := []string{"observe", "control", sessionview.SnapshotReadyCapability}
					if capable {
						features = append(features, sessionview.UpdateDrainCapability, sessionview.QueueReadCapability)
					}
					if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
						"type": "capabilities", "version": 1, "session": identity.SessionID, "instance": identity.InstanceID, "features": features,
					}); err != nil {
						return err
					}
					if capable {
						if err := replyRestartQueue(w, identity, false, false, false); err != nil {
							return err
						}
					}
					if tc.mode == "legacy" || tc.mode == "mixed" {
						return w.closed()
					}
					reserved := initialInputFrame{"type": "reserved", "generation": i + 1}
					if tc.mode == "partial" && i == size-1 {
						reserved = initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}
					}
					if err := w.exchange(initialInputFrame{"type": "reserve"}, reserved); err != nil {
						return err
					}
					if reserved["type"] == "error" {
						return w.closed()
					}
					request := initialInputFrame{"type": "drain_update", "session": identity.SessionID, "instance": identity.InstanceID,
						"operation_id": operationID, "generation": i + 1}
					ack := initialInputFrame{"type": "update_draining", "session": identity.SessionID, "instance": identity.InstanceID,
						"operation_id": operationID, "generation": i + 1}
					if err := w.exchange(request, ack); err != nil {
						return err
					}
					if tc.mode == "partial" {
						return w.closed()
					}
					if tc.mode == "exit" && i == size-1 {
						return w.expect(request)
					}
					checks := 2
					if tc.mode == "exit" {
						checks = 1
					}
					for range checks {
						if err := w.exchange(request, ack); err != nil {
							return err
						}
					}
					return w.closed()
				})
				seats = append(seats, snajpagentRestartSeat{
					Owner: ownerlaunch.Owner{SessionID: identity.SessionID, InstanceID: identity.InstanceID}, dotdir: socket,
				})
				peers = append(peers, done)
			}
			cohort := snajpagentRestartCohort{seats: seats}
			defer cohort.close()
			var err error
			cohort.drain, err = reserveSnajpagentRestartCohort(t.Context(), seats, operationID, nil,
				func(ctx context.Context, seat snajpagentRestartSeat) (*sessionview.Client, func(context.Context) error, error) {
					client, err := sessionview.Dial(ctx, seat.dotdir, sessionview.Identity{SessionID: seat.SessionID, InstanceID: seat.InstanceID})
					return client, func(ctx context.Context) error { return ctx.Err() }, err
				})
			switch tc.mode {
			case "legacy", "mixed":
				if !errors.Is(err, errSnajpagentRestartUnsupportedSeat) || len(cohort.drain) != 0 {
					t.Fatalf("incapable cohort = %v, %v", cohort.drain, err)
				}
			case "partial":
				if !errors.Is(err, errSnajpagentRestartDrain) || len(cohort.drain) != 0 {
					t.Fatalf("partial drain path = %v, %v", cohort.drain, err)
				}
			default:
				if err != nil || len(cohort.drain) != size {
					t.Fatalf("reserve cohort = %v, %v", cohort.drain, err)
				}
				start := time.Now()
				now := start
				if tc.quietAt == 0 {
					now = now.Add(288 * time.Second)
				}
				deadline, err := snajpagentRestartWaitUntil(start.Format(time.RFC3339Nano), now)
				if err != nil {
					t.Fatal(err)
				}
				samples := 0
				err = waitSnajpagentRestart(t.Context(), deadline, func() time.Time { return now },
					func(_ context.Context, delay time.Duration) error { now = now.Add(delay); return nil },
					func(context.Context) (bool, error) { samples++; return samples == tc.quietAt, nil })
				if err != nil || samples != tc.wantSample || now.Sub(start) != time.Duration(tc.wantSec)*time.Second {
					t.Fatalf("grace got %v, %d samples, %v", err, samples, now.Sub(start))
				}
				err = cohort.checkDrain(t.Context())
				if tc.mode == "exit" {
					if !errors.Is(err, errSnajpagentRestartDrain) {
						t.Fatalf("lost owner was admitted: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				} else if err := cohort.checkDrain(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			cohort.close()
			for _, done := range peers {
				awaitInitialInputPeer(t, done)
			}
		})
	}
}

func TestSnajpagentRestartDrainRequiresExactAdmittedSeats(t *testing.T) {
	cohort := snajpagentRestartCohort{seats: []snajpagentRestartSeat{
		{dotdir: "/lead", Owner: ownerlaunch.Owner{PID: 1}},
		{dotdir: "/peer", Owner: ownerlaunch.Owner{PID: 2}},
	}}
	cohort.lead.Spec.Descriptor.AppStorePath = "/selected-writer"
	cuts := []ownerlaunch.StoppedJournalSnapshot{
		{JournalSnapshot: ownerlaunch.JournalSnapshot{Dotdir: "/lead", Executable: "/selected-writer/bin/snajpagent", Owner: ownerlaunch.Owner{PID: 1}}},
		{JournalSnapshot: ownerlaunch.JournalSnapshot{Dotdir: "/peer", Executable: "/selected-writer/bin/snajpagent", Owner: ownerlaunch.Owner{PID: 2}}},
	}
	if !cohort.matchesCuts(cuts) || cohort.matchesCuts(cuts[:1]) {
		t.Fatal("admitted cut did not require the entire cohort")
	}
	cuts[1].Owner.PID++
	if cohort.matchesCuts(cuts) {
		t.Fatal("a replacement owner inherited the reservation")
	}
}

func TestSnajpagentRestartInterruptUsesOriginalCutoffOnce(t *testing.T) {
	for _, tc := range []struct {
		name               string
		consent            bool
		start, quiet, done int
		issue              bool
	}{
		{name: "natural finish wins", consent: true, start: 278, quiet: 282, done: 283},
		{name: "first job at 285", consent: true, start: 280, quiet: 290, done: 290, issue: true},
		{name: "slow command after interruption", consent: true, start: 280, quiet: 326, done: 330, issue: true},
		{name: "unproved close at 360", consent: true, start: 280, done: 360, issue: true},
		{name: "legacy or retry waits passively", start: 280, done: 300},
		{name: "expired receipt cannot issue", consent: true, start: 300, done: 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := time.Now()
			now := first.Add(time.Duration(tc.start) * time.Second)
			deadline := first.Add(snajpagentRestartGrace)
			window := snajpagentRestartInterruption{}
			if tc.consent && now.Before(deadline) {
				deadline = window.arm(deadline)
			}
			calls := 0
			clock := func() time.Time { return now }
			wait := func(_ context.Context, delay time.Duration) error { now = now.Add(delay); return nil }
			sample := func(context.Context) (bool, error) {
				return tc.quiet != 0 && !now.Before(first.Add(time.Duration(tc.quiet)*time.Second)), nil
			}
			interrupt := func(ctx context.Context) (bool, error) {
				calls++
				if now.Sub(first) != 285*time.Second || ctx.Err() != nil {
					t.Fatalf("interruption ran outside the original cutoff: %v, %v", now.Sub(first), ctx.Err())
				}
				return true, nil
			}
			if err := window.wait(t.Context(), deadline, clock, wait, sample, interrupt); err != nil {
				t.Fatal(err)
			}
			if now.Sub(first) != time.Duration(tc.done)*time.Second || (calls == 1) != tc.issue || window.possible != tc.issue {
				t.Fatalf("wait = %v, interruptions = %d, possible effects = %t", now.Sub(first), calls, window.possible)
			}
			if tc.issue {
				// Final admission can re-enter grace on a changed sample.
				if err := window.wait(t.Context(), deadline, clock, wait, func(context.Context) (bool, error) { return false, nil }, interrupt); err != nil {
					t.Fatal(err)
				}
				if calls != 1 || !now.Equal(deadline) {
					t.Fatalf("re-entry issued again or extended deadline: %d, %v", calls, now.Sub(first))
				}
			}
		})
	}
}

func TestSnajpagentRestartInterruptRequiresAllSeatsBeforeIssue(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		changed, blocked, lost bool
	}{
		{name: "one unknown seat suppresses every request", changed: true},
		{name: "lost receipt or custody suppresses every request", blocked: true},
		{name: "lost acknowledgement cannot erase possible effects", lost: true},
		{name: "only busy or active-goal seats receive a request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := []snajpagentRestartInterruptTarget{
				{turn: strings.Repeat("a", 32), needed: true},
				{revision: 9, needed: true},
				{},
			}
			issued := make([]bool, len(want))
			possible, err := interruptSnajpagentRestartSeats(t.Context(), len(want), func(i int) (snajpagentRestartInterruptTarget, error) {
				if i == 2 && tc.changed {
					return snajpagentRestartInterruptTarget{}, sessionlaunch.ErrHeld
				}
				return want[i], nil
			}, func(bool) error {
				if tc.blocked {
					return sessionlaunch.ErrHeld
				}
				return nil
			}, func(i int, target snajpagentRestartInterruptTarget) error {
				if target != want[i] {
					t.Errorf("changed observed target: %+v", target)
				}
				issued[i] = true
				if i == 0 && tc.lost {
					return sessionview.ErrProtocol
				}
				return nil
			})
			if tc.changed || tc.blocked {
				if possible || !errors.Is(err, sessionlaunch.ErrHeld) || !reflect.DeepEqual(issued, []bool{false, false, false}) {
					t.Fatalf("blocked cutoff = %v, %v, %v", possible, issued, err)
				}
			} else if !possible || !reflect.DeepEqual(issued, []bool{true, true, false}) ||
				(tc.lost && !errors.Is(err, sessionview.ErrProtocol)) || (!tc.lost && err != nil) {
				t.Fatalf("cutoff = %v, %v, %v", possible, issued, err)
			}
		})
	}
}

func TestSnajpagentRestartExpiredRetryCannotAdmitStop(t *testing.T) {
	for _, warning := range []string{"", errSnajpagentRestartInterrupted.Error()} {
		op := restartUpdateFixtureOperation("fixture")
		op.Attempt = 2
		op.Error = warning
		op.StartedAt = time.Now().Add(-301 * time.Second).UTC().Format(time.RFC3339Nano)
		if err := (&Server{}).runSnajpagentUpdate(t.Context(), op, false, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expired retry reached admission: %v", err)
		}
	}
}

func TestSnajpagentRestartGoalProofOnlyForIdleLeadAlone(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, tc := range []struct {
		name    string
		targets []snajpagentRestartInterruptTarget
		want    bool
	}{
		{name: "solo lead", targets: []snajpagentRestartInterruptTarget{{needed: true, goalID: id}}, want: true},
		{name: "full lead only", targets: []snajpagentRestartInterruptTarget{{needed: true, goalID: id}, {}}, want: true},
		{name: "active turn", targets: []snajpagentRestartInterruptTarget{{needed: true, goalID: id, turn: id}}},
		{name: "peer also affected", targets: []snajpagentRestartInterruptTarget{{needed: true, goalID: id}, {needed: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			possible, err := interruptSnajpagentRestartSeats(t.Context(), len(tc.targets), func(i int) (snajpagentRestartInterruptTarget, error) {
				return tc.targets[i], nil
			}, func(expectGoal bool) error {
				if expectGoal != tc.want {
					t.Errorf("expected goal notice = %v, want %v", expectGoal, tc.want)
				}
				return nil
			}, func(i int, target snajpagentRestartInterruptTarget) error {
				if (target.goalID != "") != (tc.want && i == 0) {
					t.Errorf("seat %d received the wrong goal proof request", i)
				}
				return nil
			})
			if err != nil || !possible {
				t.Fatalf("ordinary interruption = %v, %v", possible, err)
			}
		})
	}
}

func TestSnajpagentRestartGoalSuccessorRejectsLaterWork(t *testing.T) {
	owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	cut := sessionview.DirectWatermark{Sequence: 10, End: 200, SHA256: strings.Repeat("c", 64)}
	target := sessionview.UpdateResumeTarget{Owner: owner, OperationID: strings.Repeat("d", 32), Cut: cut}
	policy := sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Enabled: true, Generation: 7}
	before := sessionview.State{Sequence: 12, End: 240, SHA256: strings.Repeat("e", 64), GoalPolicy: policy,
		UpdateResume: sessionview.UpdateResumeState{UpdateResumeTarget: target, Status: sessionview.UpdateResumeJoining},
		ActiveGoals:  sessionview.ActiveGoals{Owner: owner, GoalSetRevision: cut.Sequence}}
	outgoing := policy
	outgoing.Generation = 2
	for _, tc := range []struct {
		name   string
		change func(*sessionview.State)
	}{
		{name: "unchanged Full joining suffix"},
		{name: "policy hold", change: func(state *sessionview.State) { state.GoalPolicy.Phase = sessionview.GoalPolicyHeld }},
		{name: "generation advanced", change: func(state *sessionview.State) { state.GoalPolicy.Generation++ }},
		{name: "active turn", change: func(state *sessionview.State) { state.Active, state.ActiveTurnID = true, owner.SessionID }},
		{name: "goal revision advanced", change: func(state *sessionview.State) { state.ActiveGoals.GoalSetRevision++ }},
		{name: "later event", change: func(state *sessionview.State) { state.Sequence++ }},
		{name: "lost release", change: func(state *sessionview.State) { state.UpdateResume.Status = sessionview.UpdateResumeJoining }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := before
			state.UpdateResume.Status = sessionview.UpdateResumeReleased
			if tc.change != nil {
				tc.change(&state)
			}
			if got := snajpagentRestartGoalSuccessor(state, before, target, outgoing); got != (tc.change == nil) {
				t.Fatalf("continuation allowed = %v", got)
			}
		})
	}
}

func TestSnajpagentRestartGoalRequiresKnownRemainingBudget(t *testing.T) {
	limit, used := int64(10), int64(9)
	row := sessionview.GoalRow{ID: strings.Repeat("a", 32), Accounting: &sessionview.GoalAccounting{TokenBudget: &limit, TokensUsed: &used}}
	if !restartGoalHasBudget(row) {
		t.Fatal("positive remaining budget rejected")
	}
	used = limit
	if restartGoalHasBudget(row) {
		t.Fatal("exhausted goal admitted")
	}
	row.Accounting.TokenBudget = nil
	if !restartGoalHasBudget(row) {
		t.Fatal("accounted unlimited goal rejected")
	}
	row.Accounting.TokensUsed = nil
	if restartGoalHasBudget(row) {
		t.Fatal("unknown accounting admitted")
	}
}

func TestSnajpagentRestartGoalLostReplyOnlyLooksUpOriginalID(t *testing.T) {
	check := func(ctx context.Context) error { return ctx.Err() }
	owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	request := sessionview.GoalRequest{Owner: owner, RequestID: strings.Repeat("c", 32), GoalID: strings.Repeat("d", 32),
		Action: sessionview.GoalResume, GoalSetRevision: 11, PolicyGeneration: 3,
		UpdateWatermark: sessionview.DirectWatermark{Sequence: 14, End: 270, SHA256: strings.Repeat("a", 64)}}
	hello := func(w *initialInputWirePeer) error {
		return w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
			"features": []string{"observe", "control", "receipts", sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability, sessionview.UpdateGoalResumeCapability},
		})
	}
	for _, mode := range []string{"committed", "noop", "crossed", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			expected := initialInputFrame{"session": owner.SessionID, "instance": owner.InstanceID, "goal_id": request.GoalID,
				"goal_set_revision": float64(request.GoalSetRevision), "policy_generation": float64(request.PolicyGeneration),
				"action": "resume", "update_watermark": initialInputFrame{"seq": 14, "end": 270, "sha256": request.UpdateWatermark.SHA256}}
			socket, issued := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := hello(w); err != nil {
					return err
				}
				if err := w.exchange(initialInputFrame{"type": "reserve"},
					initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
					return err
				}
				if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7},
					initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": false}); err != nil {
					return err
				}
				submit := initialInputFrame{"type": "goal_mutate", "id": request.RequestID, "generation": 7}
				for key, value := range expected {
					submit[key] = value
				}
				return w.expect(submit) // Close the wire before the mutation reply.
			})
			client, err := sessionview.Dial(t.Context(), socket, owner)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			control, err := client.AcquireController(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			lookups := 0
			var observed <-chan error
			connect := func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
				lookups++
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := hello(w); err != nil {
						return err
					}
					reply := initialInputFrame{"type": "result", "id": request.RequestID, "status": "unknown"}
					if mode != "unknown" {
						reply["operation"], reply["expected"], reply["draft_cleared"] = "goal_mutate", expected, 0
						reply["status"], reply["seq"], reply["event"], reply["goal_set_revision"] = "committed", 15, "goal_resumed", 15
						reply["goal_id"] = request.GoalID
						reply["watermark"] = initialInputFrame{"seq": 16, "end": 300, "sha256": strings.Repeat("e", 64)}
						if mode == "noop" {
							reply["status"], reply["seq"], reply["event"], reply["goal_set_revision"] = "noop", 0, "", 11
						}
						if mode == "crossed" {
							reply["goal_id"] = owner.SessionID
						}
					}
					if err := w.exchange(initialInputFrame{"type": "receipt", "id": request.RequestID}, reply); err != nil {
						return err
					}
					return w.closed()
				})
				observed = done
				passive, err := sessionview.Dial(ctx, socket, owner)
				return passive, check, err
			}
			if got := issueSnajpagentRestartGoal(t.Context(), client, control, request, connect, check); got != (mode == "committed") {
				t.Fatalf("continuation confirmed = %v", got)
			}
			if lookups != 1 {
				t.Fatalf("lookups = %d, want one", lookups)
			}
			awaitInitialInputPeer(t, issued)
			awaitInitialInputPeer(t, observed)
			if mode == "committed" {
				// The native peer committed and the worker's own connection
				// lost the acknowledgement. Reopen without its volatile notice.
				fixture := newArchiveFixture(t)
				config := fixture.server.config
				config.UserStateRoot = t.TempDir()
				const selected = "/nix/store/fixture"
				config.SnajpagentNew = &SnajpagentNewServices{
					CheckOperator: check, PairedWriter: &SnajpagentPairedWriter{PackageRoot: selected},
				}
				store, err := newLifecycleOperationStore(config.Workspace, config.UserStateRoot)
				if err != nil {
					t.Fatal(err)
				}
				statusServer := &Server{config: config}
				op := restartUpdateFixtureOperation(fixture.audience.receipt.Slug)
				op.Phase, op.Error = "stopping", errSnajpagentRestartInterrupted.Error()
				op.Options.SessionTargetID = statusServer.restartUpdateSessionTarget(op.Slug)
				op.Options.JournalExpected = true
				op.Options.JournalEvidence = strings.Repeat("a", 64)
				if err := store.restartUpdateStore().saveOperation(op.Slug, &op); err != nil {
					t.Fatal(err)
				}
				checkStatus := func(phase, state string) {
					t.Helper()
					reopened, err := store.restartUpdateStore().loadReadOnly()
					if err != nil || reopened[op.Slug].Error != op.Error {
						t.Fatalf("reopened receipt lost Stop classification: %v", err)
					}
					fresh := &Server{config: config, operationStore: store, operations: reopened}
					fresh.publishLifecycleSnapshot(op.Slug, reopened[op.Slug], time.Now())
					for _, cli := range []bool{false, true} {
						req := httptest.NewRequest(http.MethodGet, fresh.config.BaseURL+"/api/sessions/"+op.Slug+"/operation", nil)
						if cli {
							req = req.WithContext(WithManagedNewCLI(req.Context(), selected, check))
						}
						recorder := httptest.NewRecorder()
						fresh.lifecycleStatus(recorder, op.Slug, req)
						var display restartUpdateResponse
						if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &display) != nil ||
							display.State != state || display.Phase != phase || display.GoalResumeOutcome != "unconfirmed" ||
							display.Error != snajpagentRestartPossibleEffects {
							t.Errorf("fresh status (CLI %t, HTTP %d) = state %q, phase %q, outcome %q, warning %q",
								cli, recorder.Code, display.State, display.Phase, display.GoalResumeOutcome, display.Error)
						}
					}
				}
				checkStatus("stopping", "paused")
				// Independently proved landing changes disposition only. A
				// subsequent process reads the same canonical interruption marker.
				op.State, op.Phase = "complete", "complete"
				if err := store.restartUpdateStore().saveOperation(op.Slug, &op); err != nil {
					t.Fatal(err)
				}
				checkStatus("complete", "complete")
			}
		})
	}
}

func TestRestartRelayUsesPerOwnerIntervals(t *testing.T) {
	relay := make(snajpagentRestartRelay)
	var cuts []ownerlaunch.StoppedJournalSnapshot
	for i, address := range []string{"", "peer", "added"} {
		owner := ownerlaunch.Owner{PID: int32(i + 1)}
		cut := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner: owner, Sequence: 100, End: 150, SHA256: strings.Repeat("a", 64),
		}}
		cuts = append(cuts, cut)
		idle := sessionview.DirectWatermark{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}
		relay[owner] = &snajpagentRelayPeer{address: address, idle: idle}
		relay[owner].required.Store(i != 0)
		var admission stop.TeamAdmission
		if i < 2 {
			admission.Prior = []stop.TeamIssuer{
				{Through: sessionview.DirectWatermark{Sequence: 4}},
				{Through: sessionview.DirectWatermark{Sequence: []uint64{71, 16}[i]}},
			}
		}
		if relay.admitReplay(cut, admission, sessionview.DirectWatermark{}, "revision") ||
			relay.admitReplay(cut, admission, idle, "") || !relay.admitReplay(cut, admission, idle, "revision") {
			t.Fatal("wrong replay admission")
		}
	}
	path := filepath.Join(t.TempDir(), "verifier")
	for _, marked := range []bool{false, true} {
		if marked {
			if err := os.WriteFile(path+".relay-after", nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		missing := false
		read := func(_ context.Context, cut ownerlaunch.StoppedJournalSnapshot, _, _ string, names []string, outgoing bool, after uint64) ([]string, error) {
			want := uint64(0)
			if marked {
				want = []uint64{71, 16, 0}[cut.Owner.PID-1]
			}
			if after != want {
				t.Fatalf("owner %d got after %d, want %d", cut.Owner.PID, after, want)
			}
			if !outgoing {
				return []string{"current", "new"}, nil
			}
			if names[0] == "added" {
				return []string{"new"}, nil
			}
			if missing {
				return []string{"unreceived"}, nil
			}
			return []string{"current"}, nil
		}
		if proved, err := relay.prove(t.Context(), cuts, path, "room", read); err != nil || len(proved) != 2 {
			t.Fatal("failed to admit current writes")
		}
		missing = true
		if _, err := relay.prove(t.Context(), cuts, path, "room", read); !errors.Is(err, errSnajpagentRoomRelay) {
			t.Fatal("accepted a missing current receive")
		}
	}
}

func TestRestartPeerRequiresExactIdleAndReceivedRoomWrites(t *testing.T) {
	busy := sessionview.ErrSnapshotBusy
	state := sessionview.State{Sequence: 5, End: 15, SHA256: strings.Repeat("a", 64)}
	idle := sessionview.DirectWatermark(snajpagentStopBound(state))
	p := &snajpagentRelayPeer{address: "worker", idle: idle}
	changed := state
	changed.Sequence++
	active := state
	active.Active = true
	if (*snajpagentRelayPeer)(nil).observe(busy, state) != busy || p.observe(busy, active) != busy ||
		p.observe(busy, changed) != busy || p.observe(sessionview.ErrSnapshotConflict, state) == nil ||
		p.observe(errors.Join(busy, context.Canceled), state) == nil || p.required.Load() {
		t.Fatal("deferred an unrelated refusal")
	}
	lead := ownerlaunch.Owner{PID: 1}
	owner := ownerlaunch.Owner{PID: 2}
	cuts := []ownerlaunch.StoppedJournalSnapshot{
		{JournalSnapshot: ownerlaunch.JournalSnapshot{Owner: lead}},
		{JournalSnapshot: ownerlaunch.JournalSnapshot{Owner: owner, Sequence: idle.Sequence, End: idle.End, SHA256: idle.SHA256}},
	}
	relay := snajpagentRestartRelay{owner: p}
	reads := 0
	sent := "original"
	read := func(_ context.Context, cut ownerlaunch.StoppedJournalSnapshot, program, endpoint string, names []string, outgoing bool, after uint64) ([]string, error) {
		reads++
		if program != "proof" || endpoint != "room" || !slices.Equal(names, []string{"worker"}) {
			t.Fatal("crossed Room")
		}
		if outgoing && cut == cuts[1] {
			return []string{sent}, nil
		}
		if !outgoing && cut == cuts[0] {
			return []string{"original"}, nil
		}
		t.Fatal("wrong owner")
		return nil, nil
	}
	prove := func() (snajpagentRestartRelay, error) { return relay.prove(t.Context(), cuts, "proof", "room", read) }
	if verified, err := prove(); err != nil || len(verified) > 0 || reads != 0 {
		t.Fatal("read an ordinary idle peer")
	}
	if p.observe(busy, state) != nil || !p.required.Load() {
		t.Fatal("missed exact idle candidate")
	}
	if verified, err := prove(); err != nil || verified[owner] != p || reads != 2 {
		t.Fatal("expected one scan per owner")
	}
	sent = "changed"
	if _, err := prove(); !errors.Is(err, errSnajpagentRoomRelay) {
		t.Fatal("accepted a different received stream")
	}
	cuts[1].End++
	if _, err := prove(); !errors.Is(err, errSnajpagentRoomRelay) || reads != 4 {
		t.Fatal("accepted or rescanned a different cut")
	}
	cuts = cuts[:1]
	if _, err := prove(); !errors.Is(err, errSnajpagentRoomRelay) {
		t.Fatal("accepted a missing peer")
	}
	relay = snajpagentRestartRelay{lead: p}
	if _, err := prove(); !errors.Is(err, errSnajpagentRoomRelay) {
		t.Fatal("accepted the lead as a peer")
	}
}

func TestSnajpagentRestartFailedLeadProof(t *testing.T) {
	lead := ownerlaunch.Owner{PID: 7, SessionID: strings.Repeat("a", 32)}
	state := sessionview.State{Sequence: 18, End: 31, SHA256: strings.Repeat("a", 64)}
	p := &snajpagentRelayPeer{failedTurn: true, idle: sessionview.DirectWatermark(snajpagentStopBound(state))}
	busy := sessionview.ErrSnapshotBusy
	active := state
	active.ActiveGoals.ActiveGoalCount = 1
	if p.observe(busy, active) != busy || p.observe(sessionview.ErrSnapshotConflict, state) == nil || p.required.Load() {
		t.Fatal("overrode a nonterminal refusal")
	}
	if p.observe(busy, state) != nil || !p.required.Load() {
		t.Fatal("did not consume matching proof")
	}
	relay := snajpagentRestartRelay{lead: p}
	cut := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{Dotdir: t.TempDir(), Owner: lead, Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}}
	media := filepath.Join(cut.Dotdir, "sessions", lead.SessionID, "media")
	if err := os.MkdirAll(media, 0700); err != nil {
		t.Fatal(err)
	}
	matching, err := relay.prove(t.Context(), []ownerlaunch.StoppedJournalSnapshot{cut}, "", "", nil)
	if err != nil || matching[lead] != p {
		t.Fatal("lost proof before final recheck")
	}
	if _, err := relay.prove(t.Context(), []ownerlaunch.StoppedJournalSnapshot{{}, cut}, "", "", nil); err == nil {
		t.Fatal("accepted a peer")
	}
	if err := os.WriteFile(filepath.Join(media, "asset"), []byte("draft"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := relay.prove(t.Context(), []ownerlaunch.StoppedJournalSnapshot{cut}, "", "", nil); !errors.Is(err, busy) {
		t.Fatal("ignored possible terminal attachment")
	}
	cut.End++
	if _, err := relay.prove(t.Context(), []ownerlaunch.StoppedJournalSnapshot{cut}, "", "", nil); err == nil {
		t.Fatal("accepted a changed journal")
	}
}

func TestSnajpagentRestartDisconnectedRoom(t *testing.T) {
	endpoint := "team/" + strings.Repeat("a", 32)
	agent := sessionview.IRCObservation{Endpoint: endpoint, Route: sessionview.IRCRoute{Identity: "agent", Room: "#team", Connection: strings.Repeat("b", 32), Generation: 2}}
	operator := agent
	operator.Route.Identity = "operator"
	pair := []sessionview.IRCObservation{agent, operator}
	var admitted stop.RoomCloseRoute
	if err := proveDisconnectedRestartRoom(pair, endpoint, &admitted); err != nil || !admitted.Valid() || admitted.Connection != agent.Route.Connection || admitted.Generation != 2 {
		t.Fatalf("lost disconnected pair: %+v %v", admitted, err)
	}
	for name, mutate := range map[string]func(*sessionview.IRCObservation){
		"joined":     func(o *sessionview.IRCObservation) { o.Joined = true },
		"connected":  func(o *sessionview.IRCObservation) { o.Connected = true },
		"foreign":    func(o *sessionview.IRCObservation) { o.Endpoint = "other" },
		"generation": func(o *sessionview.IRCObservation) { o.Route.Generation++ },
		"duplicate":  func(o *sessionview.IRCObservation) { o.Route.Identity = "agent" },
		"missing":    func(o *sessionview.IRCObservation) { o.Route.Room = "" },
	} {
		bad := slices.Clone(pair)
		mutate(&bad[1])
		if !errors.Is(proveDisconnectedRestartRoom(bad, endpoint, nil), sessionlaunch.ErrHeld) {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestSnajpagentRestartGraceRefreshesOnlyProvedIdleFailures(t *testing.T) {
	state := sessionview.State{Sequence: 6, End: 93, SHA256: strings.Repeat("b", 64)}
	active := state
	active.Active = true
	calls := 0
	valid := false
	p := &snajpagentRelayPeer{verifyFailure: func(_ context.Context, got sessionview.State) bool {
		calls++
		return valid && got.Sequence == state.Sequence
	}}
	busy := sessionview.ErrSnapshotBusy
	if p.sample(t.Context(), busy, active) != busy || p.sample(t.Context(), sessionview.ErrIdentity, state) != sessionview.ErrIdentity || calls != 0 {
		t.Fatal("attempted to override a live turn or identity failure")
	}
	if p.sample(t.Context(), busy, state) != busy || p.required.Load() {
		t.Fatal("accepted an unproved failure")
	}
	valid = true
	if p.sample(t.Context(), busy, state) != nil || !p.required.Load() || !p.failedTurn {
		t.Fatal("could not recognize a failure after reservation")
	}
	state.Sequence++
	state.End++
	if p.observe(busy, state) != busy || calls != 2 {
		t.Fatal("final admission refreshed a changed boundary")
	}
	if p.sample(t.Context(), busy, state) != nil || p.observe(busy, state) != nil || calls != 3 {
		t.Fatal("grace did not reverify the failed turn after a room append")
	}
	if snajpagentRestartIntakeVeto(sessionview.ErrQueueChanged) || !snajpagentRestartIntakeVeto(errSnajpagentRestartIntakeUnproved) ||
		!snajpagentRestartIntakeVeto(errSnajpagentRestartIntakeBusy) {
		t.Fatal("only a proved change is retryable")
	}
}

func TestSnajpagentRestartQueueMovementBeforeInterrupt(t *testing.T) {
	reads, issues, checks := 0, 0, 0
	possible, err := interruptSnajpagentRestartSeats(t.Context(), 1, func(int) (snajpagentRestartInterruptTarget, error) {
		reads++
		if reads == 1 {
			return snajpagentRestartInterruptTarget{}, sessionview.ErrQueueChanged
		}
		return snajpagentRestartInterruptTarget{turn: "current", needed: true}, nil
	}, func(bool) error { checks++; return nil }, func(_ int, target snajpagentRestartInterruptTarget) error {
		issues++
		if target.turn != "current" {
			t.Fatal("issued against an obsolete turn")
		}
		return sessionview.ErrQueueChanged
	})
	if !possible || !errors.Is(err, sessionview.ErrQueueChanged) || reads != 2 || issues != 1 || checks != 1 {
		t.Fatalf("possible=%v err=%v reads=%d issues=%d checks=%d", possible, err, reads, issues, checks)
	}
}
