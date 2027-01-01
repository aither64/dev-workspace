package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedCohortOuterLifecycleSize(t *testing.T) {
	// Total bytes including LF from the representative 6–10 writer shapes.
	// The second Archive includes the corresponding completed first Resume.
	sizes := []struct {
		writers           int
		archive, recovery [2]int
	}{
		{6, [2]int{27227, 69349}, [2]int{40962, 94156}},
		{7, [2]int{31104, 79199}, [2]int{46978, 107994}},
		{8, [2]int{34987, 89083}, [2]int{53000, 121866}},
		{9, [2]int{38870, 98995}, [2]int{59022, 135766}},
		{10, [2]int{42744, 108926}, [2]int{65035, 149685}},
	}
	for _, size := range sizes {
		t.Run(fmt.Sprint(size.writers), func(t *testing.T) {
			workspace := t.TempDir()
			const slug = "example"
			id := strings.Repeat("a", 64)
			locks := filepath.Join(workspace, "worktrees", ".locks")
			if err := os.MkdirAll(locks, 0700); err != nil {
				t.Fatal(err)
			}
			for i := range size.archive {
				record := outerCohortSizeRecord(workspace, slug, id, size.writers, i == 1)
				record["cohort"].(map[string]any)["room_irc"] = map[string]string{"generation": strings.Repeat("b", 32)}
				archive := map[string]any{"schema": 6, "workspace": workspace, "slug": slug,
					"operation_id": id, "phase": "prepared", "mode": "archived", "retained_thread_id": nil, "snajpagent": record}
				archivePath := filepath.Join(locks, slug+".archive.json")
				writeCohortSizeFixture(t, archivePath, archive, size.archive[i], false)
				pending, pendingErr := PendingLifecycle(workspace, slug)
				progress, raw, readErr := ReadManagedDrainProgress(workspace, slug)
				if pendingErr != nil || pending != "archive" || readErr != nil || progress == nil || !progress.ManagedDrain || len(raw) == 0 {
					t.Errorf("transfer=%d archive size=%d pending=%q (%v), progress error=%v", i+1, size.archive[i], pending, pendingErr, readErr)
				}
				if err := os.Remove(archivePath); err != nil {
					t.Fatal(err)
				}
				recovery := t.TempDir()
				if err := os.Chmod(recovery, 0700); err != nil {
					t.Fatal(err)
				}
				removal := map[string]any{"schema": 3, "state": "prepared", "phase": "thread_retiring", "force": false,
					"workspace": workspace, "slug": slug, "operation_id": id, "tracking": "work", "recovery": recovery, "snajpagent": record}
				removalPath := filepath.Join(locks, slug+".removal.json")
				writeCohortSizeFixture(t, removalPath, removal, size.archive[i], false)
				pending, pendingErr = PendingLifecycle(workspace, slug)
				progress, readErr = PendingLifecycleProgress(workspace, slug)
				if pendingErr != nil || pending != "delete" || readErr != nil || progress == nil || !progress.ManagedDrain {
					t.Errorf("transfer=%d removal size=%d pending=%q (%v), progress error=%v", i+1, size.archive[i], pending, pendingErr, readErr)
				}
				if err := os.Remove(removalPath); err != nil {
					t.Fatal(err)
				}
				recoveryPath := filepath.Join(recovery, "recovery.json")
				recoveryContents := writeCohortSizeFixture(t, recoveryPath, removal, size.recovery[i], true)
				if marker, got, err := readRemovalRecoveryMarker(recovery); err != nil || marker.OperationID != id || string(got) != string(recoveryContents) {
					t.Errorf("transfer=%d recovery size=%d read error=%v", i+1, size.recovery[i], err)
				}
			}
		})
	}
}

func outerCohortSizeRecord(workspace, slug, operation string, writers int, second bool) map[string]any {
	identity := map[string]any{"SessionID": strings.Repeat("d", 32), "InstanceID": strings.Repeat("e", 32)}
	prepare := map[string]any{"Owner": identity, "RequestID": strings.Repeat("b", 32), "Generation": 1}
	members := make([]map[string]any, 0, writers-1)
	resumed := make([]map[string]any, 0, writers-1)
	for i := 1; i < writers; i++ {
		members = append(members, map[string]any{
			"prepare": prepare, "receipt": map[string]any{"Request": prepare, "Proof": map[string]any{"Startup": map[string]int{"seq": 1}}},
			"sampled": map[string]any{"Owner": identity},
		})
		resumed = append(resumed, map[string]any{"owner": identity, "worker": map[string]any{"member": fmt.Sprint("implementer", i)}})
	}
	record := map[string]any{"schema": 4, "phase": "drained", "operation_id": operation, "prepare": prepare,
		"sample": map[string]any{"target": map[string]any{"session": map[string]any{"workspace": workspace, "slug": slug}}},
		"cohort": map[string]any{"members": members}}
	if second {
		record["schema"] = 5
		record["completed_resume"] = map[string]any{"phase": "ready", "owner": identity, "members": resumed,
			"request": map[string]any{"cohort": map[string]any{"members": resumed}, "operation_id": strings.Repeat("c", 64)}}
	}
	return record
}

func writeCohortSizeFixture(t *testing.T, path string, value map[string]any, size int, pretty bool) []byte {
	t.Helper()
	var data []byte
	var err error
	if pretty {
		data, err = json.MarshalIndent(value, "", "  ")
	} else {
		data, err = json.Marshal(value)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Supply the measured width inside the native arm using insignificant
	// JSON whitespace, without retaining any private proof or test data.
	start := bytes.Index(data, []byte(`"snajpagent":`))
	if start < 0 || len(data)+1 > size {
		t.Fatal("invalid fixture size")
	}
	cut := start + bytes.IndexByte(data[start:], '{') + 1
	withSpace := make([]byte, 0, size)
	withSpace = append(withSpace, data[:cut]...)
	withSpace = append(withSpace, bytes.Repeat([]byte(" "), size-len(data)-1)...)
	withSpace = append(withSpace, data[cut:]...)
	data = append(withSpace, '\n')
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestManagedCohortOuterLifecycleSizeLimits(t *testing.T) {
	workspace := t.TempDir()
	const slug = "example"
	id := strings.Repeat("a", 64)
	addMember := func(record map[string]any) {
		cohort := record["cohort"].(map[string]any)
		members := cohort["members"].([]map[string]any)
		cohort["members"] = append(members, members[0])
	}
	for _, tc := range []struct {
		name string
		size int
		edit func(map[string]any, map[string]any)
		want bool
	}{
		{"cohort at limit", 1 << 20, nil, true},
		{"cohort one byte over", 1<<20 + 1, nil, false},
		{"legacy at original limit", 64 << 10, func(_ map[string]any, record map[string]any) {
			record["schema"] = 1
			delete(record, "cohort")
			delete(record, "completed_resume")
		}, true},
		{"solo one byte over original limit", 64<<10 + 1, func(_ map[string]any, record map[string]any) {
			delete(record, "cohort")
		}, false},
		{"unrelated outer schema", 64<<10 + 1, func(outer, _ map[string]any) { outer["schema"] = 2 }, false},
		{"wrong native operation", 64<<10 + 1, func(_, record map[string]any) {
			record["operation_id"] = strings.Repeat("b", 64)
		}, false},
		{"archived removal with original operation", 64<<10 + 1, func(outer, record map[string]any) {
			original := strings.Repeat("b", 64)
			outer["tracking"], outer["snajpagent_archive_operation"] = "archive", original
			record["operation_id"] = original
		}, true},
		{"archived removal without original operation", 64<<10 + 1, func(outer, _ map[string]any) {
			outer["tracking"] = "archive"
		}, false},
		{"missing completed cohort", 64<<10 + 1, func(_, record map[string]any) {
			delete(record, "completed_resume")
		}, false},
		{"empty cohort", 64<<10 + 1, func(_, record map[string]any) {
			record["cohort"] = map[string]any{"members": []any{}}
		}, false},
		{"classic Team added a member after Resume", 64<<10 + 1, func(_, record map[string]any) {
			addMember(record)
		}, true},
		{"Full room grew after Resume", 64<<10 + 1, func(_, record map[string]any) {
			cohort := record["cohort"].(map[string]any)
			cohort["room_irc"] = map[string]string{"generation": strings.Repeat("b", 32)}
			members := cohort["members"].([]map[string]any)
			for i, m := range members {
				m["worker"] = map[string]any{"worker": map[string]string{"member": fmt.Sprint("implementer", i+1)}}
			}
			cohort["members"] = append(members, map[string]any{"prepare": members[0]["prepare"], "receipt": members[0]["receipt"], "sampled": members[0]["sampled"], "worker": map[string]any{"worker": map[string]string{"member": "reviewer0"}}})
		}, true},
		{"Full room changed its restored prefix", 64<<10 + 1, func(_, record map[string]any) {
			addMember(record)
			record["cohort"].(map[string]any)["room_irc"] = map[string]string{"generation": strings.Repeat("b", 32)}
		}, false},
		{"completed Ready lost a member", 64<<10 + 1, func(_, record map[string]any) {
			completed := record["completed_resume"].(map[string]any)
			completed["members"] = completed["members"].([]map[string]any)[1:]
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := outerCohortSizeRecord(workspace, slug, id, 6, true)
			recovery := t.TempDir()
			if err := os.Chmod(recovery, 0700); err != nil {
				t.Fatal(err)
			}
			removal := map[string]any{"schema": 3, "state": "prepared", "phase": "thread_retiring", "force": false,
				"workspace": workspace, "slug": slug, "operation_id": id, "tracking": "work", "recovery": recovery, "snajpagent": record}
			if tc.edit != nil {
				tc.edit(removal, record)
			}
			path := filepath.Join(recovery, "recovery.json")
			data := writeCohortSizeFixture(t, path, removal, tc.size, true)
			_, _, markerErr := readRemovalRecoveryMarker(recovery)
			_, _, progressErr := readLifecycleProgressFile(path, slug, workspace, "delete", nil)
			envelopeErr := ValidateLargeManagedRemoval(data)
			for _, err := range []error{markerErr, progressErr, envelopeErr} {
				if (err == nil) != tc.want {
					t.Fatalf("accept %t, bytes=%d: %v", tc.want, tc.size, err)
				}
			}
		})
	}
}

func TestManagedCohortOuterMetadataUsesWholeEnvelopeLimit(t *testing.T) {
	workspace := t.TempDir()
	const slug = "example"
	operation := strings.Repeat("a", 64)
	record := outerCohortSizeRecord(workspace, slug, operation, 6, false)
	heads := map[string]string{}
	var worktrees []map[string]any
	for i := 0; i < 1000; i++ {
		name := fmt.Sprintf("project-%04d", i)
		heads[name] = operation
		worktrees = append(worktrees, map[string]any{
			"name": name, "project": name, "path": filepath.Join(workspace, "worktrees", slug, name),
			"git_common_dir": filepath.Join(workspace, "repos", name+".git"), "branch": "example",
			"head_sha": operation, "dirty": false, "removed": false,
		})
	}
	const size = 768 << 10
	for _, tc := range []struct {
		operation, phase string
		fields           map[string]any
	}{
		{"archive", "prepared", map[string]any{"schema": 6, "mode": "archived", "retained_thread_id": nil, "proven_heads": heads}},
		{"delete", "thread_retiring", map[string]any{"schema": 3, "state": "prepared", "force": false, "tracking": "work", "worktrees": worktrees, "worktrees_sealed": true}},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			tc.fields["workspace"], tc.fields["slug"], tc.fields["operation_id"] = workspace, slug, operation
			tc.fields["snajpagent"], tc.fields["phase"] = record, tc.phase
			path := filepath.Join(t.TempDir(), "lifecycle.json")
			data := writeCohortSizeFixture(t, path, tc.fields, size, true)
			fields, err := readLifecycleObject(data, 1<<20)
			if err != nil || len(data)-len(fields["snajpagent"]) <= 64<<10 {
				t.Fatalf("fixture did not exceed the former metadata limit: %v", err)
			}
			if progress, found, err := readLifecycleProgressFile(path, slug, workspace, tc.operation, nil); err != nil || !found || !progress.ManagedDrain {
				t.Fatalf("matching wide envelope: %v", err)
			}
			if tc.operation == "delete" {
				if _, _, err := readRemovalMarkerFile(path); err != nil {
					t.Fatalf("matching wide recovery copy: %v", err)
				}
			}
		})
	}
}
