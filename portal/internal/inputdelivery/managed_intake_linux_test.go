//go:build linux

package inputdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

func intakeFixture(workspace string, index int) (ManagedIntakeKey, ManagedIntakeDestination, ManagedIntakeRequest) {
	base := managedFixture(workspace, ManagedDirect)
	key := ManagedIntakeKey{Session: base.Key.Session, Member: "lead", Conversation: base.Intent.Incarnation,
		ID: fmt.Sprintf("a0000000-0000-4000-8000-%012x", index)}
	destination := ManagedIntakeDestination{
		Handle: agentbackend.ExecutionHandle{Conversation: agentbackend.ConversationRef{
			Session: key.Session, Backend: "snajpagent", Member: key.Member,
			Incarnation: key.Conversation, NativeID: base.Claim.SessionID,
		}, Generation: strings.Repeat("a", 64)},
		ReceiptID: strings.Repeat("b", 64), ReceiptSHA256: strings.Repeat("c", 64),
		BindingRevision: 3, DeletionEpoch: strings.Repeat("d", 64), OwnerInstance: base.Claim.InstanceID,
		SettingsSHA256: strings.Repeat("e", 64), PolicySHA256: strings.Repeat("f", 64),
	}
	request := ManagedIntakeRequest{Mode: ManagedIntakeSend, Message: "Repeated fixture message", SelectionSHA256: strings.Repeat("1", 64)}
	return key, destination, request
}

func intakeAllow(ctx context.Context) error { return ctx.Err() }

func newManagedIntakeFixture(t *testing.T) (string, ManagedProvisionScope, *ManagedStore) {
	t.Helper()
	root, scope, store := provisionManagedV2(t)
	if err := store.InitializeIntake(t.Context()); err != nil {
		t.Fatal(err)
	}
	return root, scope, store
}

func admitIntakeFixture(t *testing.T, store *ManagedStore, index int) ManagedIntake {
	t.Helper()
	key, destination, request := intakeFixture(store.workspace, index)
	row, err := store.AdmitIntake(t.Context(), key, destination, request, intakeAllow)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func intakeAttemptFixture(row ManagedIntake, nativeID string) ManagedAttempt {
	attempt := managedFixture(row.Key.Session.Workspace, ManagedDirect)
	attempt.Key = row.Key.managed(row.Request.kind(), ManagedIntakeAttemptID(row))
	attempt.Intent.Mode = attempt.Key.Kind
	attempt.Intent.Operation = attempt.Key.ExternalID
	attempt.Intent.Target = row.Key.Conversation
	attempt.Intent.Incarnation = row.Key.Conversation
	attempt.Intent.Caller = row.Key.Member
	attempt.Intent.BindingRevision = row.Destination.BindingRevision
	attempt.Intent.TurnID = row.Request.TurnID
	attempt.Intent.Wire = row.Request.Message
	attempt.Intent.TextSHA256 = ManagedTextSHA256(attempt.Intent.Wire)
	attempt.Intent.Detail, _ = json.Marshal(map[string]string{
		"receipt_id": row.Destination.ReceiptID, "receipt_sha256": row.Destination.ReceiptSHA256,
	})
	switch row.Request.Mode {
	case ManagedIntakeSteer:
		attempt.Intent.ComposerAction = ComposerSteer
	case ManagedIntakeQueue:
		attempt.Intent.ComposerAction = ComposerEnqueue
	}
	attempt.Claim = &ManagedClaim{SessionID: row.Destination.Handle.Conversation.NativeID,
		InstanceID: row.Destination.OwnerInstance, RequestID: nativeID}
	attempt.InputIssued = true
	return attempt
}

func TestManagedIntakeExplicitSchemaDedupAndFIFO(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	key, destination, request := intakeFixture(scope.Workspace, 1)
	if _, err := store.AdmitIntake(ctx, key, destination, request, intakeAllow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("admit without schema: %v", err)
	}
	if err := store.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	first := admitIntakeFixture(t, store, 1)
	second := admitIntakeFixture(t, store, 2)
	if first.Sequence >= second.Sequence || !first.Head || second.Head {
		t.Fatal("allocated inconsistent FIFO order", first.Sequence, second.Sequence)
	}

	other, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	repeated, err := other.AdmitIntake(ctx, key, destination, request, intakeAllow)
	if err != nil || !reflect.DeepEqual(repeated, first) {
		t.Fatal("dedup changed receipt", err)
	}

	for name, modify := range map[string]func(*ManagedIntakeDestination, *ManagedIntakeRequest){
		"text": func(_ *ManagedIntakeDestination, r *ManagedIntakeRequest) { r.Message += " changed" },
		"selection": func(_ *ManagedIntakeDestination, r *ManagedIntakeRequest) {
			r.SelectionSHA256 = strings.Repeat("8", 64)
		},
		"owner": func(d *ManagedIntakeDestination, _ *ManagedIntakeRequest) { d.OwnerInstance = managedReportNative },
		"mode and turn": func(_ *ManagedIntakeDestination, r *ManagedIntakeRequest) {
			r.Mode, r.TurnID = ManagedIntakeSteer, managedTurnID
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, r := destination, request
			modify(&d, &r)
			if _, err := other.AdmitIntake(ctx, key, d, r, intakeAllow); !errors.Is(err, ErrConflict) {
				t.Fatal("changed request passed dedup", err)
			}
		})
	}
	withdrawn := errors.New("fixture operator revoked")
	withdrawal := func(context.Context) error { return withdrawn }
	if _, err := other.AdmitIntake(ctx, key, destination, request, withdrawal); !errors.Is(err, withdrawn) {
		t.Fatal("dedup skipped admission", err)
	}
	if due, err := other.DueIntake(ctx, 10, ManagedIntakeCursor{}, 3); err != nil || len(due) != 1 || due[0].Key != first.Key {
		t.Fatal("due did not select only oldest head", len(due), err)
	}
	if won, err := other.IssueIntake(ctx, second, intakeAttemptFixture(second, managedReportNative), managedAllow); err != nil || won {
		t.Fatal("younger row issued", won, err)
	}
	if _, err := other.Load(ctx, intakeAttemptFixture(second, managedReportNative).Key); !errors.Is(err, ErrNotFound) {
		t.Fatal("younger row leaked a managed claim", err)
	}
	list, err := other.ListIntake(ctx, key, 0)
	if err != nil || len(list) != 2 || list[0].Key != first.Key || list[1].Key != second.Key {
		t.Fatal("list did not preserve sequence", err)
	}

	// A member has an independent head even if its public UUID matches.
	member, memberDestination := key, destination
	member.Member, member.Conversation = "implementer0", strings.Repeat("9", 64)
	memberDestination.Handle.Conversation.Member, memberDestination.Handle.Conversation.Incarnation = member.Member, member.Conversation
	memberRow, err := other.AdmitIntake(ctx, member, memberDestination, request, intakeAllow)
	if err != nil || !memberRow.Head {
		t.Fatal("independent recipient was serialized with lead", err)
	}
	if due, err := other.DueIntake(ctx, 10, first.Cursor(), 1); err != nil || len(due) != 1 || due[0].Key != member {
		t.Fatal("due cursor did not reach independent recipient", len(due), err)
	}
}

func TestManagedRecipientIntakeWork(t *testing.T) {
	root, scope, owner := provisionManagedV2(t)
	ctx := t.Context()
	reader, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(context.Background())
	key, destination, request := intakeFixture(scope.Workspace, 1)
	check := func(store *ManagedStore, key ManagedIntakeKey, want bool) {
		t.Helper()
		if got, err := store.HasRecipientIntakeWork(ctx, key); err != nil || got != want {
			t.Fatalf("recipient outstanding = %t, %v; want %t", got, err, want)
		}
	}
	check(reader, key, false)
	legacy, err := CreateManaged(ctx, t.TempDir(), scope.Workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close(context.Background())
	check(legacy, key, false)
	if err := owner.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := owner.AdmitIntake(ctx, key, destination, request, intakeAllow)
	if err != nil || row.State != ManagedIntakeQueued || !row.Head || row.Attempt != 0 || row.Native != nil {
		t.Fatalf("queued unissued head: %v", err)
	}
	check(reader, key, true)
	other := key
	other.Member = "implementer0"
	check(reader, other, false)
	other = key
	other.Conversation = strings.Repeat("d", 64)
	check(reader, other, false)
	if stored, err := owner.LoadIntake(ctx, key); err != nil || !reflect.DeepEqual(stored, row) {
		t.Fatal("passive recipient check changed the queued row", err)
	}
	if dropped, err := owner.DropIntake(ctx, key, destination, intakeAllow); err != nil || dropped.State != ManagedIntakeDropped {
		t.Fatal("could not seed terminal control", err)
	}
	check(reader, key, false)
}

func TestManagedIntakeLegacyAndPrePostDrop(t *testing.T) {
	root, scope, owner := provisionManagedV2(t)
	ctx := t.Context()
	legacy, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close(context.Background())
	key, d, r := intakeFixture(scope.Workspace, 1)
	older := intakeAttemptFixture(ManagedIntake{Key: key, Destination: d, Request: &r}, managedReportNative)
	older.Key.ExternalID = key.ID
	older.Intent.Operation = key.ID
	older.InputIssued = false
	if won, err := legacy.CAS(ctx, nil, older, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := owner.InitializeIntake(ctx); err != nil {
		t.Fatal(err)
	}
	steer := r
	steer.Mode, steer.TurnID = ManagedIntakeSteer, managedTurnID
	if _, err := owner.AdmitIntake(ctx, key, d, steer, intakeAllow); !errors.Is(err, ErrConflict) {
		t.Fatal("intake reused legacy Direct UUID", err)
	}
	if _, err := owner.DropIntake(ctx, key, d, intakeAllow); !errors.Is(err, ErrConflict) {
		t.Fatal("tombstone hid legacy reservation", err)
	}
	head := admitIntakeFixture(t, owner, 2)
	issuedOlder := older
	issuedOlder.InputIssued = true
	if won, err := legacy.CAS(ctx, &older, issuedOlder, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatal("open legacy handle bypassed the head", won, err)
	}
	renewedOlder := issuedOlder
	renewedOlder.Intent.ControllerGeneration++
	if won, err := legacy.IssueReservedDirect(ctx, older, renewedOlder, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatal("legacy renewal bypassed the head", won, err)
	}
	editKey, editDestination, editRequest := intakeFixture(scope.Workspace, 10)
	editRequest.Mode = ManagedIntakeQueue
	edit := intakeAttemptFixture(ManagedIntake{Key: editKey, Destination: editDestination, Request: &editRequest}, managedReportNative)
	edit.Key.ExternalID, edit.Intent.Operation, edit.InputIssued = editKey.ID, editKey.ID, false
	edit.Intent.ComposerAction = ComposerEdit
	edit.Claim.RequestID = managedAssignmentNative
	if won, err := legacy.CAS(ctx, nil, edit, managedAllow); err != nil || !won {
		t.Fatal("native queue edit was blocked by waiting input", won, err)
	}
	edit.Key.ExternalID, edit.Intent.Operation, edit.Claim.RequestID = head.Key.ID, head.Key.ID, managedDirectNative
	if won, err := legacy.CAS(ctx, nil, edit, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatal("native queue edit reused the intake UUID", won, err)
	}

	key, d, r = intakeFixture(scope.Workspace, 3)
	tombstone, err := owner.DropIntake(ctx, key, d, intakeAllow)
	if err != nil || tombstone.Request != nil || tombstone.State != ManagedIntakeDropped || tombstone.Head {
		t.Fatal("pre-POST Drop did not make a tombstone", err)
	}
	repeated, err := legacy.AdmitIntake(ctx, key, d, r, intakeAllow)
	if err != nil || !reflect.DeepEqual(repeated, tombstone) {
		t.Fatal("delayed POST resurrected tombstone", err)
	}
	drift := d
	drift.OwnerInstance = managedReportNative
	if _, err := legacy.AdmitIntake(ctx, key, drift, r, intakeAllow); !errors.Is(err, ErrConflict) {
		t.Fatal("changed owner adopted tombstone", err)
	}
	if _, err := owner.DropIntake(ctx, head.Key, head.Destination, intakeAllow); err != nil {
		t.Fatal(err)
	}
	if pending, err := owner.HasIntakeWork(ctx, head.Key.Session); pending || err != nil {
		t.Fatal("terminal tombstones fenced lifecycle", pending, err)
	}
	composer := intakeAttemptFixture(ManagedIntake{Key: key, Destination: d, Request: &steer}, managedDirectNative)
	composer.Key.ExternalID, composer.Intent.Operation, composer.InputIssued = key.ID, key.ID, false
	if won, err := legacy.CAS(ctx, nil, composer, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatal("legacy Composer reused a tombstoned public UUID", won, err)
	}
	key, d, r = intakeFixture(scope.Workspace, 4)
	composer.Key.ExternalID, composer.Intent.Operation = key.ID, key.ID
	if won, err := legacy.CAS(ctx, nil, composer, managedAllow); !won || err != nil {
		t.Fatal("unrelated legacy admission was blocked", won, err)
	}
	if _, err := owner.AdmitIntake(ctx, key, d, r, intakeAllow); !errors.Is(err, ErrConflict) {
		t.Fatal("intake reused legacy Composer UUID", err)
	}
}

func TestManagedIntakeConcurrentDedupAndDropIssue(t *testing.T) {
	root, scope, firstStore := newManagedIntakeFixture(t)
	secondStore, err := OpenProvisionedManaged(t.Context(), root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer secondStore.Close(context.Background())
	ctx := t.Context()
	key, d, r := intakeFixture(scope.Workspace, 1)
	start := make(chan struct{})
	type admitted struct {
		row ManagedIntake
		err error
	}
	got := make(chan admitted, 2)
	for _, store := range []*ManagedStore{firstStore, secondStore} {
		go func() {
			<-start
			row, err := store.AdmitIntake(ctx, key, d, r, intakeAllow)
			got <- admitted{row, err}
		}()
	}
	close(start)
	a, b := <-got, <-got
	if a.err != nil || b.err != nil || !reflect.DeepEqual(a.row, b.row) {
		t.Fatal("two handles failed to deduplicate", a.err, b.err)
	}
	successor := admitIntakeFixture(t, firstStore, 2)
	native := intakeAttemptFixture(a.row, managedDirectNative)
	type issued struct {
		won bool
		err error
	}
	results := make(chan issued, 1)
	drops := make(chan admitted, 1)
	start = make(chan struct{})
	go func() {
		<-start
		won, err := firstStore.IssueIntake(ctx, a.row, native, managedAllow)
		results <- issued{won, err}
	}()
	go func() {
		<-start
		row, err := secondStore.DropIntake(ctx, key, d, intakeAllow)
		drops <- admitted{row, err}
	}()
	close(start)
	issue, drop := <-results, <-drops
	if issue.err != nil || drop.err != nil {
		t.Fatal("race returned database error", issue.err, drop.err)
	}
	if issue.won {
		if drop.row.State != ManagedIntakeDispatching || drop.row.Native == nil {
			t.Fatal("Drop erased issued custody", drop.row.State)
		}
		linked, err := secondStore.LoadIntakeAttempt(ctx, drop.row)
		if err != nil || !reflect.DeepEqual(linked, native) {
			t.Fatal("issue link and native claim were not atomic", err)
		}
	} else {
		if drop.row.State != ManagedIntakeDropped {
			t.Fatal("neither claimant won", drop.row.State)
		}
		if _, err := secondStore.Claimed(ctx, *native.Claim); !errors.Is(err, ErrNotFound) {
			t.Fatal("Drop left an orphan native claim", err)
		}
	}
	younger, err := secondStore.LoadIntake(ctx, successor.Key)
	if err != nil || younger.Head == issue.won {
		t.Fatal("successor head ignored issue/drop result", younger.Head, err)
	}
}

func TestManagedIntakeSelectorRefusalResolvesConcurrentAdmission(t *testing.T) {
	for _, winner := range []ManagedIntakeState{ManagedIntakeQueued, ManagedIntakeNotSent} {
		t.Run(string(winner), func(t *testing.T) {
			root, scope, first := newManagedIntakeFixture(t)
			ctx := t.Context()
			second, err := OpenProvisionedManaged(ctx, root, scope, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close(context.Background())
			key, original, request := intakeFixture(scope.Workspace, 1)
			changed := original
			changed.SettingsSHA256 = strings.Repeat("2", 64)
			admit := func(store *ManagedStore, admit func(context.Context) error) (ManagedIntake, error) {
				return store.AdmitIntake(ctx, key, original, request, admit)
			}
			refuse := func(store *ManagedStore, admit func(context.Context) error) (ManagedIntake, error) {
				return store.ResolvePlainIntake(ctx, key, changed, request, true, admit)
			}
			winning, following := admit, refuse
			if winner == ManagedIntakeNotSent {
				winning, following = refuse, admit
			}
			type result struct {
				row ManagedIntake
				err error
			}
			entered, release := make(chan struct{}), make(chan struct{})
			firstResult, secondResult := make(chan result, 1), make(chan result, 1)
			go func() {
				row, err := winning(first, func(ctx context.Context) error {
					close(entered)
					<-release
					return ctx.Err()
				})
				firstResult <- result{row, err}
			}()
			select {
			case <-entered:
			case early := <-firstResult:
				t.Fatalf("first writer failed before transaction: %v", early.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			competing := make(chan struct{})
			go func() {
				close(competing)
				row, err := following(second, intakeAllow)
				secondResult <- result{row, err}
			}()
			<-competing
			close(release)
			a, b := <-firstResult, <-secondResult
			if a.err != nil || b.err != nil || a.row.State != winner || !reflect.DeepEqual(a.row, b.row) {
				t.Fatalf("competing POSTs did not preserve the first transaction: %+v %+v", a, b)
			}
			rows, err := second.ListIntake(ctx, key, 100)
			if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], a.row) {
				t.Fatalf("competing POSTs changed persisted custody: %v %v", rows, err)
			}
		})
	}
}

func TestManagedIntakeUncertainCommitAndRecovery(t *testing.T) {
	for _, published := range []bool{false, true} {
		t.Run(fmt.Sprint(published), func(t *testing.T) {
			root, scope, store := newManagedIntakeFixture(t)
			ctx := t.Context()
			head := admitIntakeFixture(t, store, 1)
			later := admitIntakeFixture(t, store, 2)
			native := intakeAttemptFixture(head, managedDirectNative)
			lost := errors.New("fixture lost commit acknowledgement")
			commit := store.commit
			store.commit = func(ctx context.Context) error {
				if published {
					if err := commit(ctx); err != nil {
						return err
					}
				}
				return lost
			}
			if won, err := store.IssueIntake(ctx, head, native, managedAllow); won || !errors.Is(err, lost) {
				t.Fatal("uncertain commit gave frame permission", won, err)
			}
			if err := store.Close(ctx); err != nil {
				t.Fatal(err)
			}
			cold, err := OpenProvisionedManaged(ctx, root, scope, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer cold.Close(context.Background())
			current, err := cold.LoadIntake(ctx, head.Key)
			if err != nil {
				t.Fatal(err)
			}
			linked, claimErr := cold.Claimed(ctx, *native.Claim)
			if !published {
				if !reflect.DeepEqual(current, head) || !errors.Is(claimErr, ErrNotFound) {
					t.Fatal("rolled back transaction left custody", current.State, claimErr)
				}
				return
			}
			if current.State != ManagedIntakeDispatching || claimErr != nil || !reflect.DeepEqual(linked, native) {
				t.Fatal("committed records did not recover together", current.State, claimErr)
			}
			if won, err := cold.IssueIntake(ctx, head, native, managedAllow); won || err != nil {
				t.Fatal("restart allowed reissuing stale head", won, err)
			}
			if won, err := cold.ReconcileIntake(ctx, current, 400); err != nil || !won {
				t.Fatal(won, err)
			}
			if due, err := cold.DueIntake(ctx, 399, ManagedIntakeCursor{}, 5); len(due) != 0 || err != nil {
				t.Fatal("uncertain head lost hold", len(due), err)
			}
			current, err = cold.LoadIntake(ctx, head.Key)
			if err != nil {
				t.Fatal(err)
			}
			terminal := native
			terminal.InputProof = ManagedInputProof{State: ManagedProofAccepted, RequestID: native.Claim.RequestID,
				Event: "input_received", Sequence: native.Intent.Frontier.Sequence + 1, Detail: json.RawMessage(`{}`)}
			if won, err := cold.CAS(ctx, &native, terminal, managedAllow); err != nil || !won {
				t.Fatal("passive proof could not settle", won, err)
			}
			if won, err := cold.ReconcileIntake(ctx, current, 500); err != nil || !won {
				t.Fatal("recovery could not advance head", won, err)
			}
			if due, err := cold.DueIntake(ctx, 400, ManagedIntakeCursor{}, 5); err != nil || len(due) != 1 || due[0].Key != later.Key {
				t.Fatal("terminal proof did not advance exactly once", len(due), err)
			}
			list, err := cold.ListIntake(ctx, head.Key, 1)
			if err != nil || len(list) != 2 || list[0].State != ManagedIntakeSent || list[1].Key != later.Key {
				t.Fatal("ordered public status lost the terminal receipt", err)
			}
		})
	}
}

func TestManagedIntakeRetriesOnlyQualifiedRefusedAttempt(t *testing.T) {
	_, _, store := newManagedIntakeFixture(t)
	ctx := t.Context()
	head := admitIntakeFixture(t, store, 1)
	later := admitIntakeFixture(t, store, 2)
	native := intakeAttemptFixture(head, managedDirectNative)
	if won, err := store.IssueIntake(ctx, head, native, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	current, err := store.LoadIntake(ctx, head.Key)
	if err != nil {
		t.Fatal(err)
	}
	updated := native
	updated.Intent.ControllerGeneration++
	updated.Intent.Selection = strings.Repeat("3", 64)
	if won, err := store.ReissueIntakeDirect(ctx, current, native, updated, managedAllow); err != nil || !won {
		t.Fatal("proved same-ID H reissue did not preserve the link", won, err)
	}
	if won, err := store.ReissueIntakeDirect(ctx, head, native, updated, managedAllow); won || !errors.Is(err, ErrInvalid) {
		t.Fatal("original queued snapshot could reissue", won, err)
	}
	if won, err := store.RetryIntake(ctx, current, 100, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatal("empty proof allowed a new attempt", won, err)
	}
	refused := updated
	refused.InputProof = ManagedInputProof{State: ManagedProofRefused, RequestID: updated.Claim.RequestID, Detail: json.RawMessage(`{}`)}
	if won, err := store.CAS(ctx, &updated, refused, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	unqualified := errors.New("fixture refusal unqualified")
	if won, err := store.RetryIntake(ctx, current, 100, func(context.Context, ManagedAttempt) error { return unqualified }); won || !errors.Is(err, unqualified) {
		t.Fatal("retry skipped qualification", won, err)
	}
	if won, err := store.RetryIntake(ctx, current, 100, func(_ context.Context, saved ManagedAttempt) error {
		if !reflect.DeepEqual(saved, refused) {
			return ErrConflict
		}
		return nil
	}); err != nil || !won {
		t.Fatal("qualified refusal could not resume", won, err)
	}
	current, err = store.LoadIntake(ctx, head.Key)
	if err != nil || current.State != ManagedIntakeQueued || current.Attempt != 1 || current.Sequence != head.Sequence {
		t.Fatal("retry replaced the public FIFO record", current.State, err)
	}
	if due, err := store.DueIntake(ctx, 99, ManagedIntakeCursor{}, 3); err != nil || len(due) != 0 {
		t.Fatal("transient hold let successor overtake", err)
	}
	if due, err := store.DueIntake(ctx, 100, ManagedIntakeCursor{}, 3); err != nil || len(due) != 1 || due[0].Key != head.Key {
		t.Fatal("retry did not preserve the head", err)
	}
	reuse := intakeAttemptFixture(current, refused.Claim.RequestID)
	if won, err := store.IssueIntake(ctx, current, reuse, managedAllow); won || !errors.Is(err, ErrConflict) {
		t.Fatal("retry reused the previous native claim", won, err)
	}
	newAttempt := intakeAttemptFixture(current, managedReportNative)
	if newAttempt.Key == refused.Key || !managedUUID.MatchString(newAttempt.Key.ExternalID) ||
		newAttempt.Key.ExternalID == current.Key.ID {
		t.Fatal("retry reused the private logical key")
	}
	if won, err := store.IssueIntake(ctx, current, newAttempt, managedAllow); err != nil || !won {
		t.Fatal("fresh private attempt denied", won, err)
	}
	if saved, err := store.Claimed(ctx, *refused.Claim); err != nil || !reflect.DeepEqual(saved, refused) {
		t.Fatal("old refused proof or claim was discarded", err)
	}
	if row, err := store.LoadIntake(ctx, later.Key); err != nil || row.Head {
		t.Fatal("younger request skipped issued retry", err)
	}
}

func TestManagedIntakeDropRejectsStaleIssueAndFreezeFiles(t *testing.T) {
	_, _, store := newManagedIntakeFixture(t)
	ctx := t.Context()
	key, destination, request := intakeFixture(store.workspace, 1)
	request.Message = ""
	request.AttachmentIDs = []string{managedAssignmentOperation, managedReportID}
	request.UploadClaimSHA256, request.WireSHA256 = strings.Repeat("a", 64), strings.Repeat("b", 64)
	original, err := store.AdmitIntake(ctx, key, destination, request, intakeAllow)
	if err != nil {
		t.Fatal(err)
	}
	request.AttachmentIDs[0], request.AttachmentIDs[1] = request.AttachmentIDs[1], request.AttachmentIDs[0]
	if _, err := store.AdmitIntake(ctx, key, destination, request, intakeAllow); !errors.Is(err, ErrConflict) {
		t.Fatal("changed file order reused immutable job", err)
	}
	if original.Request.AttachmentIDs[0] != managedAssignmentOperation {
		t.Fatal("admission aliased caller slice")
	}
	head := admitIntakeFixture(t, store, 2)
	firstDrop, err := store.DropIntake(ctx, original.Key, original.Destination, intakeAllow)
	if err != nil || firstDrop.State != ManagedIntakeDropped || firstDrop.Request == nil {
		t.Fatal("Drop lost admitted file custody", err)
	}
	next, err := store.LoadIntake(ctx, head.Key)
	if err != nil || !next.Head {
		t.Fatal("Drop did not expose next FIFO head", err)
	}
	issued := intakeAttemptFixture(next, managedDirectNative)
	if _, err := store.DropIntake(ctx, next.Key, next.Destination, intakeAllow); err != nil {
		t.Fatal(err)
	}
	if won, err := store.IssueIntake(ctx, next, issued, managedAllow); err != nil || won {
		t.Fatal("stale worker issued after Drop", won, err)
	}
	if _, err := store.Load(ctx, issued.Key); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale issue left a native reservation", err)
	}
}

func TestManagedIntakeRejectsSchemaDrift(t *testing.T) {
	root, scope, store := newManagedIntakeFixture(t)
	ctx := t.Context()
	if _, err := store.db.ExecContext(ctx, "DROP INDEX managed_intake_v1_due"); err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeIntake(ctx); !errors.Is(err, ErrInvalid) {
		t.Fatal("explicit initialization adopted partial schema", err)
	}
	other, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	key, destination, request := intakeFixture(scope.Workspace, 1)
	if _, err := other.AdmitIntake(ctx, key, destination, request, intakeAllow); !errors.Is(err, ErrInvalid) {
		t.Fatal("reopened store admitted on partial schema", err)
	}
	old, err := CreateManaged(ctx, t.TempDir(), scope.Workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close(context.Background())
	if err := old.InitializeIntake(ctx); !errors.Is(err, ErrInvalid) {
		t.Fatal("v1 acquired the v2 intake", err)
	}
}

func TestManagedIntakeUnwrittenDirectRequeueAtomic(t *testing.T) {
	for _, outcome := range []string{"acknowledged", "lost reply", "rolled back", "stale body", "stale head", "dropped"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			root, scope, store := newManagedIntakeFixture(t)
			first := admitIntakeFixture(t, store, 1)
			later := admitIntakeFixture(t, store, 2)
			issued := intakeAttemptFixture(first, managedDirectNative)
			if won, err := store.IssueIntake(ctx, first, issued, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			linked, err := store.LoadIntake(ctx, first.Key)
			if err != nil || linked.State != ManagedIntakeDispatching {
				t.Fatal("missing issued link", err)
			}
			originalCommit := store.commit
			lost := errors.New("fixture commit acknowledgement lost")
			switch outcome {
			case "lost reply", "rolled back":
				store.commit = func(ctx context.Context) error {
					if outcome == "lost reply" {
						if err := originalCommit(ctx); err != nil {
							return err
						}
					}
					return lost
				}
			case "stale body":
				issued.Intent.ControllerGeneration++
			case "stale head":
				first.Revision++
			}
			won, err := store.RequeueUnwrittenIntakeDirect(ctx, first, issued, 200)
			switch outcome {
			case "acknowledged", "dropped":
				if !won || err != nil {
					t.Fatal(won, err)
				}
			case "lost reply", "rolled back":
				if won || !errors.Is(err, lost) {
					t.Fatal("uncertain transaction was acknowledged", won, err)
				}
			case "stale body":
				if won || !errors.Is(err, ErrConflict) {
					t.Fatal("crossed issued body permitted cleanup", won, err)
				}
			case "stale head":
				if won || err != nil {
					t.Fatal("crossed head permitted cleanup", won, err)
				}
			}
			if err := store.Close(ctx); err != nil {
				t.Fatal(err)
			}
			cold, err := OpenProvisionedManaged(ctx, root, scope, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer cold.Close(context.Background())
			current, err := cold.LoadIntake(ctx, first.Key)
			if err != nil {
				t.Fatal(err)
			}
			claim, err := cold.LoadIntakeAttempt(ctx, current)
			if err != nil || !claim.InputIssued || *claim.Claim != *linked.Native || current.Attempt != 1 ||
				current.Sequence != linked.Sequence || !current.Head {
				t.Fatal("reopen lost the original claim or FIFO", err)
			}
			if outcome == "rolled back" || outcome == "stale body" || outcome == "stale head" {
				if !reflect.DeepEqual(current, linked) || claim.InputProof.State != "" {
					t.Fatal("uncertain or stale cleanup changed the linked attempt")
				}
				return
			}
			want := ManagedInputProof{State: ManagedProofRefused, RequestID: issued.Claim.RequestID,
				Detail: json.RawMessage(`{"diagnostic":"portal: Direct frame not attempted","schema":1}`)}
			if !reflect.DeepEqual(claim.InputProof, want) || current.State != ManagedIntakeQueued ||
				current.Revision != linked.Revision+1 || current.NextAttemptMS != 200 {
				t.Fatal("store split the no-frame proof from the exact requeue")
			}
			if outcome == "dropped" {
				dropped, err := cold.DropIntake(ctx, first.Key, first.Destination, intakeAllow)
				if err != nil || dropped.State != ManagedIntakeDropped {
					t.Fatal("Drop did not win the requeued head", err)
				}
				again := intakeAttemptFixture(current, managedReportNative)
				if won, err := cold.IssueIntake(ctx, current, again, managedAllow); won || err != nil {
					t.Fatal("stale worker could issue after Drop", won, err)
				}
				due, err := cold.DueIntake(ctx, 200, ManagedIntakeCursor{}, 3)
				if err != nil || len(due) != 1 || due[0].Key != later.Key {
					t.Fatal("Drop did not advance the exact follower", err)
				}
			}
		})
	}
}

func TestManagedIntakeUnwrittenGatedRequeue(t *testing.T) {
	for _, mode := range []ManagedIntakeMode{ManagedIntakeSend, ManagedIntakeSteer, ManagedIntakeQueue} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			root, scope, store := newManagedIntakeFixture(t)
			key, destination, request := intakeFixture(scope.Workspace, 1)
			request.Mode = mode
			switch mode {
			case ManagedIntakeSend:
				key.Member, destination.Handle.Conversation.Member = "implementer0", "implementer0"
			case ManagedIntakeSteer:
				request.TurnID = managedTurnID
			}
			queued, err := store.AdmitIntake(ctx, key, destination, request, intakeAllow)
			if err != nil {
				t.Fatal(err)
			}
			issued := intakeAttemptFixture(queued, managedDirectNative)
			if won, err := store.IssueIntake(ctx, queued, issued, managedAllow); err != nil || !won {
				t.Fatalf("issue = %t, %v", won, err)
			}
			proof := ManagedInputProof{State: ManagedProofRefused, RequestID: issued.Claim.RequestID, TurnID: request.TurnID,
				Detail: json.RawMessage(ManagedIntakeNonissueDetail)}
			crossed := proof
			crossed.RequestID = managedReportNative
			if won, err := store.RequeueUnwrittenIntake(ctx, queued, issued, crossed, 900); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("crossed proof = %t, %v", won, err)
			}
			if mode == ManagedIntakeSteer {
				crossed = proof
				crossed.TurnID = ""
				if won, err := store.RequeueUnwrittenIntake(ctx, queued, issued, crossed, 900); won || !errors.Is(err, ErrInvalid) {
					t.Fatalf("missing Steer turn = %t, %v", won, err)
				}
			}
			if won, err := store.RequeueUnwrittenIntake(ctx, queued, issued, proof, 900); err != nil || !won {
				t.Fatalf("cleanup = %t, %v", won, err)
			}
			if won, err := store.RequeueUnwrittenIntake(ctx, queued, issued, proof, 901); err != nil || won {
				t.Fatalf("stale issuer rewrote the retry schedule: %t, %v", won, err)
			}
			cold, err := OpenProvisionedManaged(ctx, root, scope, testGate)
			if err != nil {
				t.Fatal(err)
			}
			defer cold.Close(context.Background())
			row, err := cold.LoadIntake(ctx, key)
			if err != nil || row.State != ManagedIntakeQueued || row.Key != key || row.Sequence != queued.Sequence ||
				row.Attempt != 1 || !row.Head || row.NextAttemptMS != 900 || !reflect.DeepEqual(row.Request, queued.Request) {
				t.Fatalf("reopen lost the original FIFO position: %v", err)
			}
			saved, err := cold.LoadIntakeAttempt(ctx, row)
			issued.InputProof = proof
			if err != nil || !reflect.DeepEqual(saved, issued) {
				t.Fatalf("reopen lost the exact refusal: %v", err)
			}
		})
	}
}
