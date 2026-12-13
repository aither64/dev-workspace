package uploads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"golang.org/x/sys/unix"
)

func fixture(t *testing.T) (*Store, *Backend) {
	t.Helper()
	root := t.TempDir()
	store, err := New(filepath.Join(root, "state"), filepath.Join(root, "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	store.MinFreeBytes = 0
	store.UploadLimits = conversation.UploadLimits{FileBytes: 64, PromptBytes: 64, SessionBytes: 96, WorkspaceBytes: 128, ChunkBytes: 4, Files: 10}
	scope, err := store.SessionScope(context.Background(), "example", "thread", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	return store, &Backend{Store: store, ScopeID: scope.ID, BaseURL: "/uploads/s-example", CheckIdle: func(context.Context, []Scope) error { return nil }}
}
func create(t *testing.T, backend *Backend, name string, data []byte) conversation.Upload {
	t.Helper()
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	file, err := backend.Create(context.Background(), conversation.UploadRequest{ClientID: id, Name: name, Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	for offset := 0; offset < len(data); offset += int(backend.Limits().ChunkBytes) {
		chunk := data[offset:min(len(data), offset+int(backend.Limits().ChunkBytes))]
		file, err = backend.Append(context.Background(), file.ID, int64(offset), hash(chunk), bytes.NewReader(chunk))
		if err != nil {
			t.Fatal(err)
		}
	}
	file, err = backend.Complete(context.Background(), file.ID)
	if err != nil {
		t.Fatal(err)
	}
	return file
}
func hash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func status(t *testing.T, err error, want int) {
	t.Helper()
	var target *conversation.UploadError
	if !errors.As(err, &target) || target.Status != want {
		t.Fatalf("error=%v, want status %d", err, want)
	}
}

func TestDefaultPromptFilesSubmissionAndPreparation(t *testing.T) {
	store, backend := fixture(t)
	store.UploadLimits = DefaultLimits()
	if backend.Limits().Files != 50 {
		t.Fatalf("default prompt files=%d", backend.Limits().Files)
	}
	ctx := context.Background()
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = create(t, backend, fmt.Sprintf("file-%02d.txt", i), []byte("x")).ID
	}
	for _, kind := range []string{"send", "steer", "queue"} {
		t.Run(kind, func(t *testing.T) {
			attempt, _ := newID()
			_, err := backend.Prepare(ctx, kind, attempt, "prompt", ids)
			status(t, err, 400)
			wire, err := backend.Prepare(ctx, kind, attempt, "prompt", ids[:50])
			if err != nil || strings.Count(wire, `"name":`) != 50 {
				t.Fatalf("50-file submission: %v, references=%d", err, strings.Count(wire, `"name":`))
			}
			again, err := backend.Prepare(ctx, kind, attempt, "prompt", ids[:50])
			if err != nil || again != wire {
				t.Fatal("submission replay changed wire text", err)
			}
		})
	}
	draft, err := store.NewDraft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	draftBackend := &Backend{Store: store, ScopeID: draft.ID}
	for i := range ids {
		ids[i] = create(t, draftBackend, fmt.Sprintf("draft-%02d.txt", i), []byte("x")).ID
	}
	requestID, _ := newID()
	status(t, store.ValidatePreparation(ctx, requestID, draft.ID, "prompt", ids), 400)
	if err := store.ValidatePreparation(ctx, requestID, draft.ID, "prompt", ids[:50]); err != nil {
		t.Fatal(err)
	}
	wire, err := store.ClaimPreparation(ctx, requestID, draft.ID, "prompt", ids[:50])
	if err != nil || strings.Count(wire, `"name":`) != 50 {
		t.Fatal("50-file preparation claim", err)
	}
	again, err := store.ClaimPreparation(ctx, requestID, draft.ID, "prompt", ids[:50])
	if err != nil || again != wire {
		t.Fatal("preparation replay changed wire text", err)
	}
}

func TestDefaultPromptFilesRetainsByteAndReferenceBounds(t *testing.T) {
	store, backend := fixture(t)
	store.UploadLimits = DefaultLimits()
	ids := []string{create(t, backend, "first.txt", []byte("ab")).ID, create(t, backend, "second.txt", []byte("cd")).ID}
	store.UploadLimits.PromptBytes = 3
	_, err := backend.Prepare(context.Background(), "send", "byte-bound", "", ids)
	status(t, err, 413)
	store.UploadLimits = DefaultLimits()
	ids = nil
	for i := 0; i < 50; i++ {
		ids = append(ids, create(t, backend, fmt.Sprintf("%02d-%s.txt", i, strings.Repeat("\\", 240)), nil).ID)
	}
	_, err = backend.Prepare(context.Background(), "send", "reference-bound", "", ids)
	status(t, err, 413)
	if !strings.Contains(err.Error(), "references exceed the prompt limit") {
		t.Fatalf("wrong reference-bound failure: %v", err)
	}
}

func TestChunkRecoveryAndImmutableCompletion(t *testing.T) {
	store, backend := fixture(t)
	ctx := context.Background()
	id, _ := newID()
	file, err := backend.Create(ctx, conversation.UploadRequest{ClientID: id, Name: "test.log", Size: 6})
	if err != nil {
		t.Fatal(err)
	}
	again, err := backend.Create(ctx, conversation.UploadRequest{ClientID: id, Name: "test.log", Size: 6})
	if err != nil || again.ID != file.ID {
		t.Fatal("creation retry changed identity", err)
	}
	_, err = backend.Append(ctx, file.ID, 0, hash([]byte("wrong")), bytes.NewReader([]byte("abcd")))
	status(t, err, 400)
	file, err = backend.Append(ctx, file.ID, 0, hash([]byte("abcd")), bytes.NewReader([]byte("abcd")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Append(ctx, file.ID, 0, hash([]byte("abcd")), bytes.NewReader([]byte("abcd")))
	status(t, err, 409)
	// Simulate an interrupted append whose bytes reached disk but whose offset
	// did not become durable. A restarted store must use the recorded offset.
	record := fileRecord{ID: file.ID, Name: file.Name}
	f, err := os.OpenFile(store.filePath(record, true), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("uncommitted")
	f.Close()
	restarted, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	restarted.UploadLimits = store.UploadLimits
	backend.Store = restarted
	file, err = backend.Status(ctx, file.ID)
	if err != nil || file.Offset != 4 {
		t.Fatal(file, err)
	}
	_, err = backend.Complete(ctx, file.ID)
	status(t, err, 409)
	_, err = backend.Append(ctx, file.ID, 4, hash([]byte("ef")), bytes.NewReader([]byte("ef")))
	if err != nil {
		t.Fatal(err)
	}
	file, err = backend.Complete(ctx, file.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backend.Complete(ctx, file.ID); err != nil {
		t.Fatal(err)
	}
	content, err := backend.Open(ctx, file.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := io.ReadAll(content.File)
	content.File.Close()
	if string(result) != "abcdef" {
		t.Fatalf("data=%q", result)
	}
	_, err = backend.Append(ctx, file.ID, 6, hash([]byte("x")), bytes.NewReader([]byte("x")))
	status(t, err, 409)
}

func TestPromptAssociationRetryDeletionAndFork(t *testing.T) {
	store, backend := fixture(t)
	ctx := context.Background()
	file := create(t, backend, "input.txt", []byte("hello"))
	attempt, _ := newID()
	wire, err := backend.Prepare(ctx, "send", attempt, "", []string{file.ID})
	if err != nil || !bytes.Contains([]byte(wire), []byte(store.Directory)) {
		t.Fatal(wire, err)
	}
	_, err = backend.Prepare(ctx, "send", attempt, "different", []string{file.ID})
	status(t, err, 409)
	err = backend.Delete(ctx, file.ID, true)
	status(t, err, 409)
	transcript := codex.Transcript{Entries: []codex.TranscriptEntry{{Kind: "userMessage", ItemID: "item", ClientUserMessageID: attempt, Text: wire, ClientUserMessageDigest: "unchanged"}}}
	if err = backend.ObserveTranscript(ctx, &transcript); err != nil {
		t.Fatal(err)
	}
	entry := transcript.Entries[0]
	if entry.Text != wire || entry.ClientUserMessageDigest != "unchanged" || entry.DisplayText == nil || *entry.DisplayText != "" || len(entry.Attachments) != 1 {
		t.Fatal(entry)
	}
	child, err := store.SessionScope(ctx, "child", "child-thread", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Fork(ctx, "thread", child, transcript.Entries); err != nil {
		t.Fatal(err)
	}
	childBackend := &Backend{Store: store, ScopeID: child.ID, BaseURL: "/uploads/s-child", CheckIdle: backend.CheckIdle}
	inherited, err := childBackend.Open(ctx, file.ID)
	if err != nil {
		t.Fatal(err)
	}
	inherited.File.Close()
	err = backend.Delete(ctx, file.ID, false)
	status(t, err, 409)
	backend.CheckIdle = func(_ context.Context, refs []Scope) error {
		if len(refs) != 2 {
			t.Fatalf("references=%d", len(refs))
		}
		return problem(409, "busy")
	}
	status(t, backend.Delete(ctx, file.ID, true), 409)
	backend.CheckIdle = childBackend.CheckIdle
	if err = backend.Delete(ctx, file.ID, true); err != nil {
		t.Fatal(err)
	}
	deleted, err := childBackend.Status(ctx, file.ID)
	if err != nil || deleted.State != "deleted" {
		t.Fatal(deleted, err)
	}
	if _, err = os.Stat(store.filePath(fileRecord{ID: file.ID, Name: file.Name}, false)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted bytes remain", err)
	}
	retry, err := backend.Prepare(ctx, "send", attempt, "", []string{file.ID})
	if err != nil || retry != wire {
		t.Fatal("receipt retry lost original text", err)
	}
}

func TestQuotasAreReservedAcrossConcurrentRequests(t *testing.T) {
	store, backend := fixture(t)
	ctx := context.Background()
	store.UploadLimits.FileBytes = 64
	var wg sync.WaitGroup
	results := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, _ := newID()
			_, err := backend.Create(ctx, conversation.UploadRequest{ClientID: id, Name: "large", Size: 48})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else {
			status(t, err, 413)
		}
	}
	if accepted != 2 {
		t.Fatalf("accepted=%d", accepted)
	}
	other, _ := store.NewDraft(ctx)
	otherBackend := &Backend{Store: store, ScopeID: other.ID}
	id, _ := newID()
	_, err := otherBackend.Create(ctx, conversation.UploadRequest{ClientID: id, Name: "over-workspace", Size: 48})
	status(t, err, 413)
	store.MinFreeBytes = ^uint64(0) / 2
	id, _ = newID()
	_, err = otherBackend.Create(ctx, conversation.UploadRequest{ClientID: id, Name: "disk", Size: 1})
	status(t, err, 507)
}

func TestRefusedQueueAttachmentCanBeDiscardedOrSentDirectly(t *testing.T) {
	for _, direct := range []bool{false, true} {
		_, backend := fixture(t)
		ctx := context.Background()
		file := create(t, backend, "document.txt", []byte("hello"))
		ids := []string{file.ID}
		wire, err := backend.Prepare(ctx, "queue", "queue-id", "read this", ids)
		if err != nil {
			t.Fatal(err)
		}
		if err := backend.ReleaseRefusedQueue(ctx, "queue-id", "other input"); err == nil {
			t.Fatal("wrong wire accepted")
		}
		status(t, backend.Delete(ctx, file.ID, false), 409)
		for i := 0; i < 2; i++ {
			if err := backend.ReleaseRefusedQueue(ctx, "queue-id", wire); err != nil {
				t.Fatal(err)
			}
		}
		if direct {
			message, err := backend.Prepare(ctx, "send", "new-id", "read this", ids)
			if err != nil {
				t.Fatal(err)
			}
			transcript := codex.Transcript{Entries: []codex.TranscriptEntry{{Kind: "userMessage", ItemID: "user-item", Text: message, ClientUserMessageID: "new-id"}}}
			if err := backend.ObserveTranscript(ctx, &transcript); err != nil {
				t.Fatal(err)
			}
			backend.CheckIdle = func(context.Context, []Scope) error { return nil }
		}
		if err := backend.Delete(ctx, file.ID, direct); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExpirationScopeIsolationAndExplicitSessionRemoval(t *testing.T) {
	store, backend := fixture(t)
	ctx := context.Background()
	empty := create(t, backend, "empty", nil)
	sent := create(t, backend, "same-name", []byte("sent"))
	draft := create(t, backend, "same-name", []byte("temp"))
	outsider, _ := store.NewDraft(ctx)
	foreign := &Backend{Store: store, ScopeID: outsider.ID}
	_, err := foreign.Status(ctx, sent.ID)
	status(t, err, 404)
	attempt, _ := newID()
	wire, err := backend.Prepare(ctx, "queue", attempt, "Use input", []string{sent.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	store.Now = func() time.Time { return now.Add(8 * 24 * time.Hour) }
	if err = store.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{empty.ID, draft.ID} {
		file, err := backend.Status(ctx, id)
		if err == nil && file.State != "deleted" {
			t.Fatal("draft did not expire")
		}
	}
	file, _ := backend.Status(ctx, sent.ID)
	if file.State != "ready" {
		t.Fatal("pending submission expired")
	}
	queue := []codex.QueueEntry{{ID: "queue", Text: wire, ClientUserMessageID: attempt}}
	if err = backend.ObserveQueue(ctx, queue); err != nil {
		t.Fatal(err)
	}
	if err = backend.QueueDeleted(ctx, "queue"); err != nil {
		t.Fatal(err)
	}
	if err = store.RemoveSession(ctx, "example", "different-thread", "epoch"); err != nil {
		t.Fatal(err)
	}
	// Reuse of a slug cannot make the old scope own the replacement thread.
	replacement, _ := store.SessionScope(ctx, "example", "replacement", "new-epoch")
	if replacement.ID == backend.ScopeID {
		t.Fatal("scope was reused")
	}
	if err = store.RemoveSession(ctx, "example", "thread", "epoch"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Scope(ctx, backend.ScopeID); err == nil {
		t.Fatal("deleted owner still accessible")
	}
}

func TestInitialDraftExpiryAcceptanceAndDeletionEpoch(t *testing.T) {
	store, _ := fixture(t)
	ctx := context.Background()
	draft, _ := store.NewDraft(ctx)
	backend := &Backend{Store: store, ScopeID: draft.ID}
	rejected := create(t, backend, "rejected", []byte("no"))
	if _, err := backend.Prepare(ctx, "initial", "first", "", []string{rejected.ID}); err != nil {
		t.Fatal(err)
	}
	accepted := create(t, backend, "accepted", []byte("yes"))
	wire, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("", []string{accepted.ID}), "", []string{accepted.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.RetainCreations(ctx, map[string][]CreationUploadOwner{wire: {{ReceiptID: "original", Slug: "creating", Epoch: "before"}}}); err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	store.Now = func() time.Time { return now.Add(8 * 24 * time.Hour) }
	if err = store.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	file, err := backend.Status(ctx, rejected.ID)
	if err == nil && file.State != "deleted" {
		t.Fatal("unaccepted initial draft did not expire")
	}
	file, _ = backend.Status(ctx, accepted.ID)
	if file.State != "ready" {
		t.Fatal("accepted initial input expired")
	}
	if err = store.RemoveSession(ctx, "creating", "thread", "other-epoch"); err != nil {
		t.Fatal(err)
	}
	file, _ = backend.Status(ctx, accepted.ID)
	if file.State != "ready" {
		t.Fatal("foreign deletion removed pending creation")
	}
	if err = store.RemoveSession(ctx, "creating", "thread", "before"); err != nil {
		t.Fatal(err)
	}
	if _, err = backend.Status(ctx, accepted.ID); err == nil {
		t.Fatal("deleted draft remained accessible")
	}
}

func TestInitialAdoptionAfterForkAndRestart(t *testing.T) {
	store, _ := fixture(t)
	ctx := context.Background()
	draft, err := store.NewDraft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend := &Backend{Store: store, ScopeID: draft.ID}
	file := create(t, backend, "initial.txt", []byte("input"))
	wire, err := backend.Prepare(ctx, "initial", "creation", "", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	status(t, store.BindCreation(ctx, wire, "source", "source-thread", "epoch"), 409)
	if err := store.AdoptInitial(ctx, digestText(wire), "source", "source-thread", "epoch"); err != nil {
		t.Fatalf("legitimate manifest-only adoption failed: %v", err)
	}
	child, err := store.SessionScope(ctx, "child", "child-thread", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	entries := []codex.TranscriptEntry{{Kind: "userMessage", ItemID: "initial", Text: wire}}
	if err := store.Fork(ctx, "source-thread", child, entries); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.BindCreation(ctx, wire, "source", "source-thread", "epoch"); err != nil {
		t.Fatalf("fork reference prevented original adoption after restart: %v", err)
	}
	status(t, restarted.BindCreation(ctx, wire, "foreign", "foreign-thread", "epoch"), 409)
	for _, scopeID := range []string{draft.ID, child.ID} {
		view := &Backend{Store: restarted, ScopeID: scopeID}
		transcript := codex.Transcript{Entries: append([]codex.TranscriptEntry{}, entries...)}
		if err := view.ObserveTranscript(ctx, &transcript); err != nil {
			t.Fatal(err)
		}
		if len(transcript.Entries[0].Attachments) != 1 || transcript.Entries[0].Attachments[0].ID != file.ID {
			t.Fatal("original or inherited attachment was lost")
		}
	}
}

func TestInitialAttachmentDoesNotRebindToRepeatedText(t *testing.T) {
	_, backend := fixture(t)
	ctx := context.Background()
	file := create(t, backend, "initial.txt", []byte("input"))
	wire, err := backend.Prepare(ctx, "initial", "creation", "", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	initial := codex.TranscriptEntry{Kind: "userMessage", ItemID: "initial", Text: wire}
	transcript := codex.Transcript{Entries: []codex.TranscriptEntry{initial}}
	if err := backend.ObserveTranscript(ctx, &transcript); err != nil {
		t.Fatal(err)
	}
	copy := codex.Transcript{Entries: []codex.TranscriptEntry{{Kind: "userMessage", ItemID: "copy", Text: wire}}}
	if err := backend.ObserveTranscript(ctx, &copy); err != nil {
		t.Fatal(err)
	}
	if len(copy.Entries[0].Attachments) != 0 {
		t.Fatal("repeated text acquired the initial attachment association")
	}
	if _, err := backend.Prepare(ctx, "send", "followup", "", []string{file.ID}); err != nil {
		t.Fatal(err)
	}
	transcript = codex.Transcript{Entries: []codex.TranscriptEntry{
		initial, {Kind: "userMessage", ItemID: "followup-item", ClientUserMessageID: "followup", Text: wire},
	}}
	if err := backend.ObserveTranscript(ctx, &transcript); err != nil {
		t.Fatal(err)
	}
	if err := backend.Delete(ctx, file.ID, true); err != nil {
		t.Fatalf("observed repeated input remained unresolved: %v", err)
	}
}

func TestForkRecoversUnobservedSourceSubmission(t *testing.T) {
	store, backend := fixture(t)
	ctx := context.Background()
	file := create(t, backend, "input", []byte("abcd"))
	attempt, _ := newID()
	wire, err := backend.Prepare(ctx, "send", attempt, "review", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	child, _ := store.SessionScope(ctx, "child", "child-thread", "epoch")
	transcript := codex.Transcript{Entries: []codex.TranscriptEntry{{Kind: "userMessage", ItemID: "inherited", Text: wire}}}
	if err = store.Fork(ctx, "thread", child, transcript.Entries); err != nil {
		t.Fatal(err)
	}
	inherited := &Backend{Store: store, ScopeID: child.ID}
	if err = inherited.ObserveTranscript(ctx, &transcript); err != nil {
		t.Fatal(err)
	}
	if len(transcript.Entries[0].Attachments) != 1 {
		t.Fatal("fork lost attachments before source acknowledgement")
	}
}

func TestCatalogReclaimsExpiredMetadataAfterRestart(t *testing.T) {
	store, backend := fixture(t)
	ctx := context.Background()
	file := create(t, backend, "rejected", []byte("input"))
	if len(file.Checksums) != 0 {
		t.Fatal("completed upload exposed internal chunk hashes")
	}
	if _, err := backend.Prepare(ctx, "initial", "rejected", "", []string{file.ID}); err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	if err := store.transaction(ctx, func(data *catalog) (bool, error) {
		for len(data.Scopes) < maxRecords {
			id, _ := newID()
			data.Scopes[id] = Scope{ID: id, Draft: true, Created: now}
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NewDraft(ctx); err == nil {
		t.Fatal("record admission limit bypassed")
	}
	restarted, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	restarted.Now = func() time.Time { return now.Add(8 * 24 * time.Hour) }
	if err := restarted.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.transaction(ctx, func(data *catalog) (bool, error) {
		if len(data.Files) != 0 || len(data.Submissions) != 0 || len(data.Scopes) != 0 {
			t.Fatalf("obsolete metadata retained: %d files, %d submissions, %d scopes", len(data.Files), len(data.Submissions), len(data.Scopes))
		}
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.NewDraft(ctx); err != nil {
		t.Fatal("capacity not recovered", err)
	}
	backend.Store = restarted
	if _, err := backend.Prepare(ctx, "initial", "rejected", "", []string{file.ID}); err == nil {
		t.Fatal("expired prepared input was replayed")
	}
	if _, err := os.Stat(store.filePath(fileRecord{ID: file.ID, Name: file.Name}, false)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired bytes retained", err)
	}
}

func TestConflictedCreationReleasesDraftAndCanBeRetried(t *testing.T) {
	store, _ := fixture(t)
	ctx := context.Background()
	scope, _ := store.NewDraft(ctx)
	backend := &Backend{Store: store, ScopeID: scope.ID}
	file := create(t, backend, "input", nil)
	wire, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("", []string{file.ID}), "", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RetainCreations(ctx, map[string][]CreationUploadOwner{wire: {{ReceiptID: "original", Slug: "conflict", Epoch: "epoch"}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.RetainCreations(ctx, map[string][]CreationUploadOwner{wire: {{ReceiptID: "original", Slug: "conflict", Epoch: "epoch", Deleted: true}}}); err != nil {
		t.Fatal(err)
	}
	scope, err = store.Scope(ctx, scope.ID)
	if err != nil || scope.Slug != "" {
		t.Fatal("conflicted draft remains bound", scope, err)
	}
	if _, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("", []string{file.ID}), "", []string{file.ID}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Delete(ctx, file.ID, false); err != nil {
		t.Fatal("conflicted file remains pinned", err)
	}
	if _, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("", []string{file.ID}), "", []string{file.ID}); err == nil {
		t.Fatal("removed prepared input replayed")
	}
}

func TestBindCreationPreservesCancelledSubmissionAndUsesBoundClaim(t *testing.T) {
	store, backend, file := preparationFixture(t)
	ctx := t.Context()
	ids := []string{file.ID}
	attempt := DirectCreationAttempt("original", ids)
	wire, err := backend.Prepare(ctx, "initial", attempt, "original", ids)
	if err != nil {
		t.Fatal(err)
	}
	owner := CreationUploadOwner{ReceiptID: "failed", Slug: "old-session", Epoch: "epoch"}
	if err := store.RetainCreations(ctx, map[string][]CreationUploadOwner{wire: {owner}}); err != nil {
		t.Fatal(err)
	}
	owner.Deleted = true
	if err := store.RetainCreations(ctx, map[string][]CreationUploadOwner{wire: {owner}}); err != nil {
		t.Fatal(err)
	}
	status(t, store.BindCreation(ctx, wire, "new-session", "thread", "epoch"), 409)
	requestID := "00000000-0000-4000-8000-000000000221"
	if got, err := store.ClaimPreparation(ctx, requestID, backend.ScopeID, "original", ids); err != nil || got != wire {
		t.Fatalf("new claim for the unchanged wire: %q, %v", got, err)
	}
	if err := store.BindPreparation(ctx, requestID, backend.ScopeID, wire, "new-session", "epoch"); err != nil {
		t.Fatal(err)
	}
	if err := store.BindCreation(ctx, wire, "new-session", "thread", "epoch"); err != nil {
		t.Fatal(err)
	}
	data, err := store.readCatalog(true)
	if err != nil {
		t.Fatal(err)
	}
	if old := data.Submissions[backend.ScopeID+"/initial/"+attempt]; old.State != "cancelled" {
		t.Fatalf("old submission changed: %+v", old)
	}
	if current := data.Submissions[backend.ScopeID+"/initial/preparation:"+requestID]; current.State != "observed" {
		t.Fatalf("current bound preparation was not observed: %+v", current)
	}
}

func TestSessionRemovalRequiresThreadForExistingOwner(t *testing.T) {
	store, backend := fixture(t)
	file := create(t, backend, "input", nil)
	if err := store.RemoveSession(context.Background(), "example", "", "epoch"); err == nil {
		t.Fatal("removal finalized without thread proof")
	}
	content, err := backend.Open(context.Background(), file.ID)
	if err != nil {
		t.Fatal("failed removal changed file", err)
	}
	content.File.Close()
}

func TestMetadataByteLimitRetainsRecoveryHeadroom(t *testing.T) {
	store, uploads := fixture(t)
	ctx := t.Context()
	file := create(t, uploads, "input", []byte("first!"))
	attempt, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := uploads.Prepare(ctx, "send", attempt, "caption", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	newUpload := func(name string) conversation.Upload {
		t.Helper()
		id, err := newID()
		if err != nil {
			t.Fatal(err)
		}
		file, err := uploads.Create(ctx, conversation.UploadRequest{ClientID: id, Name: name, Size: 4})
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	growth, completing := newUpload("growth"), newUpload("completing")
	chunk := []byte("data")
	if _, err := uploads.Append(ctx, completing.ID, 0, hash(chunk), bytes.NewReader(chunk)); err != nil {
		t.Fatal(err)
	}
	// Position the existing history just below the reserve in one write.
	// Retained and in-progress digest bytes both count toward the same cap.
	if err := store.transaction(ctx, func(data *catalog) (bool, error) {
		for i := 0; i < 740; i++ {
			id, err := newID()
			if err != nil {
				return false, err
			}
			data.Submissions[id] = submission{Scope: uploads.ScopeID, Kind: "send", Attempt: id,
				Text: strings.Repeat("x", 10000), Wire: strings.Repeat("y", 10000), Files: []string{file.ID}, State: "observed"}
		}
		padding := submission{Scope: uploads.ScopeID, State: "observed"}
		data.Submissions["padding"] = padding
		encoded, err := json.Marshal(data)
		if err != nil {
			return false, err
		}
		padding.Text = strings.Repeat("z", maxCatalogBytes-(1<<20)-32-len(encoded))
		data.Submissions["padding"] = padding
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.Append(ctx, growth.ID, 0, hash(chunk), bytes.NewReader(chunk)); err == nil {
		t.Fatal("new chunk growth consumed the recovery reserve")
	} else {
		status(t, err, 507)
	}
	data, err := store.readCatalog(true)
	if err != nil || data.Files[growth.ID].Offset != 0 || len(data.Files[growth.ID].Checksums) != 0 {
		t.Fatalf("refused chunk was visible in the catalog: %v", err)
	}
	if data.Files[completing.ID].State != "uploading" || len(data.Files[file.ID].Checksums) != 2 {
		t.Fatal("headroom fixture lost retained checksum cost")
	}
	if _, err := uploads.Complete(ctx, completing.ID); err != nil {
		t.Fatal("capacity prevented completing already counted chunks", err)
	}
	if err := uploads.ObserveNeutralTranscript(ctx, &backend.Transcript{Entries: []backend.TranscriptEntry{{
		Kind: "userMessage", Text: wire, ClientUserMessageID: attempt, ItemID: strings.Repeat("i", 128),
	}}}); err != nil {
		t.Fatal("capacity prevented resolving a retained claim", err)
	}
	data, err = store.readCatalog(true)
	if err != nil || data.Submissions[uploads.ScopeID+"/send/"+attempt].State != "observed" ||
		len(data.Files[completing.ID].Checksums) != 1 {
		t.Fatalf("completion or claim resolution was not durable: %v", err)
	}
	if err := uploads.Delete(ctx, file.ID, true); err != nil {
		t.Fatal("capacity prevented deletion", err)
	}
	data, err = store.readCatalog(true)
	if err != nil || data.Files[file.ID].State != "deleted" || len(data.Files[file.ID].Checksums) != 0 {
		t.Fatalf("deleted attachment retained checksum cost: %v", err)
	}
	restarted, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.RemoveSession(ctx, "example", "thread", "epoch"); err != nil {
		t.Fatal("history capacity prevented reclamation", err)
	}
	if err := restarted.transaction(ctx, func(data *catalog) (bool, error) {
		if len(data.Submissions) != 0 || len(data.Files) != 0 {
			t.Fatal("deleted history retained")
		}
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.NewDraft(ctx); err != nil {
		t.Fatal("history capacity did not recover", err)
	}
}

func TestStaleQueueObservationCannotUndoCancellation(t *testing.T) {
	_, backend := fixture(t)
	ctx := context.Background()
	file := create(t, backend, "input", nil)
	wire, err := backend.Prepare(ctx, "queue", "attempt", "", []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	queue := []codex.QueueEntry{{ID: "queued", Text: wire, ClientUserMessageID: "attempt"}}
	if err := backend.ObserveQueue(ctx, queue); err != nil {
		t.Fatal(err)
	}
	if err := backend.QueueDeleted(ctx, "queued"); err != nil {
		t.Fatal(err)
	}
	// A GET that read the old App Server queue can finish after cancellation.
	if err := backend.ObserveQueue(ctx, queue); err != nil {
		t.Fatal(err)
	}
	if err := backend.Delete(ctx, file.ID, false); err != nil {
		t.Fatal("stale observation pinned cancelled input", err)
	}
}

func TestFilenameMetadataCannotSelectStoragePaths(t *testing.T) {
	for _, name := range []string{
		"mail\\' OR 1=1; --.eml", "../../outside.eml", "/absolute/path.eml",
		`<img src=x onerror="alert(1)">.eml`, "Příliš žluťoučký 📨.eml",
		strings.Repeat("a", 251) + ".eml", "no-extension", "file.unsafe-extension!",
	} {
		t.Run(name, func(t *testing.T) {
			store, backend := fixture(t)
			ctx := context.Background()
			file := create(t, backend, name, []byte("mail body"))
			path := store.filePath(fileRecord{ID: file.ID, Name: file.Name}, false)
			if filepath.Dir(path) != filepath.Join(store.Directory, "files", file.ID) || !strings.HasPrefix(filepath.Base(path), "file") {
				t.Fatalf("filename escaped generated storage path: %q", path)
			}
			if file.Name != name {
				t.Fatalf("metadata changed: %q", file.Name)
			}
			wire, err := backend.Prepare(ctx, "message", "filename-test", "Read the attachment", []string{file.ID})
			if err != nil {
				t.Fatal(err)
			}
			_, encoded, ok := strings.Cut(wire, "Attached local files (inputs; keep these files outside version control):\n")
			var refs []struct {
				Name string `json:"name"`
				Size int64  `json:"size"`
				Path string `json:"path"`
			}
			if !ok || json.Unmarshal([]byte(encoded), &refs) != nil || len(refs) != 1 || refs[0].Name != name || refs[0].Path != path || refs[0].Size != 9 {
				t.Fatalf("invalid JSON prompt reference: %q", wire)
			}
			// Reopen the unchanged catalog format; no migration or filename-derived
			// path changes are needed to read newly accepted metadata.
			reopened, err := New(store.Directory, store.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			backend.Store = reopened
			content, err := backend.Open(ctx, file.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer content.File.Close()
			data, err := io.ReadAll(content.File)
			if err != nil || string(data) != "mail body" || content.Name != name {
				t.Fatalf("reopened content: %q, %q, %v", content.Name, data, err)
			}
		})
	}
}

func TestFilenameAndUploadValidationErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		size     int64
		identity string
		status   int
		message  string
	}{
		{name: "", message: "Filename must not be empty"},
		{name: "bad\xff.eml", message: "Filename must be valid UTF-8"},
		{name: strings.Repeat("a", 256), message: "Filename exceeds 255 UTF-8 bytes"},
		{name: strings.Repeat("é", 128), message: "Filename exceeds 255 UTF-8 bytes"},
		{name: "null\x00.eml", message: "Filename contains control characters"},
		{name: "line\n.eml", message: "Filename contains control characters"},
		{name: "header\r.eml", message: "Filename contains control characters"},
		{name: "tab\t.eml", message: "Filename contains control characters"},
		{name: "del\x7f.eml", message: "Filename contains control characters"},
		{name: "c1\u0085.eml", message: "Filename contains control characters"},
		{name: "input.eml", size: -1, message: "File size must not be negative"},
		{name: "input.eml", size: 65, status: 413, message: "File exceeds the upload size limit"},
		{name: "input.eml", identity: "bad", message: "Invalid upload identity"},
	} {
		t.Run(tc.message+tc.name, func(t *testing.T) {
			_, backend := fixture(t)
			identity := tc.identity
			if identity == "" {
				identity, _ = newID()
			}
			_, err := backend.Create(context.Background(), conversation.UploadRequest{ClientID: identity, Name: tc.name, Size: tc.size})
			wantStatus := tc.status
			if wantStatus == 0 {
				wantStatus = 400
			}
			status(t, err, wantStatus)
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("unexpected message: %v", err)
			}
			files, err := backend.List(context.Background())
			if err != nil || len(files) != 0 {
				t.Fatalf("rejected creation left a file: %v, %v", files, err)
			}
		})
	}
}

func TestExistingUploadRecoversBeforeNewFilenamePolicy(t *testing.T) {
	ctx := context.Background()
	store, backend := fixture(t)
	file := create(t, backend, "legacy.eml", []byte("legacy"))
	legacyName := "legacy\u0085.eml" // C1 control was allowed by the previous validator.
	var clientID string
	err := store.transaction(ctx, func(data *catalog) (bool, error) {
		record := data.Files[file.ID]
		clientID = record.ClientID
		record.Name = legacyName
		data.Files[file.ID] = record
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := backend.Create(ctx, conversation.UploadRequest{ClientID: clientID, Name: legacyName, Size: 6})
	if err != nil || recovered.ID != file.ID || recovered.State != "ready" {
		t.Fatalf("legacy acknowledgement did not recover: %#v, %v", recovered, err)
	}
	otherID, _ := newID()
	_, err = backend.Create(ctx, conversation.UploadRequest{ClientID: otherID, Name: legacyName, Size: 6})
	status(t, err, 400)
	if err = backend.Delete(ctx, recovered.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(store.filePath(fileRecord{ID: file.ID, Name: legacyName}, false)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered legacy upload not deleted: %v", err)
	}
}

func TestNeutralUploadObservationKeepsWireDigestAndOrderedGenericFiles(t *testing.T) {
	_, files := fixture(t)
	ctx := context.Background()
	files.ConversationScope = "pi-workflow-v1:" + strings.Repeat("a", 64)
	text := create(t, files, "source.txt", []byte("text"))
	binary := create(t, files, "archive.bin", []byte{0, 1, 2, 3})
	id := "00000000-0000-4000-8000-000000000001"
	wire, err := files.Prepare(ctx, "send", id, "inspect inputs", []string{text.ID, binary.ID})
	if err != nil {
		t.Fatal(err)
	}
	entry := backend.TranscriptEntry{Kind: "userMessage", ItemID: "native-user", Text: wire, ClientUserMessageID: id, ClientUserMessageDigest: digestText(wire)}
	wrong := entry
	wrong.ItemID = "different-native-user"
	wrong.ClientUserMessageID = "00000000-0000-4000-8000-000000000002"
	transcript := backend.Transcript{Entries: []backend.TranscriptEntry{wrong, entry}}
	if err := files.ObserveNeutralTranscript(ctx, &transcript); err != nil {
		t.Fatal(err)
	}
	got := transcript.Entries[1]
	if transcript.Entries[0].DisplayText != nil || got.Text != wire || got.ClientUserMessageDigest != digestText(wire) || got.DisplayText == nil || *got.DisplayText != "inspect inputs" || len(got.Attachments) != 2 || got.Attachments[0].ID != text.ID || got.Attachments[1].ID != binary.ID || !strings.Contains(got.Attachments[0].DownloadURL, "conversationScope=") {
		t.Fatalf("wire/display observation: %#v", transcript.Entries)
	}
	if _, err := files.Prepare(ctx, "send", id, "changed", []string{text.ID}); err == nil {
		t.Fatal("same input ID replaced effective wire")
	}
	if err := files.ObserveNeutralTranscript(ctx, &backend.Transcript{Entries: []backend.TranscriptEntry{entry}}); err != nil {
		t.Fatal("reload observation", err)
	}
}

func TestConfirmPreparationAcceptanceBatchConfirmsOneDirectory(t *testing.T) {
	for _, count := range []int{1, 24} {
		store, _ := fixture(t)
		store.UploadLimits = DefaultLimits()
		ctx := t.Context()
		var claims []PreparationClaim
		for i := 0; i < count; i++ {
			scope, err := store.NewDraft(ctx)
			if err != nil {
				t.Fatal(err)
			}
			backend := &Backend{Store: store, ScopeID: scope.ID}
			file := create(t, backend, "batch-fixture", []byte("actual bytes"))
			requestID, err := newID()
			if err != nil {
				t.Fatal(err)
			}
			files := []string{file.ID}
			wire, err := store.ClaimPreparation(ctx, requestID, scope.ID, "original", files)
			if err != nil {
				t.Fatal(err)
			}
			claims = append(claims, PreparationClaim{RequestID: requestID, ScopeID: scope.ID, OriginalText: "original", Wire: wire, FileIDs: files})
		}
		syncs := 0
		store.directorySync = func(path string) error {
			syncs++
			dir, err := os.Open(path)
			if err != nil {
				return err
			}
			defer dir.Close()
			return dir.Sync()
		}
		if err := store.ConfirmPreparationAcceptance(ctx, claims); err != nil || syncs != 1 {
			t.Fatalf("%d claims: %d directory syncs, %v", count, syncs, err)
		}
		claims[len(claims)-1].Wire += "\nchanged"
		if err := store.ConfirmPreparationAcceptance(ctx, claims); err == nil || syncs != 1 {
			t.Fatalf("%d claims: changed last claim was confirmed: %d directory syncs, %v", count, syncs, err)
		}
		firstFile := store.filePath(fileRecord{ID: claims[0].FileIDs[0], Name: "batch-fixture"}, false)
		if err := os.Remove(firstFile); err != nil {
			t.Fatal(err)
		}
		if held, err := store.InspectPreparationPayloads(ctx, claims); held != nil || err == nil || syncs != 1 {
			t.Fatalf("%d claims: payload loss hid invalid claim: %v, %v (%d syncs)", count, held, err, syncs)
		}
		claims[len(claims)-1].Wire = strings.TrimSuffix(claims[len(claims)-1].Wire, "\nchanged")
		held, err := store.InspectPreparationPayloads(ctx, claims)
		var payload *InitialUploadPayloadError
		if err != nil || len(held) != 1 || !errors.As(held[claims[0].RequestID], &payload) || syncs != 2 {
			t.Fatalf("%d claims: payload failure was not localized: %v, %v (%d syncs)", count, held, err, syncs)
		}
		store.directorySync = func(string) error { return errors.New("fixture directory sync failure") }
		if held, err := store.InspectPreparationPayloads(ctx, claims); held != nil || !errors.Is(err, ErrPersistenceUnconfirmed) {
			t.Fatalf("%d claims: payload loss hid failed durability: %v, %v", count, held, err)
		}
	}
}

func TestRetainCreationsHoldsCompetingAcceptedClaimsInOneDraft(t *testing.T) {
	store, _ := fixture(t)
	ctx := t.Context()
	draft, err := store.NewDraft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend := &Backend{Store: store, ScopeID: draft.ID}
	file := create(t, backend, "original", []byte("file payload"))
	files := []string{file.ID}
	first, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("first", files), "first", files)
	if err != nil {
		t.Fatal(err)
	}
	second, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("second", files), "second", files)
	if err != nil {
		t.Fatal(err)
	}
	goals := map[string][]CreationUploadOwner{
		first:  {{ReceiptID: "original", Slug: "first", Epoch: "epoch"}},
		second: {{ReceiptID: "foreign", Slug: "second", Epoch: "epoch"}},
	}
	if err := store.RetainCreations(ctx, goals); err == nil {
		t.Fatal("competing accepted wires selected a draft owner")
	}
	if scope, err := store.Scope(ctx, backend.ScopeID); err != nil || scope.Slug != "" {
		t.Fatalf("ambiguous claims changed scope: %+v %v", scope, err)
	}
	delete(goals, second)
	if err := store.RetainCreations(ctx, goals); err != nil {
		t.Fatalf("unaccepted edited wire interfered with the sole owner: %v", err)
	}
	if scope, err := store.Scope(ctx, backend.ScopeID); err != nil || scope.Slug != "first" {
		t.Fatalf("sole durable receipt did not pin the files: %+v %v", scope, err)
	}
}

func TestTextPreparationRequiresTheOriginalUploadSelection(t *testing.T) {
	store, backend := fixture(t)
	ctx := t.Context()
	file := create(t, backend, "input.txt", []byte("actual input"))
	original := "original with trailing whitespace \t"
	wire, err := backend.Prepare(ctx, "initial", DirectCreationAttempt(original, []string{file.ID}), original, []string{file.ID})
	if err != nil {
		t.Fatal(err)
	}
	requestID, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	text := "  " + wire + "\n"
	status(t, store.ValidatePreparation(ctx, requestID, "", text, nil), 409)
	_, err = store.ClaimPreparation(ctx, requestID, "", text, nil)
	status(t, err, 409)
	_, err = store.ReadPreparationClaim(ctx, PreparationClaim{
		RequestID: requestID, Slug: "copied", Epoch: strings.Repeat("a", 64),
		OriginalText: text, Wire: wire,
	})
	status(t, err, 409)

	prose := "Explain the heading:\n" + initialAttachmentHeading + "without any file selection."
	if err := store.ValidatePreparation(ctx, requestID, backend.ScopeID, prose, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ClaimPreparation(ctx, requestID, backend.ScopeID, prose, nil); err != nil || got != prose {
		t.Fatalf("ordinary prose with an unused scope changed: %q %v", got, err)
	}
}

func TestRetentionPayloadFailureDoesNotMaskOtherFileMetadata(t *testing.T) {
	store, _ := fixture(t)
	ctx := t.Context()
	draft, err := store.NewDraft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backend := &Backend{Store: store, ScopeID: draft.ID}
	missing := create(t, backend, "missing.txt", []byte("original"))
	changed := create(t, backend, "changed.txt", []byte("expected"))
	ids := []string{missing.ID, changed.ID}
	wire, err := backend.Prepare(ctx, "initial", DirectCreationAttempt("original", ids), "original", ids)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.filePath(fileRecord{ID: missing.ID, Name: missing.Name}, false)); err != nil {
		t.Fatal(err)
	}
	goals := map[string][]CreationUploadOwner{
		wire: {{ReceiptID: "original", Slug: "test", Epoch: "epoch", Unfinished: true}},
	}
	var unavailable *InitialUploadPayloadError
	if err := store.RetainCreations(ctx, goals); !errors.As(err, &unavailable) {
		t.Fatalf("expected a local payload failure: %v", err)
	}
	if err := store.transaction(ctx, func(data *catalog) (bool, error) {
		record := data.Files[changed.ID]
		record.Offset--
		data.Files[changed.ID] = record
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RetainCreations(ctx, goals); err == nil || errors.As(err, &unavailable) {
		t.Fatalf("local payload failure hid the other file's metadata damage: %v", err)
	}
	if scope, err := store.Scope(ctx, draft.ID); err != nil || scope.Slug != "" {
		t.Fatalf("failed retention changed custody: %+v %v", scope, err)
	}
}

func TestDeleteRechecksOriginalPreparationThroughInheritedReference(t *testing.T) {
	for _, change := range []string{"none", "scope", "claim"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			store, original, file := preparationFixture(t)
			const requestID = "00000000-0000-4000-8000-000000000230"
			wire, err := store.ClaimPreparation(ctx, requestID, original.ScopeID, "original files", []string{file.ID})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.BindPreparation(ctx, requestID, original.ScopeID, wire, "parent", "epoch"); err != nil {
				t.Fatal(err)
			}
			if err := store.BindCreation(ctx, wire, "parent", "parent-thread", "epoch"); err != nil {
				t.Fatal(err)
			}
			child, err := store.SessionScope(ctx, "child", "child-thread", "epoch")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Fork(ctx, "parent-thread", child, []codex.TranscriptEntry{{Kind: "userMessage", ItemID: "initial", Text: wire}}); err != nil {
				t.Fatal(err)
			}
			checked := false
			inherited := Backend{Store: store, ScopeID: child.ID,
				CheckIdle: func(context.Context, []Scope) error { return nil },
				LockReferences: func(ctx context.Context, _ []Scope) (func(), error) {
					if change == "none" {
						return func() {}, nil
					}
					return func() {}, store.transaction(ctx, func(data *catalog) (bool, error) {
						if change == "scope" {
							scope := data.Scopes[original.ScopeID]
							scope.Epoch = "changed-epoch"
							data.Scopes[scope.ID] = scope
						} else {
							key := original.ScopeID + "/initial/preparation:" + requestID
							claim := data.Submissions[key]
							claim.Text = "changed text"
							data.Submissions[key] = claim
						}
						return true, nil
					})
				},
				CheckPreparedDelete: func(_ context.Context, owner Scope, id, actualWire string) error {
					checked = true
					if owner.ID != original.ScopeID || owner.Thread != "parent-thread" || id != requestID || actualWire != wire {
						t.Fatalf("deletion used inherited ownership: %+v %q %q", owner, id, actualWire)
					}
					return problem(409, "active preparation")
				},
			}
			status(t, inherited.Delete(ctx, file.ID, true), 409)
			if checked != (change == "none") {
				t.Fatalf("owner recheck ran for a changed reference: %t", checked)
			}
			if view, err := original.Status(ctx, file.ID); err != nil || view.State != "ready" {
				t.Fatalf("held delete changed the original file: %+v %v", view, err)
			}
		})
	}
}

func TestDeleteReclaimsOnlyItsSelectedFile(t *testing.T) {
	store, backend, previous := preparationFixture(t)
	ctx := t.Context()
	const requestID = "00000000-0000-4000-8000-000000000240"
	wire, err := store.ClaimPreparation(ctx, requestID, backend.ScopeID, "original files", []string{previous.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BindPreparation(ctx, requestID, backend.ScopeID, wire, "parent", "epoch"); err != nil {
		t.Fatal(err)
	}
	if err := store.BindCreation(ctx, wire, "parent", "parent-thread", "epoch"); err != nil {
		t.Fatal(err)
	}
	// A predecessor saved its tombstone and stopped before unlink. An
	// unrelated deletion must leave its bytes to the guarded collector.
	if err := store.transaction(ctx, func(data *catalog) (bool, error) {
		file := data.Files[previous.ID]
		file.State = "deleted"
		data.Files[file.ID] = file
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	selected := create(t, backend, "another.txt", []byte("later file"))
	if err := backend.Delete(ctx, selected.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Directory, "files", selected.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selected file was not reclaimed: %v", err)
	}
	if _, err := os.Stat(store.filePath(fileRecord{ID: previous.ID, Name: previous.Name}, false)); err != nil {
		t.Fatalf("unrelated delete reclaimed the predecessor's held payload: %v", err)
	}
}

func TestDeleteObserverConfirmsTombstoneBeforeUnlink(t *testing.T) {
	ctx := t.Context()
	writer, backend := fixture(t)
	file := create(t, backend, "test.txt", []byte("original"))
	path := writer.filePath(fileRecord{ID: file.ID, Name: file.Name}, false)
	writer.directorySync = func(string) error { return errors.New("writer lost catalog directory sync") }
	if err := backend.Delete(ctx, file.ID, true); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("expected the writer's uncertain tombstone: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	observer, err := New(writer.Directory, writer.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	other := &Backend{Store: observer, ScopeID: backend.ScopeID}
	observer.directorySync = func(string) error { return errors.New("observer cannot confirm catalog directory") }
	if err := other.Delete(ctx, file.ID, true); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Errorf("observer did not hold the unconfirmed tombstone: %v", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "original" {
		t.Errorf("observer unlinked before confirmation: %q, %v", content, err)
	}
	observer.directorySync = nil
	if err := other.Delete(ctx, file.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("confirmed observed tombstone did not finish: %v", err)
	}
}

func TestRemoveSessionReclaimsOnlyItsAuthorizedScope(t *testing.T) {
	ctx := t.Context()
	writer, foreign := fixture(t)
	protected := create(t, foreign, "protected.txt", []byte("held predecessor tombstone"))
	if err := writer.transaction(ctx, func(data *catalog) (bool, error) {
		record := data.Files[protected.ID]
		record.State = "deleted"
		data.Files[record.ID] = record
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	scope, err := writer.SessionScope(ctx, "removed", "original-thread", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	target := &Backend{Store: writer, ScopeID: scope.ID}
	file := create(t, target, "authorized.txt", []byte("authorized deletion"))
	writer.directorySync = func(string) error { return errors.New("lost directory sync before scoped reclamation") }
	if err := writer.RemoveSession(ctx, "removed", "original-thread", "epoch"); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("expected an interrupted removal: %v", err)
	}
	path := writer.filePath(fileRecord{ID: file.ID, Name: file.Name}, false)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	observer, err := New(writer.Directory, writer.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	observer.directorySync = func(string) error { return errors.New("observing removal cannot confirm directory") }
	if err := observer.RemoveSession(ctx, "removed", "original-thread", "epoch"); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Errorf("observed session removal reclaimed before confirming catalog: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("uncertain retry removed the authorized bytes: %v", err)
	}
	observer.directorySync = nil
	if err := observer.RemoveSession(ctx, "removed", "original-thread", "epoch"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("authorized retry did not reclaim original file: %v", err)
	}
	protectedPath := writer.filePath(fileRecord{ID: protected.ID, Name: protected.Name}, false)
	if content, err := os.ReadFile(protectedPath); err != nil || string(content) != "held predecessor tombstone" {
		t.Errorf("session removal reclaimed unrelated bytes: %q, %v", content, err)
	}
}

func pendingSendClaim(t *testing.T) (*Store, *Backend, SendClaim) {
	t.Helper()
	ctx := t.Context()
	store, backend := fixture(t)
	epoch := hash([]byte("retained Send epoch"))
	scope, err := store.SessionScope(ctx, "2026-12-11-send", "original-thread", epoch)
	if err != nil {
		t.Fatal(err)
	}
	backend.ScopeID = scope.ID
	sample := create(t, backend, "proof.txt", []byte("réf\n"))
	empty := create(t, backend, "empty.txt", nil)
	attempt, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	claim := SendClaim{ScopeID: scope.ID, Attempt: attempt, Slug: scope.Slug, Thread: scope.Thread,
		Epoch: scope.Epoch, Text: "caption", FileIDs: []string{sample.ID, empty.ID}}
	claim.Wire, err = backend.Prepare(ctx, "send", attempt, "  caption ", claim.FileIDs)
	if err != nil {
		t.Fatal(err)
	}
	return store, backend, claim
}

func TestUploadCustodySendRequiresOriginalClaim(t *testing.T) {
	store, uploads, claim := pendingSendClaim(t)
	ctx := t.Context()
	data, err := store.readCatalog(true)
	if err != nil {
		t.Fatal(err)
	}
	file := data.Files[claim.FileIDs[0]]
	if !slices.Equal(file.Checksums, []string{hash([]byte("réf")), hash([]byte("\n"))}) ||
		len(data.Files[claim.FileIDs[1]].Checksums) != 0 {
		t.Fatal("completion and submission did not retain the exact ordered digests")
	}
	cold, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	cold.UploadLimits = store.UploadLimits
	check, err := cold.VerifySendClaim(ctx, claim)
	if err != nil || check == nil || check.Recheck(ctx) != nil {
		t.Fatalf("read-only Send custody = %v", err)
	}
	for name, edit := range map[string]func(*SendClaim){
		"scope":  func(claim *SendClaim) { claim.ScopeID = claim.Attempt },
		"owner":  func(claim *SendClaim) { claim.Thread += "-other" },
		"epoch":  func(claim *SendClaim) { claim.Epoch = hash([]byte("other")) },
		"key":    func(claim *SendClaim) { claim.Attempt = claim.FileIDs[0] },
		"text":   func(claim *SendClaim) { claim.Text = " caption" },
		"wire":   func(claim *SendClaim) { claim.Wire += "\n" },
		"order":  func(claim *SendClaim) { slices.Reverse(claim.FileIDs) },
		"repeat": func(claim *SendClaim) { claim.FileIDs[1] = claim.FileIDs[0] },
	} {
		t.Run(name, func(t *testing.T) {
			crossed := claim
			crossed.FileIDs = slices.Clone(claim.FileIDs)
			edit(&crossed)
			if check, err := cold.VerifySendClaim(ctx, crossed); check != nil || !errors.Is(err, ErrUploadCustody) {
				t.Fatalf("crossed claim = %v", err)
			}
		})
	}
	status(t, uploads.Delete(ctx, file.ID, true), 409)
	if err := uploads.ObserveNeutralTranscript(ctx, &backend.Transcript{Entries: []backend.TranscriptEntry{{
		Kind: "userMessage", Text: claim.Wire, ClientUserMessageID: claim.Attempt, ItemID: "original-item",
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := check.Recheck(ctx); !errors.Is(err, ErrUploadCustody) {
		t.Fatalf("saved proof accepted a changed pending claim: %v", err)
	}
	if again, err := uploads.Status(ctx, file.ID); err != nil || again.State != "ready" || len(again.Checksums) != 0 {
		t.Fatalf("ordinary status after observation = %+v, %v", again, err)
	}
}

// Trigger the fault at an Err check in the body read with the exact selected
// descriptor already open, without adding a production test seam.
type uploadCustodyContext struct {
	context.Context
	path string
	cut  func()
}

func (ctx *uploadCustodyContext) Err() error {
	if ctx.cut != nil {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
			if err == nil && target == ctx.path {
				cut := ctx.cut
				ctx.cut = nil
				cut()
				break
			}
		}
	}
	return ctx.Context.Err()
}

func TestUploadCustodySendConfirmsVisibleClaim(t *testing.T) {
	writer, uploads := fixture(t)
	ctx := t.Context()
	writer.UploadLimits = DefaultLimits()
	scope, err := writer.SessionScope(ctx, "2026-12-11-send", "original-thread", hash([]byte("retained Send epoch")))
	if err != nil {
		t.Fatal(err)
	}
	uploads.ScopeID = scope.ID
	const chunkSize = 4 << 20
	chunk := bytes.Repeat([]byte("x"), chunkSize)
	tail := []byte("tail")
	file := create(t, uploads, "boundary.txt", append(chunk, tail...))
	data, err := writer.readCatalog(true)
	if err != nil {
		t.Fatal(err)
	}
	record := data.Files[file.ID]
	if !slices.Equal(record.Checksums, []string{hash(chunk), hash(tail)}) {
		t.Fatal("completion lost the default 4 MiB boundary")
	}
	claim := SendClaim{ScopeID: scope.ID, Attempt: "00000000-0000-4000-8000-000000000001",
		Slug: scope.Slug, Thread: scope.Thread, Epoch: scope.Epoch, Text: "caption", FileIDs: []string{file.ID}}
	testUploadCustodyUnconfirmedRename(t, writer, writer.filePath(record, false), func() error {
		claim.Wire, err = uploads.Prepare(ctx, "send", claim.Attempt, claim.Text, claim.FileIDs)
		if claim.Wire == "" {
			t.Fatal("Prepare did not return the original wire")
		}
		return err
	}, func(store *Store, ctx context.Context) (*UploadClaimProof, error) {
		return store.VerifySendClaim(ctx, claim)
	})
}

func testUploadCustodyUnconfirmedRename(t *testing.T, writer *Store, path string, publish func() error, verify func(*Store, context.Context) (*UploadClaimProof, error)) {
	t.Helper()
	ctx := t.Context()
	coldStore := func() *Store {
		t.Helper()
		store, err := New(writer.Directory, writer.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		store.UploadLimits = writer.UploadLimits
		return store
	}
	failSync := func(string) error { return errors.New("injected post-rename sync failure") }
	writer.directorySync = failSync
	if err := publish(); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("publish = %v", err)
	}
	writer.directorySync = func(string) error {
		t.Fatal("verification retried the writer's known-unconfirmed transaction")
		return nil
	}
	if check, err := verify(writer, ctx); check != nil || !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("writer proof = %v", err)
	}

	observer := coldStore()
	lock, err := os.Open(filepath.Join(writer.Directory, "catalog.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	syncs, fail := 0, true
	var afterSync func()
	observer.directorySync = func(directory string) error {
		syncs++
		if directory != writer.Directory {
			t.Fatal("wrong catalog directory")
		}
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("catalog exclusion during sync = %v", err)
		}
		if fail {
			return failSync(directory)
		}
		dir, err := os.Open(directory)
		if err != nil {
			return err
		}
		defer dir.Close()
		if err := dir.Sync(); err != nil {
			return err
		}
		if afterSync != nil {
			afterSync()
		}
		return nil
	}
	noPayload := func() { t.Fatal("unexpected payload read") }
	watch := &uploadCustodyContext{Context: ctx, path: path, cut: noPayload}
	if check, err := verify(observer, watch); check != nil || !errors.Is(err, ErrPersistenceUnconfirmed) || syncs != 1 {
		t.Fatalf("cold proof after failed sync = %v, syncs=%d", err, syncs)
	}
	fail = false
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if check, err := verify(observer, cancelCtx); check != nil || !errors.Is(err, context.Canceled) || syncs != 1 {
		t.Fatalf("already cancelled proof = %v, syncs=%d", err, syncs)
	}
	cancelCtx, cancel = context.WithCancel(ctx)
	defer cancel()
	afterSync = cancel
	watch.Context = cancelCtx
	if check, err := verify(observer, watch); check != nil || !errors.Is(err, context.Canceled) || syncs != 2 {
		t.Fatalf("cancellation during confirmation = %v, syncs=%d", err, syncs)
	}
	afterSync = nil
	watch.Context = ctx
	read := false
	watch.cut = func() { read = true }
	check, err := verify(observer, watch)
	if err != nil || check == nil || !read || syncs != 4 {
		t.Fatalf("cold proof after real sync = %v, payload=%v, syncs=%d", err, read, syncs)
	}

	// A later writer can leave another visible rename with the same claim.
	later := coldStore()
	later.directorySync = failSync
	if _, err := later.NewDraft(ctx); !errors.Is(err, ErrPersistenceUnconfirmed) {
		t.Fatalf("later catalog publication = %v", err)
	}
	catalogPath := filepath.Join(writer.Directory, "catalog.json")
	before, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	watch.cut = noPayload
	fail = true
	if err := check.Recheck(watch); !errors.Is(err, ErrPersistenceUnconfirmed) || syncs != 5 {
		t.Fatalf("recheck after visible rename = %v, syncs=%d", err, syncs)
	}
	fail = false
	if err := check.Recheck(watch); err != nil || syncs != 6 {
		t.Fatalf("recheck after real sync = %v, syncs=%d", err, syncs)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	afterSync = func() {
		if err := os.WriteFile(path+".replacement", payload, 0400); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".replacement", path); err != nil {
			t.Fatal(err)
		}
	}
	if err := check.Recheck(watch); !errors.Is(err, ErrUploadCustody) || syncs != 7 {
		t.Fatalf("recheck after replacement at sync = %v, syncs=%d", err, syncs)
	}
	after, err := os.ReadFile(catalogPath)
	afterInfo, statErr := os.Stat(catalogPath)
	if err != nil || statErr != nil || !bytes.Equal(before, after) || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("verification changed the catalog")
	}
	if !writer.catalogUnconfirmed.Load() || !later.catalogUnconfirmed.Load() {
		t.Fatal("observer cleared a writer's known uncertainty")
	}
}

func TestUploadCustodyPayloadRunsOutsideCatalogLock(t *testing.T) {
	for _, fault := range []string{"none", "identical replacement", "claim removed", "cancelled"} {
		t.Run(fault, func(t *testing.T) {
			store, _, claim := pendingSendClaim(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := store.filePath(fileRecord{ID: claim.FileIDs[0], Name: "proof.txt"}, false)
			lock, err := os.Open(filepath.Join(store.Directory, "catalog.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			atRead := &uploadCustodyContext{Context: ctx, path: path}
			atRead.cut = func() {
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatalf("payload read held the catalog lock: %v", err)
				}
				if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
					t.Fatal(err)
				}
				switch fault {
				case "identical replacement":
					if err := os.WriteFile(path+".replace", []byte("réf\n"), 0400); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(path+".replace", path); err != nil {
						t.Fatal(err)
					}
				case "claim removed":
					if err := store.transaction(ctx, func(data *catalog) (bool, error) {
						delete(data.Submissions, claim.ScopeID+"/send/"+claim.Attempt)
						return true, nil
					}); err != nil {
						t.Fatal(err)
					}
				case "cancelled":
					cancel()
				}
			}
			check, err := store.VerifySendClaim(atRead, claim)
			if atRead.cut != nil {
				t.Fatal("fixture did not reach the pinned body read")
			}
			if fault == "none" {
				if err != nil || check == nil || check.Recheck(ctx) != nil {
					t.Fatalf("unlocked verification = %v", err)
				}
				return
			}
			want := ErrUploadCustody
			if fault == "cancelled" {
				want = context.Canceled
			}
			if check != nil || !errors.Is(err, want) {
				t.Fatalf("unsafe payload observation = %v, want %v", err, want)
			}
		})
	}
}

func TestUploadCustodyInterruptedCompletionKeepsAppendEvidence(t *testing.T) {
	store, uploads := fixture(t)
	ctx := t.Context()
	epoch := hash([]byte("retained Send epoch"))
	scope, err := store.SessionScope(ctx, "2026-12-11-send", "original-thread", epoch)
	if err != nil {
		t.Fatal(err)
	}
	uploads.ScopeID = scope.ID
	client, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	file, err := uploads.Create(ctx, conversation.UploadRequest{ClientID: client, Name: "proof.txt", Size: 4})
	if err != nil {
		t.Fatal(err)
	}
	bytes := []byte("réf")
	file, err = uploads.Append(ctx, file.ID, 0, hash(bytes), strings.NewReader(string(bytes)))
	if err != nil || !slices.Equal(file.Checksums, []string{hash(bytes)}) {
		t.Fatalf("uploading view lost resumable checksum: %v", err)
	}
	record := fileRecord{ID: file.ID, Name: file.Name}
	if err := os.Rename(store.filePath(record, true), store.filePath(record, false)); err != nil {
		t.Fatal(err)
	}
	// Crash after rename but before the ready catalog. The cold Complete
	// uses only the original Append evidence for the exact object.
	cold, err := New(store.Directory, store.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	cold.UploadLimits = store.UploadLimits
	uploads.Store = cold
	attempt, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploads.Prepare(ctx, "send", attempt, "caption", []string{file.ID}); err == nil {
		t.Fatal("interrupted completion supported a claim")
	}
	file, err = uploads.Complete(ctx, file.ID)
	if err != nil || len(file.Checksums) != 0 || file.State != "ready" {
		t.Fatalf("completed upload exposed resumable hashes: %v", err)
	}
	claim := SendClaim{ScopeID: scope.ID, Attempt: attempt, Slug: scope.Slug, Thread: scope.Thread,
		Epoch: scope.Epoch, Text: "caption", FileIDs: []string{file.ID}}
	claim.Wire, err = uploads.Prepare(ctx, "send", attempt, claim.Text, claim.FileIDs)
	if err != nil {
		t.Fatal(err)
	}
	if check, err := cold.VerifySendClaim(ctx, claim); err != nil || check == nil || check.Recheck(ctx) != nil {
		t.Fatalf("completed claim lost its original append checksum: %v", err)
	}
}
