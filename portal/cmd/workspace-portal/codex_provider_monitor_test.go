package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
)

func retainUnsubmittedProviderMonitor(t *testing.T, f *forkProviderFixture) (string, []byte) {
	t.Helper()
	id := strings.Repeat("a", 32)
	digest := func(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
	source := monitoroperation.Source{Kind: "local", Argv: []string{"fixture"}, Cwd: f.root, InputIdentity: "fixture", Revision: "fixture", InvocationID: id}
	request := monitoroperation.StartRequest{ID: id, Brief: "fixture", Source: source}
	op := monitoroperation.Operation{
		Schema: monitoroperation.Schema, ID: id, Workspace: f.root, Brief: request.Brief, Source: source, RequestDigest: digest(request), CreatedAt: time.Now().UTC(),
		Owner:         monitoroperation.Owner{Slug: "one", RootThreadID: "one", Incarnation: f.source.Rosters["one"].Incarnation, OriginTurnID: "turn", Socket: f.source.Socket, SocketEpoch: f.source.SocketIdentity, RuntimeSchema: 1},
		UtilityPolicy: monitoroperation.UtilityPolicy{PackageRoot: f.root, CatalogDigest: strings.Repeat("b", 64), NativeName: "fixture", Model: "fixture", Effort: "low", Instructions: "fixture", Sandbox: "read-only", ApprovalPolicy: "never", MaxConcurrent: 1},
		Launch:        monitoroperation.Launch{State: "unsubmitted", ProjectID: "project", ThreadID: "utility", CreateAttempted: true, BootstrapAttempted: true, BootstrapMarker: "fixture", MessageID: digest([]string{"monitor", id, "launch"})[:32], Envelope: "fixture"},
	}
	path := filepath.Join(f.root, "monitor-operations", fmt.Sprintf("%x", sha256.Sum256([]byte(f.root))), id+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	store, err := monitoroperation.NewStore(f.root, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	return path, before
}
