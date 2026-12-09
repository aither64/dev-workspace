package turnretry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func metadataFixture(t *testing.T, count int) (Store, Scope) {
	t.Helper()
	store, scope := Store{Root: t.TempDir(), Workspace: "/workspace"}, fixtureScope()
	tx, err := store.Lock(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	tx.State.Enroll(Observation{})
	for i := 0; i < count; i++ {
		p := retentionSnapshot(fmt.Sprint("input-", i), "active")
		p.CommonInstructions = strings.Repeat("retained instructions ", 200)
		p.Digest, _ = p.Hash()
		if err := tx.State.AddSnapshot(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Save(); err != nil {
		t.Fatal(err)
	}
	return store, scope
}

func TestRetryMetadataReadAllocationBudget(t *testing.T) {
	for _, count := range []int{1, snapshotReadBatch} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			store, scope := metadataFixture(t, count)
			full, err := store.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			metadata, err := store.LoadMetadata(scope)
			if err != nil {
				t.Fatal(err)
			}
			if len(full.Snapshots) != count || len(metadata.Snapshots) != 0 || full.EvidenceRevision() != metadata.EvidenceRevision() {
				t.Fatal("passive read materialized evidence or changed revision")
			}
			full.Snapshots, full.evidence = []Snapshot{}, nil
			metadata.evidence = nil
			if !reflect.DeepEqual(full, metadata) {
				t.Fatal("metadata read changed scheduling state")
			}
			allocations := func(load func(Scope) (State, error)) float64 {
				return testing.AllocsPerRun(10, func() {
					if _, err := load(scope); err != nil {
						t.Fatal(err)
					}
				})
			}
			eager, passive := allocations(store.Load), allocations(store.LoadMetadata)
			// Fixed marker/SQLite costs dominate the small case; the larger case must
			// avoid at least half the allocations with ample headroom for toolchains.
			budget := eager
			if count == snapshotReadBatch {
				budget = eager * .5
			}
			t.Logf("snapshots=%d full=%.0f metadata=%.0f budget=%.0f", count, eager, passive, budget)
			if passive >= budget {
				t.Fatal("passive scheduling repeated eager evidence work")
			}
		})
	}
}

func TestRetryMetadataKeepsValidationAndRecovery(t *testing.T) {
	for _, change := range []string{"scope", "marker-permissions", "database-permissions", "marker-shape", "metadata", "pending-proof", "missing-database", "migration-pending", "unmarked-fallback-proof"} {
		t.Run(change, func(t *testing.T) {
			store, scope := metadataFixture(t, snapshotReadBatch+1)
			switch change {
			case "scope":
				scope.Root = "different"
			case "marker-permissions":
				if err := os.Chmod(store.path(scope), 0644); err != nil {
					t.Fatal(err)
				}
			case "database-permissions":
				if err := os.Chmod(store.databasePath(scope), 0644); err != nil {
					t.Fatal(err)
				}
			case "marker-shape":
				if err := atomicPrivateFile(store.path(scope), []byte(`{"schema":3,"schema":3}`)); err != nil {
					t.Fatal(err)
				}
			case "metadata", "pending-proof":
				state, err := store.LoadMetadata(scope)
				if err != nil {
					t.Fatal(err)
				}
				if change == "metadata" {
					state.Epoch = 0
				} else {
					id, _ := NewID()
					p := proof("failed")
					p.Digest = "invalid"
					state.Phase = "scheduled"
					state.DeadlineMS = 1
					state.Pending = &Pending{ID: id, Action: "action", Failure: "failed", Snapshot: p}
				}
				data, _ := json.Marshal(state)
				db, err := openEvidence(store.databasePath(scope), true)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec("UPDATE retry_state SET body=? WHERE id=1", data)
				db.Close()
				if err != nil {
					t.Fatal(err)
				}
			case "missing-database", "migration-pending":
				if change == "migration-pending" {
					marker, _ := json.Marshal(evidenceMarker{Schema: Schema, Scope: scope, Source: "empty", Ready: false})
					if err := atomicPrivateFile(store.path(scope), marker); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Remove(store.databasePath(scope)); err != nil {
					t.Fatal(err)
				}
			case "unmarked-fallback-proof":
				original, err := os.ReadFile(store.path(scope))
				if err != nil {
					t.Fatal(err)
				}
				tx, err := store.Lock(context.Background(), scope)
				if err != nil {
					t.Fatal(err)
				}
				// Outside the eager read batch: metadata must retain the capability query.
				p, err := tx.State.Snapshot(fmt.Sprint("input-", snapshotReadBatch))
				if err != nil || p == nil {
					t.Fatal("missing last snapshot", err)
				}
				p.Origin = "provider-fallback"
				p.Digest, _ = p.Hash()
				if err := tx.State.AddSnapshot(*p); err != nil {
					t.Fatal(err)
				}
				if err := tx.Save(); err != nil {
					t.Fatal(err)
				}
				tx.Close()
				if _, err := store.LoadMetadata(scope); err != nil {
					t.Fatal("marked proof refused", err)
				}
				if err := atomicPrivateFile(store.path(scope), original); err != nil {
					t.Fatal(err)
				}
			}
			_, fullErr := store.Load(scope)
			_, metadataErr := store.LoadMetadata(scope)
			if fullErr == nil || metadataErr == nil || fullErr.Error() != metadataErr.Error() {
				t.Fatal("metadata lost full reader's refusal", fullErr, metadataErr)
			}
			if change == "migration-pending" && !errors.Is(metadataErr, ErrMigrationPending) {
				t.Fatal(metadataErr)
			}
			if change == "missing-database" && errors.Is(metadataErr, ErrMigrationPending) {
				t.Fatal("database loss became migration")
			}
		})
	}
}

func TestRetryMetadataLegacyKeepsSnapshotsWithoutMigration(t *testing.T) {
	for _, schema := range []int{1, 2} {
		store, scope := metadataFixture(t, 1)
		state := New(scope)
		state.Schema = schema
		fillRetention(&state, "active", 2)
		data, _ := json.Marshal(state)
		if err := atomicPrivateFile(store.path(scope), data); err != nil {
			t.Fatal(err)
		}
		loaded, err := store.LoadMetadata(scope)
		if err != nil || loaded.EvidenceRevision() != -1 || !reflect.DeepEqual(state, loaded) {
			t.Fatal("legacy state changed", err)
		}
		unchanged, err := os.ReadFile(store.path(scope))
		if err != nil || string(unchanged) != string(data) {
			t.Fatal("passive read migrated state", err)
		}
	}
}
