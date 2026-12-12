//go:build linux

package inputdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

const (
	managedAssignmentOperation = "11111111-1111-4111-8111-111111111111"
	managedReportID            = "22222222-2222-4222-8222-222222222222"
	managedDirectID            = "33333333333333333333333333333333"
	managedNativeSession       = "44444444444444444444444444444444"
	managedNativeInstance      = "55555555555555555555555555555555"
	managedAssignmentNative    = "66666666666666666666666666666666"
	managedReportNative        = "77777777777777777777777777777777"
	managedDirectNative        = "88888888888888888888888888888888"
	managedTurnID              = "99999999999999999999999999999999"
)

var managedAllow = func(ctx context.Context, _ ManagedAttempt) error { return ctx.Err() }

func managedFixture(workspace string, kind ManagedKind) ManagedAttempt {
	key := ManagedKey{Kind: kind,
		Session: agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-12-managed-fixture", Incarnation: strings.Repeat("a", 64)},
		Member:  "implementer0"}
	intent := ManagedIntent{Caller: "lead", Target: key.Member, Incarnation: strings.Repeat("b", 64),
		BindingRevision: 4, Selection: strings.Repeat("c", 64), Operation: managedAssignmentOperation,
		Mode: kind, Wire: "lead -> implementer0\nImplement the exact package.", Detail: json.RawMessage(`{"schema":1,"stage":"reserved"}`)}
	record := ManagedAttempt{Schema: 1, Key: key, Intent: intent}
	switch kind {
	case ManagedReport:
		record.Key.ExternalID = managedReportID
		record.Intent.Caller, record.Intent.Target = record.Key.Member, "lead"
		record.Intent.Operation = record.Key.ExternalID
		record.Intent.TurnID = managedTurnID
		record.Intent.Wire = "implementer0 -> lead\nImplemented and verified."
		record.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedReportNative}
	case ManagedDirect:
		record.Key.Member, record.Key.Conversation, record.Key.ExternalID = "lead", "original-ready-lead", managedDirectID
		record.Intent.Caller, record.Intent.Target = record.Key.Member, record.Key.Conversation
		record.Intent.Operation = record.Key.ExternalID
		record.Intent.Wire = "Send one protected direct turn."
		record.Intent.ControllerGeneration = 17
		record.Intent.Frontier = ManagedFrontier{Sequence: 23, End: 4096, SHA256: strings.Repeat("d", 64)}
		record.Intent.TextSHA256 = ManagedTextSHA256(record.Intent.Wire)
		record.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedDirectNative}
	}
	return record
}

func TestManagedStoreFixedPathFreshCreateAndColdOpen(t *testing.T) {
	ctx := t.Context()
	root, workspace := t.TempDir(), t.TempDir()
	want := filepath.Join(userstate.WorkspaceDirectory(root, "snajpagent", workspace), "delivery.sqlite")
	if got := ManagedPath(root, workspace); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
	if _, err := OpenManaged(ctx, root, workspace, testGate); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery created missing state: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(want)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery created directory: %v", err)
	}
	store, err := CreateManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(want); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("database mode: %+v, %v", info, err)
	}
	if _, err := CreateManaged(ctx, root, workspace, testGate); !errors.Is(err, ErrConflict) {
		t.Fatalf("fresh create replaced existing store: %v", err)
	}
	record := managedFixture(workspace, ManagedDirect)
	if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
		t.Fatalf("insert = %t, %v", won, err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err = OpenManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if got, err := store.Load(ctx, record.Key); err != nil || !reflect.DeepEqual(got, record) {
		t.Fatalf("cold load = %+v, %v", got, err)
	}
	if _, err := os.Stat(Path(root, workspace)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("managed store created or changed the Pi database: %v", err)
	}
}

func TestManagedFreshCreateRefusesPredecessorAndOrphanSidecars(t *testing.T) {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		t.Run(strings.TrimPrefix(suffix, "-")+" predecessor", func(t *testing.T) {
			root, workspace := t.TempDir(), t.TempDir()
			path := ManagedPath(root, workspace)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+suffix, []byte("predecessor"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := CreateManaged(t.Context(), root, workspace, testGate); !errors.Is(err, ErrConflict) {
				t.Fatalf("fresh create accepted %q: %v", suffix, err)
			}
			data, err := os.ReadFile(path + suffix)
			if err != nil || string(data) != "predecessor" {
				t.Fatalf("predecessor changed: %q, %v", data, err)
			}
			if suffix != "" {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("sidecar recovery created database: %v", err)
				}
			}
		})
	}
}

func TestManagedRecoveryRefusesUntrustedSQLiteCompanion(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	store, err := CreateManaged(t.Context(), root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	companion := ManagedPath(root, workspace) + "-wal"
	if err := os.WriteFile(companion, []byte("untrusted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(companion, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenManaged(t.Context(), root, workspace, testGate); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsafe sidecar accepted: %v", err)
	}
}

func TestManagedAssignmentCASOrdersClaimsAndStrongestProof(t *testing.T) {
	ctx := t.Context()
	store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	record := managedFixture(store.workspace, ManagedAssignment)
	if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || won {
		t.Fatalf("equal insert won = %t, %v", won, err)
	}
	changed := record
	changed.Intent.Wire += " changed"
	if won, err := store.CAS(ctx, nil, changed, managedAllow); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("changed duplicate = %t, %v", won, err)
	}

	issued := record
	issued.WorkerIssued = true
	if won, err := store.CAS(ctx, &record, issued, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.CAS(ctx, &record, issued, managedAllow); err != nil || won {
		t.Fatalf("stale worker issue won = %t, %v", won, err)
	}
	pending := issued
	pending.WorkerProof = ManagedWorkerProof{State: ManagedProofPending, RequestID: managedAssignmentOperation,
		Detail: json.RawMessage(`{"request":"worker","state":"pending"}`)}
	if won, err := store.CAS(ctx, &issued, pending, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	weaker := pending
	weaker.WorkerProof = ManagedWorkerProof{State: ManagedProofUnknown, RequestID: managedAssignmentOperation,
		Detail: json.RawMessage(`{"request":"worker","state":"unknown"}`)}
	if won, err := store.CAS(ctx, &pending, weaker, managedAllow); !errors.Is(err, ErrInvalid) || won {
		t.Fatalf("unknown erased Pending = %t, %v", won, err)
	}
	ready := pending
	ready.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: managedAssignmentOperation,
		OwnerSession: managedNativeSession, OwnerInstance: managedNativeInstance,
		Detail: json.RawMessage(`{"request":"worker","state":"ready"}`)}
	if won, err := store.CAS(ctx, &pending, ready, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	bound := ready
	bound.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedAssignmentNative}
	if won, err := store.CAS(ctx, &ready, bound, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	inputIssued := bound
	inputIssued.InputIssued = true
	if won, err := store.CAS(ctx, &bound, inputIssued, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	inputPending := inputIssued
	inputPending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: managedAssignmentNative,
		Detail: json.RawMessage(`{"request":"input","state":"pending"}`)}
	if won, err := store.CAS(ctx, &inputIssued, inputPending, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	inputUnknown := inputPending
	inputUnknown.InputProof = ManagedInputProof{State: ManagedProofUnknown, RequestID: managedAssignmentNative,
		Detail: json.RawMessage(`{"request":"input","state":"unknown"}`)}
	if won, err := store.CAS(ctx, &inputPending, inputUnknown, managedAllow); !errors.Is(err, ErrInvalid) || won {
		t.Fatalf("unscoped miss erased Pending = %t, %v", won, err)
	}
	accepted := inputPending
	accepted.InputProof = ManagedInputProof{State: ManagedProofAccepted, RequestID: managedAssignmentNative,
		Event: "input_received", Sequence: 12, Detail: json.RawMessage(`{"event":"input_received","sequence":12}`)}
	if won, err := store.CAS(ctx, &inputPending, accepted, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	published := accepted
	published.ReadyPublished = true
	if won, err := store.CAS(ctx, &accepted, published, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	retired := published
	retired.Retired = true
	if won, err := store.CAS(ctx, &published, retired, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if claimed, err := store.Claimed(ctx, *retired.Claim); err != nil || !reflect.DeepEqual(claimed, retired) {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	changedClaim := retired
	changedClaim.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: strings.Repeat("e", 32)}
	if won, err := store.CAS(ctx, &retired, changedClaim, managedAllow); !errors.Is(err, ErrInvalid) || won {
		t.Fatalf("retired claim reused = %t, %v", won, err)
	}
}

func TestManagedAssignmentUnexpectedProofIsTerminalAndColdStable(t *testing.T) {
	for _, test := range []struct {
		name    string
		event   string
		pending bool
	}{
		{"immediate queue", "future_turn_queued", false},
		{"pending then steer", "steering_added", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			root, workspace := t.TempDir(), t.TempDir()
			store, err := CreateManaged(ctx, root, workspace, testGate)
			if err != nil {
				t.Fatal(err)
			}
			record := managedFixture(workspace, ManagedAssignment)
			if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			issued := record
			issued.WorkerIssued = true
			if won, err := store.CAS(ctx, &record, issued, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			ready := issued
			ready.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: managedAssignmentOperation,
				OwnerSession: managedNativeSession, OwnerInstance: managedNativeInstance,
				Detail: json.RawMessage(`{"request":"worker","state":"ready"}`)}
			if won, err := store.CAS(ctx, &issued, ready, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			bound := ready
			bound.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance,
				RequestID: managedAssignmentNative}
			if won, err := store.CAS(ctx, &ready, bound, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			prior := bound
			prior.InputIssued = true
			if won, err := store.CAS(ctx, &bound, prior, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			if test.pending {
				pending := prior
				pending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: managedAssignmentNative,
					Detail: json.RawMessage(`{"request":"input","state":"pending"}`)}
				if won, err := store.CAS(ctx, &prior, pending, managedAllow); err != nil || !won {
					t.Fatal(won, err)
				}
				prior = pending
			}
			unexpected := prior
			unexpected.InputProof = ManagedInputProof{State: ManagedProofUnexpected,
				RequestID: managedAssignmentNative, Event: test.event, Sequence: 13,
				Detail: json.RawMessage(fmt.Sprintf(`{"event":%q,"sequence":13}`, test.event))}
			if won, err := store.CAS(ctx, &prior, unexpected, managedAllow); err != nil || !won {
				t.Fatalf("unexpected = %t, %v", won, err)
			}
			if err := store.Close(ctx); err != nil {
				t.Fatal(err)
			}
			store, err = OpenManaged(ctx, root, workspace, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(context.Background())
			if got, err := store.Load(ctx, record.Key); err != nil || !reflect.DeepEqual(got, unexpected) {
				t.Fatalf("cold unexpected = %+v, %v, want %+v", got, err, unexpected)
			}
			accepted := unexpected
			accepted.InputProof = ManagedInputProof{State: ManagedProofAccepted, RequestID: managedAssignmentNative,
				Event: "input_received", Sequence: 14, Detail: json.RawMessage(`{"event":"input_received","sequence":14}`)}
			if won, err := store.CAS(ctx, &unexpected, accepted, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted replaced unexpected = %t, %v", won, err)
			}
			miss := unexpected
			miss.InputProof = ManagedInputProof{State: ManagedProofUnknown, RequestID: managedAssignmentNative,
				Detail: json.RawMessage(`{"state":"unknown"}`)}
			if won, err := store.CAS(ctx, &unexpected, miss, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("miss erased unexpected = %t, %v", won, err)
			}
			report := managedFixture(workspace, ManagedReport)
			report.InputIssued = true
			report.InputProof = unexpected.InputProof
			report.InputProof.RequestID = report.Claim.RequestID
			report.InputProof.TurnID = report.Intent.TurnID
			if err := report.Validate(workspace); !errors.Is(err, ErrInvalid) {
				t.Fatalf("report accepted unexpected proof: %v", err)
			}
		})
	}
}

func TestManagedClaimsCollideAcrossKindsAndDirectWitnessIsImmutable(t *testing.T) {
	ctx := t.Context()
	store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	report := managedFixture(store.workspace, ManagedReport)
	if won, err := store.CAS(ctx, nil, report, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	direct := managedFixture(store.workspace, ManagedDirect)
	direct.Claim = report.Claim
	if won, err := store.CAS(ctx, nil, direct, managedAllow); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("cross-kind collision = %t, %v", won, err)
	}
	direct.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedDirectNative}
	if won, err := store.CAS(ctx, nil, direct, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	for name, change := range map[string]func(*ManagedAttempt){
		"controller generation": func(r *ManagedAttempt) { r.Intent.ControllerGeneration++ },
		"frontier end":          func(r *ManagedAttempt) { r.Intent.Frontier.End++ },
		"text": func(r *ManagedAttempt) {
			r.Intent.Wire += " changed"
			r.Intent.TextSHA256 = ManagedTextSHA256(r.Intent.Wire)
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := direct
			change(&changed)
			if won, err := store.CAS(ctx, nil, changed, managedAllow); !errors.Is(err, ErrConflict) || won {
				t.Fatalf("changed direct witness = %t, %v", won, err)
			}
		})
	}
	hyphen := report
	hyphen.Key.ExternalID = strings.ReplaceAll(report.Key.ExternalID, "-", "")
	hyphen.Intent.Operation = hyphen.Key.ExternalID
	hyphen.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: strings.Repeat("f", 32)}
	if won, err := store.CAS(ctx, nil, hyphen, managedAllow); err != nil || !won {
		t.Fatalf("hyphen-distinct key = %t, %v", won, err)
	}
}

func TestManagedLostCommitAcknowledgementReopensWithoutWinningAgain(t *testing.T) {
	ctx := t.Context()
	root, workspace := t.TempDir(), t.TempDir()
	store, err := CreateManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	record := managedFixture(workspace, ManagedDirect)
	lost := errors.New("fixture commit acknowledgement lost")
	commit := store.commit
	store.commit = func(ctx context.Context) error {
		if err := commit(ctx); err != nil {
			return err
		}
		return lost
	}
	var admissions atomic.Int32
	admit := func(ctx context.Context, _ ManagedAttempt) error {
		admissions.Add(1)
		return ctx.Err()
	}
	if won, err := store.CAS(ctx, nil, record, admit); !errors.Is(err, lost) || won {
		t.Fatalf("lost commit = %t, %v", won, err)
	}
	if got, err := store.Load(ctx, record.Key); err != nil || !reflect.DeepEqual(got, record) {
		t.Fatalf("retained commit = %+v, %v", got, err)
	}
	if won, err := store.CAS(ctx, nil, record, admit); err != nil || won || admissions.Load() != 1 {
		t.Fatalf("reopen won = %t, admissions = %d, %v", won, admissions.Load(), err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err = OpenManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if got, err := store.Load(ctx, record.Key); err != nil || !reflect.DeepEqual(got, record) {
		t.Fatalf("cold retained commit = %+v, %v", got, err)
	}
}

func TestManagedLostCommitAcknowledgementAroundEachIssuance(t *testing.T) {
	for _, test := range []struct {
		name  string
		prior func(*testing.T, *ManagedStore) ManagedAttempt
		next  func(ManagedAttempt) ManagedAttempt
	}{
		{"worker", func(t *testing.T, store *ManagedStore) ManagedAttempt {
			return managedFixture(store.workspace, ManagedAssignment)
		}, func(record ManagedAttempt) ManagedAttempt {
			record.WorkerIssued = true
			return record
		}},
		{"input", func(t *testing.T, store *ManagedStore) ManagedAttempt {
			return managedFixture(store.workspace, ManagedDirect)
		}, func(record ManagedAttempt) ManagedAttempt {
			record.InputIssued = true
			return record
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(context.Background())
			prior := test.prior(t, store)
			if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			next := test.next(prior)
			lost := errors.New("fixture issue commit acknowledgement lost")
			commit := store.commit
			store.commit = func(ctx context.Context) error {
				if err := commit(ctx); err != nil {
					return err
				}
				return lost
			}
			if won, err := store.CAS(ctx, &prior, next, managedAllow); won || !errors.Is(err, lost) {
				t.Fatalf("lost issue = %t, %v", won, err)
			}
			if got, err := store.Load(ctx, prior.Key); err != nil || !reflect.DeepEqual(got, next) {
				t.Fatalf("issued row = %+v, %v", got, err)
			}
			if won, err := store.CAS(ctx, &prior, next, managedAllow); err != nil || won {
				t.Fatalf("issued effect repeated = %t, %v", won, err)
			}
		})
	}
}

func TestManagedReportAndDirectProofsRetainOriginalWitness(t *testing.T) {
	for _, kind := range []ManagedKind{ManagedReport, ManagedDirect} {
		t.Run(string(kind), func(t *testing.T) {
			ctx := t.Context()
			store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(context.Background())
			record := managedFixture(store.workspace, kind)
			if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			issued := record
			issued.InputIssued = true
			if won, err := store.CAS(ctx, &record, issued, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			pending := issued
			pending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: issued.Claim.RequestID,
				Detail: json.RawMessage(`{"scope":"original","state":"pending"}`)}
			if kind == ManagedReport {
				pending.InputProof.TurnID = record.Intent.TurnID
			}
			if won, err := store.CAS(ctx, &issued, pending, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			miss := pending
			miss.InputProof.State = ManagedProofUnknown
			if won, err := store.CAS(ctx, &pending, miss, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("miss erased pending = %t, %v", won, err)
			}
			accepted := pending
			accepted.InputProof.State = ManagedProofAccepted
			accepted.InputProof.Sequence = 41
			accepted.InputProof.Event = "input_received"
			if kind == ManagedReport {
				accepted.InputProof.Event = "steering_added"
			} else {
				accepted.InputProof.Sequence = record.Intent.Frontier.Sequence + 1
			}
			accepted.InputProof.Detail = json.RawMessage(`{"scope":"original","state":"accepted"}`)
			if won, err := store.CAS(ctx, &pending, accepted, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			if kind == ManagedDirect {
				stale := pending
				stale.InputProof = accepted.InputProof
				stale.InputProof.Sequence++
				if won, err := store.CAS(ctx, &pending, stale, managedAllow); won || !errors.Is(err, ErrInvalid) {
					t.Fatalf("skipped direct sequence accepted = %t, %v", won, err)
				}
			}
			contradiction := accepted
			contradiction.InputProof = ManagedInputProof{State: ManagedProofRefused, RequestID: accepted.Claim.RequestID,
				TurnID: accepted.InputProof.TurnID, Detail: json.RawMessage(`{"scope":"original","state":"refused"}`)}
			if won, err := store.CAS(ctx, &accepted, contradiction, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("terminal contradiction replaced proof = %t, %v", won, err)
			}
		})
	}
}

func TestManagedAdmissionInterruptionAndIndexedBodyValidation(t *testing.T) {
	ctx := t.Context()
	store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	record := managedFixture(store.workspace, ManagedDirect)
	if _, err := store.Claimed(ctx, *record.Claim); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing claim = %v", err)
	}
	denied := errors.New("fixture admission withdrawn")
	if won, err := store.CAS(ctx, nil, record, func(_ context.Context, next ManagedAttempt) error {
		if !reflect.DeepEqual(next, record) {
			t.Fatalf("admission candidate = %+v", next)
		}
		return denied
	}); !errors.Is(err, denied) || won {
		t.Fatalf("denied insert = %t, %v", won, err)
	}
	if _, err := store.Load(ctx, record.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("denial persisted row: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if won, err := store.CAS(canceled, nil, record, managedAllow); !errors.Is(err, context.Canceled) || won {
		t.Fatalf("canceled insert = %t, %v", won, err)
	}
	if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE managed_attempts SET member='implementer1'"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claimed(ctx, *record.Claim); !errors.Is(err, ErrInvalid) {
		t.Fatalf("indexed/body mismatch accepted: %v", err)
	}
}

func TestManagedMaximumEscapedRecordProgressesAndColdReopens(t *testing.T) {
	ctx := t.Context()
	root, workspace := t.TempDir(), t.TempDir()
	store, err := CreateManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	record := managedFixture(workspace, ManagedAssignment)
	record.Key.Member = strings.Repeat("a", 64)
	record.Intent.Target = record.Key.Member
	record.Intent.Wire = managedAssignmentEnvelopeFixture(record.Key.Member, strings.Repeat("<", 20_000))
	record.Intent.Detail = managedLargeDetail("intent")
	if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	issued := record
	issued.WorkerIssued = true
	if won, err := store.CAS(ctx, &record, issued, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	workerPending := issued
	workerPending.WorkerProof = ManagedWorkerProof{State: ManagedProofPending, RequestID: issued.Intent.Operation,
		Detail: managedLargeDetail("worker-pending")}
	if won, err := store.CAS(ctx, &issued, workerPending, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	ready := workerPending
	ready.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: issued.Intent.Operation,
		OwnerSession: managedNativeSession, OwnerInstance: managedNativeInstance, Detail: managedLargeDetail("worker-ready")}
	if won, err := store.CAS(ctx, &workerPending, ready, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	bound := ready
	bound.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedAssignmentNative}
	if won, err := store.CAS(ctx, &ready, bound, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	inputIssued := bound
	inputIssued.InputIssued = true
	if won, err := store.CAS(ctx, &bound, inputIssued, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	inputPending := inputIssued
	inputPending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: managedAssignmentNative,
		Detail: managedLargeDetail("input-pending")}
	if won, err := store.CAS(ctx, &inputIssued, inputPending, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	accepted := inputPending
	accepted.InputProof = ManagedInputProof{State: ManagedProofAccepted, RequestID: managedAssignmentNative,
		Event: "input_received", Sequence: 51, Detail: managedLargeDetail("input-accepted")}
	if won, err := store.CAS(ctx, &inputPending, accepted, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	final := accepted
	final.ReadyPublished = true
	if encoded, err := json.Marshal(final); err != nil || len(encoded) <= 256<<10 || len(encoded) > managedRecordLimit {
		t.Fatalf("fixture does not exceed old read bound: %d, %v", len(encoded), err)
	}
	if won, err := store.CAS(ctx, &accepted, final, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err = OpenManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if got, err := store.Load(ctx, final.Key); err != nil || !reflect.DeepEqual(got, final) {
		t.Fatalf("maximum cold load = %+v, %v", got, err)
	}
	if got, err := store.Claimed(ctx, *final.Claim); err != nil || !reflect.DeepEqual(got, final) {
		t.Fatalf("maximum cold claim = %+v, %v", got, err)
	}
}

func TestManagedEncodedBoundRefusesBeforeAdmissionAndRead(t *testing.T) {
	workspace := "/" + strings.Repeat("<", 80<<10)
	next := managedFixture(workspace, ManagedAssignment)
	next.Intent.Wire = strings.Repeat("<", managedAssignmentWireLimit)
	next.Intent.Detail = managedLargeDetail("intent")
	next.WorkerIssued = true
	next.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: next.Intent.Operation,
		OwnerSession: managedNativeSession, OwnerInstance: managedNativeInstance, Detail: managedLargeDetail("worker")}
	next.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedAssignmentNative}
	next.InputIssued = true
	next.InputProof = ManagedInputProof{State: ManagedProofAccepted, RequestID: managedAssignmentNative,
		Event: "input_received", Sequence: 61, Detail: managedLargeDetail("input")}
	prior := next
	next.ReadyPublished = true
	if err := next.Validate(workspace); err != nil {
		t.Fatalf("oversized fixture is otherwise invalid: %v", err)
	}
	encoded, err := json.Marshal(next)
	if err != nil || len(encoded) <= managedRecordLimit {
		t.Fatalf("fixture does not exceed encoded bound: %d, %v", len(encoded), err)
	}
	var admissions atomic.Int32
	store := &ManagedStore{workspace: workspace}
	if won, err := store.CAS(t.Context(), &prior, next, func(context.Context, ManagedAttempt) error {
		admissions.Add(1)
		return nil
	}); won || !errors.Is(err, ErrInvalid) || admissions.Load() != 0 {
		t.Fatalf("oversized write = %t, admissions=%d, %v", won, admissions.Load(), err)
	}
	if _, err := decodeManaged(encoded, workspace); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized read = %v", err)
	}
}

func TestManagedLogicalReadRefusesNativeIndexDriftBeforeAdmission(t *testing.T) {
	for _, test := range []struct {
		name string
		sql  string
		arg  any
	}{
		{"native id", "UPDATE managed_attempts SET native_id=?", strings.Repeat("e", 32)},
		{"owner", "UPDATE managed_attempts SET native_session=?", strings.Repeat("f", 32)},
		{"partial null", "UPDATE managed_attempts SET native_instance=?", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(context.Background())
			record := managedFixture(store.workspace, ManagedDirect)
			if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			if _, err := store.db.ExecContext(ctx, "PRAGMA ignore_check_constraints=ON"); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(ctx, test.sql, test.arg); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Load(ctx, record.Key); !errors.Is(err, ErrInvalid) {
				t.Fatalf("logical load accepted index drift: %v", err)
			}
			next := record
			next.InputIssued = true
			var admissions atomic.Int32
			if won, err := store.CAS(ctx, &record, next, func(context.Context, ManagedAttempt) error {
				admissions.Add(1)
				return nil
			}); won || !errors.Is(err, ErrInvalid) || admissions.Load() != 0 {
				t.Fatalf("CAS healed drift = %t, admissions=%d, %v", won, admissions.Load(), err)
			}
		})
	}
}

func TestManagedTeamEnvelopeAndDirectWireBounds(t *testing.T) {
	ctx := t.Context()
	store, err := CreateManaged(ctx, t.TempDir(), t.TempDir(), testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	message := strings.Repeat("m", 20_000)
	member := strings.Repeat("a", 64)
	assignment := managedFixture(store.workspace, ManagedAssignment)
	assignment.Key.Member = member
	assignment.Intent.Target = member
	assignment.Intent.Wire = managedAssignmentEnvelopeFixture(member, message)
	if len(assignment.Intent.Wire) != managedAssignmentWireLimit {
		t.Fatalf("assignment envelope length = %d", len(assignment.Intent.Wire))
	}
	if won, err := store.CAS(ctx, nil, assignment, managedAllow); err != nil || !won {
		t.Fatalf("maximum assignment envelope = %t, %v", won, err)
	}
	report := managedFixture(store.workspace, ManagedReport)
	report.Key.Member = member
	report.Intent.Caller = member
	report.Intent.Wire = managedReportEnvelopeFixture(member, message)
	if len(report.Intent.Wire) != managedReportWireLimit {
		t.Fatalf("report envelope length = %d", len(report.Intent.Wire))
	}
	if won, err := store.CAS(ctx, nil, report, managedAllow); err != nil || !won {
		t.Fatalf("maximum report envelope = %t, %v", won, err)
	}
	tooLongAssignment := assignment
	tooLongAssignment.Intent.Wire += "x"
	if err := tooLongAssignment.Validate(store.workspace); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized assignment envelope = %v", err)
	}
	tooLongReport := report
	tooLongReport.Intent.Wire += "x"
	if err := tooLongReport.Validate(store.workspace); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized report envelope = %v", err)
	}
	direct := managedFixture(store.workspace, ManagedDirect)
	direct.Intent.Wire = strings.Repeat("d", 20_000)
	direct.Intent.TextSHA256 = ManagedTextSHA256(direct.Intent.Wire)
	if won, err := store.CAS(ctx, nil, direct, managedAllow); err != nil || !won {
		t.Fatalf("maximum direct wire = %t, %v", won, err)
	}
	tooLong := direct
	tooLong.Key.ExternalID = strings.Repeat("f", 32)
	tooLong.Intent.Operation = tooLong.Key.ExternalID
	tooLong.Intent.Wire += "x"
	tooLong.Intent.TextSHA256 = ManagedTextSHA256(tooLong.Intent.Wire)
	tooLong.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: strings.Repeat("a", 32)}
	if won, err := store.CAS(ctx, nil, tooLong, managedAllow); won || !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized direct wire = %t, %v", won, err)
	}
}

func managedLargeDetail(label string) json.RawMessage {
	prefix := `{"kind":"` + label + `","padding":"`
	suffix := `"}`
	return json.RawMessage(prefix + strings.Repeat("x", managedDetailLimit-len(prefix)-len(suffix)) + suffix)
}

func managedAssignmentEnvelopeFixture(member, message string) string {
	return "Team assignment from lead to " + member + ":\n\n" + message +
		"\n\nSend results or blocking questions to lead with report_to_lead. Use a new message_id for each message; reuse it only to retry that message."
}

func managedReportEnvelopeFixture(member, message string) string {
	return "Team assignment from " + member + " to lead:\n\n" + message
}

type managedProcessSpec struct {
	Root, Workspace string
	Record          ManagedAttempt
	Prior           *ManagedAttempt
	Crash           string
	Ready, Start    string
	Result          string
}

type managedProcessResult struct {
	Won   bool
	Error string
}

func TestManagedStoreProcess(t *testing.T) {
	path := os.Getenv("MANAGED_STORE_PROCESS_SPEC")
	if path == "" {
		t.Skip("subprocess fixture")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec managedProcessSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	store, err := OpenManaged(t.Context(), spec.Root, spec.Workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	if spec.Crash != "" {
		if spec.Prior == nil {
			t.Fatal("crash fixture has no prior row")
		}
		commit := store.commit
		store.commit = func(ctx context.Context) error {
			if spec.Crash == "after_commit" {
				if err := commit(ctx); err != nil {
					return err
				}
			} else if spec.Crash != "before_commit" {
				return errors.New("unknown managed crash point")
			}
			os.Exit(73)
			return nil
		}
		if won, err := store.CAS(t.Context(), spec.Prior, spec.Record, managedAllow); err != nil || won {
			t.Fatalf("crash seam returned: %t, %v", won, err)
		}
		t.Fatal("crash seam did not exit")
	}
	if err := os.WriteFile(spec.Ready, []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	managedWait(t, func() bool { _, err := os.Stat(spec.Start); return err == nil })
	won, casErr := store.CAS(t.Context(), nil, spec.Record, managedAllow)
	result := managedProcessResult{Won: won}
	if errors.Is(casErr, ErrConflict) {
		result.Error = "conflict"
	} else if casErr != nil {
		result.Error = casErr.Error()
	}
	data, _ = json.Marshal(result)
	if err := os.WriteFile(spec.Result, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestManagedTwoProcessCASAndNativeCollision(t *testing.T) {
	for _, test := range []struct {
		name string
		rows func(string) [2]ManagedAttempt
		want []managedProcessResult
	}{
		{"same logical key", func(workspace string) [2]ManagedAttempt {
			record := managedFixture(workspace, ManagedDirect)
			return [2]ManagedAttempt{record, record}
		}, []managedProcessResult{{Won: true}, {}}},
		{"cross kind native collision", func(workspace string) [2]ManagedAttempt {
			report := managedFixture(workspace, ManagedReport)
			direct := managedFixture(workspace, ManagedDirect)
			direct.Claim = report.Claim
			return [2]ManagedAttempt{report, direct}
		}, []managedProcessResult{{Won: true}, {Error: "conflict"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, workspace := t.TempDir(), t.TempDir()
			store, err := CreateManaged(t.Context(), root, workspace, testGate)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows := test.rows(workspace)
			directory := t.TempDir()
			start := filepath.Join(directory, "start")
			commands := make([]*exec.Cmd, 2)
			outputs := make([]strings.Builder, 2)
			results := make([]string, 2)
			for i := range commands {
				spec := managedProcessSpec{Root: root, Workspace: workspace, Record: rows[i], Start: start,
					Ready: filepath.Join(directory, fmt.Sprintf("ready-%d", i)), Result: filepath.Join(directory, fmt.Sprintf("result-%d", i))}
				results[i] = spec.Result
				data, _ := json.Marshal(spec)
				specPath := filepath.Join(directory, fmt.Sprintf("spec-%d.json", i))
				if err := os.WriteFile(specPath, data, 0o600); err != nil {
					t.Fatal(err)
				}
				commands[i] = exec.Command(os.Args[0], "-test.run=^TestManagedStoreProcess$", "-test.count=1")
				commands[i].Env = append(os.Environ(), "MANAGED_STORE_PROCESS_SPEC="+specPath)
				commands[i].Stdout = &outputs[i]
				commands[i].Stderr = &outputs[i]
				if err := commands[i].Start(); err != nil {
					t.Fatal(err)
				}
			}
			managedWait(t, func() bool {
				for i := range commands {
					if _, err := os.Stat(filepath.Join(directory, fmt.Sprintf("ready-%d", i))); err != nil {
						return false
					}
				}
				return true
			})
			if err := os.WriteFile(start, []byte("start"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := make([]managedProcessResult, 2)
			for i, command := range commands {
				if err := command.Wait(); err != nil {
					t.Fatalf("process %d: %v\n%s", i, err, outputs[i].String())
				}
				data, err := os.ReadFile(results[i])
				if err != nil || json.Unmarshal(data, &got[i]) != nil {
					t.Fatalf("result %d: %q, %v", i, data, err)
				}
			}
			if !sameManagedResults(got, test.want) {
				t.Fatalf("results = %+v, want permutation of %+v", got, test.want)
			}
		})
	}
}

func TestManagedProcessCrashAroundEachIssuance(t *testing.T) {
	for _, kind := range []string{"worker", "input"} {
		for _, crash := range []string{"before_commit", "after_commit"} {
			t.Run(kind+"/"+crash, func(t *testing.T) {
				ctx := t.Context()
				root, workspace := t.TempDir(), t.TempDir()
				store, err := CreateManaged(ctx, root, workspace, testGate)
				if err != nil {
					t.Fatal(err)
				}
				prior := managedFixture(workspace, ManagedAssignment)
				if kind == "input" {
					prior = managedFixture(workspace, ManagedDirect)
				}
				if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
					t.Fatal(won, err)
				}
				next := prior
				if kind == "worker" {
					next.WorkerIssued = true
				} else {
					next.InputIssued = true
				}
				if err := store.Close(ctx); err != nil {
					t.Fatal(err)
				}

				managedCrashProcess(t, managedProcessSpec{Root: root, Workspace: workspace, Prior: &prior, Record: next, Crash: crash})
				store, err = OpenManaged(ctx, root, workspace, testGate)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close(context.Background())
				want := prior
				if crash == "after_commit" {
					want = next
				}
				if got, err := store.Load(ctx, prior.Key); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("cold row = %+v, want %+v, %v", got, want, err)
				}
				if kind == "input" {
					if got, err := store.Claimed(ctx, *prior.Claim); err != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("cold claim = %+v, want %+v, %v", got, want, err)
					}
				}
				won, err := store.CAS(ctx, &prior, next, managedAllow)
				if crash == "before_commit" {
					if err != nil || !won {
						t.Fatalf("surviving issuer = %t, %v", won, err)
					}
				} else if err != nil || won {
					t.Fatalf("committed issuance replay = %t, %v", won, err)
				}
				if won, err := store.CAS(ctx, &prior, next, managedAllow); err != nil || won {
					t.Fatalf("stale issuance replay = %t, %v", won, err)
				}
				if won, err := store.CAS(ctx, nil, next, managedAllow); err != nil || won {
					t.Fatalf("equal issuance replay = %t, %v", won, err)
				}
			})
		}
	}
}

func TestManagedPendingSurvivesProcessExitAndColdReopen(t *testing.T) {
	for _, kind := range []string{"worker", "input"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			root, workspace := t.TempDir(), t.TempDir()
			store, err := CreateManaged(ctx, root, workspace, testGate)
			if err != nil {
				t.Fatal(err)
			}
			record := managedFixture(workspace, ManagedAssignment)
			if kind == "input" {
				record = managedFixture(workspace, ManagedDirect)
			}
			if won, err := store.CAS(ctx, nil, record, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			issued := record
			pending := issued
			unknown := issued
			if kind == "worker" {
				issued.WorkerIssued = true
				pending = issued
				pending.WorkerProof = ManagedWorkerProof{State: ManagedProofPending, RequestID: issued.Intent.Operation,
					Detail: json.RawMessage(`{"scope":"original","state":"pending"}`)}
				unknown = pending
				unknown.WorkerProof = ManagedWorkerProof{State: ManagedProofUnknown, RequestID: issued.Intent.Operation,
					Detail: json.RawMessage(`{"scope":"original","state":"unknown"}`)}
			} else {
				issued.InputIssued = true
				pending = issued
				pending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: issued.Claim.RequestID,
					Detail: json.RawMessage(`{"scope":"original","state":"pending"}`)}
				unknown = pending
				unknown.InputProof = ManagedInputProof{State: ManagedProofUnknown, RequestID: issued.Claim.RequestID,
					Detail: json.RawMessage(`{"scope":"original","state":"unknown"}`)}
			}
			if won, err := store.CAS(ctx, &record, issued, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			if err := store.Close(ctx); err != nil {
				t.Fatal(err)
			}
			managedCrashProcess(t, managedProcessSpec{Root: root, Workspace: workspace, Prior: &issued, Record: pending, Crash: "after_commit"})
			store, err = OpenManaged(ctx, root, workspace, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(context.Background())
			if got, err := store.Load(ctx, record.Key); err != nil || !reflect.DeepEqual(got, pending) {
				t.Fatalf("cold pending = %+v, %v", got, err)
			}
			if record.Claim != nil {
				if got, err := store.Claimed(ctx, *record.Claim); err != nil || !reflect.DeepEqual(got, pending) {
					t.Fatalf("cold pending claim = %+v, %v", got, err)
				}
			}
			if won, err := store.CAS(ctx, &pending, unknown, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("cold miss erased Pending = %t, %v", won, err)
			}
		})
	}
}

func TestManagedStoreLeavesPreexistingPiDatabaseBytesAndIdentityUntouched(t *testing.T) {
	ctx := t.Context()
	root, workspace := t.TempDir(), t.TempDir()
	pi, err := Open(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	if err := pi.Close(ctx); err != nil {
		t.Fatal(err)
	}
	piPath := Path(root, workspace)
	before, err := os.ReadFile(piPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(piPath)
	if err != nil {
		t.Fatal(err)
	}
	managed, err := CreateManaged(ctx, root, workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	record := managedFixture(workspace, ManagedDirect)
	if won, err := managed.CAS(ctx, nil, record, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := managed.Close(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(piPath)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(piPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("Pi database changed: bytes=%t identity=%t", bytes.Equal(after, before), os.SameFile(beforeInfo, afterInfo))
	}
}

func managedCrashProcess(t *testing.T, spec managedProcessSpec) {
	t.Helper()
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(specPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestManagedStoreProcess$", "-test.count=1")
	command.Env = append(os.Environ(), "MANAGED_STORE_PROCESS_SPEC="+specPath)
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 73 {
		t.Fatalf("crash process = %v\n%s", err, output)
	}
}

func sameManagedResults(got, want []managedProcessResult) bool {
	used := make([]bool, len(want))
	for _, result := range got {
		found := false
		for i, expected := range want {
			if !used[i] && result == expected {
				used[i], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func managedWait(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("managed fixture did not become ready")
		}
		time.Sleep(time.Millisecond)
	}
}
