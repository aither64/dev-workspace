//go:build linux

package inputdelivery

import (
	"encoding/json"
	"testing"
)

func TestManagedPeerStartupNeverClaimsInput(t *testing.T) {
	ctx := t.Context()
	workspace := t.TempDir()
	store, err := CreateManaged(ctx, t.TempDir(), workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(ctx)
	reserved := managedFixture(workspace, ManagedPeerStartup)
	reserved.Intent.Wire = ""
	issued := reserved
	issued.WorkerIssued = true
	proved := issued
	proved.WorkerProof = ManagedWorkerProof{State: ManagedProofReady, RequestID: issued.Intent.Operation,
		OwnerSession: managedNativeSession, OwnerInstance: managedNativeInstance, Detail: json.RawMessage(`{"schema":1}`)}
	ready := proved
	ready.ReadyPublished = true
	skip := reserved
	skip.WorkerIssued = true
	skip.ReadyPublished = true
	if skip.Validate(workspace) == nil {
		t.Fatal("startup marked Ready before it has proof")
	}
	crossed := proved
	crossed.Claim = &ManagedClaim{SessionID: managedNativeSession, InstanceID: managedNativeInstance, RequestID: managedAssignmentNative}
	if crossed.Validate(workspace) == nil {
		t.Fatal("peer startup accepted an input claim")
	}
	var prior *ManagedAttempt
	for _, row := range []ManagedAttempt{reserved, issued, proved, ready} {
		ok, err := store.CAS(ctx, prior, row, managedAllow)
		if err != nil || !ok {
			t.Fatalf("save startup state %#v: %v", row, err)
		}
		prior = &row
	}
	seen := 0
	if err := store.ReadTeamLifecycle(ctx, ready.Key.Session, ManagedPeerStartup, func(row ManagedAttempt) bool {
		seen++
		return row.ReadyPublished && row.WorkerProof.OwnerInstance == managedNativeInstance && !row.InputIssued
	}); err != nil || seen != 1 {
		t.Fatalf("startup scan got %d: %v", seen, err)
	}
}
