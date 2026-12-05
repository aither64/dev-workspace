package teamruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type semanticTestClient struct {
	*testClient
	tokens         map[string]string
	failure        string
	busy           string
	afterObserve   func(string)
	rootStates     []workspacecodex.ArchiveState
	rootFailure    error
	observeFailure error
	observed       int
}

type semanticOriginTestClient struct {
	*memberOriginTestClient
	tokens       map[string]string
	failure      string
	busy         string
	afterObserve func(string)
	observed     int
}

func (client *semanticOriginTestClient) ObserveThreadIdentity(_ context.Context, id, cwd, project string, _ workspacecodex.ArchiveState) (workspacecodex.ThreadObservation, error) {
	client.observed++
	if client.afterObserve != nil {
		client.afterObserve(id)
	}
	if id == client.failure {
		return workspacecodex.ThreadObservation{}, &workspacecodex.ObservationError{Code: "submission_unverified", Message: "opaque failure"}
	}
	return workspacecodex.ThreadObservation{Schema: 1, ThreadID: id, Cwd: cwd, ActivityKnown: true, Idle: id != client.busy, ActivityToken: client.tokens[id], Diagnostics: []workspacecodex.ObservationDiagnostic{}}, nil
}

func (client *semanticTestClient) ProveArchivedRootThread(ctx context.Context, id, cwd string) (workspacecodex.ArchiveState, error) {
	if client.rootFailure != nil {
		return workspacecodex.ArchiveUnknown, client.rootFailure
	}
	if len(client.rootStates) > 0 {
		value := client.rootStates[0]
		client.rootStates = client.rootStates[1:]
		return value, nil
	}
	return client.ProveArchivedThread(ctx, id, cwd, "")
}
func (client *semanticTestClient) ObserveThreadIdentity(_ context.Context, id, cwd, project string, _ workspacecodex.ArchiveState) (workspacecodex.ThreadObservation, error) {
	client.observed++
	if client.observeFailure != nil {
		return workspacecodex.ThreadObservation{}, client.observeFailure
	}
	if client.afterObserve != nil {
		client.afterObserve(id)
	}
	if id == client.failure {
		return workspacecodex.ThreadObservation{}, &workspacecodex.ObservationError{Code: "submission_unverified", Message: "opaque failure"}
	}
	return workspacecodex.ThreadObservation{Schema: 1, ThreadID: id, Cwd: cwd, ActivityKnown: true, Idle: id != client.busy, ActivityToken: client.tokens[id], Diagnostics: []workspacecodex.ObservationDiagnostic{}}, nil
}

// Share the existing serialized observation lineage with materialization owners.
func boundLineageFixture(t *testing.T, store *Store, hops int) (string, string) {
	t.Helper()
	if hops != 1 && hops != 2 {
		t.Fatal("unsupported fixture hop count")
	}
	statePath, authorityPath := boundReportingFixture(t, store)
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state codexproviders.State
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "openai", Providers: []codexproviders.Provider{
		{ID: "openai", Label: "OpenAI", Kind: "subscription"},
		{ID: "pool-b", Label: "Pool B", Kind: "codex-lb", BaseURL: "http://127.0.0.1:1/v1", TokenFile: filepath.Join(filepath.Dir(statePath), "pool.token")},
	}}
	encoded, _ := json.Marshal(catalog)
	if err := os.WriteFile(codexproviders.CatalogPath(), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	op1, op2 := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	digest1 := ""
	binding := state.Bindings["bound"]
	for i, op := range []string{op1, op2}[:hops] {
		evidence := codexproviders.BindingEvidence{Schema: 1, OperationID: op, Workspace: state.Workspace, Root: state.Root, Socket: state.Socket, PreviousBindingRevision: uint64(i + 1), CommittedBindingRevision: uint64(i + 2), SnapshotDigest: strings.Repeat("e", 64)}
		oldProvider, nextProvider := "openai", "pool-b"
		if i == 1 {
			oldProvider, nextProvider = nextProvider, oldProvider
		}
		for _, row := range [][2]string{{"lead", "origin-root"}, {"implementer0", "origin-member"}} {
			old, next, previous := row[1], "current-"+strings.TrimPrefix(row[1], "origin-"), ""
			if i+1 < hops {
				next = "middle-" + row[1]
			}
			if i == 1 {
				old, previous = "middle-"+row[1], op1
			}
			evidence.Participants = append(evidence.Participants, codexproviders.BindingParticipant{Key: codexproviders.BindingKey{Workspace: store.workspace, Slug: "bound", RootThreadID: "origin-root", Incarnation: binding.Incarnation, Member: row[0], OriginalThreadID: row[1]}, OldThreadID: old, NewThreadID: next, OldProvider: oldProvider, NewProvider: nextProvider, PreviousOperationID: previous, PreviousEvidenceDigest: digest1})
		}
		sealed, _ := json.Marshal(evidence)
		sum := sha256.Sum256(sealed)
		digest := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), op+".snapshot.json.evidence"), sealed, 0600); err != nil {
			t.Fatal(err)
		}
		digest1 = digest
		if i+1 == hops {
			for original, c := range binding.Conversations {
				c.OperationID, c.EvidenceDigest, c.Provider = op, digest, nextProvider
				binding.Conversations[original] = c
			}
			state.Active = nextProvider
		}
	}
	binding.Revision = uint64(hops + 1)
	state.BindingRevision = binding.Revision
	state.Bindings["bound"] = binding
	encoded, _ = json.Marshal(state)
	if err := os.WriteFile(statePath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(authorityPath)
	if err != nil {
		t.Fatal(err)
	}
	var authority map[string]any
	if err := json.Unmarshal(raw, &authority); err != nil {
		t.Fatal(err)
	}
	authority["codex_binding_revision"] = binding.Revision
	encoded, _ = json.Marshal(authority)
	if err := os.WriteFile(authorityPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	return statePath, authorityPath
}

func rewriteBoundEvidence(t *testing.T, statePath, operation string, change func(*codexproviders.BindingEvidence)) {
	t.Helper()
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state codexproviders.State
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(statePath), operation+".snapshot.json.evidence")
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var evidence codexproviders.BindingEvidence
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	change(&evidence)
	sealed, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(sealed)
	digest := hex.EncodeToString(sum[:])
	binding := state.Bindings["bound"]
	for original, conversation := range binding.Conversations {
		if conversation.OperationID == operation {
			conversation.EvidenceDigest = digest
			binding.Conversations[original] = conversation
		}
	}
	state.Bindings["bound"] = binding
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, sealed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBoundRetainedObservationUsesCurrentAndSealedHistoryOnly(t *testing.T) {
	tests := []struct {
		name  string
		hops  int
		fault string
	}{
		{"one-hop", 1, "none"},
		{"two-hop", 2, "none"},
		{"busy-ancestor", 2, "busy-ancestor"},
		{"unknown-ancestor", 2, "unknown-ancestor"},
		{"foreign-ancestor", 2, "foreign-ancestor"},
		{"stale-binding", 2, "stale-binding"},
		{"final-parent-evidence-drift", 2, "final-parent-evidence-drift"},
		{"missing-parent-evidence", 2, "missing-parent-evidence"},
		{"unsealed-parent-evidence", 2, "unsealed-parent-evidence"},
		{"wrong-parent", 2, "wrong-parent"},
		{"mismatched-key", 2, "mismatched-key"},
		{"ambiguous-evidence", 2, "ambiguous-evidence"},
		{"original-key-mismatch", 2, "original-key-mismatch"},
		{"retired-current", 2, "retired-current"},
		{"archived-no-authority", 2, "archived-no-authority"},
		{"foreign-unsealed", 2, "foreign-unsealed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			statePath, authorityPath := boundLineageFixture(t, store, test.hops)
			latestOperation := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			if test.hops == 2 {
				latestOperation = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
			}
			switch test.fault {
			case "missing-parent-evidence":
				if err := os.Remove(filepath.Join(filepath.Dir(statePath), latestOperation+".snapshot.json.evidence")); err != nil {
					t.Fatal(err)
				}
			case "unsealed-parent-evidence":
				if err := os.WriteFile(filepath.Join(filepath.Dir(statePath), latestOperation+".snapshot.json.evidence"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong-parent":
				rewriteBoundEvidence(t, statePath, latestOperation, func(evidence *codexproviders.BindingEvidence) {
					for i := range evidence.Participants {
						if evidence.Participants[i].Key.Member == "implementer0" {
							evidence.Participants[i].OldThreadID = "wrong-parent"
						}
					}
				})
			case "mismatched-key":
				rewriteBoundEvidence(t, statePath, latestOperation, func(evidence *codexproviders.BindingEvidence) {
					for i := range evidence.Participants {
						if evidence.Participants[i].Key.Member == "implementer0" {
							evidence.Participants[i].Key.Member = "implementer1"
						}
					}
				})
			case "ambiguous-evidence":
				rewriteBoundEvidence(t, statePath, latestOperation, func(evidence *codexproviders.BindingEvidence) {
					for _, participant := range evidence.Participants {
						if participant.Key.Member == "implementer0" {
							evidence.Participants = append(evidence.Participants, participant)
							break
						}
					}
				})
			case "original-key-mismatch":
				raw, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				var state codexproviders.State
				if err := json.Unmarshal(raw, &state); err != nil {
					t.Fatal(err)
				}
				binding := state.Bindings["bound"]
				conversation := binding.Conversations["origin-member"]
				conversation.Member = "implementer1"
				binding.Conversations["origin-member"] = conversation
				state.Bindings["bound"] = binding
				raw, _ = json.Marshal(state)
				if err := os.WriteFile(statePath, raw, 0600); err != nil {
					t.Fatal(err)
				}
			case "retired-current":
				if _, err := store.Update(context.Background(), "bound", "origin-root", false, func(roster *Roster) error {
					roster.Members[0].RetireIntent = "remove"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			var state codexproviders.State
			if err := json.Unmarshal(raw, &state); err != nil {
				t.Fatal(err)
			}
			project := "11111111-1111-1111-1111-111111111111"
			cwd := filepath.Join(store.workspace, "work", "bound")
			base := &testClient{archived: map[string]bool{}}
			tokens := map[string]string{}
			ids := []string{"current-root", "origin-root", "current-member", "origin-member"}
			if test.hops == 2 {
				ids = []string{"current-root", "middle-origin-root", "origin-root", "current-member", "middle-origin-member", "origin-member"}
			}
			for _, id := range ids {
				source := "vscode"
				var p *string
				if strings.Contains(id, "member") {
					source = "appServer"
					p = &project
				}
				base.threads = append(base.threads, codex.ThreadMetadata{ID: id, Cwd: cwd, Source: source, ProjectID: p})
				tokens[id] = id + "-token"
			}
			parents := map[string]string{"current-member": "origin-member"}
			if test.hops == 2 {
				parents = map[string]string{"current-member": "middle-origin-member", "middle-origin-member": "origin-member"}
			}
			origin := &memberOriginTestClient{testClient: base, cwd: cwd, project: project, parents: parents}
			client := &semanticOriginTestClient{memberOriginTestClient: origin, tokens: tokens}
			if test.fault == "busy-ancestor" {
				client.busy = "origin-root"
			}
			if test.fault == "unknown-ancestor" {
				client.failure = "middle-origin-member"
			}
			if test.fault == "foreign-ancestor" {
				base.threads[1].Cwd += "-foreign"
			}
			if test.fault == "foreign-unsealed" {
				base.threads = append(base.threads, codex.ThreadMetadata{ID: "unsealed", Cwd: cwd, Source: "exec"})
			}
			if test.fault == "stale-binding" {
				client.afterObserve = func(string) {
					state.BindingRevision = 4
					b := state.Bindings["bound"]
					b.Revision = 4
					state.Bindings["bound"] = b
					raw, _ := json.Marshal(state)
					if err := os.WriteFile(statePath, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if test.fault == "final-parent-evidence-drift" {
				drifted := false
				client.afterObserve = func(string) {
					if drifted {
						return
					}
					drifted = true
					path := filepath.Join(filepath.Dir(statePath), latestOperation+".snapshot.json.evidence")
					sealed, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, append(sealed, '\n'), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if test.fault == "archived-no-authority" {
				manifest, err := os.ReadFile(filepath.Join(cwd, "portal.yml"))
				if err != nil {
					t.Fatal(err)
				}
				manifest = append(manifest, []byte("finalized_at: '2026-11-25T00:00:00Z'\n")...)
				if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), manifest, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cwd, "state.md"), []byte("---\nlifecycle: archived\n---\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(store.workspace, "archive"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(cwd, filepath.Join(store.workspace, "archive", "bound")); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(authorityPath); err != nil {
					t.Fatal(err)
				}
				for _, thread := range base.threads {
					base.archived[thread.ID] = true
				}
			}
			service := Service{Store: store, Client: client, Workspace: store.workspace}
			result, err := service.ObserveRetained(context.Background(), "bound", "origin-root", "retained-identity")
			if err != nil {
				t.Fatal(err)
			}
			if test.fault == "none" || test.fault == "archived-no-authority" || test.fault == "busy-ancestor" {
				wantSubjects := 4
				if test.hops == 2 {
					wantSubjects = 6
				}
				if !result.ActivityKnown || len(result.Subjects) != wantSubjects || result.Subjects[0].ThreadID != "current-root" {
					t.Fatal("retained lineage not proved", result)
				}
				if result.Idle == (test.fault == "busy-ancestor") {
					t.Fatal("ancestor activity omitted", result)
				}
				want := []string{"fork:current-member:" + parents["current-member"], "fork:current-member:" + parents["current-member"]}
				if test.fault == "archived-no-authority" {
					want = nil
				}
				if !reflect.DeepEqual(origin.checks, want) {
					t.Fatal("current route lost sealed parent", origin.checks)
				}
			} else if result.ActivityKnown || result.Idle {
				t.Fatal("unsafe retained proof", test.fault, result)
			}
			if len(base.archives) != 0 || len(base.resumes) != 0 || len(base.sends) != 0 {
				t.Fatal("observation performed native effects", base)
			}
			if test.fault == "archived-no-authority" {
				if _, err := store.ResolveConversation("bound", "origin-root", "lead", "origin-root"); err == nil {
					t.Fatal("archived observation granted execution")
				}
			}
		})
	}
}

func TestRetainedObservationIgnoresFrozenForkSourceAsRouteParent(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(map[bool]string{false: "provenance-only", true: "native-snapshot"}[native], func(t *testing.T) {
			store, err := NewStore(t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			reportingFixture(t, store, "legacy", "origin-root", "origin-member")
			if _, err := store.Update(context.Background(), "legacy", "origin-root", false, func(roster *Roster) error {
				source := &ForkSourceSnapshot{Workspace: store.workspace, Slug: "source", RootThreadID: "source-root", Revision: 1, Digest: strings.Repeat("d", 64), Members: []ForkSourceMember{{Address: "implementer0", Thread: "source-member"}}}
				if native {
					source.SourceNativeThreadID = "snapshot-root"
					source.Members[0].SourceNativeThreadID = "snapshot-member"
				}
				roster.ForkSource = source
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			cwd := filepath.Join(store.workspace, "work", "legacy")
			project := "11111111-1111-1111-1111-111111111111"
			base := &testClient{threads: []codex.ThreadMetadata{{ID: "origin-root", Cwd: cwd, Source: "vscode"}, {ID: "origin-member", Cwd: cwd, Source: "appServer", ProjectID: &project}}}
			origin := &memberOriginTestClient{testClient: base, cwd: cwd, project: project, parents: map[string]string{}}
			client := &semanticOriginTestClient{memberOriginTestClient: origin, tokens: map[string]string{"origin-root": "root-token", "origin-member": "member-token"}}
			service := Service{Store: store, Client: client, Workspace: store.workspace}
			result, err := service.ObserveRetained(context.Background(), "legacy", "origin-root", "retained-identity")
			if err != nil || !result.ActivityKnown || len(result.Subjects) != 2 {
				t.Fatal("ordinary origin not observed", result, err)
			}
			if !reflect.DeepEqual(origin.checks, []string{"fresh:origin-member", "fresh:origin-member"}) || len(base.forkChecks) != 0 {
				t.Fatal("frozen fork snapshot promoted to route authority", origin.checks, base.forkChecks)
			}
		})
	}
}

func TestObserveRetainedAggregatesRootAndArchivedMemberWithoutSettingsActivity(t *testing.T) {
	service, base, members := archivePreflightFixture(t, false)
	client := &semanticTestClient{testClient: base, tokens: map[string]string{"root-one": "root-token", members[0].Thread: "archived-token", members[1].Thread: "member-token"}}
	service.Client = client
	first, err := service.ObserveRetained(context.Background(), "one", "root-one", "bound-target")
	if err != nil || !first.ActivityKnown || !first.Idle || len(first.Subjects) != 3 || first.LastActivityAt != nil {
		t.Fatalf("observation=%#v, %v", first, err)
	}
	if first.Subjects[0].ArchiveState != "active" || first.Subjects[1].ArchiveState != "archived" || first.Subjects[2].ArchiveState != "active" {
		t.Fatalf("archival evidence=%#v", first.Subjects)
	}
	_, err = service.Store.Update(context.Background(), "one", "root-one", false, func(roster *Roster) error { roster.Members[0].Model = "another-model"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	settings, err := service.ObserveRetained(context.Background(), "one", "root-one", "bound-target")
	if err != nil || settings.ActivityToken != first.ActivityToken {
		t.Fatalf("settings became activity: %#v %v", settings, err)
	}
	client.tokens[members[1].Thread] = "new-turn"
	changed, _ := service.ObserveRetained(context.Background(), "one", "root-one", "bound-target")
	if changed.ActivityToken == first.ActivityToken {
		t.Fatal("member turn did not change aggregate")
	}
	if len(base.archives) != 0 || len(base.clearedThreads) != 0 || len(base.resumes) != 0 {
		t.Fatal("observation mutated retained conversations")
	}
}

func TestRetainedActivityTokenExcludesArchivalProofAndKeepsOldPayload(t *testing.T) {
	identities := [][3]string{{"member", "thread", "project"}}
	subjects := []ObservationSubject{{Address: "lead", ThreadID: "root", ActivityToken: "turn", Idle: true}}
	old := workspacecodex.ObservationToken([]any{1, identities, subjects})
	for _, state := range []string{"active", "fresh", "archived"} {
		subjects[0].ArchiveState = state
		if token := retainedActivityToken(identities, subjects); token != old {
			t.Fatalf("%s changed activity", state)
		}
	}
	subjects[0].ActivityToken = "new-turn"
	if retainedActivityToken(identities, subjects) == old {
		t.Fatal("actual turn was omitted")
	}
}

func TestObserveRetainedRefusesUnknownOrDriftingArchivalState(t *testing.T) {
	for _, states := range [][]workspacecodex.ArchiveState{{workspacecodex.ArchiveUnknown}, {workspacecodex.ArchiveActive, workspacecodex.ArchiveArchived}} {
		service, base, members := archivePreflightFixture(t, false)
		service.Client = &semanticTestClient{testClient: base, tokens: map[string]string{"root-one": "root", members[0].Thread: "one", members[1].Thread: "two"}, rootStates: states}
		result, err := service.ObserveRetained(context.Background(), "one", "root-one", "bound")
		if err != nil || result.ActivityKnown || result.Idle {
			t.Fatalf("unsafe archival state=%#v %v", result, err)
		}
	}
}

func TestObserveRetainedUnknownSubmissionAndForeignSourceFailClosed(t *testing.T) {
	service, base, members := archivePreflightFixture(t, true)
	client := &semanticTestClient{testClient: base, tokens: map[string]string{"root-one": "root", members[0].Thread: "member", members[1].Thread: "member"}, failure: members[1].Thread}
	service.Client = client
	result, err := service.ObserveRetained(context.Background(), "one", "root-one", "bound-target")
	if err != nil || result.ActivityKnown || result.Idle || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "submission_unverified" {
		t.Fatalf("unknown=%#v, %v", result, err)
	}
	client.failure = ""
	listedBefore := len(base.listOptions)
	base.threads = append(base.threads, codex.ThreadMetadata{ID: "unknown-native", Cwd: base.threads[0].Cwd, Source: "exec"})
	result, _ = service.ObserveRetained(context.Background(), "one", "root-one", "bound-target")
	if result.ActivityKnown || result.Idle {
		t.Fatal("unknown noninteractive same-CWD conversation succeeded")
	}
	for _, options := range base.listOptions[listedBefore:] {
		if !reflect.DeepEqual(options.SourceKinds, workspacecodex.ArchiveDiscoverySourceKinds()) {
			t.Fatalf("incomplete discovery sources: %#v", options)
		}
	}
}

func TestRetainedObservationSafeFailureBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, stage, code, cause string
		observed                 int
	}{
		{"ownership", "team_ownership", "retained_set_unverified", "canceled", 0},
		{"roster", "roster_initial", "retained_set_unverified", "unclassified", 0},
		{"routes", "routes_initial", "retained_set_unverified", "unclassified", 0},
		{"native identity", "route_identity", "retained_set_unverified", "deadline", 0},
		{"native activity", "route_activity", "submission_unverified", "observation", 1},
		{"monitor", "monitor_inventory", "retained_set_unverified", "unclassified", 3},
		{"active set", "active_set", "retained_set_unverified", "unclassified", 3},
		{"final roster", "roster_final", "retained_set_unverified", "unclassified", 3},
		{"final routes", "routes_final", "retained_set_unverified", "unclassified", 3},
		{"final identity", "route_identity_final", "retained_set_unverified", "unclassified", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, base, members := archivePreflightFixture(t, false)
			client := &semanticTestClient{testClient: base, tokens: map[string]string{"root-one": "root", members[0].Thread: "one", members[1].Thread: "two"}}
			service.Client = client
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			secret := "secret-thread token=NEVER_LOG /private/raw-error"
			switch tc.name {
			case "ownership":
				cancel()
			case "roster":
				os.WriteFile(service.Store.path("one"), []byte(secret), 0600)
			case "routes":
				_, err := service.Store.Update(ctx, "one", "root-one", false, func(r *Roster) error { r.Members[0].State = "creating"; return nil })
				if err != nil {
					t.Fatal(err)
				}
			case "native identity":
				client.rootFailure = &codex.TransportError{Err: context.DeadlineExceeded}
			case "native activity":
				client.observeFailure = &workspacecodex.ObservationError{Code: "submission_unverified", Message: secret}
			case "monitor":
				hash := sha256.Sum256([]byte(service.Store.workspace))
				dir := filepath.Join(service.Store.stateRoot, "monitor-operations", hex.EncodeToString(hash[:]))
				os.MkdirAll(dir, 0700)
				os.WriteFile(filepath.Join(dir, strings.Repeat("1", 32)+".json"), []byte(secret), 0600)
			case "active set":
				base.threads = append(base.threads, codex.ThreadMetadata{ID: "foreign", Cwd: base.threads[0].Cwd, Source: "exec"})
			case "final roster":
				client.afterObserve = func(id string) {
					if id == members[1].Thread {
						_, err := service.Store.Update(ctx, "one", "root-one", false, func(r *Roster) error { r.Members[0].Thread = "changed-thread"; return nil })
						if err != nil {
							t.Fatal(err)
						}
					}
				}
			case "final routes":
				client.afterObserve = func(id string) {
					if id == members[1].Thread {
						dir := filepath.Join(service.Store.workspace, "work", "one")
						os.MkdirAll(dir, 0700)
						os.WriteFile(filepath.Join(dir, "portal.yml"), []byte("not: [yaml"), 0600)
					}
				}
			case "final identity":
				client.rootStates = []workspacecodex.ArchiveState{workspacecodex.ArchiveActive, workspacecodex.ArchiveArchived}
			}
			got, err := service.ObserveRetained(ctx, "one", "root-one", "target")
			if err != nil || got.ActivityKnown || got.Idle || got.ActivityToken != "" || got.Failure == nil {
				t.Fatal("unknown/refusal changed", got, err)
			}
			want := workspacecodex.ObservationFailure{Stage: tc.stage, Code: tc.code, Cause: tc.cause}
			if *got.Failure != want {
				t.Fatalf("safe tuple=%+v want=%+v", *got.Failure, want)
			}
			if client.observed != tc.observed {
				t.Fatalf("activity calls=%d want=%d", client.observed, tc.observed)
			}
			before, _ := json.Marshal(got)
			got.Failure = nil
			after, _ := json.Marshal(got)
			if string(before) != string(after) || strings.Contains(string(before), secret) {
				t.Fatal("metadata or raw error entered JSON")
			}
			if len(base.archives)+len(base.resumes)+len(base.deleted)+len(base.clearedThreads) != 0 {
				t.Fatal("failure exposure created effects")
			}
		})
	}
}
