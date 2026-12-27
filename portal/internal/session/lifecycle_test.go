package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestManagedDrainCohortRetryFencesTheOriginalSample(t *testing.T) {
	frozen := `{"schema":4,"phase":"quiescing","sample":{"sequence":4},"prepare":{"Owner":{},"RequestID":"lead","Generation":0,"Watermark":{"seq":4}},"cohort":{"roster_sha256":"original","members":[{"sampled":{"seq":3},"prepare":{"Owner":{},"RequestID":"member","Generation":0,"Watermark":{"seq":3}}}]}}`
	current := `{"schema":4,"phase":"bound","sample":{"sequence":4},"prepare":{"Owner":{},"RequestID":"lead","Generation":1,"Watermark":{"seq":7}},"cohort":{"roster_sha256":"original","final":{"seq":7},"members":[{"sampled":{"seq":3},"prepare":{"Owner":{},"RequestID":"member","Generation":0,"Watermark":{"seq":5}}}]}}`
	completed := `{ "phase":"ready", "request":{"operation_id":"revive","archive":{"archive_operation":"source","archive_sha256":"original"}}, "owner":{"InstanceID":"resumed"}, "worker":{"RequestID":"resumed-lead"}, "members":[{"worker":{"RequestID":"resumed-member"},"ready":{"InstanceID":"member-successor"}}] }`
	withResume := func(record, arm string) string {
		return strings.TrimSuffix(record, "}") + `,"completed_resume":` + arm + "}"
	}
	withSchema := func(record, schema string) string {
		return strings.Replace(record, `"schema":4`, `"schema":`+schema, 1)
	}
	for _, trial := range []struct {
		operation, suffix, fields, phase string
	}{
		{"archive", "archive", `"schema":6,"mode":"archived","retained_thread_id":null`, "prepared"},
		{"delete", "removal", `"schema":3,"force":false,"tracking":"work"`, "thread_retiring"},
	} {
		t.Run(trial.operation, func(t *testing.T) {
			workspace := t.TempDir()
			const slug = "example"
			journalID := strings.Repeat("a", 64)
			path := filepath.Join(workspace, "worktrees", ".locks", slug+"."+trial.suffix+".json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			write := func(record string) {
				t.Helper()
				journal := fmt.Sprintf(`{%s,"workspace":%q,"slug":%q,"operation_id":%q,"phase":%q,"snajpagent":%s}`,
					trial.fields, workspace, slug, journalID, trial.phase, record)
				if err := os.WriteFile(path, []byte(journal), 0600); err != nil {
					t.Fatal(err)
				}
			}
			read := func(record string) string {
				t.Helper()
				write(record)
				progress, err := PendingLifecycleProgress(workspace, slug)
				if err != nil || progress == nil || !progress.ManagedDrain || progress.Operation != trial.operation ||
					progress.Phase != trial.phase || progress.JournalID != journalID {
					t.Fatalf("wrong pending progress: %+v, %v", progress, err)
				}
				same, raw, err := ReadManagedDrainProgress(workspace, slug)
				if err != nil || same == nil || same.Evidence != progress.Evidence || string(raw) != record {
					t.Fatalf("managed drain did not return the exact current observation: %+v, %v", same, err)
				}
				return progress.Evidence
			}
			legacy := read(frozen)
			typed := strings.Replace(frozen, `"sequence":4`, `"sequence":4,"inode":9007199254740993`, 1)
			sorted := strings.Replace(current, `"sequence":4`, `"inode":9007199254740993,"sequence":4`, 1)
			original := read(typed)
			if read(sorted) != original || read(strings.Replace(sorted, "9007199254740993", "9007199254740992", 1)) == original {
				t.Fatal("nested object order or large inode changed retry identity")
			}
			write(sorted)
			var typedRecord struct {
				Schema int    `json:"schema"`
				Phase  string `json:"phase"`
				Sample struct {
					Sequence int    `json:"sequence"`
					Inode    uint64 `json:"inode"`
				} `json:"sample"`
				Prepare json.RawMessage `json:"prepare"`
				Cohort  json.RawMessage `json:"cohort"`
			}
			drain := managedDrainRead{original: &typedRecord}
			progress, err := pendingLifecycleProgress(workspace, slug, &drain)
			if err != nil || drain.legacy == "" || drain.legacy == original || !MatchesLegacyDrainEvidence(workspace, slug, *progress, drain.legacy, &typedRecord) {
				t.Fatal("typed order was lost", err)
			}
			write(strings.Replace(sorted, "9007199254740993", "9007199254740992", 1))
			if MatchesLegacyDrainEvidence(workspace, slug, *progress, drain.legacy, &typedRecord) {
				t.Fatal("legacy upgrade accepted a changed inode")
			}
			if got := read(current); got != legacy {
				t.Fatal("recording the legacy final cut changed retry evidence")
			}
			before := read(withResume(withSchema(frozen, "5"), completed))
			after := withResume(withSchema(current, "5"), completed)
			if got := read(after); got != before || got == legacy {
				t.Fatal("recording the resumed final cut lost its retry evidence")
			}
			for _, change := range []struct{ field, original, replacement string }{
				{"sample", `"sequence":4`, `"sequence":3`},
				{"member cut", `"sampled":{"seq":3}`, `"sampled":{"seq":2}`},
				{"member request", `"RequestID":"member"`, `"RequestID":"another"`},
				{"roster", `"roster_sha256":"original"`, `"roster_sha256":"another"`},
				{"resume link", `"archive_operation":"source"`, `"archive_operation":"another"`},
				{"resume owner", `"InstanceID":"resumed"`, `"InstanceID":"another"`},
				{"resume worker", `"RequestID":"resumed-lead"`, `"RequestID":"another"`},
				{"resume member", `"InstanceID":"member-successor"`, `"InstanceID":"another"`},
			} {
				if got := read(strings.Replace(after, change.original, change.replacement, 1)); got == before {
					t.Fatalf("retry matched changed %s evidence", change.field)
				}
			}

			// A completed solo Resume has no cohort or IRC final cut.
			solo := withResume(strings.SplitN(withSchema(frozen, "5"), `,"cohort":`, 2)[0]+"}",
				`{"phase":"lead-proved","owner":{"InstanceID":"solo-successor"}}`)
			solo = strings.Replace(solo, `"phase":"quiescing"`, `"phase":"sampled"`, 1)
			if before, after := read(solo), read(strings.Replace(solo, `"Generation":0`, `"Generation":1`, 1)); before != after {
				t.Fatal("the solo projection changed across binding")
			}
			for _, bad := range []string{
				withSchema(frozen, "3"),
				withSchema(frozen, "5"),
				withResume(frozen, completed),
				withResume(withSchema(frozen, "5"), "null"),
				withResume(withSchema(frozen, "5"), "[]"),
				withResume(withSchema(frozen, "5"), `"resume"`),
				strings.Replace(after, `"RequestID":"member"`, `"OtherID":"member"`, 1),
			} {
				write(bad)
				if progress, err := PendingLifecycleProgress(workspace, slug); err == nil || progress != nil {
					t.Fatalf("pending progress accepted malformed evidence: %+v", progress)
				}
				if progress, raw, err := ReadManagedDrainProgress(workspace, slug); err == nil || progress != nil || raw != nil {
					t.Fatalf("managed drain accepted malformed evidence: %+v", progress)
				}
			}
		})
	}
}

func TestLifecycleCodexTargetsStrictShapeAndExactRevisionEvidence(t *testing.T) {
	good := `{"incarnation":"` + strings.Repeat("a", 64) + `","revision":18446744073709551614,"threadId":"current-root","members":[{"member":"implementer0","originalThreadId":"origin-member","threadId":"current-member"}]}`
	targets, err := DecodeCodexTargets([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if targets.Revision != ^uint64(0)-1 {
		t.Fatal("revision lost integer precision", targets.Revision)
	}
	copy := targets.Clone()
	*copy.Members[0].ThreadID = "other"
	if *targets.Members[0].ThreadID != "current-member" || SameCodexTargets(&targets, copy) {
		t.Fatal("capture aliases its copy")
	}
	for _, bad := range []string{"null", `{}`, strings.Replace(good, `"revision":18446744073709551614`, `"revision":1.0`, 1), strings.Replace(good, `"members":[`, `"members":null,"ignored":[`, 1), strings.Replace(good, `"threadId":"current-root"`, `"threadId":""`, 1), strings.Replace(good, `"originalThreadId":"origin-member",`, "", 1), strings.Replace(good, `"threadId":"current-member"`, `"threadId":"current-root"`, 1), strings.Replace(good, `"revision":18446744073709551614`, `"revision":2,"revision":3`, 1)} {
		if _, err := DecodeCodexTargets([]byte(bad)); err == nil {
			t.Fatal("malformed capture admitted", bad)
		}
	}
	unstarted := strings.Replace(strings.Replace(good, `"originalThreadId":"origin-member"`, `"originalThreadId":null`, 1), `"threadId":"current-member"`, `"threadId":null`, 1)
	nullTargets, err := DecodeCodexTargets([]byte(unstarted))
	if err != nil || nullTargets.Validate(false) == nil {
		t.Fatal("unstarted tuple acquired ordinary target permission", err)
	}
	workspace := t.TempDir()
	directory := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "bound.archive.json")
	write := func(value CodexTargets, phase string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"schema": 2, "workspace": workspace, "slug": "bound", "operation_id": strings.Repeat("b", 64), "phase": phase, "mode": "complete", "retained_thread_id": "origin-root", "codex_targets": value})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(targets, "prepared")
	before, err := PendingLifecycleProgress(workspace, "bound")
	if err != nil {
		t.Fatal(err)
	}
	write(targets, "quiesced")
	after, err := PendingLifecycleProgress(workspace, "bound")
	if err != nil || before.Evidence != after.Evidence || !SameCodexTargets(before.CodexTargets, after.CodexTargets) {
		t.Fatal("phase altered capture evidence", err)
	}
	targets.Revision++
	write(targets, "quiesced")
	changed, err := PendingLifecycleProgress(workspace, "bound")
	if err != nil || changed.Evidence == after.Evidence {
		t.Fatal("adjacent uint64 revisions shared evidence", err)
	}
}

func TestLifecycleNullCaptureHasOnlyItsOwnedDeletionProjection(t *testing.T) {
	id := strings.Repeat("b", 64)
	capture := `{"incarnation":"` + strings.Repeat("a", 64) + `","revision":18446744073709551615,"threadId":"native-root","members":[{"member":"implementer0","originalThreadId":null,"threadId":null}]}`
	valid := `{"operation_id":"` + id + `","codex_targets":` + capture + `}`
	command, err := DecodeLifecycleCommandInput([]byte(valid))
	if err != nil || command.OperationID != id || command.Targets == nil || command.Targets.Revision != ^uint64(0) || command.Targets.Validate(false) == nil {
		t.Fatal("null command lost deletion-only capture", command, err)
	}
	absent, err := DecodeLifecycleCommandInput([]byte(`{"operation_id":"` + id + `"}`))
	if err != nil || absent.Targets != nil {
		t.Fatal("accepted absence gained a capture", absent, err)
	}
	for _, bad := range []string{
		`null`, `[]`, `{}`, `{"operation_id":null}`, `{"operation_id":"` + strings.ToUpper(id) + `"}`,
		strings.Replace(valid, capture, "null", 1), strings.Replace(valid, `"threadId":null`, `"threadId":"member"`, 1),
		strings.Replace(valid, `"originalThreadId":null,`, "", 1), strings.Replace(valid, `"member":`, `"member":"other","member":`, 1),
		strings.Replace(valid, `"operation_id":`, `"operation_id":"`+id+`","operation_id":`, 1),
		valid + `{}`, valid + strings.Repeat(" ", 64<<10), valid + string([]byte{0xff}),
		`{"operation_id":"` + id + `","other":null}`, `{"operation_id":"` + id + `","other":{"codex_targets":` + capture + `}}`,
		`{"operation_id":"` + id + `","other":` + strings.Repeat("[", 66) + `1` + strings.Repeat("]", 66) + `}`,
	} {
		if _, err := DecodeLifecycleCommandInput([]byte(bad)); err == nil {
			t.Fatal("invalid command gained a null exception", bad[:min(len(bad), 200)])
		}
	}
	workspace := t.TempDir()
	locks := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(locks, 0700); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"delete", "archive", "revive"} {
		suffix := operation
		if operation == "delete" {
			suffix = "removal"
		}
		path := filepath.Join(locks, "example."+suffix+".json")
		body := map[string]any{"schema": 1, "workspace": workspace, "slug": "example", "operation_id": id, "phase": "prepared", "force": true, "codex_targets": command.Targets}
		if operation == "archive" {
			body["mode"] = "archived"
		}
		data, _ := json.Marshal(body)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		progress, err := PendingLifecycleProgress(workspace, "example")
		if operation == "delete" {
			if err != nil || progress == nil || !SameCodexTargets(progress.CodexTargets, command.Targets) {
				t.Fatal("delete progress lost null tuple", progress, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "no exact paired identity") {
			t.Fatal("nondeletion progress accepted null tuple", operation, progress)
		}
		if after, err := os.ReadFile(path); err != nil || string(after) != string(data) {
			t.Fatal("progress projection mutated its owner", err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range []string{`{"ordinary":null}`, `{"ordinary":{"codex_targets":` + capture + `}}`, `{"pi":{},"codex_targets":` + capture + `}`} {
		if _, _, err := decodeLifecycleObject([]byte(body), 64<<10); err == nil {
			t.Fatal("record gained an unrelated null exception", body)
		}
	}
}

func TestPendingLifecycleRecognizesOneOwningOperation(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	writeJournal := func(suffix string) {
		t.Helper()
		path := filepath.Join(root, "example"+suffix)
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeJournal(".revive.json")
	operation, err := PendingLifecycle(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	if operation != "revive" {
		t.Fatalf("expected revive, got %q", operation)
	}
}

func TestPendingLifecycleProgressReadsTheValidatedJournalPhase(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "example.archive.json")
	journalID := strings.Repeat("a", 64)
	payload := `{"schema":2,"slug":"example","workspace":"` + workspace + `","phase":"clusters_released","mode":"complete","operation_id":"` + journalID + `"}`
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}

	progress, err := PendingLifecycleProgress(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	if progress.Operation != "archive" || progress.Phase != "clusters_released" ||
		progress.Mode != "complete" || progress.JournalID != journalID || progress.UpdatedAt.IsZero() {
		t.Fatalf("progress = %#v", progress)
	}
}

func TestPendingLifecycleProgressReadsReviveOperationIdentity(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	journalID := strings.Repeat("b", 64)
	payload := `{"schema":3,"slug":"example","workspace":"` + workspace +
		`","phase":"prepared","operation_id":"` + journalID + `"}`
	if err := os.WriteFile(
		filepath.Join(root, "example.revive.json"), []byte(payload), 0o600,
	); err != nil {
		t.Fatal(err)
	}

	progress, err := PendingLifecycleProgress(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	if progress.Operation != "revive" || progress.Phase != "prepared" ||
		progress.JournalID != journalID {
		t.Fatalf("progress = %#v", progress)
	}
}

func TestPendingLifecycleProgressBindsManagedReviveArchive(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "worktrees", ".locks", "example.revive.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	archive, digest := strings.Repeat("a", 64), strings.Repeat("b", 64)
	journal := map[string]any{
		"schema": 7, "workspace": workspace, "slug": "example", "operation_id": strings.Repeat("c", 64),
		"phase": "prepared", "lifecycle": "archived", "retained_thread_id": nil,
		"archive_operation_id": archive, "snajpagent_archive_sha256": digest, "snajpagent_tracking_local": true,
		"plan_sha256": digest, "target_state_sha256": digest, "target_portal_sha256": digest,
	}
	read := func() (*LifecycleProgress, error) {
		t.Helper()
		wire, err := json.Marshal(journal)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, wire, 0600); err != nil {
			t.Fatal(err)
		}
		return PendingLifecycleProgress(workspace, "example")
	}
	before, err := read()
	if err != nil || before.ManagedRevive == nil ||
		*before.ManagedRevive != (ManagedReviveOrigin{ArchiveOperation: archive, ArchiveSHA256: digest,
			PlanSHA256: digest, TargetStateSHA256: digest, TargetPortalSHA256: digest}) {
		t.Fatal("managed revive archive proof is missing", err)
	}
	journal["phase"] = "runtime_starting"
	after, err := read()
	if err != nil || after.Evidence != before.Evidence {
		t.Fatal("managed revive changed archive proof across phase publication", err)
	}
	journal["retained_thread_id"] = "other"
	if _, err := read(); err == nil {
		t.Fatal("managed revive admitted a Codex root")
	}
	journal["retained_thread_id"] = nil
	delete(journal, "snajpagent_archive_sha256")
	if _, err := read(); err == nil {
		t.Fatal("managed revive admitted a missing archive proof")
	}
}

func TestPendingLifecycleProgressKeepsManagedArchiveAcrossDrain(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "worktrees", ".locks", "example.archive.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	prepare := map[string]any{"Generation": 0, "RequestID": strings.Repeat("a", 32)}
	record := map[string]any{
		"schema": 2, "phase": "sampled", "prepare": prepare,
		"sample": map[string]string{"communication_sha256": strings.Repeat("b", 64)},
	}
	journal := map[string]any{
		"schema": 6, "workspace": workspace, "slug": "example", "operation_id": strings.Repeat("c", 64),
		"phase": "prepared", "mode": "archived", "retained_thread_id": nil, "snajpagent": record,
	}
	read := func() string {
		t.Helper()
		wire, err := json.Marshal(journal)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, wire, 0600); err != nil {
			t.Fatal(err)
		}
		progress, err := PendingLifecycleProgress(workspace, "example")
		if err != nil {
			t.Fatal(err)
		}
		return progress.Evidence
	}
	before := read()
	prepare["Generation"] = uint64(9007199254740993)
	record["phase"], record["receipt"], record["drained"] = "drained", map[string]string{}, map[string]string{}
	journal["phase"] = "tracking_archived"
	if got := read(); got != before {
		t.Fatal("proved progress changed the original operation")
	}
	prepare["RequestID"] = strings.Repeat("d", 32)
	if got := read(); got == before {
		t.Fatal("a replacement managed prepare request matched the original operation")
	}
}

func TestPendingLifecycleProgressBindsImmutableEvidenceAcrossPhaseWrites(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "example.archive.json")
	write := func(phase, thread string) {
		t.Helper()
		payload := fmt.Sprintf(`{"schema":2,"slug":"example","workspace":%q,"operation_id":%q,"mode":"complete","phase":%q,"retained_thread_id":%s,"target_tracking_sha256":%q}`,
			workspace, strings.Repeat("a", 64), phase, thread, strings.Repeat("b", 64))
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("prepared", `"root-a"`)
	before, err := PendingLifecycleProgress(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	write("tracking_committed", `"root-a"`)
	after, err := PendingLifecycleProgress(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	if before.Evidence == "" || before.Evidence != after.Evidence || !after.RootRecorded || after.RetainedThreadID == nil || *after.RetainedThreadID != "root-a" {
		t.Fatalf("phase write changed journal ownership: %#v, %#v", before, after)
	}
	write("tracking_committed", `"root-b"`)
	changed, err := PendingLifecycleProgress(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	if changed.Evidence == after.Evidence {
		t.Fatal("root change retained journal evidence")
	}
	write("tracking_committed", `null`)
	absent, err := PendingLifecycleProgress(workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	if !absent.RootRecorded || absent.RetainedThreadID != nil {
		t.Fatalf("root absence = %#v", absent)
	}
	write("tracking_committed", `{}`)
	if _, err := PendingLifecycleProgress(workspace, "example"); err == nil {
		t.Fatal("malformed retained root was accepted")
	}
}

func TestPendingLifecycleProgressToleratesAtomicJournalReplacement(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "example.archive.json")
	payload := []byte(`{"schema":2,"slug":"example","workspace":"` + workspace + `","phase":"prepared","mode":"complete","operation_id":"` + strings.Repeat("a", 64) + `"}`)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	errorsSeen := make(chan error, 4)
	done := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				progress, err := PendingLifecycleProgress(workspace, "example")
				if err != nil {
					errorsSeen <- err
					return
				}
				if progress != nil && progress.Operation != "archive" {
					errorsSeen <- errors.New("wrong lifecycle operation")
					return
				}
			}
		}()
	}
	for index := range 500 {
		temporary := filepath.Join(root, fmt.Sprintf("journal-%d.tmp", index))
		if err := os.WriteFile(temporary, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(temporary, path); err != nil {
			t.Fatal(err)
		}
	}
	close(done)
	readers.Wait()
	close(errorsSeen)
	for err := range errorsSeen {
		t.Fatal(err)
	}
}

func TestPendingLifecyclesIncludesJournalOnlyDeletion(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := `{"schema":1,"slug":"example","workspace":"` + workspace + `","phase":"tracking_preserved","force":false,"operation_id":"` + strings.Repeat("a", 64) + `"}`
	if err := os.WriteFile(filepath.Join(root, "example.removal.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}

	pending, err := PendingLifecycles(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if pending["example"].Operation != "delete" || pending["example"].Phase != "tracking_preserved" ||
		pending["example"].JournalID != strings.Repeat("a", 64) {
		t.Fatalf("pending lifecycles = %#v", pending)
	}
}

func TestPendingLifecycleProgressRejectsAnInvalidOperationIdentity(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := `{"schema":1,"slug":"example","workspace":"` + workspace + `","phase":"prepared","force":false,"operation_id":"NOT-AN-ID"}`
	if err := os.WriteFile(filepath.Join(root, "example.removal.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PendingLifecycleProgress(workspace, "example"); err == nil ||
		!strings.Contains(err.Error(), "operation identity") {
		t.Fatalf("invalid operation identity error = %v", err)
	}
}

func TestPendingLifecycleProgressRejectsFIFOWithoutBlocking(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "example.removal.json"), 0o600); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	_, err := PendingLifecycleProgress(workspace, "example")
	if err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("FIFO lifecycle journal error = %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("FIFO lifecycle journal blocked for %s", elapsed)
	}
}

func TestPendingLifecycleProgressRejectsAnInvalidOrForeignPhase(t *testing.T) {
	for _, payload := range []string{
		`{"slug":"other","workspace":"WORKSPACE","phase":"prepared","mode":"complete","operation_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"slug":"example","workspace":"WORKSPACE","phase":"invented","mode":"complete","operation_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"slug":"example","workspace":"WORKSPACE","phase":"prepared","mode":"invented","operation_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
	} {
		workspace := t.TempDir()
		root := filepath.Join(workspace, "worktrees", ".locks")
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		payload = strings.ReplaceAll(payload, "WORKSPACE", workspace)
		if err := os.WriteFile(filepath.Join(root, "example.archive.json"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := PendingLifecycleProgress(workspace, "example"); err == nil {
			t.Fatal("invalid progress was accepted")
		}
	}
}

func TestPendingLifecycleFailsClosedForConflictingOrUnsafeState(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "worktrees", ".locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".archive.json", ".removal.json"} {
		if err := os.WriteFile(filepath.Join(root, "example"+suffix), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := PendingLifecycle(workspace, "example"); err == nil {
		t.Fatal("expected conflicting journals to fail closed")
	}

	if err := os.Remove(filepath.Join(root, "example.removal.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "example.archive.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PendingLifecycle(workspace, "example"); err == nil {
		t.Fatal("expected an unsafe journal to fail closed")
	}
}
