package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/coder/websocket"
)

func TestMaintenanceProofClientsUseEachRegisteredHome(t *testing.T) {
	m, o := maintenanceWorkerFixture(t, false)
	registry := workspaceRegistry{Schema: 1}
	const thread = "11111111-1111-7111-8111-111111111111"
	paths := map[string]string{}
	for i := range 2 {
		workspace := filepath.Join(m.workspace, fmt.Sprint(i))
		var home, path string
		socket := threadCommandAppServer(t, func(c *websocket.Conn) error {
			if err := threadCommandHandshake(c); err != nil {
				return err
			}
			for {
				r, err := threadCommandReadObject(c)
				if err != nil {
					return nil
				}
				if r["method"] != "thread/read" {
					t.Errorf("proof made native effect/request %v", r["method"])
					return nil
				}
				row := threadCommandFreshMetadata(thread, workspace, path)
				row["status"] = map[string]any{"type": "notLoaded"}
				if err := threadCommandWriteObject(c, map[string]any{"id": r["id"], "result": map[string]any{"thread": row}}); err != nil {
					return err
				}
			}
		})
		name := filepath.Base(filepath.Dir(socket))
		registry.Workspaces = append(registry.Workspaces, workspaceBinding{Name: name, Root: workspace, Hostname: fmt.Sprintf("fixture%d.example.test", i)})
		home = filepath.Join(m.store.Root, "codex-homes", name)
		path = filepath.Join(home, "archived_sessions", "rollout-2026-12-07T10-00-00-"+thread+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		header, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": thread, "cwd": workspace}})
		if err := os.WriteFile(path, append(header, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		paths[workspace] = home
		o.Services = append(o.Services, maintenance.Service{Workspace: workspace, Unit: "workspace-codex@" + name + ".service", Socket: socket})
	}
	data, _ := json.Marshal(registry)
	config := filepath.Join(m.store.Root, "registry.json")
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CONFIG", config)
	t.Setenv("DEV_WORKSPACES_RUNTIME_DIR", "/tmp")
	t.Setenv("DEV_WORKSPACE_CODEX_HOME", "/wrong-caller-home")
	for _, source := range o.Services {
		client, err := m.maintenanceProofClient(o, source)
		if err != nil {
			t.Fatal(err)
		}
		if client.CodexHome != paths[source.Workspace] {
			t.Fatal("caller home leaked", client.CodexHome)
		}
		state, err := client.ProveArchivedThread(context.Background(), thread, source.Workspace, "")
		client.Close()
		if err != nil || state != workspacecodex.ArchiveArchived {
			t.Fatal("workspace archive proof failed", state, err)
		}
	}
	for _, fault := range []string{"root", "unit", "socket", "removed"} {
		t.Run(fault, func(t *testing.T) {
			source := o.Services[0]
			switch fault {
			case "root":
				source.Workspace += "-foreign"
			case "unit":
				source.Unit = "workspace-codex@foreign.service"
			case "socket":
				source.Socket += "-foreign"
			case "removed":
				data, _ := json.Marshal(workspaceRegistry{Schema: 1, Workspaces: []workspaceBinding{}})
				if err := os.WriteFile(config, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if client, err := m.maintenanceProofClient(o, source); err == nil {
				client.Close()
				t.Fatal("changed registry tuple admitted")
			}
		})
	}
}
