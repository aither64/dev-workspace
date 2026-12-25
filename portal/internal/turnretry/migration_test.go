package turnretry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEvidenceMigrationAndInterruptedCutover(t *testing.T) {
	for _, schema := range []int{1, 2} {
		for _, interrupted := range []bool{false, true} {
			t.Run(fmt.Sprintf("schema-%d/interrupted-%t", schema, interrupted), func(t *testing.T) {
				store, scope := Store{Root: t.TempDir(), Workspace: "/workspace"}, fixtureScope()
				s := New(scope)
				s.Schema = schema
				s.Enroll(Observation{})
				observe(t, &s, "failed", "cyberPolicy", time.Unix(1000, 0))
				if err := s.Begin(time.Unix(1000, 0), Decision{Revision: "test", Capacity: true, Cybersecurity: true}); err != nil {
					t.Fatal(err)
				}
				s.Cancel("interrupted")
				data, _ := json.Marshal(s)
				if err := os.MkdirAll(filepath.Dir(store.path(scope)), 0700); err != nil {
					t.Fatal(err)
				}
				if err := atomicPrivateFile(store.path(scope), data); err != nil {
					t.Fatal(err)
				}
				if _, err := store.Load(scope); err != nil {
					t.Fatal(err)
				}
				unchanged, _ := os.ReadFile(store.path(scope))
				if string(unchanged) != string(data) {
					t.Fatal("read migrated legacy state")
				}
				if interrupted {
					if err := atomicPrivateFile(store.path(scope)+".legacy", data); err != nil {
						t.Fatal(err)
					}
					marker, _ := json.Marshal(evidenceMarker{Schema: Schema, Scope: scope, Source: "legacy"})
					if err := atomicPrivateFile(store.path(scope), marker); err != nil {
						t.Fatal(err)
					}
					if _, err := store.Load(scope); err == nil || errors.Is(err, os.ErrNotExist) {
						t.Fatal("unfinished cutover appeared absent", err)
					}
				}
				tx, err := store.Lock(context.Background(), scope)
				if err != nil {
					t.Fatal(err)
				}
				s.Schema = Schema
				if !sameState(tx.State, s) {
					t.Fatal("migration changed cancellation or uncertain identity")
				}
				if err := tx.State.Accepted("accepted", time.Unix(1001, 0)); err != nil {
					t.Fatal(err)
				}
				if err := tx.Save(); err != nil {
					t.Fatal(err)
				}
				tx.Close()
				backup, _ := os.ReadFile(store.path(scope) + ".legacy")
				if string(backup) != string(data) {
					t.Fatal("legacy recovery evidence changed")
				}
				marker, _ := os.ReadFile(store.path(scope))
				var legacy State
				if err := json.Unmarshal(marker, &legacy); err != nil || legacy.Schema <= 2 {
					t.Fatal("old strict reader could accept cutover marker")
				}
				// Crash after publishing the database but before the final marker must
				// retain new database state, rather than importing the backup again.
				var interruptedMarker evidenceMarker
				_ = json.Unmarshal(marker, &interruptedMarker)
				interruptedMarker.Ready = false
				incomplete, _ := json.Marshal(interruptedMarker)
				if err := atomicPrivateFile(store.path(scope), incomplete); err != nil {
					t.Fatal(err)
				}
				recovered, err := store.Lock(context.Background(), scope)
				if err != nil {
					t.Fatal(err)
				}
				if recovered.State.Pending.ResultTurn != "accepted" {
					t.Fatal("cutover recovery restored stale JSON")
				}
				recovered.Close()
				// Database loss after completed cutover must never restore stale JSON.
				if err := os.Remove(store.databasePath(scope)); err != nil {
					t.Fatal(err)
				}
				if tx, err := store.Lock(context.Background(), scope); err == nil {
					tx.Close()
					t.Fatal("lost database reset accepted state")
				}
			})
		}
	}
}

func TestEvidenceEmptyCutoverRecoveryAndMissingBackup(t *testing.T) {
	for _, source := range []string{"empty", "legacy"} {
		t.Run(source, func(t *testing.T) {
			store, scope := Store{Root: t.TempDir(), Workspace: "/workspace"}, fixtureScope()
			if err := os.MkdirAll(filepath.Dir(store.path(scope)), 0700); err != nil {
				t.Fatal(err)
			}
			marker, _ := json.Marshal(evidenceMarker{Schema: Schema, Scope: scope, Source: source})
			if err := atomicPrivateFile(store.path(scope), marker); err != nil {
				t.Fatal(err)
			}
			tx, err := store.Inspect(context.Background(), scope)
			if source == "legacy" {
				if err == nil {
					tx.Close()
					t.Fatal("missing backup became a fresh state")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Close()
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEvidenceBindsQueuedInputsAcrossReadBatches(t *testing.T) {
	for _, count := range []int{1, 150} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			store, scope := Store{Root: t.TempDir(), Workspace: "/workspace"}, fixtureScope()
			tx, err := store.Lock(context.Background(), scope)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Close()
			s := managedState()
			s.Epoch = 2
			s.Binding.Epoch = s.Epoch
			s.Binding.CommonInstructions = "shared instructions"
			s.Binding.Digest, _ = s.Binding.Hash()
			tx.State.Epoch = s.Epoch
			expected := make(map[string]string)
			for i := 0; i < count; i++ {
				p := managedAdmission(s, fmt.Sprintf("queue-%03d", i))
				p.BindingDigest, p.Origin, p.Options.AdditionalContext = "", "queue", nil
				want := s.Binding.Digest
				if count > 1 {
					switch i {
					case 1:
						p.Epoch = 1
						want = ""
					case 2:
						// An unrelated already-bound snapshot remains immutable.
						p.BindingDigest = hash("prior binding")
						want = p.BindingDigest
					case 70:
						p.Provider = "other provider"
						want = ""
					}
				}
				p.Digest, _ = p.Hash()
				tx.State.Snapshots = append(tx.State.Snapshots, p)
				expected[p.ID] = want
			}
			tx.State.Binding = s.Binding
			if err := tx.BindUnboundSnapshots(*s.Binding); err != nil {
				t.Fatal(err)
			}
			if got, _ := tx.State.SnapshotCount(); got != count || len(tx.State.Snapshots) > snapshotReadBatch {
				t.Fatal("binding lost or materialized queue", got)
			}
			for id, want := range expected {
				state, err := store.Load(scope)
				if err != nil {
					t.Fatal(err)
				}
				p, err := state.Snapshot(id)
				if err != nil || p == nil || p.BindingDigest != want {
					t.Fatal("queued binding changed incorrectly", id, err)
				}
			}
		})
	}
}

func TestEvidenceBindingRejectsLateEvidenceDrift(t *testing.T) {
	for _, kind := range []string{"revision", "digest", "initial-digest"} {
		t.Run(kind, func(t *testing.T) {
			store, scope := Store{Root: t.TempDir(), Workspace: "/workspace"}, fixtureScope()
			tx, err := store.Lock(context.Background(), scope)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Close()
			s := managedState()
			s.Binding.CommonInstructions = "shared instructions"
			s.Binding.Digest, _ = s.Binding.Hash()
			for i := 0; i < 150; i++ {
				p := managedAdmission(s, fmt.Sprintf("queue-%03d", i))
				p.BindingDigest, p.Origin, p.Options.AdditionalContext = "", "queue", nil
				p.Digest, _ = p.Hash()
				tx.State.Snapshots = append(tx.State.Snapshots, p)
			}
			tx.State.Binding = s.Binding
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
			db, err := openEvidence(store.databasePath(scope), true)
			if err != nil {
				t.Fatal(err)
			}
			var want string
			switch kind {
			case "revision":
				// The initial Save and first changed page each advance the
				// revision once. Change it again at the second write, before
				// the next page can adopt a crossed evidence revision.
				_, err = db.Exec(fmt.Sprintf(`CREATE TRIGGER crossed_revision AFTER UPDATE ON retry_state
					WHEN NEW.revision = %d BEGIN
					UPDATE retry_state SET revision = NEW.revision + 1 WHERE id = NEW.id;
					END`, tx.State.evidence.revision+2))
				want = "retry evidence revision changed"
			case "digest", "initial-digest":
				id := "queue-149"
				if kind == "initial-digest" {
					id = "queue-000"
				}
				_, err = db.Exec("UPDATE retry_snapshots SET body=json_set(CAST(body AS TEXT), '$.digest', 'invalid') WHERE id=?", id)
				want = "retry evidence snapshot is invalid"
			}
			if closeErr := db.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.BindUnboundSnapshots(*s.Binding); err == nil || err.Error() != want {
				t.Fatalf("changed evidence must hold: got %v, want %q", err, want)
			}
		})
	}
}
