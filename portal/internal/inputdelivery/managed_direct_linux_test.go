//go:build linux

package inputdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func reservedDirectIssue(workspace string) (ManagedAttempt, ManagedAttempt) {
	prior := managedFixture(workspace, ManagedDirect)
	prior.Key.ExternalID = managedAssignmentOperation
	prior.Key.Conversation = prior.Intent.Incarnation
	prior.Intent.Operation = prior.Key.ExternalID
	prior.Intent.Target = prior.Key.Conversation
	prior.Intent.BindingRevision = 3
	prior.Intent.Detail = json.RawMessage(`{"protected_direct_revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","schema":1}`)
	next := prior
	next.InputIssued = true
	next.Intent.ControllerGeneration++
	next.Intent.Frontier.Sequence++
	next.Intent.Frontier.End += 128
	next.Intent.Frontier.SHA256 = strings.Repeat("e", 64)
	next.Intent.Selection = strings.Repeat("f", 64)
	return prior, next
}

func TestManagedIssueReservedDirectReopensExactAttempt(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	prior, next := reservedDirectIssue(scope.Workspace)
	if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.CAS(ctx, &prior, next, managedAllow); won || !errors.Is(err, ErrInvalid) {
		t.Fatalf("general CAS changed the intent = %t, %v", won, err)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(context.Background())
	calls := 0
	admit := func(ctx context.Context, candidate ManagedAttempt) error {
		calls++
		if !reflect.DeepEqual(candidate, next) {
			t.Fatalf("admission candidate = %+v", candidate)
		}
		return ctx.Err()
	}
	if won, err := store.IssueReservedDirect(ctx, prior, next, admit); err != nil || !won || calls != 1 {
		t.Fatalf("issue = %t, %v, admissions = %d", won, err, calls)
	}
	if got, err := store.Claimed(ctx, *prior.Claim); err != nil || !reflect.DeepEqual(got, next) {
		t.Fatalf("original claim = %+v, %v", got, err)
	}
	if won, err := store.IssueReservedDirect(ctx, prior, next, admit); err != nil || won || calls != 1 {
		t.Fatalf("repeated issue = %t, %v, admissions = %d", won, err, calls)
	}
}

func TestManagedIssueReservedDirectKeepsOriginalIntent(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	prior, next := reservedDirectIssue(scope.Workspace)
	if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	for name, change := range map[string]func(*ManagedAttempt){
		"wire": func(row *ManagedAttempt) {
			row.Intent.Wire += " changed"
			row.Intent.TextSHA256 = ManagedTextSHA256(row.Intent.Wire)
		},
		"identity": func(row *ManagedAttempt) { row.Intent.BindingRevision++ },
		"claim": func(row *ManagedAttempt) {
			claim := *row.Claim
			claim.RequestID = managedReportNative
			row.Claim = &claim
		},
		"protected revision": func(row *ManagedAttempt) {
			row.Intent.Detail = json.RawMessage(`{"protected_direct_revision":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","schema":1}`)
		},
		"retired": func(row *ManagedAttempt) { row.Retired = true },
		"proof": func(row *ManagedAttempt) {
			row.InputProof = ManagedInputProof{State: ManagedProofUnknown, RequestID: row.Claim.RequestID,
				Detail: json.RawMessage(`{"state":"unknown"}`)}
		},
		"unissued": func(row *ManagedAttempt) { row.InputIssued = false },
	} {
		t.Run(name, func(t *testing.T) {
			changed := next
			change(&changed)
			if won, err := store.IssueReservedDirect(ctx, prior, changed, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("changed candidate = %t, %v", won, err)
			}
		})
	}
	for name, detail := range map[string]string{
		"files":    `{"files":{},"schema":1}`,
		"ordinary": `{"protocol":"ordinary-v1","schema":1}`,
		"plan":     `{"plan_context":"plan","schema":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			old, updated := prior, next
			old.Intent.Detail = json.RawMessage(detail)
			updated.Intent.Detail = old.Intent.Detail
			if won, err := store.IssueReservedDirect(ctx, old, updated, managedAllow); won || !errors.Is(err, ErrInvalid) {
				t.Fatalf("excluded shape = %t, %v", won, err)
			}
		})
	}
	if got, err := store.Load(ctx, prior.Key); err != nil || !reflect.DeepEqual(got, prior) {
		t.Fatalf("reservation changed = %+v, %v", got, err)
	}
}

func TestManagedIssueReservedDirectRequiresAdmissionAndV2(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	prior, next := reservedDirectIssue(scope.Workspace)
	if won, err := store.IssueReservedDirect(ctx, prior, next, managedAllow); won || !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing reservation = %t, %v", won, err)
	}
	if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	denied := errors.New("fixture admission withdrawn")
	if won, err := store.IssueReservedDirect(ctx, prior, next, func(context.Context, ManagedAttempt) error {
		return denied
	}); won || !errors.Is(err, denied) {
		t.Fatalf("withdrawn admission = %t, %v", won, err)
	}
	if got, err := store.Load(ctx, prior.Key); err != nil || !reflect.DeepEqual(got, prior) {
		t.Fatalf("reservation after withdrawal = %+v, %v", got, err)
	}
	legacy, err := CreateManaged(ctx, t.TempDir(), scope.Workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close(context.Background())
	if won, err := legacy.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := legacy.IssueReservedDirect(ctx, prior, next, managedAllow); won || !errors.Is(err, ErrInvalid) {
		t.Fatalf("legacy store = %t, %v", won, err)
	}
}

func TestManagedIssueReservedDirectFencesCompetingWrites(t *testing.T) {
	for _, conflict := range []string{"composer", "selection", "indexed claim", "retired", "late original"} {
		t.Run(conflict, func(t *testing.T) {
			_, scope, store := provisionManagedV2(t)
			ctx := t.Context()
			prior, next := reservedDirectIssue(scope.Workspace)
			if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
				t.Fatal(won, err)
			}
			var want error
			switch conflict {
			case "composer":
				composer, _ := managedComposerFixture(scope.Workspace, ComposerEnqueue)
				composer.Key = prior.Key
				composer.Key.Kind = ManagedComposer
				composer.Intent.Operation = prior.Intent.Operation
				if _, err := store.db.ExecContext(ctx, `INSERT INTO managed_attempts
(kind,session_workspace,session_slug,session_incarnation,member,conversation,external_id,native_session,native_instance,native_id,body)
VALUES (?,?,?,?,?,?,?,?,?,?,?)`, composer.Key.Kind, scope.Workspace, composer.Key.Session.Slug, composer.Key.Session.Incarnation,
					composer.Key.Member, composer.Key.Conversation, composer.Key.ExternalID, composer.Claim.SessionID,
					composer.Claim.InstanceID, composer.Claim.RequestID, mustEncodeManaged(t, composer)); err != nil {
					t.Fatal(err)
				}
				want = ErrConflict
			case "selection":
				if won, err := store.ReserveSelection(ctx, managedSelectionFixture(scope.Workspace), validateManagedSelectionFixture); err != nil || !won {
					t.Fatal(won, err)
				}
				want = ErrConflict
			case "indexed claim":
				if _, err := store.db.ExecContext(ctx, "UPDATE managed_attempts SET native_id=? WHERE kind='direct'", managedReportNative); err != nil {
					t.Fatal(err)
				}
				want = ErrInvalid
			case "retired":
				retired := prior
				retired.Retired = true
				if won, err := store.CAS(ctx, &prior, retired, managedAllow); err != nil || !won {
					t.Fatal(won, err)
				}
			case "late original":
				issued := prior
				issued.InputIssued = true
				if won, err := store.CAS(ctx, &prior, issued, managedAllow); err != nil || !won {
					t.Fatal(won, err)
				}
			}
			if won, err := store.IssueReservedDirect(ctx, prior, next, func(context.Context, ManagedAttempt) error {
				t.Fatal("competing write reached admission")
				return nil
			}); won || !errors.Is(err, want) {
				t.Fatalf("competing write = %t, %v, want %v", won, err, want)
			}
		})
	}
}

func TestManagedIssueReservedDirectConcurrentAndUncertain(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	prior, next := reservedDirectIssue(scope.Workspace)
	if won, err := store.CAS(ctx, nil, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	other, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())

	lost := errors.New("fixture commit acknowledgement lost")
	for _, handle := range []*ManagedStore{store, other} {
		commit := handle.commit
		handle.commit = func(ctx context.Context) error {
			if err := commit(ctx); err != nil {
				return err
			}
			return lost
		}
	}
	var admissions atomic.Int32
	admit := func(ctx context.Context, _ ManagedAttempt) error {
		admissions.Add(1)
		return ctx.Err()
	}
	type outcome struct {
		won bool
		err error
	}
	start := make(chan struct{})
	done := make(chan outcome, 2)
	for _, handle := range []*ManagedStore{store, other} {
		go func() {
			<-start
			won, err := handle.IssueReservedDirect(ctx, prior, next, admit)
			done <- outcome{won, err}
		}()
	}
	close(start)
	errorsLost := 0
	for range 2 {
		result := <-done
		if result.won || result.err != nil && !errors.Is(result.err, lost) {
			t.Fatalf("concurrent issue = %+v", result)
		}
		if errors.Is(result.err, lost) {
			errorsLost++
		}
	}
	if errorsLost != 1 || admissions.Load() != 1 {
		t.Fatalf("uncertain commits = %d, admissions = %d", errorsLost, admissions.Load())
	}
	if got, err := other.Claimed(ctx, *prior.Claim); err != nil || !reflect.DeepEqual(got, next) {
		t.Fatalf("original claim after lost acknowledgement = %+v, %v", got, err)
	}
}

func TestManagedReissueUnadmittedDirectRacesOnExactPrior(t *testing.T) {
	root, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	reserved, _ := reservedDirectIssue(scope.Workspace)
	prior := reserved
	prior.InputIssued = true
	if won, err := store.CAS(ctx, nil, reserved, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.CAS(ctx, &reserved, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	other, err := OpenProvisionedManaged(ctx, root, scope, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	candidate := prior
	candidate.Intent.ControllerGeneration++
	candidate.Intent.Selection = strings.Repeat("f", 64)
	if won, err := store.CAS(ctx, &prior, candidate, managedAllow); won || !errors.Is(err, ErrInvalid) {
		t.Fatalf("general CAS replaced the issued intent = %t, %v", won, err)
	}
	type outcome struct {
		won bool
		err error
		row ManagedAttempt
	}
	start := make(chan struct{})
	done := make(chan outcome, 2)
	var admissions atomic.Int32
	admit := func(ctx context.Context, _ ManagedAttempt) error {
		admissions.Add(1)
		return ctx.Err()
	}
	for i, handle := range []*ManagedStore{store, other} {
		next := candidate
		next.Intent.ControllerGeneration += uint64(i)
		go func() {
			<-start
			won, err := handle.ReissueUnadmittedDirect(ctx, prior, next, admit)
			done <- outcome{won, err, next}
		}()
	}
	close(start)
	var committed ManagedAttempt
	wins := 0
	for range 2 {
		result := <-done
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.won {
			committed = result.row
			wins++
		}
	}
	if wins != 1 || admissions.Load() != 1 {
		t.Fatalf("wins = %d, admissions = %d", wins, admissions.Load())
	}
	if got, err := other.Claimed(ctx, *prior.Claim); err != nil || !reflect.DeepEqual(got, committed) {
		t.Fatalf("original claim = %+v, %v", got, err)
	}
}

func TestManagedReissueUnadmittedDirectRejectsDriftAndProof(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	reserved, _ := reservedDirectIssue(scope.Workspace)
	prior := reserved
	prior.InputIssued = true
	next := prior
	next.Intent.ControllerGeneration++
	next.Intent.Selection = strings.Repeat("f", 64)
	if won, err := store.CAS(ctx, nil, reserved, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.CAS(ctx, &reserved, prior, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	reject := func(t *testing.T, old, updated ManagedAttempt, want error) {
		t.Helper()
		if won, err := store.ReissueUnadmittedDirect(ctx, old, updated, func(context.Context, ManagedAttempt) error {
			t.Fatal("ineligible row reached admission")
			return nil
		}); won || !errors.Is(err, want) {
			t.Fatalf("ineligible reissue = %t, %v, want %v", won, err, want)
		}
	}
	t.Run("unissued", func(t *testing.T) { reject(t, reserved, next, ErrInvalid) })
	for name, change := range map[string]func(*ManagedAttempt){
		"same generation":   func(r *ManagedAttempt) { r.Intent.ControllerGeneration = prior.Intent.ControllerGeneration },
		"lower generation":  func(r *ManagedAttempt) { r.Intent.ControllerGeneration = prior.Intent.ControllerGeneration - 1 },
		"frontier sequence": func(r *ManagedAttempt) { r.Intent.Frontier.Sequence++ },
		"frontier end":      func(r *ManagedAttempt) { r.Intent.Frontier.End++ },
		"frontier hash":     func(r *ManagedAttempt) { r.Intent.Frontier.SHA256 = strings.Repeat("a", 64) },
		"browser ID": func(r *ManagedAttempt) {
			r.Key.ExternalID = managedReportID
			r.Intent.Operation = r.Key.ExternalID
		},
		"native ID": func(r *ManagedAttempt) {
			claim := *r.Claim
			claim.RequestID = managedReportNative
			r.Claim = &claim
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := next
			change(&changed)
			reject(t, prior, changed, ErrInvalid)
		})
	}
	scopedUnknown := prior
	scopedUnknown.InputProof = ManagedInputProof{State: ManagedProofUnknown, RequestID: prior.Claim.RequestID,
		Detail: json.RawMessage(`{"scope":"original","state":"unknown"}`)}
	if won, err := store.CAS(ctx, &prior, scopedUnknown, managedAllow); err != nil || !won {
		t.Fatal(won, err)
	}
	t.Run("proved result won", func(t *testing.T) { reject(t, prior, next, nil) })
	t.Run("scoped unknown", func(t *testing.T) {
		updated := scopedUnknown
		updated.Intent.ControllerGeneration++
		reject(t, scopedUnknown, updated, ErrInvalid)
	})
}
