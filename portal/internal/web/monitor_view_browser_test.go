package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestMonitorViewContracts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for monitor browser contracts")
	}
	if output, err := exec.Command(node, "monitor_view_browser_test.cjs").CombinedOutput(); err != nil {
		t.Fatalf("monitor browser contracts: %v\n%s", err, output)
	}
}

func TestMonitorViewPiBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 for mounted Pi monitor reads")
	}
	server, receipt, native := newPiForkFixture(t, true)
	store := session.BackendBindingStore{Root: server.config.UserStateRoot, Workspace: server.config.Workspace}
	binding, err := store.Load(receipt.Request.Slug)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := session.Find(server.config.Workspace, binding.Slug)
	if err != nil {
		t.Fatal(err)
	}
	summary.ObservationIdentity, err = monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	fixture := httptest.NewUnstartedServer(nil)
	server.config.BaseURL = "https://" + fixture.Listener.Addr().String()
	server.trustedOrigins = []string{server.config.BaseURL}
	handler := server.Handler()
	fixture.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/pi-monitors" {
			member := r.URL.Query().Get("member")
			ref, err := binding.Resolve(member)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			rows := []teamMemberView{}
			for _, address := range []string{"lead", "reviewer0"} {
				rowRef, err := binding.Resolve(address)
				if err != nil {
					t.Fatal(err)
				}
				rows = append(rows, teamMemberView{Address: address, Thread: rowRef.NativeID, Stats: true, State: "ready", StateLabel: "Ready",
					Scope: piWorkflowNamespace(rowRef), Generation: native.source.Generation})
			}
			// A distinct unselected value catches accidental use of the lead's
			// generation instead of the admitted selected conversation control.
			if member != "lead" {
				rows[0].Generation = strings.Repeat("f", 64)
			}
			server.render(w, "session", pageData{Session: summary, SessionBackend: "pi", HasConversation: true,
				ConversationReady: true, ConversationScope: piWorkflowNamespace(ref), SelectedMember: member,
				SelectedThreadID: ref.NativeID, ConversationID: teamConversationID(binding.Slug, member), TeamView: &teamManagementView{Rows: rows}})
			return
		}
		handler.ServeHTTP(w, r)
	})
	fixture.StartTLS()
	defer fixture.Close()
	before := monitorHTTPFiles(t, server.config.UserStateRoot)
	creates, sends := native.creates, native.sends
	output, err := exec.Command("node", "monitor_view_browser_test.cjs", fixture.URL, "pi").CombinedOutput()
	if err != nil {
		t.Fatalf("mounted Pi monitor browser: %v\n%s", err, output)
	}
	if native.creates != creates || native.sends != sends {
		t.Fatal("mounted monitor reads caused native effects")
	}
	if !reflect.DeepEqual(before, monitorHTTPFiles(t, server.config.UserStateRoot)) {
		t.Fatal("mounted monitor reads changed retained state")
	}
	t.Log(string(output))
}

// The real session template, scripts and styles consume controlled read DTOs.
// No worker, monitor command or external provider is started by this fixture.
func TestMonitorViewBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 for monitor presentation")
	}
	server := newTestServer(t)
	httpServer := httptest.NewUnstartedServer(nil)
	server.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
	server.trustedOrigins = []string{server.config.BaseURL}
	handler := server.Handler()
	httpServer.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/monitors" {
			server.render(w, "session", pageData{
				Session:         &session.Summary{Manifest: session.Manifest{Schema: 1, Slug: "example", Codex: session.Codex{ThreadID: "thread-1"}}, ObservationIdentity: "fixture-observation"},
				HasConversation: true, ConversationReady: true, ConversationInteractive: true,
				SessionBackend: "codex", ConversationID: "example", SelectedThreadID: "thread-1",
				TeamView: &teamManagementView{Rows: []teamMemberView{
					{Address: "lead", Thread: "thread-1", Stats: true, State: "ready", StateLabel: "Ready"},
					{Address: "implementer0", Thread: "thread-2", Stats: true, State: "ready", StateLabel: "Ready"},
				}},
			})
			return
		}
		handler.ServeHTTP(w, r)
	})
	httpServer.StartTLS()
	defer httpServer.Close()
	output, err := exec.Command("node", "monitor_view_browser_test.cjs", httpServer.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("monitor view browser: %v\n%s", err, output)
	}
	t.Log(string(output))
}
