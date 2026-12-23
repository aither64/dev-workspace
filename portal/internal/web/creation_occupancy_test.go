//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"golang.org/x/sys/unix"
)

func lockOccupancyFixture(t *testing.T, s *Server, slug string) func() {
	t.Helper()
	creation, err := session.LockCreation(s.config.AuthorityDir, slug)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := session.LockRuntimeExclusive(s.config.AuthorityDir, slug)
	if err != nil {
		creation.Close()
		t.Fatal(err)
	}
	return func() {
		runtime.Close()
		creation.Close()
	}
}

func inspectOccupancyFixture(t *testing.T, s *Server, slug string, expected *sessionPreparation, admit func(context.Context, string) error) (creationOccupancyResult, error) {
	t.Helper()
	unlock := lockOccupancyFixture(t, s, slug)
	defer unlock()
	if admit == nil {
		admit = func(_ context.Context, got string) error {
			if got != slug {
				t.Fatalf("admission scope = %s, want %s", got, slug)
			}
			return nil
		}
	}
	return s.readCreationOccupancy(t.Context(), slug, expected, admit)
}

func assertOccupancy(t *testing.T, s *Server, slug string, expected *sessionPreparation, want creationOccupancy) creationOccupancyResult {
	t.Helper()
	got, err := inspectOccupancyFixture(t, s, slug, expected, nil)
	if err != nil || got.State != want {
		t.Fatalf("occupancy = %v, %v; want state %v", got.State, err, want)
	}
	return got
}

func assertOccupancyHeld(t *testing.T, s *Server, slug string, expected *sessionPreparation, want error) {
	t.Helper()
	got, err := inspectOccupancyFixture(t, s, slug, expected, nil)
	if got != (creationOccupancyResult{}) || !errors.Is(err, want) {
		t.Fatalf("occupancy = %+v, %v; want held (%v)", got, err, want)
	}
}

func writeOccupancyFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func readOccupancyFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCreationOccupancyReadsDiskWithStaleMaps(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	slug, err := creationDestination(input.CustomName, input.Date)
	if err != nil {
		t.Fatal(err)
	}

	// A stale cache entry cannot create an occupied decision or write files.
	s.preparations[managedTestRequestID] = sessionPreparation{Slug: slug}
	s.creations[slug] = creationReceipt{State: "ready"}
	_, stateBefore := os.Lstat(s.operationStore.directory)
	assertOccupancy(t, s, slug, nil, creationFree)
	if _, stateAfter := os.Lstat(s.operationStore.directory); errors.Is(stateBefore, os.ErrNotExist) != errors.Is(stateAfter, os.ErrNotExist) {
		t.Fatalf("operation store presence changed: %v -> %v", stateBefore, stateAfter)
	}
	if _, err := os.Lstat(s.preparationDirectory(false)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read populated preparation directory: %v", err)
	}
	delete(s.preparations, managedTestRequestID)
	delete(s.creations, slug)

	record, grant, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil || grant == nil {
		t.Fatalf("synthetic original handoff = %v, %v", grant, err)
	}
	prepPath, receiptPath := s.preparationPath(record.RequestID, false), s.creationPath(slug)
	prepBefore, receiptBefore := readOccupancyFixture(t, prepPath), readOccupancyFixture(t, receiptPath)
	delete(s.preparations, record.RequestID)

	assertOccupancy(t, s, slug, nil, creationOccupied)
	assertOccupancy(t, s, slug, &record, creationSameReservation)
	assertOccupancy(t, s, "2026-12-11-unrelated", nil, creationFree)
	foreign := record
	foreign.RequestID = "99999999-9999-4999-8999-999999999999"
	assertOccupancy(t, s, slug, &foreign, creationOccupied)

	changed := record
	snapshot := *record.Snapshot
	changed.Snapshot = &snapshot
	off := false
	changed.Snapshot.Input.AutomaticGoals = &off
	changed.InputDigest = versionedPreparationDigest(snapshot.Input, changed.InputVersion)
	changed.SnapshotDigest = preparationDigest(changed.Snapshot)
	assertOccupancyHeld(t, s, slug, &changed, creationIdentityHeld)
	assertManagedNewFile(t, prepPath, prepBefore)
	assertManagedNewFile(t, receiptPath, receiptBefore)
	if len(s.preparations) != 0 || len(s.creations) != 0 {
		t.Fatal("reader populated process maps")
	}
	otherReceipt := record.managedReceipt()
	otherReceipt.Snajpagent.WorkerRequestID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	encoded, err := otherReceipt.encode()
	if err != nil {
		t.Fatal(err)
	}
	writeOccupancyFixture(t, receiptPath, encoded)
	assertOccupancyHeld(t, s, slug, &record, creationIdentityHeld)
	assertManagedNewFile(t, receiptPath, encoded)
	writeOccupancyFixture(t, receiptPath, receiptBefore)

	if err := os.Remove(prepPath); err != nil {
		t.Fatal(err)
	}
	assertOccupancy(t, s, slug, &record, creationOccupied)
	assertManagedNewFile(t, receiptPath, receiptBefore)
	// An ordinary CLI journal and managed receipt cannot own this slug together.
	journal := filepath.Join(s.config.Workspace, "worktrees", ".locks", slug+".creation.json")
	writeOccupancyFixture(t, journal, []byte(`{"schema":1,"slug":"`+slug+`","state":"ready","goal_sha256":null,"run_codex":false}`))
	assertOccupancyHeld(t, s, slug, nil, creationIdentityHeld)
	if _, err := os.Lstat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reader provisioned host state: %v", err)
	}
}

func TestCreationOccupancyHoldsMissingReceiptAndCompetingPreparations(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	original, _, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil {
		t.Fatal(err)
	}
	slug := original.Slug
	if err := os.Remove(s.creationPath(slug)); err != nil {
		t.Fatal(err)
	}
	assertOccupancyHeld(t, s, slug, &original, creationIdentityHeld)
	original.State, original.Phase = "running", "reserving"
	if err := s.savePreparation(original); err != nil {
		t.Fatal(err)
	}
	assertOccupancy(t, s, slug, &original, creationSameReservation)
	assertOccupancy(t, s, slug, nil, creationOccupied)

	competing := original
	competing.RequestID = "99999999-9999-4999-8999-999999999999"
	competing.ReceiptID = strings.Repeat("b", 64)
	if err := s.savePreparation(competing); err != nil {
		t.Fatal(err)
	}
	assertOccupancyHeld(t, s, slug, &original, creationIdentityHeld)
	assertOccupancyHeld(t, s, slug, nil, creationIdentityHeld)
	assertOccupancy(t, s, "2026-12-11-unrelated", nil, creationFree)
}

func TestCreationOccupancyCompactMappingOwnsOnlyUUID(t *testing.T) {
	s, _, _ := managedNewFixture(t)
	original := ordinaryOccupancyPreparation(t, s)
	mapping := original
	mapping.State, mapping.Phase, mapping.Terminal = "terminal", "initializing", "ready"
	mapping.Base, mapping.SnapshotDigest, mapping.Snapshot, mapping.Handoff = "", "", nil, nil
	if err := validatePreparation(mapping, s.config.Workspace); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(mapping)
	if err != nil {
		t.Fatal(err)
	}
	// Crash checkpoint before the existing active-to-compact move.
	writeOccupancyFixture(t, s.preparationPath(mapping.RequestID, false), data)
	for _, completed := range []bool{false, true} {
		if completed {
			if err := os.MkdirAll(s.preparationDirectory(true), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(s.preparationPath(mapping.RequestID, false), s.preparationPath(mapping.RequestID, true)); err != nil {
				t.Fatal(err)
			}
		}
		assertOccupancy(t, s, mapping.Slug, nil, creationFree)
		assertOccupancyHeld(t, s, mapping.Slug, &original, creationIdentityHeld)
	}
}

func ordinaryOccupancyPreparation(t *testing.T, s *Server) sessionPreparation {
	t.Helper()
	record := fixturePreparation(t, s, 731, "running")
	record.State, record.Phase = "running", "reserving"
	record.Base, record.NamingOutcome, record.Slug = "ordinary", "model", "2026-10-03-ordinary"
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, record.Slug, s.config.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	record.Epoch = epoch
	request := preparationCreationRequest(record)
	record.Handoff = &request
	return record
}

func TestCreationOccupancyOrdinaryReceiptReusesExactValidation(t *testing.T) {
	s, _, _ := managedNewFixture(t)
	record := ordinaryOccupancyPreparation(t, s)
	receipt := creationReceipt{
		Schema: 1, Workspace: record.Workspace, Request: *record.Handoff,
		ReceiptID: record.ReceiptID, DeletionHistorySHA256: record.Epoch, Attempt: 1,
		State: "running", Phase: "initializing", StartedAt: record.StartedAt, UpdatedAt: record.UpdatedAt,
	}
	if err := s.saveCreation(receipt); err != nil {
		t.Fatal(err)
	}
	path := s.creationPath(record.Slug)
	before := readOccupancyFixture(t, path)
	observed := assertOccupancy(t, s, record.Slug, &record, creationOccupied)
	if observed.OrdinaryReceipt == nil || observed.OrdinaryReceipt.State != "running" ||
		observed.OrdinaryReceipt.ReceiptID != record.ReceiptID || !sameCreationRequest(observed.OrdinaryReceipt.Request, *record.Handoff) {
		t.Fatalf("ordinary receipt projection altered: %+v", observed.OrdinaryReceipt)
	}
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	assertOccupancy(t, s, record.Slug, &record, creationSameReservation)
	assertManagedNewFile(t, path, before)
	receipt.Request.Goal += " changed"
	if err := s.saveCreation(receipt); err != nil {
		t.Fatal(err)
	}
	assertOccupancyHeld(t, s, record.Slug, &record, creationIdentityHeld)
}

func TestCreationOccupancyBindingOnlyAndConflictingIdentity(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	record, _, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
	if err != nil {
		t.Fatal(err)
	}
	slug := record.Slug
	ids := record.Managed.Identity
	store := session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	if _, err := store.ReserveSnajpagent(t.Context(), session.BackendBinding{
		Schema: 1, Backend: agentbackend.Kind(snajpagentNewBackend), BackendContract: ids.BackendContract,
		Workspace: record.Workspace, Slug: slug, SessionIncarnation: ids.SessionIncarnation,
		CreationReceiptID: strings.Repeat("c", 64), State: "creating", Revision: 1,
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: ids.LeadIncarnation, State: "creating"}},
	}, func(context.Context, agentbackend.SessionRef, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertOccupancyHeld(t, s, slug, &record, creationIdentityHeld)
	for _, path := range []string{s.preparationPath(record.RequestID, false), s.creationPath(slug)} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	assertOccupancy(t, s, slug, &record, creationOccupied)
}

func TestCreationOccupancyHoldsCorruptionAndRevokedAdmission(t *testing.T) {
	const slug = "2026-12-11-exact"
	s, _, _ := managedNewFixture(t)
	path := s.creationPath(slug)
	for _, fixture := range []string{
		`{"schema":999}`, `{"schema":1,"schema":6}`, `{"rawFixture":"private text"`,
	} {
		writeOccupancyFixture(t, path, []byte(fixture))
		assertOccupancyHeld(t, s, slug, nil, creationFilesHeld)
		assertManagedNewFile(t, path, []byte(fixture))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), path); err != nil {
		t.Fatal(err)
	}
	assertOccupancyHeld(t, s, slug, nil, creationFilesHeld)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	assertOccupancyHeld(t, s, slug, nil, creationFilesHeld)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	calls := 0
	result, err := inspectOccupancyFixture(t, s, slug, nil, func(_ context.Context, got string) error {
		calls++
		if got != slug || calls > 1 {
			return errors.New("private registry or profile diagnostic")
		}
		return nil
	})
	if result != (creationOccupancyResult{}) || err != creationAdmissionHeld || calls != 2 {
		t.Fatalf("revoked authority returned %+v, %v after %d checks", result, err, calls)
	}
	record := ordinaryOccupancyPreparation(t, s)
	record.Epoch = strings.Repeat("a", 64)
	assertOccupancyHeld(t, s, record.Slug, &record, creationIdentityHeld)
}

func TestCreationOccupancyRejectsActivePreparationFIFO(t *testing.T) {
	s, _, _ := managedNewFixture(t)
	record := ordinaryOccupancyPreparation(t, s)
	path := s.preparationPath(record.RequestID, false)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("without-writer", func(t *testing.T) {
		unlock := lockOccupancyFixture(t, s, record.Slug)
		defer unlock()
		done := make(chan error, 1)
		go func() {
			result, err := s.readCreationOccupancy(t.Context(), record.Slug, &record, func(context.Context, string) error { return nil })
			if result != (creationOccupancyResult{}) {
				err = errors.New("unsafe preparation returned an occupancy projection")
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != creationFilesHeld {
				t.Fatalf("unsafe preparation = %v, want %v", err, creationFilesHeld)
			}
		case <-time.After(2 * time.Second):
			// Release a regressed blocking opener before failing the fixture.
			fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
			<-done
			t.Fatal("opening an active preparation waited for a FIFO writer")
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatalf("reader changed the FIFO: %v, %v", info, err)
		}
	})
	if t.Failed() {
		return
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	before := readOccupancyFixture(t, path)
	assertOccupancy(t, s, record.Slug, &record, creationSameReservation)
	assertManagedNewFile(t, path, before)
}

func TestCreationOccupancyHoldsUnsafeOrUnfinishedDestination(t *testing.T) {
	const slug = "2026-12-11-exact"
	s, _, _ := managedNewFixture(t)
	tracking := filepath.Join(s.config.Workspace, "work", slug)
	if err := os.MkdirAll(tracking, 0700); err != nil {
		t.Fatal(err)
	}
	assertOccupancy(t, s, slug, nil, creationOccupied)
	if err := os.Remove(tracking); err != nil {
		t.Fatal(err)
	}
	writeOccupancyFixture(t, tracking, []byte("unsafe tracking"))
	assertOccupancyHeld(t, s, slug, nil, creationFilesHeld)
	if err := os.Remove(tracking); err != nil {
		t.Fatal(err)
	}

	locks := filepath.Join(s.config.Workspace, "worktrees", ".locks")
	for _, name := range []string{"start", "archive"} {
		path := filepath.Join(locks, slug+"."+name+".json")
		writeOccupancyFixture(t, path, []byte("{}"))
		assertOccupancyHeld(t, s, slug, nil, creationFilesHeld)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
