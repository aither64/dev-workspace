package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"golang.org/x/sys/unix"
)

func TestSnajpagentBindingReservationRechecksRegisteredWorkspace(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	path := filepath.Join(state, "registry.json")
	transition, err := os.OpenFile(filepath.Join(state, "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer transition.Close()
	if err := unix.Flock(int(transition.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	authority := filepath.Join(state, "authority")
	if err := os.Mkdir(authority, 0700); err != nil {
		t.Fatal(err)
	}
	const slug = "identity-proof"
	creation, err := session.LockCreation(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer creation.Close()
	runtime, err := session.LockRuntimeExclusive(authority, slug)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	const workspace = "/workspace"
	store := session.BackendBindingStore{Root: state, Workspace: workspace}
	binding := session.BackendBinding{
		Schema: 1, Backend: "snajpagent", BackendContract: 1, Workspace: workspace, Slug: slug,
		SessionIncarnation: strings.Repeat("a", 64), CreationReceiptID: strings.Repeat("d", 64), Revision: 1, State: "creating",
		Conversations: []session.BackendConversation{{Address: "lead", Incarnation: strings.Repeat("b", 64), State: "creating"}},
	}
	notRegistered := errors.New("exact workspace is not registered")
	admit := func(_ context.Context, expected agentbackend.SessionRef, receiptID string) error {
		registry, err := loadWorkspaceRegistry(path)
		if err != nil {
			return err
		}
		for _, registered := range registry.Workspaces {
			if registered.Name == "fixture" && registered.Root == expected.Workspace && receiptID == binding.CreationReceiptID {
				return nil
			}
		}
		return notRegistered
	}
	setRegistry := func(entry string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"schema":1,"workspaces":[%s]}`, entry)), 0600); err != nil {
			t.Fatal(err)
		}
	}

	setRegistry(`{"name":"fixture","root":"/workspace","hostname":"workspace.example.test"}`)
	before, err := store.ReserveSnajpagent(ctx, binding, admit)
	if err != nil {
		t.Fatal(err)
	}
	ready := before.Binding()
	ready.Revision, ready.State = 2, "ready"
	ready.Conversations[0].State, ready.Conversations[0].NativeID = "ready", "native-lead"
	for _, entry := range []string{"", `{"name":"fixture","root":"/other","hostname":"workspace.example.test"}`, `{"name":"other","root":"/workspace","hostname":"workspace.example.test"}`} {
		setRegistry(entry)
		if _, err := store.ReserveSnajpagent(ctx, binding, admit); !errors.Is(err, notRegistered) {
			t.Fatalf("replayed after registration changed: %v", err)
		}
		if _, err := store.CompareAndSwapSnajpagent(ctx, before, ready, admit); !errors.Is(err, notRegistered) {
			t.Fatalf("advanced after registration changed: %v", err)
		}
	}
	after, err := store.LoadRetained(slug)
	if err != nil || after.Revision != 1 || after.State != "creating" || after.Conversations[0].NativeID != "" {
		t.Fatalf("refused admission changed binding: %#v, %v", after, err)
	}
}

func TestWorkspaceRouterRoutesCanonicalHostAndRedirectsAlias(t *testing.T) {
	directory := t.TempDir()
	registry := filepath.Join(directory, "registry.json")
	writeRegistry(t, registry)
	runtime, err := os.MkdirTemp("/tmp", "workspace-router-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtime) })
	instance := filepath.Join(runtime, "example-workspace")
	if err := os.MkdirAll(instance, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(instance, "portal.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	backend := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "portal")
	})}
	defer backend.Close()
	go backend.Serve(listener)

	handler := workspaceRouterHandler(registry, runtime, log.New(io.Discard, "", 0))
	request := httptest.NewRequest(http.MethodGet, "http://canonical/session", nil)
	request.Host = "example-workspace.workspace.build-host.int.example.cz"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "portal" {
		t.Fatalf("canonical response = %d %q", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "http://alias/session?q=1", nil)
	request.Host = "example-workspace-workspace.build-host.int.example.cz"
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusPermanentRedirect ||
		response.Header().Get("Location") != "https://example-workspace.workspace.build-host.int.example.cz/session?q=1" {
		t.Fatalf("alias response = %d %q", response.Code, response.Header().Get("Location"))
	}
}

func TestWorkspaceRouterRegistryMatchesManagementBoundaries(t *testing.T) {
	directory := t.TempDir()
	registry := filepath.Join(directory, "registry.json")
	if err := os.WriteFile(registry, []byte(`{"schema":1,"workspaces":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadWorkspaceRegistry(registry)
	if err != nil || len(loaded.Workspaces) != 0 {
		t.Fatalf("empty registry = %#v, %v", loaded, err)
	}

	duplicateRoot := `{"schema":1,"workspaces":[` +
		`{"name":"first","root":"/workspace","hostname":"first.example.test"},` +
		`{"name":"second","root":"/workspace","hostname":"second.example.test"}]}`
	if err := os.WriteFile(registry, []byte(duplicateRoot), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorkspaceRegistry(registry); err == nil || !strings.Contains(err.Error(), "duplicate workspace root") {
		t.Fatalf("duplicate root result = %v", err)
	}

	if err := os.WriteFile(registry, make([]byte, maxWorkspaceRegistryBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorkspaceRegistry(registry); err == nil || !strings.Contains(err.Error(), "exceeds 1 MiB") {
		t.Fatalf("oversized registry result = %v", err)
	}
}

func TestWorkspaceRouterRejectsUnknownHostAndUnsafeRegistry(t *testing.T) {
	directory := t.TempDir()
	registry := filepath.Join(directory, "registry.json")
	writeRegistry(t, registry)
	handler := workspaceRouterHandler(registry, directory, log.New(io.Discard, "", 0))
	request := httptest.NewRequest(http.MethodGet, "http://unknown/", nil)
	request.Host = "unknown.workspace.build-host.int.example.cz"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown response = %d", response.Code)
	}

	if err := os.Chmod(registry, 0o644); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unsafe registry response = %d", response.Code)
	}
}

func writeRegistry(t *testing.T, path string) {
	t.Helper()
	data := []byte(`{"schema":1,"workspaces":[{"name":"example-workspace","root":"/workspace","hostname":"example-workspace.workspace.build-host.int.example.cz","aliases":["example-workspace-workspace.build-host.int.example.cz"]}]}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
