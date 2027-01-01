//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

// Drive the saved Full admission, stopped pin, strict verifier exchange and
// publication into the existing detached supervisor and member fixture.
func publishFullUpdateRoomCutFixture(t *testing.T, f *protectedDirectHTTPFixture, source *snajpagentColdSource,
	op *lifecycleOperation,
) sessionlaunch.ManagedColdResumeLink {
	t.Helper()
	ctx, scope := t.Context(), f.audience.receipt
	server := &Server{config: f.config, operationStore: f.server.operationStore, operations: make(map[string]lifecycleOperation),
		operationRevisions: make(map[string]uint64)}
	services := &SnajpagentNewServices{}
	server.config.SnajpagentNew = services
	if op.Options.SessionTargetID = server.restartUpdateSessionTarget(op.Slug); op.Options.SessionTargetID == "" {
		t.Fatal("missing tracking target for exact cut CAS")
	}
	cut := source.cut()
	seals := []*sessionlaunch.SealedResumeWriter{&cut.Lead}
	for i := range cut.Members {
		seals = append(seals, &cut.Members[i])
	}
	if len(seals) != 8 {
		t.Fatalf("expected the installed eight-seat shape, got %d", len(seals))
	}
	var record snajpagentUpdateAdmissionRecord
	for i, seal := range seals {
		prior := &seal.Journal
		dir := filepath.Join(prior.Dotdir, "sessions", prior.Owner.SessionID)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"lock", "journal.bin"} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		prior.Directory = roomCutFixtureFileID(t, dir)
		prior.Journal = roomCutFixtureFileID(t, filepath.Join(dir, "journal.bin"))
		prior.Lock = roomCutFixtureFileID(t, filepath.Join(dir, "lock"))
		if err := os.Truncate(filepath.Join(dir, "journal.bin"), int64(prior.End)); err != nil {
			t.Fatal(err)
		}
		record.Cuts = append(record.Cuts, *prior)
		record.Routes = append(record.Routes, stop.RoomCloseRoute{Endpoint: source.Room.Endpoint,
			Connection: fmt.Sprintf("%032x", i+1), Generation: 7})
	}
	admitted := snajpagentUpdateSourceAdmissionSHA256(*source)
	if !record.valid(admitted, source.UpdateTargetID, source.operationID(), source.Update.Predecessor, source.Room.Endpoint) {
		t.Fatal("ordered admitted coordinates did not reproduce evidence")
	}
	raw, err := record.encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publishSnajpagentRecoveryRecord(ctx, scope, admitted+".admitted", raw); err != nil {
		t.Fatal(err)
	}
	if err := server.replaceLifecycleOperationLocked(scope.Slug, *op); err != nil {
		t.Fatal(err)
	}
	if err := server.commitSnajpagentUpdateStop(ctx, scope.Slug, op.Options.TargetID, op.Options.JournalID, admitted); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context) error { return ctx.Err() }
	plan := snajpagentColdPlan{source: *source}
	defer plan.close()
	for i, seal := range seals {
		final := &seal.Journal
		count := uint64(5)
		if i == 0 {
			count = 19
		}
		final.Sequence += count
		final.End += 170 * count
		final.SHA256 = planDigest(fmt.Sprintf("final full shutdown seat %d", i))
		path := filepath.Join(final.Dotdir, "sessions", final.Owner.SessionID, "journal.bin")
		if err := os.Truncate(path, int64(final.End)); err != nil {
			t.Fatal(err)
		}
		pin, err := ownerlaunch.OpenStoppedJournal(ctx, *final, func(ctx context.Context, _ ownerlaunch.StoppedJournalSnapshot) error {
			return ctx.Err()
		})
		if err != nil {
			t.Fatal("open stopped pin:", err)
		}
		writer := snajpagentColdWriter{seal: *seal, pin: pin}
		if i == 0 {
			plan.lead = writer
		} else {
			plan.members = append(plan.members, writer)
		}
	}
	final := snajpagentUpdateSourceAdmissionSHA256(*source)
	if final == admitted {
		t.Fatal("fixture did not advance")
	}
	// The separate native fixture proves these event classifications. Here
	// run the real Go exchange against an executable echo with crossed controls.
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	verifier := filepath.Join(t.TempDir(), "echo")
	const echo = `IFS= read -r request || [ -n "$request" ] || exit 2
[ "$1" = "--internal-stop-evidence-v1" ] && [ -d "$2" ] || exit 2
printf '{"type":"room_close","session_id":"%s",%s\n' "$3" "${request#*,}"
`
	setVerifier := func(body string) {
		if err := os.WriteFile(verifier, []byte("#!"+shell+"\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	services.OpenUpdateRoomVerifier = func(ctx context.Context, incumbent, target string) (string, error) {
		if incumbent != source.Update.SourceApp || target != source.Update.TargetApp {
			return "", sessionlaunch.ErrHeld
		}
		return verifier, ctx.Err()
	}
	publish := func(ctx context.Context, expected lifecycleOperation, evidence string, reentry bool) (sessionlaunch.ManagedColdResumeLink, error) {
		return server.publishSnajpagentUpdateStoppedPlan(ctx, scope, &plan, expected, evidence, reentry, check)
	}
	setVerifier("exit 2\n")
	if link, err := publish(ctx, *op, admitted, false); err == nil || link.Valid() {
		t.Fatal("verifier refusal advanced the operation")
	}
	setVerifier(`IFS= read -r request || [ -n "$request" ] || exit 2
printf '{"type":"room_close","session_id":"%032d",%s\n' 0 "${request#*,}"
`)
	if link, err := publish(ctx, *op, admitted, false); err == nil || link.Valid() {
		t.Fatal("crossed verifier reply advanced the operation")
	}
	// Change only the admitted file identity and ensure no authorization can
	// be borrowed from an otherwise valid in-order suffix.
	originalID := plan.members[0].seal.Journal.Journal
	plan.members[0].seal.Journal.Journal.Inode++
	setVerifier(echo)
	if link, err := publish(ctx, *op, admitted, false); err == nil || link.Valid() {
		t.Fatal("crossed writer file advanced the operation")
	}
	plan.members[0].seal.Journal.Journal = originalID
	crossed := *op
	crossed.Attempt++
	if link, err := publish(ctx, crossed, admitted, false); err == nil || link.Valid() {
		t.Fatal("crossed attempt advanced the operation")
	}
	saved, found, err := readSnajpagentUpdateReceipt(scope)
	if err != nil || !found || saved.Options.JournalEvidence != admitted {
		t.Fatal("publication without the cut CAS changed the receipt")
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	checks := 0
	if link, err := server.publishSnajpagentUpdateStoppedPlan(cancelled, scope, &plan, *op, admitted, true, func(ctx context.Context) error {
		checks++
		if checks == 2 {
			cancel()
		}
		return ctx.Err()
	}); err == nil || link.Valid() || checks != 2 {
		t.Fatal("cancellation at the conditional write did not hold")
	}
	assertUpdateCutSyncFailure(t, server, scope, &plan, saved, admitted, final, check)
	link, err := publish(ctx, *op, admitted, true)
	if err != nil || !link.Valid() {
		t.Fatal("prove and publish exact stopped source:", err)
	}
	saved, found, err = readSnajpagentUpdateReceipt(scope)
	if err != nil || !found || saved.Options.JournalEvidence != final || saved.Attempt != op.Attempt || !sameLifecycleRequest(saved, *op) {
		t.Fatal("final cut did not retain the exact attempt")
	}
	setVerifier("exit 2\n")
	if reused, err := publish(ctx, saved, final, true); err != nil || reused != link {
		t.Fatal("post-CAS reentry did not reuse the identical final source:", err)
	}
	*op = saved
	return link
}

func assertUpdateCutSyncFailure(t *testing.T, server *Server, scope SnajpagentReceiptScope, plan *snajpagentColdPlan,
	before lifecycleOperation, admitted, final string, check func(context.Context) error,
) {
	t.Helper()
	originalStore := server.operationStore
	testStore := *originalStore
	server.operationStore = &testStore
	defer func() { server.operationStore = originalStore }()

	sourcePath := filepath.Join(userstate.WorkspaceDirectory(scope.UserStateRoot, "snajpagent", scope.Workspace),
		"recovery", plan.source.operationID()+".json")
	raw, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, crossed string
	}{
		{name: "sync failed after exact rename"},
		{name: "sync failed and receipt crossed", crossed: "receipt"},
		{name: "sync failed and source crossed", crossed: "source"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := before
			want.Options.JournalEvidence = final
			revision := server.operationRevisions[scope.Slug]
			syncs := 0
			testStore.syncDirectory = func(*os.File) error {
				syncs++
				renamed, found, err := readSnajpagentUpdateReceipt(scope)
				if err != nil || !found || !sameLifecycleOperation(renamed, want) {
					t.Fatal("expected the actual rename before injected sync failure")
				}
				switch test.crossed {
				case "receipt":
					renamed.Attempt++
					if err := originalStore.restartUpdateStore().saveOperation(scope.Slug, &renamed); err != nil {
						t.Fatal(err)
					}
				case "source":
					if err := os.WriteFile(sourcePath, []byte("{}\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				cancel()
				return fs.ErrInvalid
			}
			link, err := server.publishSnajpagentUpdateStoppedPlan(ctx, scope, plan, before, admitted, true, check)
			testStore.syncDirectory = nil
			t.Cleanup(func() {
				if err := os.WriteFile(sourcePath, raw, 0600); err != nil {
					t.Error(err)
				}
				if err := server.replaceLifecycleOperationLocked(scope.Slug, before); err != nil {
					t.Error(err)
				}
			})
			if !errors.Is(err, fs.ErrInvalid) || syncs != 1 || link.Valid() {
				t.Fatal("uncertain write returned an armable source or retried the write")
			}
			cached, _, gotRevision := server.captureLifecycleOperation(scope.Slug)
			snapshot := server.operationSnapshots[scope.Slug]
			if test.crossed != "" {
				if gotRevision != revision || !sameLifecycleOperation(cached, before) ||
					!sameLifecycleOperation(snapshot.operation, before) {
					t.Fatal("ambiguous write adopted crossed evidence")
				}
				return
			}
			if gotRevision != revision+1 || !sameLifecycleOperation(cached, want) ||
				!sameLifecycleOperation(snapshot.operation, want) || !snapshot.checkedAt.IsZero() {
				t.Fatal("exact renamed receipt was not reflected in the cache")
			}
			observed, found, err := server.currentRestartUpdateReceipt(scope.Slug)
			if err != nil || !found || !sameLifecycleOperation(observed, want) {
				t.Fatal("same-process receipt reader cannot reopen the exact cutoff:", err)
			}
			published, err := server.publishSnajpagentUpdateStoppedPlan(t.Context(), scope, plan, observed, final, true, check)
			if err != nil || published.SourceSHA256 != planDigest(string(raw)) {
				t.Fatal("same-process re-entry did not reuse the exact immutable source:", err)
			}
		})
	}
}

func roomCutFixtureFileID(t *testing.T, path string) ownerlaunch.JournalFileID {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
}

func TestFullTeamUpdateReplayVerifier(t *testing.T) {
	services := &SnajpagentNewServices{}
	server := &Server{}
	server.config.SnajpagentNew = services
	ctx := context.Background()
	if path, err := server.teamUpdateVerifier(ctx, "/prior", "/target"); err != nil || path != "/target/bin/snajpagent" {
		t.Fatalf("legacy target verifier %q %v", path, err)
	}
	calls := 0
	services.OpenUpdateRoomVerifier = func(ctx context.Context, from, to string) (string, error) {
		calls++
		if from != "/prior" || to != "/target" {
			return "", sessionlaunch.ErrHeld
		}
		return "/qualified/bin/snajpagent", ctx.Err()
	}
	if path, err := server.teamUpdateVerifier(ctx, "/prior", "/target"); err != nil || path != "/qualified/bin/snajpagent" || calls != 1 {
		t.Fatalf("qualified verifier %q %v, %d calls", path, err, calls)
	}
	if path, err := server.teamUpdateVerifier(ctx, "/wrong", "/target"); err == nil || path != "" || calls != 2 {
		t.Fatal("refusal must not fall through to the legacy verifier")
	}
}
