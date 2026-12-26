package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestInstalledSnajpagentTeamCLI(t *testing.T) {
	binding := session.BackendBinding{
		Backend: "snajpagent", Workspace: t.TempDir(), Slug: "2026-12-13-team",
		State: "ready", Revision: 5, SessionIncarnation: "session", CreationReceiptID: "receipt",
		Conversations: []session.BackendConversation{
			{Address: "lead", State: "ready", Incarnation: "lead", NativeID: "native"},
			{Address: "implementer0", State: "ready", Incarnation: "member", NativeID: "peer"},
		},
	}
	const roster = `{"roster":{"members":[{"address":"implementer0","role":"implementer","purpose":"implementation","access":"workspace_write","state":"ready"}]}}`
	const conflict = `{"error":"Team roster is unavailable."}`
	const unknown = "Team request returned HTTP 409. Keep the same message ID."
	for _, test := range []struct {
		name, command, body, wantError string
		status                         int
	}{
		{"list", "list", roster, "", http.StatusOK},
		{"configure", "configure", `{"address":"implementer0","settings":{"model":"gpt-6.1-sol","reasoningEffort":"xhigh","provider":"codex-lb"}}`, "", http.StatusOK},
		{"busy", "configure", `{"error":"Worker busy."}`, "Worker busy.", http.StatusConflict},
		{"classic assignment", "assign", `{"code":"team_native_irc_required"}`, "Team request returned HTTP 422. Keep the same message ID.", http.StatusUnprocessableEntity},
		{"held list", "list", conflict, unknown, http.StatusConflict},
		{"held assignment", "assign", conflict, unknown, http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "team-cli-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			socket := filepath.Join(dir, "portal.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			if err := os.Chmod(socket, 0600); err != nil {
				t.Fatal(err)
			}
			options := piTeamCommandOptions{Slug: binding.Slug, Socket: socket, Origin: "https://workspace.example",
				Command: test.command, To: "implementer0", Address: "implementer0", Message: "Private test task", MessageID: "original-id"}
			if test.command == "configure" {
				options.Model = "gpt-6.1-sol"
				options.Effort = "xhigh"
			}
			received := make(chan error, 1)
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				switch {
				case r.URL.Path != "/api/sessions/"+binding.Slug+"/team" || r.Header.Get("Origin") != options.Origin ||
					r.Header.Get(portalweb.SnajpagentTeamScopeHeader) != portalweb.SnajpagentTeamScopeKey(binding):
					err = errors.New("request missed the scoped operator route")
				case test.command == "list":
					if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.ContentLength != 0 ||
						len(r.TransferEncoding) != 0 || r.Body != http.NoBody {
						err = errors.New("list did not use the original bodyless GET")
					}
				case test.command == "configure":
					var body map[string]any
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 4 ||
						body["action"] != "configure" || body["address"] != options.Address || body["model"] != options.Model || body["reasoningEffort"] != options.Effort {
						err = errors.New("worker change lost the exact pair or target")
					}
				default:
					var body map[string]any
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil ||
						body["action"] != test.command || body["messageId"] != options.MessageID || body["irc"] != nil {
						err = errors.New("operator action was rerouted or lost its message ID")
					}
				}
				received <- err
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			})}
			go func() { _ = server.Serve(listener) }()
			t.Cleanup(func() { _ = server.Close() })
			var output bytes.Buffer
			err = runInstalledTeamCommand(t.Context(), binding, options, &output)
			if test.wantError == "" {
				if err != nil || output.String() != test.body {
					t.Fatalf("list output = %q, error = %v", output.String(), err)
				}
			} else if err == nil || err.Error() != test.wantError || output.Len() != 0 ||
				strings.Contains(err.Error(), options.Message) {
				t.Fatalf("error = %v, output = %q", err, output.String())
			}
			select {
			case err := <-received:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("CLI did not reach the portal")
			}
		})
	}
}
