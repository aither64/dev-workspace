package inputdelivery

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func managedComposerFixture(workspace string, action ComposerAction) (ManagedAttempt, ManagedAttempt) {
	direct := managedFixture(workspace, ManagedDirect)
	direct.Key.Conversation = direct.Intent.Incarnation
	direct.Intent.Target = direct.Key.Conversation
	composer := direct
	composer.Key.Kind, composer.Intent.Mode, composer.Intent.ComposerAction = ManagedComposer, ManagedComposer, action
	composer.Intent.Detail = json.RawMessage(`{"schema":1,"target":"original"}`)
	composer.Claim = &ManagedClaim{SessionID: direct.Claim.SessionID, InstanceID: direct.Claim.InstanceID, RequestID: strings.Repeat("a", 32)}
	switch action {
	case ComposerWithdraw:
		composer.Intent.Wire = ""
		composer.Intent.TextSHA256 = ManagedTextSHA256("")
	case ComposerSteer:
		composer.Intent.TurnID = managedTurnID
	}
	return composer, direct
}

func TestManagedComposerV2ProofAndOriginalClaim(t *testing.T) {
	for _, action := range []ComposerAction{ComposerEnqueue, ComposerEdit, ComposerWithdraw, ComposerSteer} {
		t.Run(string(action), func(t *testing.T) {
			ctx := t.Context()
			root, scope := managedProvisionFixture(t)
			scope.StoreVersion = 2
			composer, direct := managedComposerFixture(scope.Workspace, action)
			store, err := ProvisionManaged(ctx, root, scope, testGate, managedFirstUseAllow)
			if err != nil {
				t.Fatal(err)
			}
			if won, err := store.CAS(ctx, nil, composer, managedAllow); err != nil || !won {
				t.Fatalf("reserve = %t, %v", won, err)
			}
			if won, err := store.CAS(ctx, nil, direct, managedAllow); won || !errors.Is(err, ErrConflict) {
				t.Fatalf("same browser ID entered Direct = %t, %v", won, err)
			}
			issued := composer
			issued.InputIssued = true
			if won, err := store.CAS(ctx, &composer, issued, managedAllow); err != nil || !won {
				t.Fatalf("issue = %t, %v", won, err)
			}
			pending := issued
			pending.InputProof = ManagedInputProof{State: ManagedProofPending, RequestID: composer.Claim.RequestID,
				TurnID: composer.Intent.TurnID, Detail: json.RawMessage(`{"schema":1}`)}
			if won, err := store.CAS(ctx, &issued, pending, managedAllow); err != nil || !won {
				t.Fatalf("pending = %t, %v", won, err)
			}
			terminal := pending
			terminal.InputProof.State, terminal.InputProof.Sequence, terminal.InputProof.Event = ManagedProofAccepted, 40, "input_received"
			if won, err := store.CAS(ctx, &pending, terminal, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("wrong event = %t, %v", won, err)
			}
			terminal.InputProof.Event = action.event()
			if won, err := store.CAS(ctx, &pending, terminal, managedAllow); err != nil || !won {
				t.Fatalf("terminal at nonadjacent sequence = %t, %v", won, err)
			}
			if err := store.Close(ctx); err != nil {
				t.Fatal(err)
			}
			store, err = OpenProvisionedManaged(ctx, root, scope, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close(ctx)
			if got, err := store.Claimed(ctx, *composer.Claim); err != nil || got.Key != composer.Key ||
				got.InputProof.Event != action.event() || got.InputProof.Sequence != 40 || got.Intent.ComposerAction != action {
				t.Fatalf("cold native lookup = %+v, %v", got, err)
			}
		})
	}
}

func TestManagedComposerCannotCrossDirectOrOpenV1(t *testing.T) {
	ctx := t.Context()
	root, scope := managedProvisionFixture(t)
	v1, err := CreateManaged(ctx, root, scope.Workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	composer, _ := managedComposerFixture(scope.Workspace, ComposerEnqueue)
	if won, err := v1.CAS(ctx, nil, composer, managedAllow); won || !errors.Is(err, ErrInvalid) {
		t.Fatalf("v1 Composer = %t, %v", won, err)
	}
	if err := v1.Close(ctx); err != nil {
		t.Fatal(err)
	}
	root, scope = managedProvisionFixture(t)
	scope.StoreVersion = 2
	v2, err := ProvisionManaged(ctx, root, scope, testGate, managedFirstUseAllow)
	if err != nil {
		t.Fatal(err)
	}
	defer v2.Close(ctx)
	composer, direct := managedComposerFixture(scope.Workspace, ComposerEnqueue)
	if won, err := v2.CAS(ctx, nil, direct, managedAllow); err != nil || !won {
		t.Fatalf("original Direct = %t, %v", won, err)
	}
	if won, err := v2.CAS(ctx, nil, composer, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatalf("same browser ID entered Composer = %t, %v", won, err)
	}
	other := composer
	other.Key.ExternalID, other.Intent.Operation = managedReportID, managedReportID
	other.Claim = direct.Claim
	if won, err := v2.CAS(ctx, nil, other, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatalf("native claim reused across modes = %t, %v", won, err)
	}
}
