package main

import (
	"context"
	"encoding/json"
	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"reflect"
	"strings"
	"testing"
)

func workerForkFixture(t *testing.T, provider, model string, lead bool) *forkProviderFixture {
	t.Helper()
	f := newForkProviderFixtureSettings(t, nil, true)
	f.targetProvider, f.targetModel = provider, model
	f.source.Schema, f.source.Strategy = 2, "fork-v2"
	f.source.Sessions = []string{"one"}
	f.source.Rosters = map[string]providerForkRoster{"one": f.source.Rosters["one"]}
	f.source.Origins = append([]providerForkSource{}, f.source.Participants[:2]...)
	p := f.source.Participants[1]
	if lead {
		p = f.source.Participants[0]
	}
	p.TargetModel = model
	f.source.Participants = []providerForkSource{p}
	if provider == p.Current.Provider && (model == "" || model == p.Thread.Settings.Model) {
		f.source.Participants = []providerForkSource{}
		f.source.Unchanged = []providerForkSource{p}
	}
	f.state.Schema = 4
	f.state.Workers = map[string]codexproviders.WorkerSelection{}
	o := f.state.Operation
	o.Target = provider
	o.Strategy, o.Session, o.Sessions, o.Roots = "fork-v2", "one", []string{"one"}, map[string]string{"one": "one"}
	o.Worker = &p.Current.Key
	o.Model, o.SourceModel, o.SourceReasoningEffort = model, p.Thread.Settings.Model, p.Thread.Settings.ReasoningEffort
	o.ExpectedRevision = f.state.BindingRevision
	f.source.Selection = providerForkSelection(o)
	f.source.State = f.state
	data, _ := json.Marshal(f.source)
	if err := json.Unmarshal(data, &f.source); err != nil {
		t.Fatal(err)
	}
	if err := providerAtomicJSON(f.path, f.source); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWorkerProviderForkTransaction(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model, fault string
		lead                         bool
		forks                        int
	}{
		{"member-cross-provider", "pool", "", "", false, 1},
		{"same-provider-daybreak", "openai", "gpt-daybreak-blue-latest", "", false, 1},
		{"selection-only", "openai", "", "", false, 0},
		{"lead-choice-keeps-default", "pool", "", "", true, 1},
		{"known-child-recovery", "pool", "", "commit-lost", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := workerForkFixture(t, tc.provider, tc.model, tc.lead)
			recovery := session.RecoveryStore{Root: f.root, Workspace: f.root}
			if err := recovery.Set(context.Background(), "one", "one", f.source.Socket, true, false); err != nil {
				t.Fatal(err)
			}
			if err := recovery.Update(context.Background(), "one", func(r *session.Recovery) error {
				r.ActiveThreads = []string{"one", "one-member", "unrelated-permission"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// A sibling's active turn is independent of this exact-worker switch.
			if !tc.lead {
				f.busy = "one"
			} else {
				f.busy = "one-member"
			}
			before := f.state.Bindings["one"].Conversations["one"]
			other := f.state.Bindings["two"]
			f.fault = tc.fault
			err := f.run()
			if tc.fault != "" {
				if err == nil {
					t.Fatal("lost acknowledgement accepted")
				}
				f.fault = ""
				err = f.run()
			}
			if err != nil {
				t.Fatal(err)
			}
			if f.forkRequests != tc.forks || f.state.Operation.Phase != "applied" {
				t.Fatalf("forks=%d state=%+v", f.forkRequests, f.state.Operation)
			}
			permission, err := recovery.Load("one")
			wantPermission := []string{"one", "unrelated-permission"}
			if tc.lead {
				wantPermission = []string{"one-member", "unrelated-permission"}
			} else if tc.forks == 0 {
				wantPermission = []string{"one", "one-member", "unrelated-permission"}
			}
			if err != nil || !reflect.DeepEqual(permission.ActiveThreads, wantPermission) {
				t.Fatalf("worker projection changed unrelated/no-op permission: error=%v record=%+v", err, permission)
			}
			if !reflect.DeepEqual(other, f.state.Bindings["two"]) || f.state.Active != "openai" || len(f.state.Sessions) != 0 {
				t.Fatal("worker switch changed default or other session")
			}
			if !tc.lead && before != f.state.Bindings["one"].Conversations["one"] {
				t.Fatal("member switch changed lead native binding")
			}
			key := *f.state.Operation.Worker
			if p, explicit := f.state.WorkerOverride(key); !explicit || p != tc.provider {
				t.Fatal("explicit worker selection missing")
			}
			if tc.model != "" {
				store, _ := teamruntime.NewStore(f.root, f.root)
				roster, err := store.Load("one", "one")
				if err != nil {
					t.Fatal(err)
				}
				if roster.Members[0].Model != tc.model || roster.Members[0].Effort != "low" {
					t.Fatal("target model/source effort not projected")
				}
				if err := projectProviderForkSettings(context.Background(), f.source, f.root, "one"); err != nil {
					t.Fatalf("settings projection not recoverable: %v", err)
				}
			}
		})
	}
}

func TestWorkerProviderSnapshotRejectsReplacedIdentity(t *testing.T) {
	f := workerForkFixture(t, "pool", "", false)
	f.source.State.Operation.Worker.Member = "replacement"
	if err := validateProviderForkSnapshot(f.source, f.path, f.catalog); err == nil {
		t.Fatal("replacement worker accepted")
	}
}

func TestManualWorkerSwitchRequiresExactTerminalFailure(t *testing.T) {
	for _, fault := range []string{"none", "none-cyber", "none-usage", "none-transient", "none-capacity", "none-unknown", "unproved-system-error", "newer-turn", "unresolved-submission"} {
		t.Run(fault, func(t *testing.T) {
			f := workerForkFixture(t, "pool", "", false)
			f.rawErrorInfo = manualProviderErrors[strings.TrimPrefix(fault, "none-")]
			f.failedSource = true
			leadBefore := f.state.Bindings["one"].Conversations["one"]
			if f.rawErrorInfo != nil {
				f.busy = "one"
			}
			p := f.source.Participants[0]
			if err := captureProviderForkThread(context.Background(), f.client, &p, p.Current.Provider); err != nil {
				t.Fatal(err)
			}
			f.source.Participants[0] = p
			if f.rawErrorInfo != nil {
				state, err := f.client.Client.ReadTurnState(context.Background(), p.Thread.ID)
				var turn struct {
					Error map[string]any `json:"error"`
				}
				if err != nil || !state.IsLoadedFailedTurn(state.LatestTurnID) || state.TerminalFailure == nil || state.TerminalFailure.Message != "synthetic provider error" || len(p.History.Turns) != 1 || json.Unmarshal(p.History.Turns[0], &turn) != nil || !reflect.DeepEqual(turn.Error, map[string]any{"message": "synthetic provider error", "codexErrorInfo": f.rawErrorInfo}) {
					t.Fatalf("manual worker lost actual raw failed-turn projection/history: %v", err)
				}
				if code, ok := f.rawErrorInfo.(string); ok && state.TerminalFailure.Code != code {
					t.Fatal("raw error discriminator changed")
				}
			}
			if err := providerAtomicJSON(f.path, f.source); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "unproved-system-error":
				f.unprovedFailure = true
			case "newer-turn":
				f.newerHistory = true
			case "unresolved-submission":
				if err := f.client.PrepareSendWithOptions(p.Thread.ID, "not acknowledged", "pending-client", "", false, codex.TurnOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			err := f.run()
			if fault == "none" || strings.HasPrefix(fault, "none-") {
				if err != nil || f.forkRequests != 1 {
					t.Fatalf("terminal failed source refused: %v", err)
				}
				if f.rawErrorInfo != nil && (f.source.State.Operation.Automatic != nil || f.state.Operation.ID != f.source.OperationID || f.state.Operation.Phase != "applied" || f.state.Bindings["one"].Conversations["one"] != leadBefore || f.state.Active != "openai" || len(f.state.Sessions) != 0) {
					t.Fatal("manual provider error required enrollment or changed worker scope")
				}
			} else if err == nil || f.forkRequests != 0 {
				t.Fatalf("unsafe failure proof admitted: err=%v forks=%d", err, f.forkRequests)
			}
		})
	}
}
