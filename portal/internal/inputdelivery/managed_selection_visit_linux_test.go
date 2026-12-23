//go:build linux

package inputdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestManagedVisitSelectionsExactPrefix(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	lead := managedSelectionFixture(scope.Workspace)
	insert := func(id int, project func(*ManagedKey), terminal bool) string {
		t.Helper()
		value := lead
		project(&value.Key)
		value.Key.ExternalID = fmt.Sprintf("%08x-aaaa-4aaa-8aaa-%012x", id, id)
		value.Claim.RequestID = fmt.Sprintf("%032x", id)
		value.Issued, _ = json.Marshal(managedSelectionIssue{Schema: 1, Key: value.Key, Claim: value.Claim, Choice: "fixture"})
		if won, err := store.ReserveSelection(ctx, value, validateManagedSelectionFixture); err != nil || !won {
			t.Fatal("reserve selection", won, err)
		}
		if terminal {
			if won, err := store.FinishSelection(ctx, value, managedSelectionTerminal(value, "completed"), validateManagedSelectionFixture); err != nil || !won {
				t.Fatal("finish selection", won, err)
			}
		}
		return value.Key.ExternalID
	}
	calls := make(map[string]int)
	visit := func(row ManagedSelectionRecord) error {
		calls[row.Key.ExternalID]++
		return validateManagedSelectionFixture(row)
	}
	if err := store.VisitSelections(ctx, lead.Key.Session, lead.Key.Conversation, visit); err != nil || len(calls) != 0 {
		t.Fatal("empty scope ran visitor", len(calls), err)
	}
	first := insert(20, func(*ManagedKey) {}, true)
	second := insert(1, func(*ManagedKey) {}, true)
	insert(2, func(key *ManagedKey) { key.Session.Slug = "2026-12-13-other-selection" }, true)
	insert(3, func(key *ManagedKey) { key.Session.Incarnation = strings.Repeat("3", 64) }, true)
	insert(4, func(key *ManagedKey) { key.Conversation = strings.Repeat("4", 64) }, true)

	direct := managedDirectFixtureAt(scope.Workspace, lead.Key.Session, lead.Key.Conversation, managedDirectID, managedDirectNative)
	if won, err := store.CAS(ctx, nil, direct, managedAllow); err != nil || !won {
		t.Fatal("reserve unrelated Direct", won, err)
	}
	insert(5, func(key *ManagedKey) { key.Conversation = strings.Repeat("5", 64) }, false)
	if err := store.VisitSelections(ctx, lead.Key.Session, lead.Key.Conversation, visit); err != nil || len(calls) != 2 ||
		calls[first] != 1 || calls[second] != 1 {
		t.Fatal("visitor read outside exact terminal lead prefix", len(calls), err)
	}

	rows, err := store.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+managedSelectionScopeRead, managedDetailLimit, ManagedSelection,
		lead.Key.Session.Workspace, lead.Key.Session.Slug, lead.Key.Session.Incarnation, lead.Key.Conversation)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var found bool
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "sqlite_autoindex_managed_attempts_1") && strings.Contains(detail, "conversation=?") {
			found = true
		}
	}
	if err := rows.Err(); err != nil || !found {
		t.Fatal("visitor did not use the exact primary-key prefix", err)
	}
}

func TestManagedVisitSelectionsHeldAndInvalidEvidence(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	ctx := t.Context()
	issue := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(ctx, issue, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	calls := 0
	visit := func(row ManagedSelectionRecord) error {
		calls++
		return validateManagedSelectionFixture(row)
	}
	if err := store.VisitSelections(ctx, issue.Key.Session, issue.Key.Conversation, visit); !errors.Is(err, ErrConflict) || calls != 0 {
		t.Fatal("pending evidence did not hold scope", calls, err)
	}
	if won, err := store.FinishSelection(ctx, issue, managedSelectionTerminal(issue, "failed"), validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	rejected := errors.New("fixture scope/origin validation failed")
	if err := store.VisitSelections(ctx, issue.Key.Session, issue.Key.Conversation, func(ManagedSelectionRecord) error {
		return rejected
	}); !errors.Is(err, rejected) {
		t.Fatal("owner validation was ignored", err)
	}
	if _, err := store.db.ExecContext(ctx, "PRAGMA ignore_check_constraints=ON"); err != nil {
		t.Fatal(err)
	}
	proof := managedSelectionTerminal(issue, "failed")
	t.Run("oversized proof", func(t *testing.T) {
		if _, err := store.db.ExecContext(ctx, "UPDATE managed_attempts SET proof=zeroblob(?) WHERE kind=?", managedDetailLimit+1, ManagedSelection); err != nil {
			t.Fatal(err)
		}
		if err := store.VisitSelections(ctx, issue.Key.Session, issue.Key.Conversation, visit); !errors.Is(err, ErrInvalid) || calls != 0 {
			t.Fatal("invalid payload reached visitor", calls, err)
		}
		if _, err := store.db.ExecContext(ctx, "UPDATE managed_attempts SET proof=? WHERE kind=?", proof, ManagedSelection); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("malformed prefix alias", func(t *testing.T) {
		if _, err := store.db.ExecContext(ctx, "UPDATE managed_attempts SET conversation=CAST(conversation AS BLOB) WHERE kind=?", ManagedSelection); err != nil {
			t.Fatal(err)
		}
		if err := store.VisitSelections(ctx, issue.Key.Session, issue.Key.Conversation, visit); !errors.Is(err, ErrInvalid) || calls != 0 {
			t.Fatal("malformed scope alias was skipped or accepted", calls, err)
		}
	})
}

func TestManagedVisitSelectionsCancellationAndV1(t *testing.T) {
	_, scope, store := provisionManagedV2(t)
	issue := managedSelectionFixture(scope.Workspace)
	if won, err := store.ReserveSelection(t.Context(), issue, validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	if won, err := store.FinishSelection(t.Context(), issue, managedSelectionTerminal(issue, "completed"), validateManagedSelectionFixture); err != nil || !won {
		t.Fatal(won, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := store.VisitSelections(ctx, issue.Key.Session, issue.Key.Conversation, func(ManagedSelectionRecord) error {
		cancel()
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled traversal gave usable evidence", err)
	}
	old, err := CreateManaged(t.Context(), t.TempDir(), scope.Workspace, testGate)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close(context.Background())
	if err := old.VisitSelections(t.Context(), issue.Key.Session, issue.Key.Conversation, validateManagedSelectionFixture); !errors.Is(err, ErrInvalid) {
		t.Fatal("v1 exposed selection evidence", err)
	}
}
