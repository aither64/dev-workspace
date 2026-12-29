package monitoroperation

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/google/uuid"
)

func managedFixture(t *testing.T) (ManagedStore, agentbackend.ConversationRef, ManagedCall) {
	t.Helper()
	workspace := t.TempDir()
	ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: workspace, Slug: "solo", Incarnation: "generation"}, Member: "lead", Backend: "snajpagent", Incarnation: "seat", NativeID: "native"}
	id := uuid.NewString()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	return ManagedStore{Root: t.TempDir(), Workspace: workspace}, ref, ManagedCall{Action: "start", ID: id, Brief: "test", Source: Source{Kind: "local", InvocationID: id, Cwd: workspace, Revision: "base", InputIdentity: "input", Argv: []string{sh, "-c", "echo ran >>marker; echo private; exit 7"}}}
}
func managedRaw(t *testing.T, c ManagedCall) []byte {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func TestManagedMonitorReplayAndLifecycle(t *testing.T) {
	s, ref, c := managedFixture(t)
	ctx := t.Context()
	raw := managedRaw(t, c)
	if rows, err := s.Views(ctx, ref); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, err := os.Stat(s.dir()); !os.IsNotExist(err) {
		t.Fatal("passive read created storage")
	}
	peer := ref
	peer.Member = "reviewer0"
	if _, err := s.Call(ctx, peer, "turn", raw); err == nil {
		t.Fatal("peer admitted")
	}
	for _, turn := range []string{"original", "resumed"} {
		b, err := s.Call(ctx, ref, turn, raw)
		if err != nil || !strings.Contains(string(b), "runtime-local") {
			t.Fatal(string(b), err)
		}
	}
	c.Brief = "changed"
	if _, err := s.Call(ctx, ref, "turn", managedRaw(t, c)); err == nil {
		t.Fatal("changed replay")
	}
	k := ManagedKey{ref.Session.Slug, c.ID}
	var service string
	if err := s.Update(ctx, k, false, func(m *Managed) error {
		if m.Turn != "original" {
			t.Fatal(m.Turn)
		}
		service = m.ID("service")
		m.Launch = time.Now().UTC()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RunLocal(k, service); err != nil {
		t.Fatal(err)
	}
	if err := s.RunLocal(k, service); err == nil {
		t.Fatal("repeated source")
	}
	marker, err := os.ReadFile(filepath.Join(s.Workspace, "marker"))
	if err != nil || string(marker) != "ran\n" {
		t.Fatal(err, string(marker))
	}
	rows, err := s.Views(ctx, ref)
	if err != nil || len(rows) != 1 || !strings.Contains(rows[0].Label, "test") || rows[0].Result == nil || rows[0].Result.Detail == "" || rows[0].Result.ElapsedMillis == nil || *rows[0].Result.ExitStatus != 7 || rows[0].Notification.State != "pending" {
		t.Fatal(rows, err)
	}
	m, err := s.load(k)
	if err != nil {
		t.Fatal(err)
	}
	message, err := m.Envelope()
	if err != nil || strings.Contains(message, "private\n") || !strings.Contains(message, "failed") {
		t.Fatal(message, err)
	}
	fork := ref
	fork.NativeID = "fork"
	if rows, err := s.Views(ctx, fork); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, err := s.Call(ctx, fork, "turn", raw); err == nil {
		t.Fatal("fork read original")
	}
	if err := s.Detach(ctx, ref.Session.Slug); err != nil {
		t.Fatal(err)
	}
	if keys, err := s.Active(); err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
}
func TestManagedMonitorCIAndCancel(t *testing.T) {
	s, ref, c := managedFixture(t)
	ctx := context.Background()
	c.Source = Source{Kind: "ci", Provider: "github", Repository: "owner/repo", WorkflowID: "5", RunID: "17", RunAttempt: 1, Commit: strings.Repeat("a", 40)}
	raw := managedRaw(t, c)
	b, err := s.Call(ctx, ref, "turn", raw)
	if err != nil || !strings.Contains(string(b), "runtime-ci") {
		t.Fatal(string(b), err)
	}
	if keys, err := s.Active(); err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	for _, action := range []string{"status", "cancel", "cancel", "status"} {
		b, err = s.Call(ctx, ref, "other", []byte(`{"action":"`+action+`","id":"`+c.ID+`"}`))
		if err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(string(b), "canceled") {
		t.Fatal(string(b))
	}
	if keys, err := s.Active(); err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
	c.Source.RunAttempt = 0
	c.ID = uuid.NewString()
	if _, err := s.Call(ctx, ref, "turn", managedRaw(t, c)); err == nil {
		t.Fatal("missing attempt")
	}
}

func TestManagedMonitorInterruptedHandoff(t *testing.T) {
	s, ref, c := managedFixture(t)
	ctx := t.Context()
	if _, err := s.Call(ctx, ref, "turn", managedRaw(t, c)); err != nil {
		t.Fatal(err)
	}
	k := ManagedKey{ref.Session.Slug, c.ID}
	var id string
	if err := s.Update(ctx, k, false, func(m *Managed) error {
		if err := m.Complete(ReportRequest{Slot: "terminal", Outcome: "incomplete", Detail: "test"}, time.Now().UTC()); err != nil {
			return err
		}
		id = m.MessageID()
		return s.BeginHandoff(m)
	}); err != nil {
		t.Fatal(err)
	}
	for _, admitted := range []bool{true, false} {
		s.HasHandoff = func(_ context.Context, got string) (bool, error) {
			if got != id {
				t.Fatal("wrong message")
			}
			return admitted, nil
		}
		_, err := s.Call(ctx, ref, "turn", managedRaw(t, ManagedCall{Action: "cancel", ID: c.ID}))
		if (err != nil) != admitted {
			t.Fatal(admitted, err)
		}
	}
	m, err := s.load(k)
	if err != nil || m.Canceled == nil {
		t.Fatal(m, err)
	}
}
