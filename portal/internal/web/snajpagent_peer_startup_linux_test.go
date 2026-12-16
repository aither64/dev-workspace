//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestSnajpagentPeerAddRefusesOrphanStartup(t *testing.T) {
	ctx := t.Context()
	ref := agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "2026-12-16-peer-start", Incarnation: strings.Repeat("a", 64)}
	store, err := inputdelivery.CreateManaged(ctx, t.TempDir(), ref.Workspace,
		func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(ctx)
	address := "implementer0"
	if err := requireAbsentSnajpagentPeerStart(ctx, store, ref, address); err != nil {
		t.Fatal(err)
	}
	row := inputdelivery.ManagedAttempt{
		Schema: 1, Key: teamruntime.SnajpagentPeerStartupKey(ref, address),
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedPeerStartup, Caller: "lead", Target: address,
			Incarnation: strings.Repeat("b", 64), BindingRevision: 4, Selection: strings.Repeat("c", 64),
			Operation: "12345678-1234-4234-8234-123456789abc", Detail: json.RawMessage(`{"schema":1}`)},
	}
	saved, err := store.CAS(ctx, nil, row, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() })
	if err != nil || !saved {
		t.Fatalf("reserve orphan startup: %v", err)
	}
	if err := requireAbsentSnajpagentPeerStart(ctx, store, ref, address); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
		t.Fatalf("orphan start was not held: %v", err)
	}
}
