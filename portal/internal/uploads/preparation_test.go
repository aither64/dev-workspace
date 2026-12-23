package uploads

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
)

func preparationFixture(t *testing.T) (*Store, *Backend, conversation.Upload) {
	t.Helper()
	store, _ := fixture(t)
	scope, err := store.NewDraft(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	backend := &Backend{Store: store, ScopeID: scope.ID, BaseURL: "/uploads/draft"}
	return store, backend, create(t, backend, "input.txt", []byte("data"))
}

func TestPreparationUploadValidationCompactionDoesNotClaim(t *testing.T) {
	store, backend, file := preparationFixture(t)
	ctx := context.Background()
	id := "00000000-0000-4000-8000-000000000001"
	ids := []string{file.ID}
	unused, err := store.NewDraft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	readCatalog := func() catalog {
		t.Helper()
		encoded, err := os.ReadFile(filepath.Join(store.Directory, "catalog.json"))
		if err != nil {
			t.Fatal(err)
		}
		var data catalog
		if err := json.Unmarshal(encoded, &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := readCatalog()
	if _, exists := before.Scopes[unused.ID]; !exists || len(before.Submissions) != 0 {
		t.Fatal("fixture must have an unused scope and no submissions")
	}
	now := store.Now().Add(8 * 24 * time.Hour)
	store.Now = func() time.Time { return now }
	// No intervening transaction: validation must itself save real compaction.
	if err := store.ValidatePreparation(ctx, id, backend.ScopeID, " raw prompt ", ids); err != nil {
		t.Fatal(err)
	}
	validated := readCatalog()
	if _, exists := validated.Scopes[unused.ID]; exists {
		t.Fatal("validation did not persist unrelated expired-scope compaction")
	}
	if len(validated.Submissions) != 0 {
		t.Fatal("validation persisted ownership before the preparation intent")
	}
	if !validated.Files[file.ID].Updated.Equal(before.Files[file.ID].Updated) {
		t.Fatal("validation persisted a selected-file timestamp update")
	}
	content, err := os.ReadFile(store.filePath(validated.Files[file.ID], false))
	if err != nil || string(content) != "data" {
		t.Fatalf("selected bytes=%q, %v", content, err)
	}
	// Validation leaves the scope editable, including upload and deletion.
	extra := create(t, backend, "editable.txt", []byte("more"))
	if err := backend.Delete(ctx, extra.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Complete(ctx, file.ID); err != nil {
		t.Fatal(err)
	}
	wire, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", ids)
	if err != nil {
		t.Fatal(err)
	}
	claimed := readCatalog()
	entry := claimed.Submissions[backend.ScopeID+"/initial/preparation:"+id]
	if len(claimed.Submissions) != 1 || entry.Scope != backend.ScopeID || entry.Kind != "initial" ||
		entry.Attempt != "preparation:"+id || entry.Text != " raw prompt " || entry.Wire != wire ||
		entry.State != "pending" || len(entry.Files) != 1 || entry.Files[0] != file.ID ||
		!claimed.Files[file.ID].Updated.Equal(now) {
		t.Fatalf("claim did not install exact ownership: %#v", entry)
	}
	if err := store.ValidatePreparation(ctx, id, backend.ScopeID, " raw prompt ", ids); err != nil {
		t.Fatal(err)
	}
	again, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", ids)
	if err != nil || again != wire {
		t.Fatalf("claim replay=%q, %v", again, err)
	}
	status(t, store.ValidatePreparation(ctx, id, backend.ScopeID, "changed", ids), 409)
	otherID := "00000000-0000-4000-8000-000000000002"
	status(t, store.ValidatePreparation(ctx, otherID, backend.ScopeID, " raw prompt ", ids), 409)
	_, err = store.ClaimPreparation(ctx, otherID, backend.ScopeID, " raw prompt ", ids)
	status(t, err, 409)
	status(t, backend.Delete(ctx, file.ID, true), 409)
}

func TestPreparationUploadClaimPinsAndBlocksEveryMutation(t *testing.T) {
	store, backend, file := preparationFixture(t)
	ctx := context.Background()
	id := "00000000-0000-4000-8000-000000000001"
	wire, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", []string{file.ID})
	if err != nil || wire != again {
		t.Fatalf("claim replay = %q, %v", again, err)
	}
	_, err = store.ClaimPreparation(ctx, id, backend.ScopeID, "raw prompt", []string{file.ID})
	status(t, err, 409)
	_, err = store.ClaimPreparation(ctx, "00000000-0000-4000-8000-000000000002", backend.ScopeID, " raw prompt ", []string{file.ID})
	status(t, err, 409)
	newID, _ := newID()
	_, err = backend.Create(ctx, conversation.UploadRequest{ClientID: newID, Name: "other.txt", Size: 1})
	status(t, err, 409)
	_, err = backend.Append(ctx, file.ID, 0, hash([]byte("data")), bytes.NewReader([]byte("data")))
	status(t, err, 409)
	_, err = backend.Complete(ctx, file.ID)
	status(t, err, 409)
	status(t, backend.Delete(ctx, file.ID, true), 409)
	for _, kind := range []string{"initial", "message", "queue"} {
		_, err = backend.Prepare(ctx, kind, "other", "new", []string{file.ID})
		status(t, err, 409)
	}
	store.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if err := store.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := backend.Status(ctx, file.ID)
	if err != nil || view.State != "ready" {
		t.Fatalf("accepted input collected: %#v, %v", view, err)
	}
	// This checks the current strict schema-1 reader. Exact baseline execution
	// belongs to test/preparation_compatibility.sh, not this unit test.
	encoded, err := os.ReadFile(filepath.Join(store.Directory, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var data catalog
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&data); err != nil || data.Schema != 1 {
		t.Fatalf("schema-1 compatibility: %v", err)
	}
	entry := data.Submissions[backend.ScopeID+"/initial/preparation:"+id]
	if entry.State != "pending" || data.Scopes[backend.ScopeID].Slug != "" {
		t.Fatal("pre-slug input is not retained by existing pending semantics")
	}
	if err := store.BindPreparation(ctx, id, backend.ScopeID, wire, "dated-name", "epoch"); err != nil {
		t.Fatal(err)
	}
	status(t, store.BindPreparation(ctx, id, backend.ScopeID, wire, "other-name", "epoch"), 409)
	if err := store.BindCreation(ctx, wire, "dated-name", "thread", "epoch"); err != nil {
		t.Fatal(err)
	}
	scope, err := store.Scope(ctx, backend.ScopeID)
	if err != nil || scope.Draft || scope.Thread != "thread" {
		t.Fatalf("ownership transfer: %#v %v", scope, err)
	}
	if _, err := backend.Prepare(ctx, "message", "after", "next", nil); err != nil {
		t.Fatal(err)
	}
}

func TestPreparationUploadConcurrentClaimsHaveOneOwner(t *testing.T) {
	store, backend, file := preparationFixture(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, id := range []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, err := store.ClaimPreparation(context.Background(), id, backend.ScopeID, "same", []string{file.ID})
			results <- err
		}(id)
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else {
			status(t, err, 409)
		}
	}
	if winners != 1 {
		t.Fatalf("claim winners=%d", winners)
	}
}

func TestPreparationUploadEmptySelectionDoesNotClaim(t *testing.T) {
	store, backend, _ := preparationFixture(t)
	if _, err := store.ClaimPreparation(context.Background(), "00000000-0000-4000-8000-000000000001", backend.ScopeID, "plain", nil); err != nil {
		t.Fatal(err)
	}
	id, _ := newID()
	if _, err := backend.Create(context.Background(), conversation.UploadRequest{ClientID: id, Name: "still-editable", Size: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestPreparationUploadCompetingStateIsRetainedForRecovery(t *testing.T) {
	store, backend, file := preparationFixture(t)
	id := "00000000-0000-4000-8000-000000000001"
	ctx := context.Background()
	wire, err := store.ClaimPreparation(ctx, id, backend.ScopeID, "raw", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	// An older writer can add this unchanged schema-1 initial submission. The
	// isolated baseline fixture exercises the real preceding implementation.
	if err := store.transaction(ctx, func(data *catalog) (bool, error) {
		data.Submissions[backend.ScopeID+"/initial/old-writer"] = submission{Scope: backend.ScopeID, Kind: "initial", Attempt: "old-writer", Text: "competing", Wire: "competing", Files: []string{file.ID}, State: "prepared"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = store.ClaimPreparation(ctx, id, backend.ScopeID, "raw", []string{file.ID})
	status(t, err, 409)
	status(t, store.BindPreparation(ctx, id, backend.ScopeID, wire, "dated-name", "epoch"), 409)
	status(t, store.BindCreation(ctx, wire, "dated-name", "thread", "epoch"), 409)
	if view, err := backend.Status(ctx, file.ID); err != nil || view.State != "ready" {
		t.Fatal("conflict removed selected file")
	}
}

func TestPreparationUploadPublishedClaimReplayConfirmsDurability(t *testing.T) {
	store, backend, file := preparationFixture(t)
	ctx := context.Background()
	id := "00000000-0000-4000-8000-000000000001"
	fail := true
	store.directorySync = func(directory string) error {
		if fail {
			return errors.New("injected post-rename catalog sync")
		}
		dir, err := os.Open(directory)
		if err != nil {
			return err
		}
		defer dir.Close()
		return dir.Sync()
	}
	for n := 0; n < 2; n++ {
		_, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", []string{file.ID})
		if !errors.Is(err, ErrPersistenceUnconfirmed) {
			t.Fatalf("claim=%v", err)
		}
		encoded, err := os.ReadFile(filepath.Join(store.Directory, "catalog.json"))
		var data catalog
		if err != nil || json.Unmarshal(encoded, &data) != nil || data.Submissions[backend.ScopeID+"/initial/preparation:"+id].State != "pending" {
			t.Fatalf("published claim absent: %s %v", encoded, err)
		}
		if _, err := os.Stat(store.filePath(data.Files[file.ID], false)); err != nil {
			t.Fatalf("selected bytes released=%v", err)
		}
	}
	store.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if err := store.Collect(ctx); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("collector did not abort=%v", err)
	}
	// A surviving pending record also needs confirmation without process-local
	// uncertainty knowledge; unchanged lookup alone cannot establish durability.
	store.catalogUnconfirmed.Store(false)
	if _, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", []string{file.ID}); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("unchanged replay=%v", err)
	}
	fail = false
	wire, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", []string{file.ID})
	if err != nil || wire == "" {
		t.Fatalf("confirmed claim=%q %v", wire, err)
	}
	again, err := store.ClaimPreparation(ctx, id, backend.ScopeID, " raw prompt ", []string{file.ID})
	if err != nil || again != wire {
		t.Fatalf("confirmed replay=%q %v", again, err)
	}
	if err := store.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := backend.Status(ctx, file.ID)
	if err != nil || view.State != "ready" {
		t.Fatalf("retention=%#v %v", view, err)
	}
	status(t, backend.Delete(ctx, file.ID, true), 409)
}

func boundPreparationClaim(t *testing.T, raw string) (*Store, PreparationClaim) {
	t.Helper()
	ctx := t.Context()
	store, backend, one := preparationFixture(t)
	two := create(t, backend, "second\".txt", []byte("second"))
	claim := PreparationClaim{
		RequestID: "00000000-0000-4000-8000-000000000001",
		ScopeID:   backend.ScopeID, OriginalText: raw, FileIDs: []string{one.ID, two.ID},
		Slug: "2026-12-11-prepared", Epoch: hash([]byte("retained deletion history")),
	}
	wire, err := store.ClaimPreparation(ctx, claim.RequestID, claim.ScopeID, raw, claim.FileIDs)
	if err != nil {
		t.Fatal(err)
	}
	claim.Wire = wire
	if _, err := store.ReadPreparationClaim(ctx, claim); err == nil {
		t.Fatal("unbound original claim was accepted")
	}
	if err := store.BindPreparation(ctx, claim.RequestID, claim.ScopeID, wire, claim.Slug, claim.Epoch); err != nil {
		t.Fatal(err)
	}
	return store, claim
}

func TestReadPreparationClaimColdPreservesSavedWireAndCatalog(t *testing.T) {
	for name, raw := range map[string]string{
		"raw-prompt":       " \tprompt with trailing space \t",
		"attachments-only": "",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store, claim := boundPreparationClaim(t, raw)
			if _, err := store.NewDraft(ctx); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(store.Directory, store.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			restarted.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
			restarted.directorySync = func(string) error {
				t.Fatal("read attempted to confirm catalog persistence")
				return nil
			}
			path := filepath.Join(store.Directory, "catalog.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			beforeInfo, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				got, err := restarted.ReadPreparationClaim(ctx, claim)
				if err != nil || got.Wire != claim.Wire || len(got.Files) != 2 {
					t.Fatalf("read claim = %+v, %v", got, err)
				}
				for i, file := range got.Files {
					if file.ID != claim.FileIDs[i] || file.Path != filepath.Join(store.Directory, "files", file.ID, "file.txt") ||
						file.Size != []int64{4, 6}[i] {
						t.Fatalf("unexpected ordered file %d: %+v", i, file)
					}
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("catalog changed: %v", err)
			}
			afterInfo, err := os.Stat(path)
			if err != nil || !os.SameFile(beforeInfo, afterInfo) || !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
				t.Fatalf("read replaced or updated the original catalog: %v", err)
			}
			if raw != "" {
				claim.OriginalText = "prompt with trailing space"
				_, err := restarted.ReadPreparationClaim(ctx, claim)
				status(t, err, 409)
			}
		})
	}
}

func TestReadPreparationClaimRejectsMismatchedOrLostOwnership(t *testing.T) {
	t.Run("identity and order", func(t *testing.T) {
		store, original := boundPreparationClaim(t, " raw ")
		for name, change := range map[string]func(*PreparationClaim){
			"request": func(c *PreparationClaim) { c.RequestID = "00000000-0000-4000-8000-000000000002" },
			"scope":   func(c *PreparationClaim) { c.ScopeID = "00000000-0000-4000-8000-000000000003" },
			"raw":     func(c *PreparationClaim) { c.OriginalText = "raw" },
			"wire":    func(c *PreparationClaim) { c.Wire += "\n" },
			"order":   func(c *PreparationClaim) { c.FileIDs = []string{c.FileIDs[1], c.FileIDs[0]} },
			"repeat":  func(c *PreparationClaim) { c.FileIDs = []string{c.FileIDs[0], c.FileIDs[0]} },
			"slug":    func(c *PreparationClaim) { c.Slug = "other-destination" },
			"epoch":   func(c *PreparationClaim) { c.Epoch = hash(nil) },
		} {
			t.Run(name, func(t *testing.T) {
				claim := original
				change(&claim)
				got, err := store.ReadPreparationClaim(t.Context(), claim)
				status(t, err, 409)
				if got.Wire != "" || len(got.Files) != 0 {
					t.Fatal("mismatched claim returned wire or paths")
				}
			})
		}
	})
	for _, reason := range []string{"removed", "adopted by Codex", "competing", "disk missing", "mode", "size", "symlink", "nonexact saved paths", "unconfirmed"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			store, claim := boundPreparationClaim(t, " raw ")
			id := claim.FileIDs[0]
			path := filepath.Join(store.Directory, "files", id, "file.txt")
			var err error
			switch reason {
			case "removed":
				err = store.RemoveSession(ctx, claim.Slug, "", claim.Epoch)
			case "adopted by Codex":
				err = store.BindCreation(ctx, claim.Wire, claim.Slug, "codex-thread", claim.Epoch)
			case "competing":
				err = store.transaction(ctx, func(data *catalog) (bool, error) {
					data.Submissions[claim.ScopeID+"/initial/competitor"] = submission{
						Scope: claim.ScopeID, Kind: "initial", Attempt: "competitor", State: "pending",
					}
					return true, nil
				})
			case "disk missing":
				err = os.Remove(path)
			case "mode":
				err = os.Chmod(path, 0600)
			case "size":
				err = errors.Join(os.Remove(path), os.WriteFile(path, []byte("different size"), 0400))
			case "symlink":
				other := filepath.Join(t.TempDir(), "other")
				err = errors.Join(os.WriteFile(other, []byte("data"), 0400), os.Remove(path), os.Symlink(other, path))
			case "nonexact saved paths":
				claim.Wire = strings.Replace(claim.Wire, path, filepath.Join(store.Directory, "files", "other.txt"), 1)
				err = store.transaction(ctx, func(data *catalog) (bool, error) {
					key := claim.ScopeID + "/initial/preparation:" + claim.RequestID
					entry := data.Submissions[key]
					entry.Wire = claim.Wire
					data.Submissions[key] = entry
					return true, nil
				})
			case "unconfirmed":
				store.catalogUnconfirmed.Store(true)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.ReadPreparationClaim(ctx, claim)
			if reason == "unconfirmed" {
				if !errors.Is(err, ErrPersistenceUnconfirmed) {
					t.Fatalf("unconfirmed binding read = %v", err)
				}
			} else {
				status(t, err, 409)
			}
			if got.Wire != "" || len(got.Files) != 0 {
				t.Fatal("unproved claim returned wire or paths")
			}
		})
	}
}

func TestReadPreparationClaimTextOnlyDoesNotCreateStore(t *testing.T) {
	root := t.TempDir()
	store, err := New(filepath.Join(root, "absent"), filepath.Join(root, "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	claim := PreparationClaim{
		RequestID:    "00000000-0000-4000-8000-000000000001",
		OriginalText: "\u00a0  original prompt \t",
		Wire:         "original prompt", Slug: "2026-12-11-prepared", Epoch: hash(nil),
	}
	if got, err := store.ReadPreparationClaim(t.Context(), claim); err != nil || got.Wire != claim.Wire || len(got.Files) != 0 {
		t.Fatalf("text-only = %+v, %v", got, err)
	}
	claim.Wire = claim.OriginalText
	_, err = store.ReadPreparationClaim(t.Context(), claim)
	status(t, err, 409)
	claim.ScopeID = "00000000-0000-4000-8000-000000000002"
	claim.FileIDs = []string{"00000000-0000-4000-8000-000000000003"}
	if _, err := store.ReadPreparationClaim(t.Context(), claim); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing attachment catalog = %v", err)
	}
	if _, err := os.Stat(store.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read created upload storage: %v", err)
	}
}

func TestReadPreparationClaimSharesExistingCatalogLock(t *testing.T) {
	store, claim := boundPreparationClaim(t, "")
	lock, err := store.lockCatalog(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := store.ReadPreparationClaim(ctx, claim); err != nil {
		t.Fatalf("shared reader blocked another reader: %v", err)
	}
	lock.Close()

	lock, err = store.lockCatalog(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	waiter, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := store.ReadPreparationClaim(waiter, claim); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read ignored existing writer: %v", err)
	}
}

func TestUploadCustodyPreparationConfirmsVisibleBinding(t *testing.T) {
	writer, uploads, file := preparationFixture(t)
	ctx := t.Context()
	claim := PreparationClaim{
		RequestID: "00000000-0000-4000-8000-000000000001",
		ScopeID:   uploads.ScopeID, OriginalText: " original caption ", FileIDs: []string{file.ID},
		Slug: "2026-12-11-prepared", Epoch: hash([]byte("retained preparation epoch")),
	}
	wire, err := writer.ClaimPreparation(ctx, claim.RequestID, claim.ScopeID, claim.OriginalText, claim.FileIDs)
	if err != nil {
		t.Fatal(err)
	}
	claim.Wire = wire
	path := writer.filePath(fileRecord{ID: file.ID, Name: file.Name}, false)
	testUploadCustodyUnconfirmedRename(t, writer, path, func() error {
		return writer.BindPreparation(ctx, claim.RequestID, claim.ScopeID, claim.Wire, claim.Slug, claim.Epoch)
	}, func(store *Store, ctx context.Context) (*UploadClaimProof, error) {
		return store.VerifyPreparationClaim(ctx, claim, "")
	})
}

func TestUploadCustodyPreparationBoundDraftAndAdoptedThread(t *testing.T) {
	store, claim := boundPreparationClaim(t, "  original caption  ")
	ctx := t.Context()
	if _, err := store.NewDraft(ctx); err != nil {
		t.Fatal(err)
	}
	cold, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	cold.UploadLimits = store.UploadLimits
	check, err := cold.VerifyPreparationClaim(ctx, claim, "")
	if err != nil || check == nil || check.Recheck(ctx) != nil {
		t.Fatalf("bound draft proof = %v", err)
	}
	const thread = "adopted-thread"
	if err := store.BindCreation(ctx, claim.Wire, claim.Slug, thread, claim.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := check.Recheck(ctx); !errors.Is(err, ErrUploadCustody) {
		t.Fatalf("draft proof survived adoption: %v", err)
	}
	for _, crossed := range []string{"", "different-thread"} {
		if check, err := cold.VerifyPreparationClaim(ctx, claim, crossed); check != nil || !errors.Is(err, ErrUploadCustody) {
			t.Fatalf("crossed preparation phase or thread: %v", err)
		}
	}
	if check, err := cold.VerifyPreparationClaim(ctx, claim, thread); err != nil || check == nil || check.Recheck(ctx) != nil {
		t.Fatalf("adopted claim proof = %v", err)
	}
}

func TestUploadCustodyPreparationHoldsLegacyAndChangedBytes(t *testing.T) {
	for _, fault := range []string{"legacy", "chunk order", "incompatible geometry", "equal length rewrite", "symlink", "unconfirmed catalog"} {
		t.Run(fault, func(t *testing.T) {
			store, claim := boundPreparationClaim(t, "")
			ctx := t.Context()
			cold, err := New(store.Directory, store.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			cold.UploadLimits = store.UploadLimits
			check, err := cold.VerifyPreparationClaim(ctx, claim, "")
			if err != nil || check == nil {
				t.Fatalf("initial proof = %v", err)
			}
			path := filepath.Join(store.Directory, "files", claim.FileIDs[1], "file.txt")
			want := ErrUploadCustody
			switch fault {
			case "legacy", "chunk order":
				if err := store.transaction(ctx, func(data *catalog) (bool, error) {
					record := data.Files[claim.FileIDs[1]]
					if fault == "legacy" {
						record.Checksums = nil
					} else {
						record.Checksums[0], record.Checksums[1] = record.Checksums[1], record.Checksums[0]
					}
					data.Files[record.ID] = record
					return true, nil
				}); err != nil {
					t.Fatal(err)
				}
			case "incompatible geometry":
				cold.UploadLimits.ChunkBytes = 3
			case "equal length rewrite":
				if err := os.Chmod(path, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("edited"), 0400); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0400); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Fatal(err)
				}
			case "unconfirmed catalog":
				cold.catalogUnconfirmed.Store(true)
				want = ErrPersistenceUnconfirmed
			}
			catalogPath := filepath.Join(store.Directory, "catalog.json")
			before, err := os.ReadFile(catalogPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := check.Recheck(ctx); !errors.Is(err, want) {
				t.Fatalf("saved custody proof survived %s: %v", fault, err)
			}
			if check, err := cold.VerifyPreparationClaim(ctx, claim, ""); check != nil || !errors.Is(err, want) {
				t.Fatalf("new proof survived %s: %v", fault, err)
			}
			after, err := os.ReadFile(catalogPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("custody verification rewrote catalog")
			}
			if fault == "legacy" {
				got, err := cold.ReadPreparationClaim(ctx, claim)
				if err != nil || got.Wire != claim.Wire {
					t.Fatalf("ordinary cold claim rejected legacy file: %v", err)
				}
			}
		})
	}
}
