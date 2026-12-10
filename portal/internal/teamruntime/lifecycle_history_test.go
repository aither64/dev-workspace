package teamruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
)

func lifecycleHistoryFixture(t *testing.T, hops int, operation string) (Service, *testClient, LifecycleSelection, string) {
	t.Helper()
	store, err := NewStore(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	statePath, _ := boundLineageFixture(t, store, hops)
	targets, err := store.CaptureLifecycleTargets("bound", "origin-root", operation)
	if err != nil {
		t.Fatal(err)
	}
	// This helper runs after ordinary member retirement, including on retries.
	if _, err := store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
		roster.Members[0].State = "archived"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client := &testClient{archived: map[string]bool{"current-member": true}}
	ids := []string{"current-root", "origin-root", "current-member", "origin-member", "unrelated"}
	if hops == 2 {
		ids = append(ids, "middle-origin-root", "middle-origin-member")
	}
	project := "11111111-1111-1111-1111-111111111111"
	for _, id := range ids {
		thread := codex.ThreadMetadata{ID: id, Cwd: filepath.Join(store.workspace, "work", "bound"), Source: "vscode"}
		if strings.Contains(id, "member") {
			thread.ProjectID = &project
		}
		client.threads = append(client.threads, thread)
	}
	return Service{Store: store, Client: client}, client, LifecycleSelection{Operation: operation, Targets: targets}, statePath
}

func TestArchiveLifecyclePredecessorsRetiresSealedLineageAndRetries(t *testing.T) {
	for _, operation := range []string{"archive", "delete"} {
		for _, hops := range []int{1, 2} {
			for _, force := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/hops=%d/force=%t", operation, hops, force), func(t *testing.T) {
					service, client, selection, statePath := lifecycleHistoryFixture(t, hops, operation)
					before, err := os.ReadFile(statePath)
					if err != nil {
						t.Fatal(err)
					}
					// A native archive that succeeds but loses its reply is reconciled.
					client.archiveResultError = errors.New("lost archive response")
					if err := service.ArchiveLifecyclePredecessors(context.Background(), "bound", "origin-root", selection, force); err != nil {
						t.Fatal(err)
					}
					want := []string{"origin-root", "origin-member"}
					if hops == 2 {
						want = []string{"middle-origin-root", "origin-root", "middle-origin-member", "origin-member"}
					}
					if !reflect.DeepEqual(client.archives, want) || client.archived["current-root"] || client.archived["unrelated"] {
						t.Fatalf("wrong retirement set: %v", client.archives)
					}
					if force {
						if !reflect.DeepEqual(client.interrupts, want) {
							t.Fatal("explicit archive missed predecessor queue/goal shutdown", client.interrupts)
						}
					} else if len(client.interrupts) != 0 {
						t.Fatal("ordinary retirement interrupted a predecessor")
					}
					if err := service.ArchiveLifecyclePredecessors(context.Background(), "bound", "origin-root", selection, force); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(client.archives, want) || client.listCalls != 0 || len(client.resumes) != 0 || len(client.starts) != 0 {
						t.Fatal("retry replayed retirement, scanned history or started a conversation")
					}
					after, err := os.ReadFile(statePath)
					if err != nil || string(before) != string(after) {
						t.Fatal("retirement changed provider state", err)
					}
				})
			}
		}
	}
}

func TestArchiveLifecyclePredecessorsRejectsUnprovedSelectionBeforeEffects(t *testing.T) {
	for _, fault := range []string{"revision", "missing-evidence", "cwd", "project", "busy", "submission", "missing-history"} {
		t.Run(fault, func(t *testing.T) {
			service, client, selection, statePath := lifecycleHistoryFixture(t, 2, "archive")
			switch fault {
			case "revision":
				selection.Targets.Revision++
			case "missing-evidence":
				if err := os.Remove(filepath.Join(filepath.Dir(statePath), "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb.snapshot.json.evidence")); err != nil {
					t.Fatal(err)
				}
			case "cwd":
				client.threads[3].Cwd += "-foreign"
			case "project":
				client.threads[3].ProjectID = nil
			case "busy":
				client.idleErrors = map[string]error{"origin-member": errors.New("active turn")}
			case "submission":
				client.unresolvedAttempts = map[string]bool{"origin-member": true}
			case "missing-history":
				client.freshThreads = map[string]bool{"origin-member": true}
			}
			if err := service.ArchiveLifecyclePredecessors(context.Background(), "bound", "origin-root", selection, false); err == nil {
				t.Fatal("unsafe predecessor retirement was accepted")
			}
			if len(client.archives)+len(client.interrupts)+len(client.clearedThreads) != 0 {
				t.Fatal("preflight failure mutated conversations")
			}
		})
	}
}

func TestArchiveLifecyclePredecessorsKeepsLegacyAbsence(t *testing.T) {
	if err := (Service{}).ArchiveLifecyclePredecessors(context.Background(), "legacy", "root", LifecycleSelection{Operation: "archive"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveReadyRecognizesOnlyIdleSealedPredecessors(t *testing.T) {
	for _, fault := range []string{"none", "unknown", "busy", "submission"} {
		t.Run(fault, func(t *testing.T) {
			service, client, selection, _ := lifecycleHistoryFixture(t, 2, "archive")
			if fault != "unknown" {
				var owned []codex.ThreadMetadata
				for _, thread := range client.threads {
					if thread.ID != "unrelated" {
						owned = append(owned, thread)
					}
				}
				client.threads = owned
			}
			if fault == "busy" {
				client.idleErrors = map[string]error{"origin-member": errors.New("active turn")}
			}
			if fault == "submission" {
				client.unresolvedAttempts = map[string]bool{"origin-root": true}
			}
			err := service.RequireArchiveReadyAll(context.Background(), "bound", "origin-root", selection)
			if (err == nil) != (fault == "none") {
				t.Fatalf("preflight result: %v", err)
			}
			if len(client.archives)+len(client.interrupts)+len(client.clearedThreads) != 0 {
				t.Fatal("preflight mutated conversations")
			}
		})
	}
}
