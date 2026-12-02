package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func writeWorkerReaderJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

// Reuse the retained original/current-child fixture; only its supported format
// generation changes. These tests never manufacture execution grants in product.
func boundWorkerReaderFixture(t *testing.T, stateSchema, bindingSchema int) (*Server, *teamruntime.Store, codexproviders.State, string) {
	t.Helper()
	s, store, _, statePath := lifecycleBoundCaptureFixture(t)
	selected, err := filepath.EvalSymlinks(s.config.HostProfile)
	if err != nil {
		t.Fatal(err)
	}
	s.config.PackageRoot, s.config.WorkspaceName = selected, "registered"
	triple := map[string]int{"codexProviderBindingStateSchema": 3, "codexProviderForkTransitionPolicy": 1, "codexRuntimeAuthoritySchema": 3}
	if stateSchema == 4 {
		triple = map[string]int{"codexProviderBindingStateSchema": 4, "codexProviderForkTransitionPolicy": 2, "codexRuntimeAuthoritySchema": 4}
	}
	writeWorkerReaderJSON(t, filepath.Join(selected, "share/workspace-portal/runtime-contract.json"), triple)
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state codexproviders.State
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state.Schema = stateSchema
	if stateSchema == 4 {
		state.Workers = map[string]codexproviders.WorkerSelection{}
	}
	writeWorkerReaderJSON(t, statePath, state)
	if bindingSchema == 4 {
		manifest := filepath.Join(s.config.Workspace, "work/example/portal.yml")
		data, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		updated := strings.Replace(strings.Replace(string(data), "schema: 6", "schema: 7", 1), "binding_schema: 3", "binding_schema: 4", 1)
		if err := os.WriteFile(manifest, []byte(updated), 0600); err != nil {
			t.Fatal(err)
		}
		authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
		if err != nil {
			t.Fatal(err)
		}
		authority.Schema = 4
		writeWorkerReaderJSON(t, filepath.Join(s.config.AuthorityDir, "example.json"), authority)
	}
	return s, store, state, statePath
}

func TestProviderWatchBoundResumeRequiresCurrentEligibleGrant(t *testing.T) {
	for _, versions := range [][2]int{{3, 3}, {4, 3}, {4, 4}} {
		t.Run(fmt.Sprintf("state%d-binding%d", versions[0], versions[1]), func(t *testing.T) {
			s, store, state, statePath := boundWorkerReaderFixture(t, versions[0], versions[1])
			// The observer's outer RecoverSessions gate supplies no restriction.
			s.config.RecoverSessions = false
			if !s.providerThreadResumeAllowed("root-child") {
				t.Fatal("current granted lead was refused")
			}
			for _, denied := range []string{"thread-1", "member-origin", "member-child", "foreign-thread"} {
				if s.providerThreadResumeAllowed(denied) {
					t.Fatal("ungranted or noncurrent watch resumed", denied)
				}
			}
			ctx := context.Background()
			if err := s.recoveryStore().Update(ctx, "example", func(r *session.Recovery) error {
				r.ActiveThreads = append(r.ActiveThreads, "member-child")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !s.providerThreadResumeAllowed("member-child") {
				t.Fatal("current granted ready member was refused")
			}
			record, err := s.recoveryStore().Load("example")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.recoveryStore().Update(ctx, "example", func(r *session.Recovery) error { r.SocketIdentity = "old-epoch"; return nil }); err != nil {
				t.Fatal(err)
			}
			if s.providerThreadResumeAllowed("root-child") || s.providerThreadResumeAllowed("member-child") {
				t.Fatal("old-epoch grant resumed")
			}
			if err := s.recoveryStore().Update(ctx, "example", func(r *session.Recovery) error { *r = record; return nil }); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Update(ctx, "example", "thread-1", false, func(r *teamruntime.Roster) error {
				r.Members[0].State = "removed"
				now := time.Now().UTC()
				r.Members[0].RemovedAt = &now
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if s.providerThreadResumeAllowed("member-child") || !s.providerThreadResumeAllowed("root-child") {
				t.Fatal("removed member retained permission or affected the lead")
			}
			authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, "example", s.config.Workspace)
			if err != nil {
				t.Fatal(err)
			}
			stale := authority
			stale.CodexBindingRevision++
			writeWorkerReaderJSON(t, filepath.Join(s.config.AuthorityDir, "example.json"), stale)
			if s.providerThreadResumeAllowed("root-child") {
				t.Fatal("stale authority resumed")
			}
			writeWorkerReaderJSON(t, filepath.Join(s.config.AuthorityDir, "example.json"), authority)
			catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
			if err != nil {
				t.Fatal(err)
			}
			state.Operation = &codexproviders.Operation{ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Target: "openai", CatalogDigest: catalog.Digest,
				Phase: "applying", Strategy: "fork-v1", Stage: "forking", Blockers: []string{}, Sessions: []string{"example"}, Roots: map[string]string{"example": "thread-1"}}
			writeWorkerReaderJSON(t, statePath, state)
			if _, err := s.providerWatchState(); err != nil {
				t.Fatal("reserved watch state fixture is invalid", err)
			}
			if s.providerThreadResumeAllowed("root-child") {
				t.Fatal("provider reservation lost its resume fence")
			}
		})
	}
}

type watchRefreshRecorder struct {
	*boundRecoveryTestCodex
	refreshed chan string
}

func (c *watchRefreshRecorder) RefreshThreadSubscription(_ context.Context, thread string) error {
	c.refreshed <- thread
	return nil
}

func TestProviderWatchSchema4SavedMarkerResolvesCurrentMember(t *testing.T) {
	for _, fault := range []string{"none", "waiting", "superseded", "replaced-member"} {
		t.Run(fault, func(t *testing.T) {
			s, store, state, statePath := boundWorkerReaderFixture(t, 4, 4)
			recorder := &watchRefreshRecorder{boundRecoveryTestCodex: s.config.Codex.(*boundRecoveryTestCodex), refreshed: make(chan string, 8)}
			s.config.Codex = recorder
			catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
			if err != nil {
				t.Fatal(err)
			}
			const operation = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
			state.Operation = &codexproviders.Operation{ID: operation, Target: "openai", CatalogDigest: catalog.Digest, Phase: "applied", Strategy: "fork-v1", Stage: "restoring-terminals", Blockers: []string{}, Sessions: []string{"example"}, Roots: map[string]string{"example": "thread-1"}}
			if fault == "waiting" {
				state.Operation.Phase, state.Operation.Stage = "waiting", "accepted"
			}
			if fault == "superseded" {
				state.Operation.ID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
			}
			writeWorkerReaderJSON(t, statePath, state)
			if fault == "replaced-member" {
				if _, err := store.Update(context.Background(), "example", "thread-1", false, func(r *teamruntime.Roster) error {
					r.Members[0].Thread = "replacement-origin"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			directory := filepath.Dir(statePath)
			marker := filepath.Join(directory, operation+".watch.json")
			writeWorkerReaderJSON(t, marker, map[string]any{"schema": 1, "operation": operation, "workspace": s.config.Workspace, "socket": s.config.CodexSocket})
			writeWorkerReaderJSON(t, filepath.Join(directory, operation+".snapshot.json"), map[string]any{"schema": 1, "operation": operation, "workspace": s.config.Workspace, "threads": []any{
				map[string]string{"ID": "member-origin", "Slug": "example", "Cwd": filepath.Join(s.config.Workspace, "work/example"), "MemberAddress": "implementer0"},
			}})
			if _, err := s.providerWatchState(); err != nil {
				t.Fatal("saved watch state fixture is invalid", err)
			}
			if fault == "none" {
				if err := s.requireCurrentHostProfileFor("example"); err != nil {
					t.Fatal("saved watch package admission fixture is invalid", err)
				}
				if current, err := store.ResolveConversation("example", "thread-1", "implementer0", "member-origin"); err != nil || current.ThreadID != "member-child" {
					t.Fatal("saved watch current target fixture is invalid", current, err)
				}
			}
			s.startProviderWatchRecovery()
			defer s.Close()
			if fault == "none" {
				select {
				case target := <-recorder.refreshed:
					if target != "member-child" {
						t.Fatal("saved watch refreshed original or unrelated target", target)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("current saved watch was not refreshed")
				}
				return
			}
			select {
			case target := <-recorder.refreshed:
				t.Fatal("invalid saved watch reached native refresh", fault, target)
			case <-time.After(1200 * time.Millisecond):
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal("unreconciled marker was discarded", err)
			}
		})
	}
}
