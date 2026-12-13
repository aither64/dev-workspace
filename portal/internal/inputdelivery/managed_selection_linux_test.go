//go:build linux

package inputdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

const (
	managedSelectionUUID       = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	managedSelectionSession    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	managedSelectionInstance   = "cccccccccccccccccccccccccccccccc"
	managedSelectionRequest    = "dddddddddddddddddddddddddddddddd"
	managedSelectionLead       = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	managedSelectionSessionInc = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
)

type managedSelectionIssue struct {
	Schema int
	Key    ManagedKey
	Claim  ManagedClaim
	Choice string
}

type managedSelectionProof struct {
	Schema      int
	OperationID string
	RequestID   string
	State       string
}

func managedSelectionFixture(workspace string) ManagedSelectionRecord {
	key := ManagedKey{Kind: ManagedSelection,
		Session: agentbackend.SessionRef{Workspace: workspace, Slug: "2026-12-13-selection-fixture", Incarnation: managedSelectionSessionInc},
		Member:  "lead", Conversation: managedSelectionLead, ExternalID: managedSelectionUUID}
	claim := ManagedClaim{SessionID: managedSelectionSession, InstanceID: managedSelectionInstance, RequestID: managedSelectionRequest}
	issued, _ := json.Marshal(managedSelectionIssue{Schema: 1, Key: key, Claim: claim, Choice: "gateway-secondary"})
	return ManagedSelectionRecord{Key: key, Claim: claim, Issued: issued}
}

func managedSelectionTerminal(record ManagedSelectionRecord, state string) []byte {
	proof, _ := json.Marshal(managedSelectionProof{Schema: 1, OperationID: record.Key.ExternalID,
		RequestID: record.Claim.RequestID, State: state})
	return proof
}

func validateManagedSelectionFixture(record ManagedSelectionRecord) error {
	var issued managedSelectionIssue
	if json.Unmarshal(record.Issued, &issued) != nil {
		return ErrInvalid
	}
	exact, err := json.Marshal(issued)
	if err != nil || !bytes.Equal(exact, record.Issued) || issued.Schema != 1 || issued.Key != record.Key ||
		issued.Claim != record.Claim || issued.Choice == "" {
		return ErrInvalid
	}
	if record.Proof == nil {
		return nil
	}
	var proof managedSelectionProof
	if json.Unmarshal(record.Proof, &proof) != nil {
		return ErrInvalid
	}
	exact, err = json.Marshal(proof)
	if err != nil || !bytes.Equal(exact, record.Proof) || proof.Schema != 1 || proof.OperationID != record.Key.ExternalID ||
		proof.RequestID != record.Claim.RequestID || proof.State == "" {
		return ErrInvalid
	}
	return nil
}

func provisionManagedV2(t *testing.T) (string, ManagedProvisionScope, *ManagedStore) {
	t.Helper()
	root, scope := managedProvisionFixture(t)
	scope.StoreVersion = 2
	store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return root, scope, store
}

func TestManagedProvisionV2IsExplicitAndExact(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	if store.version != 2 {
		t.Fatalf("store version = %d", store.version)
	}
	recordBytes, err := os.ReadFile(ManagedProvisionPath(root, scope.Workspace))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(managedProvisionRecord{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, StoreVersion: 2})
	if !bytes.Equal(recordBytes, want) {
		t.Fatalf("v2 provision record = %q, want %q", recordBytes, want)
	}
	var userVersion, metadataVersion int
	var journalMode string
	if err := store.db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(t.Context(), "SELECT version FROM metadata WHERE id=1").Scan(&metadataVersion); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if userVersion != 2 || metadataVersion != 2 || journalMode != "wal" {
		t.Fatalf("version witnesses = user %d, metadata %d, journal %q", userVersion, metadataVersion, journalMode)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenManaged(t.Context(), root, scope.Workspace, testGate); !errors.Is(err, ErrInvalid) {
		t.Fatalf("raw v1 opener accepted v2 store: %v", err)
	}
	for _, version := range []int{0, 1} {
		legacy := scope
		legacy.StoreVersion = version
		if _, err := OpenProvisionedManaged(t.Context(), root, legacy, testGate); !errors.Is(err, ErrConflict) {
			t.Fatalf("v1 scope %d accepted v2 pair: %v", version, err)
		}
	}
	reopened, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	for _, version := range []int{-1, 3} {
		t.Run(fmt.Sprintf("unsupported-%d", version), func(t *testing.T) {
			badRoot, badScope := managedProvisionFixture(t)
			badScope.StoreVersion = version
			if _, err := ProvisionManaged(t.Context(), badRoot, badScope, testGate, managedFirstUseAllow); !errors.Is(err, ErrInvalid) {
				t.Fatalf("unsupported version = %v", err)
			}
			if _, err := os.Stat(ManagedPath(badRoot, badScope.Workspace)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unsupported version created database: %v", err)
			}
			if _, err := os.Stat(ManagedProvisionPath(badRoot, badScope.Workspace)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unsupported version created record: %v", err)
			}
		})
	}

	zero := ManagedProvisionScope{WorkspaceName: "managed-fixture", Workspace: "/workspace/example"}
	one := zero
	one.StoreVersion = 1
	zeroBytes, _ := json.Marshal(zero.record())
	oneBytes, _ := json.Marshal(one.record())
	wantV1 := []byte(`{"workspaceName":"managed-fixture","workspace":"/workspace/example","storeVersion":1}`)
	if !bytes.Equal(zeroBytes, wantV1) || !bytes.Equal(oneBytes, wantV1) {
		t.Fatalf("v1 bytes changed: zero %q, explicit %q", zeroBytes, oneBytes)
	}
	legacyRoot, legacyScope := managedProvisionFixture(t)
	legacyScope.StoreVersion = 1
	legacy, err := ProvisionManaged(t.Context(), legacyRoot, legacyScope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.version != 1 {
		t.Fatalf("explicit v1 opened version %d", legacy.version)
	}
	legacyRecord, err := os.ReadFile(ManagedProvisionPath(legacyRoot, legacyScope.Workspace))
	if err != nil {
		t.Fatal(err)
	}
	wantLegacy, _ := json.Marshal(legacyScope.record())
	if !bytes.Equal(legacyRecord, wantLegacy) {
		t.Fatalf("explicit v1 record = %q, want %q", legacyRecord, wantLegacy)
	}
	if err := legacy.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestManagedSelectionReserveFinishAndColdRecovery(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	if pending, err := store.SelectionPending(t.Context()); err != nil || pending {
		t.Fatalf("initial pending = %t, %v", pending, err)
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || !won {
		t.Fatalf("reserve = %t, %v", won, err)
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || won {
		t.Fatalf("reserve replay = %t, %v", won, err)
	}
	if pending, err := store.SelectionPending(t.Context()); err != nil || !pending {
		t.Fatalf("reserved pending = %t, %v", pending, err)
	}
	loaded, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture)
	if err != nil || !sameManagedSelection(loaded, record) {
		t.Fatalf("issued load = %+v, %v", loaded, err)
	}
	if _, err := store.Load(t.Context(), record.Key); !errors.Is(err, ErrInvalid) {
		t.Fatalf("selection bypassed typed loader: %v", err)
	}
	if _, err := store.Claimed(t.Context(), record.Claim); !errors.Is(err, ErrConflict) {
		t.Fatalf("selection claim projected as delivery: %v", err)
	}

	proof := managedSelectionTerminal(record, "completed")
	other, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	if won, err := other.FinishSelection(t.Context(), record, proof, validateManagedSelectionFixture); err != nil || !won {
		t.Fatalf("finish = %t, %v", won, err)
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || won {
		t.Fatalf("reserve replay after another handle finished = %t, %v", won, err)
	}
	divergent := record.clone()
	divergent.Issued, _ = json.Marshal(managedSelectionIssue{Schema: 1, Key: divergent.Key, Claim: divergent.Claim, Choice: "different"})
	if won, err := store.ReserveSelection(t.Context(), divergent, validateManagedSelectionFixture); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("divergent reserve after finish = %t, %v", won, err)
	}
	withProof := record.clone()
	withProof.Proof = proof
	if won, err := store.ReserveSelection(t.Context(), withProof, validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) || won {
		t.Fatalf("proof-bearing reserve replay = %t, %v", won, err)
	}
	if err := other.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if won, err := store.FinishSelection(t.Context(), record, proof, validateManagedSelectionFixture); err != nil || won {
		t.Fatalf("finish replay = %t, %v", won, err)
	}
	if won, err := store.FinishSelection(t.Context(), record, managedSelectionTerminal(record, "failed"), validateManagedSelectionFixture); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("contradictory finish = %t, %v", won, err)
	}
	if pending, err := store.SelectionPending(t.Context()); err != nil || pending {
		t.Fatalf("terminal pending = %t, %v", pending, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, err = OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	want := record.clone()
	want.Proof = proof
	loaded, err = store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture)
	if err != nil || !sameManagedSelection(loaded, want) {
		t.Fatalf("cold terminal = %+v, %v", loaded, err)
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || won {
		t.Fatalf("cold reserve replay after finish = %t, %v", won, err)
	}
	if _, err := store.Claimed(t.Context(), record.Claim); !errors.Is(err, ErrConflict) {
		t.Fatalf("terminal selection released native claim: %v", err)
	}
}

func TestManagedSelectionValidatesProjectedIdentityAndProof(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	for _, mutate := range []func(*ManagedSelectionRecord){
		func(r *ManagedSelectionRecord) { r.Key.Session.Slug = "2026-12-13-other" },
		func(r *ManagedSelectionRecord) { r.Key.Conversation = strings.Repeat("1", 64) },
		func(r *ManagedSelectionRecord) { r.Key.ExternalID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" },
		func(r *ManagedSelectionRecord) { r.Claim.RequestID = strings.Repeat("2", 32) },
	} {
		changed := record.clone()
		mutate(&changed)
		if won, err := store.ReserveSelection(t.Context(), changed, validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) || won {
			t.Fatalf("mismatched projection = %t, %v", won, err)
		}
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	for _, proof := range [][]byte{[]byte{}, []byte(`{"Schema":1}`), managedSelectionTerminal(record, "completed")} {
		candidate := proof
		if bytes.Equal(proof, managedSelectionTerminal(record, "completed")) {
			var decoded managedSelectionProof
			_ = json.Unmarshal(proof, &decoded)
			decoded.RequestID = strings.Repeat("3", 32)
			candidate, _ = json.Marshal(decoded)
		}
		if won, err := store.FinishSelection(t.Context(), record, candidate, validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) || won {
			t.Fatalf("invalid proof %q = %t, %v", candidate, won, err)
		}
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE managed_attempts SET proof=? WHERE kind='selection'", []byte{}); err == nil {
		t.Fatal("selection schema accepted an empty proof BLOB")
	}
	if pending, err := store.SelectionPending(t.Context()); err != nil || !pending {
		t.Fatalf("rejected empty proof released pending hold = %t, %v", pending, err)
	}
	if _, err := store.Claimed(t.Context(), record.Claim); !errors.Is(err, ErrConflict) {
		t.Fatalf("rejected empty proof released native claim: %v", err)
	}
	direct := managedFixture(scope.Workspace, ManagedDirect)
	if won, err := store.CAS(t.Context(), nil, direct, managedAllow); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("rejected empty proof allowed fresh delivery = %t, %v", won, err)
	}
	var mismatched managedSelectionProof
	_ = json.Unmarshal(managedSelectionTerminal(record, "completed"), &mismatched)
	mismatched.RequestID = strings.Repeat("4", 32)
	badProof, _ := json.Marshal(mismatched)
	if _, err := store.db.ExecContext(t.Context(), "UPDATE managed_attempts SET proof=? WHERE kind='selection'", badProof); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cold proof mismatch accepted: %v", err)
	}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE managed_attempts SET proof=NULL WHERE kind='selection'"); err != nil {
		t.Fatal(err)
	}

	if _, err := store.db.ExecContext(t.Context(), "UPDATE managed_attempts SET session_slug='2026-12-13-corrupt' WHERE kind='selection'"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cold projected mismatch accepted: %v", err)
	}
	if _, err := store.LoadSelection(t.Context(), strings.Repeat("a", 32), validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) {
		t.Fatalf("non-UUID lookup accepted: %v", err)
	}
}

func TestManagedSelectionSchemaBoundsLoadedProjection(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	for _, test := range []struct {
		name  string
		query string
		arg   int
	}{
		{"oversized issuance", "UPDATE managed_attempts SET body=zeroblob(?) WHERE kind='selection'", managedDetailLimit + 1},
		{"empty proof", "UPDATE managed_attempts SET proof=zeroblob(?) WHERE kind='selection'", 0},
		{"oversized combined", "UPDATE managed_attempts SET proof=zeroblob(?) WHERE kind='selection'", managedDetailLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := store.db.ExecContext(t.Context(), test.query, test.arg); err == nil {
				t.Fatal("selection schema accepted structurally invalid payload")
			}
		})
	}
	if _, err := store.db.ExecContext(t.Context(), "PRAGMA ignore_check_constraints=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(t.Context(),
		"UPDATE managed_attempts SET body=zeroblob(?),proof=NULL WHERE kind='selection'", managedDetailLimit+1); err != nil {
		t.Fatal(err)
	}
	var validations atomic.Int32
	if _, err := store.LoadSelection(t.Context(), record.Key.ExternalID, func(ManagedSelectionRecord) error {
		validations.Add(1)
		return nil
	}); !errors.Is(err, ErrInvalid) || validations.Load() != 0 {
		t.Fatalf("oversized stored projection = validations %d, %v", validations.Load(), err)
	}
}

func TestManagedSelectionPayloadBoundAndNullProof(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	record.Issued = bytes.Repeat([]byte("i"), managedDetailLimit-1)
	allow := func(ManagedSelectionRecord) error { return nil }
	if won, err := store.ReserveSelection(t.Context(), record, allow); err != nil || !won {
		t.Fatalf("maximum issued reserve = %t, %v", won, err)
	}
	if won, err := store.FinishSelection(t.Context(), record, []byte("p"), allow); err != nil || !won {
		t.Fatalf("maximum combined finish = %t, %v", won, err)
	}
	want := record.clone()
	want.Proof = []byte("p")
	if got, err := store.LoadSelection(t.Context(), record.Key.ExternalID, allow); err != nil || !sameManagedSelection(got, want) {
		t.Fatalf("maximum combined load = issued %d proof %d, %v", len(got.Issued), len(got.Proof), err)
	}

	for _, test := range []struct {
		name   string
		issued int
		proof  []byte
	}{
		{"empty issued", 0, nil},
		{"oversized issued", managedDetailLimit + 1, nil},
		{"empty terminal", 1, []byte{}},
		{"oversized combined", managedDetailLimit, []byte("p")},
	} {
		t.Run(test.name, func(t *testing.T) {
			otherRoot, otherScope, other := provisionManagedV2(t)
			_ = otherRoot
			candidate := managedSelectionFixture(otherScope.Workspace)
			candidate.Issued = bytes.Repeat([]byte("i"), test.issued)
			if test.proof == nil {
				if won, err := other.ReserveSelection(t.Context(), candidate, allow); !errors.Is(err, ErrInvalid) || won {
					t.Fatalf("reserve = %t, %v", won, err)
				}
				return
			}
			if won, err := other.ReserveSelection(t.Context(), candidate, allow); err != nil || !won {
				t.Fatal(won, err)
			}
			if won, err := other.FinishSelection(t.Context(), candidate, test.proof, allow); !errors.Is(err, ErrInvalid) || won {
				t.Fatalf("finish = %t, %v", won, err)
			}
		})
	}
}

func TestManagedSelectionHoldBlocksOnlyFreshDeliveryEffects(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	assignment := managedFixture(scope.Workspace, ManagedAssignment)
	if won, err := store.CAS(t.Context(), nil, assignment, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	selection := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(t.Context(), selection, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	for _, fresh := range []ManagedAttempt{managedFixture(scope.Workspace, ManagedDirect), managedFixture(scope.Workspace, ManagedReport)} {
		if won, err := store.CAS(t.Context(), nil, fresh, managedAllow); !errors.Is(err, ErrConflict) || won {
			t.Fatalf("fresh %s under hold = %t, %v", fresh.Key.Kind, won, err)
		}
	}
	issued := assignment
	issued.WorkerIssued = true
	if won, err := store.CAS(t.Context(), &assignment, issued, managedAllow); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("worker issue under hold = %t, %v", won, err)
	}
	ready := assignment
	ready.WorkerIssued = true
	ready.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: ready.Intent.Operation,
		OwnerSession: managedNativeSession, OwnerInstance: managedNativeInstance, Detail: json.RawMessage(`{"scope":"original"}`)}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE managed_attempts SET body=? WHERE kind='assignment'", mustEncodeManaged(t, ready)); err != nil {
		t.Fatal(err)
	}
	claim := ready
	claim.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedAssignmentNative}
	if won, err := store.CAS(t.Context(), &ready, claim, managedAllow); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("native claim under hold = %t, %v", won, err)
	}

	terminal := selection.clone()
	terminal.Proof = managedSelectionTerminal(selection, "completed")
	if won, err := store.FinishSelection(t.Context(), selection, terminal.Proof, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.CAS(t.Context(), &ready, claim, managedAllow); err != nil || !won {
		t.Fatalf("claim after terminal = %t, %v", won, err)
	}
	input := claim
	input.InputIssued = true
	if won, err := store.CAS(t.Context(), &claim, input, managedAllow); err != nil || !won {
		t.Fatalf("input issue after terminal = %t, %v", won, err)
	}
}

func mustEncodeManaged(t *testing.T, record ManagedAttempt) []byte {
	t.Helper()
	data, err := encodeManaged(record)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestManagedSelectionLostCommitAcknowledgements(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	lost := errors.New("lost commit acknowledgement")
	originalCommit := store.commit
	store.commit = func(ctx context.Context) error {
		if err := originalCommit(ctx); err != nil {
			return err
		}
		return lost
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); !errors.Is(err, lost) || won {
		t.Fatalf("lost reserve acknowledgement = %t, %v", won, err)
	}
	store.commit = originalCommit
	if got, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); err != nil || !sameManagedSelection(got, record) {
		t.Fatalf("reserved recovery = %+v, %v", got, err)
	}
	proof := managedSelectionTerminal(record, "completed")
	store.commit = func(ctx context.Context) error {
		if err := originalCommit(ctx); err != nil {
			return err
		}
		return lost
	}
	if won, err := store.FinishSelection(t.Context(), record, proof, validateManagedSelectionFixture); !errors.Is(err, lost) || won {
		t.Fatalf("lost finish acknowledgement = %t, %v", won, err)
	}
	store.commit = originalCommit
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	store, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	want := record.clone()
	want.Proof = proof
	if got, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); err != nil || !sameManagedSelection(got, want) {
		t.Fatalf("terminal cold recovery = %+v, %v", got, err)
	}
}

func TestManagedSelectionCancellationAfterEachCommitIsUncertain(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	originalGate := store.gate

	reserveCtx, cancelReserve := context.WithCancel(t.Context())
	store.gate = func(ctx context.Context, run func() error) error {
		err := run()
		cancelReserve()
		return err
	}
	if won, err := store.ReserveSelection(reserveCtx, record, validateManagedSelectionFixture); !errors.Is(err, context.Canceled) || won {
		t.Fatalf("canceled reserve acknowledgement = %t, %v", won, err)
	}
	store.gate = originalGate
	if got, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); err != nil || !sameManagedSelection(got, record) {
		t.Fatalf("reserve after cancellation = %+v, %v", got, err)
	}

	proof := managedSelectionTerminal(record, "completed")
	finishCtx, cancelFinish := context.WithCancel(t.Context())
	store.gate = func(ctx context.Context, run func() error) error {
		err := run()
		cancelFinish()
		return err
	}
	if won, err := store.FinishSelection(finishCtx, record, proof, validateManagedSelectionFixture); !errors.Is(err, context.Canceled) || won {
		t.Fatalf("canceled finish acknowledgement = %t, %v", won, err)
	}
	store.gate = originalGate
	want := record.clone()
	want.Proof = proof
	if got, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); err != nil || !sameManagedSelection(got, want) {
		t.Fatalf("finish after cancellation = %+v, %v", got, err)
	}

	readCtx, cancelRead := context.WithCancel(t.Context())
	store.gate = func(ctx context.Context, run func() error) error {
		err := run()
		cancelRead()
		return err
	}
	if got, err := store.LoadSelection(readCtx, record.Key.ExternalID, validateManagedSelectionFixture); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, ManagedSelectionRecord{}) {
		t.Fatalf("canceled read returned evidence = %+v, %v", got, err)
	}
	store.gate = originalGate
}

func TestManagedSelectionCollisionOrdersAndRetainedClaims(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	assignment := managedFixture(scope.Workspace, ManagedAssignment)
	if won, err := store.CAS(t.Context(), nil, assignment, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	ready := assignment
	ready.WorkerIssued = true
	ready.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: ready.Intent.Operation,
		OwnerSession: managedSelectionSession, OwnerInstance: managedSelectionInstance, Detail: json.RawMessage(`{"ready":true}`)}
	if _, err := store.db.ExecContext(t.Context(), "UPDATE managed_attempts SET body=? WHERE kind='assignment'", mustEncodeManaged(t, ready)); err != nil {
		t.Fatal(err)
	}
	claim := ready
	claim.Claim = &ManagedClaim{SessionID: managedSelectionSession, InstanceID: managedSelectionInstance, RequestID: managedSelectionRequest}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	left, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close(context.Background())
	right, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close(context.Background())
	selection := managedSelectionFixture(scope.Workspace)
	start := make(chan struct{})
	type result struct {
		won bool
		err error
	}
	results := make(chan result, 2)
	go func() {
		<-start
		won, err := left.CAS(t.Context(), &ready, claim, managedAllow)
		results <- result{won, err}
	}()
	go func() {
		<-start
		won, err := right.ReserveSelection(t.Context(), selection, validateManagedSelectionFixture)
		results <- result{won, err}
	}()
	close(start)
	first, second := <-results, <-results
	wins, conflicts := 0, 0
	for _, got := range []result{first, second} {
		if got.won && got.err == nil {
			wins++
		} else if !got.won && errors.Is(got.err, ErrConflict) {
			conflicts++
		} else {
			t.Fatalf("collision result = %+v", got)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("collision wins=%d conflicts=%d", wins, conflicts)
	}

	// A terminal or retired row never releases its exact native claim.
	if got, err := left.LoadSelection(t.Context(), selection.Key.ExternalID, validateManagedSelectionFixture); err == nil {
		if won, err := left.FinishSelection(t.Context(), got, managedSelectionTerminal(got, "completed"), validateManagedSelectionFixture); err != nil || !won {
			t.Fatal(won, err)
		}
		if won, err := left.CAS(t.Context(), &ready, claim, managedAllow); !errors.Is(err, ErrConflict) || won {
			t.Fatalf("terminal selection released native tuple = %t, %v", won, err)
		}
	} else if errors.Is(err, ErrNotFound) {
		loaded, loadErr := left.Load(t.Context(), assignment.Key)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		retired := loaded
		retired.Retired = true
		if won, err := left.CAS(t.Context(), &loaded, retired, managedAllow); err != nil || !won {
			t.Fatal(won, err)
		}
		if won, err := left.ReserveSelection(t.Context(), selection, validateManagedSelectionFixture); !errors.Is(err, ErrConflict) || won {
			t.Fatalf("retired delivery released native tuple = %t, %v", won, err)
		}
	} else {
		t.Fatal(err)
	}
}

func TestManagedSelectionCrossSlugUUIDAndRetiredClaimCollisions(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.FinishSelection(t.Context(), record, managedSelectionTerminal(record, "completed"), validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}

	crossSlug := record.clone()
	crossSlug.Key.Session.Slug = "2026-12-13-other-slug"
	crossSlug.Key.Session.Incarnation = strings.Repeat("1", 64)
	crossSlug.Claim.InstanceID = strings.Repeat("2", 32)
	crossSlug.Claim.RequestID = strings.Repeat("3", 32)
	crossSlug.Issued, _ = json.Marshal(managedSelectionIssue{Schema: 1, Key: crossSlug.Key, Claim: crossSlug.Claim, Choice: "gateway-secondary"})
	if won, err := store.ReserveSelection(t.Context(), crossSlug, validateManagedSelectionFixture); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("same UUID across slugs = %t, %v", won, err)
	}

	direct := managedFixture(scope.Workspace, ManagedDirect)
	if won, err := store.CAS(t.Context(), nil, direct, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	retired := direct
	retired.Retired = true
	if won, err := store.CAS(t.Context(), &direct, retired, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	collision := managedSelectionFixture(scope.Workspace)
	collision.Key.ExternalID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	collision.Claim = *retired.Claim
	collision.Issued, _ = json.Marshal(managedSelectionIssue{Schema: 1, Key: collision.Key, Claim: collision.Claim, Choice: "gateway-secondary"})
	if won, err := store.ReserveSelection(t.Context(), collision, validateManagedSelectionFixture); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("retired delivery native claim = %t, %v", won, err)
	}
}

func TestManagedSelectionHoldBlocksExistingInputIssue(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	direct := managedFixture(scope.Workspace, ManagedDirect)
	if won, err := store.CAS(t.Context(), nil, direct, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	selection := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(t.Context(), selection, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	issued := direct
	issued.InputIssued = true
	if won, err := store.CAS(t.Context(), &direct, issued, managedAllow); !errors.Is(err, ErrConflict) || won {
		t.Fatalf("input issue under unresolved selection = %t, %v", won, err)
	}
}

func TestManagedSelectionHoldPreservesIssuedRecovery(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	direct := managedFixture(scope.Workspace, ManagedDirect)
	if won, err := store.CAS(t.Context(), nil, direct, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	issued := direct
	issued.InputIssued = true
	if won, err := store.CAS(t.Context(), &direct, issued, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	selection := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(t.Context(), selection, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	pending := issued
	pending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: issued.Claim.RequestID,
		Detail: json.RawMessage(`{"scope":"original","state":"pending"}`)}
	if won, err := store.CAS(t.Context(), &issued, pending, managedAllow); err != nil || !won {
		t.Fatalf("pending recovery under selection hold = %t, %v", won, err)
	}
	accepted := pending
	accepted.InputProof = ManagedInputProof{State: ManagedProofAccepted, RequestID: issued.Claim.RequestID,
		Event: "input_received", Sequence: issued.Intent.Frontier.Sequence + 1,
		Detail: json.RawMessage(`{"scope":"original","state":"accepted"}`)}
	if won, err := store.CAS(t.Context(), &pending, accepted, managedAllow); err != nil || !won {
		t.Fatalf("terminal recovery under selection hold = %t, %v", won, err)
	}
}

func TestManagedSelectionIndexesAndBoundedPointWork(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	plan := func(query string, args ...any) string {
		t.Helper()
		rows, err := store.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		return strings.Join(details, "\n")
	}
	if got := plan("SELECT body,proof FROM managed_attempts WHERE kind=? AND external_id=?", ManagedSelection, managedSelectionUUID); !strings.Contains(got, "managed_selection_external") {
		t.Fatalf("UUID plan = %s", got)
	}
	if got := plan("SELECT 1 FROM managed_attempts WHERE kind=? AND proof IS NULL", ManagedSelection); !strings.Contains(got, "managed_selection_pending") {
		t.Fatalf("pending plan = %s", got)
	}
	if got := plan("SELECT kind FROM managed_attempts WHERE native_session=? AND native_instance=? AND native_id=?",
		managedSelectionSession, managedSelectionInstance, managedSelectionRequest); !strings.Contains(got, "managed_native_claim") {
		t.Fatalf("native plan = %s", got)
	}

	for i := 1; i <= 32; i++ {
		record := managedSelectionFixture(scope.Workspace)
		record.Key.ExternalID = fmt.Sprintf("%08x-aaaa-4aaa-8aaa-%012x", i, i)
		record.Claim.InstanceID = fmt.Sprintf("%032x", i)
		record.Claim.RequestID = fmt.Sprintf("%032x", i+100)
		issued, _ := json.Marshal(managedSelectionIssue{Schema: 1, Key: record.Key, Claim: record.Claim, Choice: "gateway-secondary"})
		record.Issued = issued
		if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || !won {
			t.Fatal(i, won, err)
		}
		if won, err := store.FinishSelection(t.Context(), record, managedSelectionTerminal(record, "completed"), validateManagedSelectionFixture); err != nil || !won {
			t.Fatal(i, won, err)
		}
	}
	var calls atomic.Int64
	validate := func(record ManagedSelectionRecord) error {
		calls.Add(1)
		return validateManagedSelectionFixture(record)
	}
	if _, err := store.LoadSelection(t.Context(), fmt.Sprintf("%08x-aaaa-4aaa-8aaa-%012x", 17, 17), validate); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("point load decoded %d records", calls.Load())
	}
	if pending, err := store.SelectionPending(t.Context()); err != nil || pending || calls.Load() != 1 {
		t.Fatalf("pending probe = %t, %v, validator calls %d", pending, err, calls.Load())
	}
}

func TestManagedSelectionCancellationAndInstanceDistinction(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	record := managedSelectionFixture(scope.Workspace)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if won, err := store.ReserveSelection(ctx, record, validateManagedSelectionFixture); !errors.Is(err, context.Canceled) || won {
		t.Fatalf("canceled reserve = %t, %v", won, err)
	}
	if _, err := store.LoadSelection(t.Context(), record.Key.ExternalID, validateManagedSelectionFixture); !errors.Is(err, ErrNotFound) {
		t.Fatalf("canceled reserve persisted: %v", err)
	}
	if won, err := store.ReserveSelection(t.Context(), record, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.FinishSelection(t.Context(), record, managedSelectionTerminal(record, "completed"), validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	direct := managedFixture(scope.Workspace, ManagedDirect)
	direct.Claim = &ManagedClaim{SessionID: record.Claim.SessionID, InstanceID: strings.Repeat("9", 32), RequestID: record.Claim.RequestID}
	if won, err := store.CAS(t.Context(), nil, direct, managedAllow); err != nil || !won {
		t.Fatalf("distinct instance tuple = %t, %v", won, err)
	}
}

func TestManagedSelectionSchemaRequiresExactV2IndexesAndVersion(t *testing.T) {
	for _, test := range []struct {
		name       string
		statements []string
	}{
		{"missing native index", []string{"DROP INDEX managed_native_claim"}},
		{"wrong native index", []string{"DROP INDEX managed_native_claim", "CREATE UNIQUE INDEX managed_native_claim ON managed_attempts(native_session,native_instance,native_id) WHERE native_instance IS NOT NULL"}},
		{"missing external index", []string{"DROP INDEX managed_selection_external"}},
		{"wrong external index", []string{"DROP INDEX managed_selection_external", "CREATE UNIQUE INDEX managed_selection_external ON managed_attempts(external_id) WHERE kind='direct'"}},
		{"missing pending index", []string{"DROP INDEX managed_selection_pending"}},
		{"wrong pending index", []string{"DROP INDEX managed_selection_pending", "CREATE UNIQUE INDEX managed_selection_pending ON managed_attempts(kind) WHERE kind='selection' AND proof IS NOT NULL"}},
		{"extra index", []string{"CREATE INDEX managed_selection_extra ON managed_attempts(kind)"}},
		{"selection trigger", []string{"CREATE TRIGGER managed_selection_remove AFTER INSERT ON managed_attempts WHEN NEW.kind='selection' BEGIN DELETE FROM managed_attempts WHERE rowid=NEW.rowid; END"}},
		{"metadata v1", []string{"UPDATE metadata SET version=1"}},
		{"user version v1", []string{"PRAGMA user_version=1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, scope, store := provisionManagedV2(t)
			if err := store.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			alterManagedSchema(t, root, scope, test.statements...)
			if opened, err := OpenProvisionedManaged(t.Context(), root, scope, testGate); !errors.Is(err, ErrInvalid) {
				if opened != nil {
					opened.Close(context.Background())
				}
				t.Fatalf("invalid v2 schema opened: %v", err)
			}
		})
	}
	t.Run("v1 database with v2 record", func(t *testing.T) {
		root, scope := managedProvisionFixture(t)
		store, err := CreateManaged(t.Context(), root, scope.Workspace, testGate)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		scope.StoreVersion = 2
		writeManagedProvisionRecord(t, root, scope)
		if opened, err := OpenProvisionedManaged(t.Context(), root, scope, testGate); !errors.Is(err, ErrInvalid) {
			if opened != nil {
				opened.Close(context.Background())
			}
			t.Fatalf("v1 database accepted with v2 record: %v", err)
		}
		var version int
		pool, connection := openManagedTestConnection(t, ManagedPath(root, scope.Workspace))
		defer pool.Close()
		defer connection.Close()
		if err := connection.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != 1 {
			t.Fatalf("mixed open changed v1 database: version %d, %v", version, err)
		}
	})
	t.Run("v2 delete journal", func(t *testing.T) {
		root, scope, store := provisionManagedV2(t)
		if err := store.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		setManagedJournalMode(t, root, scope, "DELETE")
		if opened, err := OpenProvisionedManaged(t.Context(), root, scope, testGate); !errors.Is(err, ErrInvalid) {
			if opened != nil {
				opened.Close(context.Background())
			}
			t.Fatalf("v2 DELETE journal opened: %v", err)
		}
	})
}

func TestManagedSelectionV1HasNoOptInOrIdleProbe(t *testing.T) {
	root, scope := managedProvisionFixture(t)
	store, err := ProvisionManaged(t.Context(), root, scope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := store.SelectionPending(t.Context()); !errors.Is(err, ErrInvalid) || pending {
		t.Fatalf("v1 pending probe = %t, %v", pending, err)
	}
	if won, err := store.ReserveSelection(t.Context(), managedSelectionFixture(scope.Workspace), validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) || won {
		t.Fatalf("v1 selection reserve = %t, %v", won, err)
	}
	direct := managedFixture(scope.Workspace, ManagedDirect)
	if won, err := store.CAS(t.Context(), nil, direct, managedAllow); err != nil || !won {
		t.Fatalf("v1 delivery changed = %t, %v", won, err)
	}
	if err := store.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	alterManagedSchema(t, root, scope, managedSelectionExternalSchema)
	store, err = OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatalf("v1 exact schema rejected an unrelated additional index: %v", err)
	}
	defer store.Close(context.Background())
	if got, err := store.Load(t.Context(), direct.Key); err != nil || !reflect.DeepEqual(got, direct) {
		t.Fatalf("v1 row after additional index = %+v, %v", got, err)
	}
}
