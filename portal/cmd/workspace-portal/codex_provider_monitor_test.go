package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type providerMonitorProof struct {
	op     monitoroperation.Operation
	fault  string
	proofs int
}

func (p *providerMonitorProof) ReadProject(context.Context, string) (codex.ProjectMetadata, error) {
	return codex.ProjectMetadata{ID: p.op.Launch.ProjectID, Name: "monitor " + p.op.ID}, nil
}
func (p *providerMonitorProof) ReadThreadMetadata(context.Context, string, bool) (codex.ThreadMetadata, error) {
	project := p.op.Launch.ProjectID
	if p.fault == "foreign" {
		project = "foreign"
	}
	return codex.ThreadMetadata{ID: p.op.Launch.ThreadID, Cwd: filepath.Join(p.op.Workspace, "work", p.op.Owner.Slug), ProjectID: &project, Source: "vscode"}, nil
}
func (p *providerMonitorProof) VerifyHeadlessBootstrap(context.Context, string, string, string, string) error {
	return nil
}
func (p *providerMonitorProof) ProveArchivedThread(context.Context, string, string, string) (workspacecodex.ArchiveState, error) {
	return workspacecodex.ArchiveActive, nil
}
func (p *providerMonitorProof) RequireArchiveThreadIdle(context.Context, string, string, workspacecodex.ArchiveState) error {
	return errors.New("prepared input requires exact exception")
}
func (p *providerMonitorProof) ArchiveThread(context.Context, string) error {
	panic("provider proof must not archive a monitor")
}
func (p *providerMonitorProof) HasActiveGoal(context.Context, string) (bool, error) {
	return p.fault == "goal", nil
}
func (p *providerMonitorProof) IsPreparedSendWithOptions(thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	l := p.op.Launch
	return p.fault != "receipt" && thread == l.ThreadID && text == l.Envelope && id == l.MessageID && action == "monitor-launch:"+p.op.ID && reflect.DeepEqual(options, l.Options), nil
}
func (p *providerMonitorProof) ObserveThreadIdentityExceptPreparedSend(context.Context, string, string, string, workspacecodex.ArchiveState, workspacecodex.PreparedSend) (workspacecodex.ThreadObservation, error) {
	p.proofs++
	return workspacecodex.ThreadObservation{ActivityKnown: true, Idle: p.fault != "active"}, nil
}

func TestProviderForkCanceledMonitorRequiresFreshProof(t *testing.T) {
	for _, fault := range []string{"none", "legacy-resolution", "active", "goal", "foreign", "receipt", "uncertain", "uncanceled", "effects", "delivery"} {
		t.Run(fault, func(t *testing.T) {
			workspace, stateRoot := t.TempDir(), t.TempDir()
			now := time.Now().UTC()
			id := strings.Repeat("a", 32)
			digest := func(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
			source := monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: workspace, InputIdentity: "fixture", Revision: "fixture", InvocationID: id}
			req := monitoroperation.StartRequest{ID: id, Brief: "fixture", Source: source}
			op := monitoroperation.Operation{Schema: monitoroperation.Schema, ID: id, Workspace: workspace, Brief: req.Brief, Source: source, RequestDigest: digest(req), CreatedAt: now, CanceledAt: &now,
				Owner:         monitoroperation.Owner{Slug: "fixture", RootThreadID: "root", Incarnation: "fixture", OriginTurnID: "turn", Socket: filepath.Join(workspace, "native.sock"), SocketEpoch: "epoch", RuntimeSchema: 1},
				UtilityPolicy: monitoroperation.UtilityPolicy{PackageRoot: workspace, CatalogDigest: strings.Repeat("b", 64), NativeName: "fixture", Model: "fixture", Effort: "low", Instructions: "fixture", Sandbox: "read-only", ApprovalPolicy: "never", MaxConcurrent: 1},
				Launch:        monitoroperation.Launch{State: "unsubmitted", ProjectID: "project", ThreadID: "utility", CreateAttempted: true, BootstrapAttempted: true, BootstrapMarker: "fixture", MessageID: digest([]string{"monitor", id, "launch"})[:32], Envelope: "fixture"}}
			switch fault {
			case "legacy-resolution":
				op.Launch.State, op.Launch.Termination, op.Launch.TerminatedAt = "terminated", "quiescent", &now
				op.Resolution = &monitoroperation.Resolution{ID: strings.Repeat("c", 32), At: now, LeadThreadID: "root", Evidence: []string{"source never launched"}, Detail: "resolved"}
			case "uncanceled":
				op.CanceledAt = nil
			case "uncertain":
				op.Launch.State = "submitting"
			case "effects", "delivery":
				if err := monitoroperation.AddEvent(&op, monitoroperation.ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "uncertain effects"}, now); err != nil {
					t.Fatal(err)
				}
				if fault == "delivery" {
					op.Events[0].Delivery.Status = "submitting"
				}
			}
			path := filepath.Join(stateRoot, "monitor-operations", fmt.Sprintf("%x", sha256.Sum256([]byte(workspace))), id+".json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(op)
			if err := os.WriteFile(path, before, 0600); err != nil {
				t.Fatal(err)
			}
			store, err := monitoroperation.NewStore(stateRoot, workspace)
			if err != nil {
				t.Fatal(err)
			}
			client := &providerMonitorProof{op: op, fault: fault}
			err = requireProviderForkMonitors(context.Background(), store, client, "fixture", "root")
			if fault == "none" || fault == "legacy-resolution" {
				if err != nil || client.proofs != 1 {
					t.Fatal("canceled unsent preparation remains blocked", err, client.proofs)
				}
			} else {
				var readiness *providerForkCaptureReadiness
				if !errors.As(err, &readiness) || readiness.Reason != "monitor_unproved" || readiness.MonitorID != id {
					t.Fatal("monitor refusal lost its waiting reason", err)
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Fatal("provider proof rewrote original monitor evidence")
			}
		})
	}
}
