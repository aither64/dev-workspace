//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
)

const startTestID = "7e84a7fe-8cd2-44d7-a8c0-22ce04c8dd71"
const startTestSlug = "2026-12-19-exact"

func TestSnajpagentStartContract(t *testing.T) {
	args := []string{
		"--workspace", "/work/example", "--workspace-name", "example", "--workspace-registry", "/state/registry.json",
		"--user-state-root", "/state", "--authority-dir", "/run/example/authority", "--portal-socket", "/run/example/portal.sock",
		"--portal-origin", "https://example.test", "--transition-lock", "/state/transition.lock", "--host-profile", "/state/profile",
		"--package-root", "/nix/store/" + strings.Repeat("a", 32) + "-original",
		"--expected-profile-identity", `[1,2,3,4,5,6,"profile-1-link"]`,
	}
	if result, err := parseSnajpagentStartOptions(args); err != nil || !result.install.pairedCommand ||
		result.install.baseURL != "https://example.test" || result.install.packageRoot != args[19] {
		t.Fatalf("private flags: %+v, %v", result, err)
	}
	for i, value := range map[int]string{0: "--portal-origin", 13: "https://example.test/path", 19: "/wrong/root"} {
		bad := append([]string(nil), args...)
		bad[i] = value
		if _, err := parseSnajpagentStartOptions(bad); err == nil {
			t.Fatalf("accepted invalid flag at %d", i)
		}
	}
	body := `{"requestId":"` + startTestID + `","slug":"` + startTestSlug + `","goal":"private test\n","daybreak":false,"sensitive":true}`
	input, err := readSnajpagentStartInput(strings.NewReader(body))
	if err != nil || input.Goal != "private test\n" || !input.Sensitive || input.Team != "" {
		t.Fatal("private JSON changed")
	}
	for _, bad := range []string{
		strings.Replace(body, "a8c0", "78c0", 1),
		strings.Replace(body, "12-19", "02-31", 1),
		strings.Replace(body, "private test", "/private", 1),
		strings.Replace(body, `"sensitive":`, `"team":null,"sensitive":`, 1),
		strings.Replace(body, `"sensitive":`, `"goal":"other","sensitive":`, 1),
		strings.Replace(body, `"sensitive":`, `"model":"m","sensitive":`, 1),
		body + "{}",
	} {
		if _, err := readSnajpagentStartInput(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted malformed private stdin")
		}
	}

	lead := agentteams.Role{Purpose: "lead", Model: "team-model", Effort: "high", Instructions: "test"}
	team := agentteams.Team{TeamDigest: strings.Repeat("b", 64), Roles: map[string]agentteams.Role{"team_lead": lead}}
	catalog := agentteams.Catalog{DefaultTeam: "delegated", CatalogDigest: strings.Repeat("c", 64),
		Teams: map[string]agentteams.Team{"delegated": team, "delegated_4": team, "solo": team}}
	menu := providerconfig.LaunchMenu{
		Initial: providerconfig.Selection{Model: providerconfig.Model{ID: "solo-model", Effort: "low"}},
		Profiles: []providerconfig.LaunchProfile{
			{HostProvider: "fixture", Models: []providerconfig.LaunchModel{{ID: "team-model", Efforts: []string{"high"}}, {ID: "solo-model", Efforts: []string{"low"}}}},
			{HostProvider: "openai", Models: []providerconfig.LaunchModel{{ID: "gpt-6-sol", Efforts: []string{"high"}}}},
		},
	}
	for _, tc := range []struct {
		team, provider, daybreakPreset, expectedTeam, model, effort string
	}{
		{"", "fixture", "", "delegated", "team-model", "high"},
		{"delegated_4", "fixture", "", "delegated_4", "team-model", "high"},
		{"solo", "fixture", "", "", "solo-model", "low"},
		{"solo", "openai", "gpt-6-sol", "", "gpt-6-sol", "high"},
		{"delegated", "openai", "roles1_team-model_gpt-6-sol_c_d", "delegated", "gpt-6-sol", "high"},
	} {
		input.Team, input.Daybreak = tc.team, tc.daybreakPreset != ""
		form, err := snajpagentStartForm(input, catalog, tc.provider, &menu, tc.daybreakPreset)
		if err != nil || form.Get("team") != tc.expectedTeam || form.Get("model") != tc.model ||
			form.Get("effort") != tc.effort || form.Get("goal") != input.Goal || form.Get("sensitive") != "true" ||
			form.Get("daybreakPreset") != tc.daybreakPreset || form.Get("provider") != tc.provider ||
			form.Get("browserNotificationsEnabled") != "true" || form.Get("automaticGoals") != "false" ||
			form.Get("name") != "exact" || form.Get("creation_date") != "2026-12-19" {
			t.Fatalf("incorrect managed form for %q: %v", tc.team, err)
		}
		if tc.expectedTeam == "" && (form.Has("team") || form.Has("catalogDigest")) ||
			tc.expectedTeam != "" && form.Get("catalogDigest") != catalog.CatalogDigest {
			t.Fatal("wrong catalog binding")
		}
	}
	input.Model, input.Effort = "absent", "high"
	if _, err := snajpagentStartForm(input, catalog, "fixture", &menu, ""); err == nil {
		t.Fatal("accepted unsupported model")
	}
}

func TestSnajpagentStartReceipts(t *testing.T) {
	const origin = "https://example.test"
	receipt := strings.Repeat("a", 64)
	progress := "/creations/" + startTestID + "/"
	input := snajpagentStartInput{RequestID: startTestID, Slug: startTestSlug, Goal: "private test"}
	for _, tc := range []struct {
		name, state string
		statusCode  int
		posts, gets int
	}{
		{"ready", "ready", 200, 1, 1},
		{"transient busy", "ready", 200, 1, 2},
		{"paused", "paused", 200, 1, 1},
		{"room startup settles", "ready", 200, 1, 2},
		{"room startup remains paused", "paused", 200, 1, 2},
		{"room startup terminal", "paused", 200, 1, 1},
		{"room startup loses authority", "unconfirmed", 200, 1, 2},
		{"room startup crossed receipt", "unconfirmed", 200, 1, 1},
		{"crossed receipt", "unconfirmed", 200, 1, 1},
		{"crossed attempt", "unconfirmed", 200, 1, 1},
		{"crossed landing", "unconfirmed", 200, 1, 1},
		{"foreign acceptance", "unconfirmed", 202, 1, 0},
		{"lost 202", "unconfirmed", 0, 1, 0},
		{"wrong peer", "refused", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts, gets := 0, 0
			client := &http.Client{Transport: startTestTransport(func(r *http.Request) (*http.Response, error) {
				if tc.name == "wrong peer" {
					return nil, errSnajpagentStartPeer
				}
				if r.Host != "example.test" || r.Header.Get("Origin") != origin || r.Header.Get("Accept") != "application/json" {
					t.Fatal("lost canonical request audience")
				}
				response := httptest.NewRecorder()
				status := snajpagentStartStatus{
					snajpagentStartResult: snajpagentStartResult{State: "running", RequestID: startTestID, ReceiptID: receipt, Attempt: 1, URL: progress},
					Backend:               "snajpagent", PreparationAttempt: 1,
				}
				if r.Method == http.MethodPost {
					posts++
					if r.URL.Path != "/sessions" || r.GetBody != nil || r.ParseForm() != nil ||
						r.Form.Get("goal") != input.Goal || r.Form.Get("clientRequestId") != input.RequestID {
						t.Fatal("private form did not preserve the frozen request")
					}
					if tc.name == "lost 202" {
						return nil, io.ErrUnexpectedEOF
					}
					if tc.name == "foreign acceptance" {
						status.Backend = "pi"
					}
					response.WriteHeader(http.StatusAccepted)
				} else {
					gets++
					if posts != 1 || r.Method != http.MethodGet || r.URL.Path != "/api/session-creations/"+startTestID ||
						r.Header.Get("X-Workspace-Preparation-Receipt") != receipt || r.Body != nil {
						t.Fatal("status escaped exact receipt scope")
					}
					if tc.name == "transient busy" && gets == 1 {
						response.WriteHeader(http.StatusServiceUnavailable)
						return response.Result(), nil
					}
					status.State, status.Slug, status.CanonicalURL = "ready", startTestSlug, "/"+startTestSlug+"/"
					switch tc.name {
					case "paused":
						status.State, status.Slug, status.CanonicalURL = "paused", "", ""
					case "room startup settles", "room startup remains paused", "room startup terminal", "room startup loses authority", "room startup crossed receipt":
						if gets == 2 && tc.name == "room startup loses authority" {
							response.WriteHeader(http.StatusNotFound)
							return response.Result(), nil
						}
						if gets == 1 || tc.name == "room startup remains paused" {
							status.State, status.Slug, status.CanonicalURL = "paused", "", ""
							status.Phase, status.Detail = "initializing", "room-startup"
							status.CanRetry = tc.name != "room startup terminal"
							if tc.name == "room startup crossed receipt" {
								status.ReceiptID = strings.Repeat("b", 64)
							}
						}
					case "crossed receipt":
						status.ReceiptID = strings.Repeat("b", 64)
					case "crossed attempt":
						status.Attempt, status.PreparationAttempt = 2, 2
					case "crossed landing":
						status.CanonicalURL = "/other/"
					}
					response.WriteHeader(tc.statusCode)
				}
				if err := json.NewEncoder(response).Encode(status); err != nil {
					t.Fatal(err)
				}
				return response.Result(), nil
			})}
			form := map[string][]string{"goal": {input.Goal}, "clientRequestId": {input.RequestID}}
			got := submitSnajpagentStart(t.Context(), client, origin, input, form, 0)
			if got.State != tc.state || got.RequestID != input.RequestID || got.URL != progress || posts != tc.posts || gets != tc.gets {
				t.Fatalf("result %+v, requests %d/%d", got, posts, gets)
			}
			if tc.state == "ready" && (got.CanonicalURL != "/"+input.Slug+"/" || got.Slug != input.Slug || got.ReceiptID != receipt) ||
				tc.state != "ready" && (got.CanonicalURL != "" || got.Slug != "") {
				t.Fatalf("result escaped proved state: %+v", got)
			}
		})
	}
}

type startTestTransport func(*http.Request) (*http.Response, error)

func (transport startTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestSnajpagentStartUnixWrongPeer(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "portal.sock")
	listen, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listen.Close()
	allow := portalOperatorPolicy("/proc/self/exe", "/proc/self/exe", "", uint32(os.Geteuid()))
	if allow == nil {
		t.Fatal("could not open current binary proof")
	}
	conn, err := dialSnajpagentStartPortal(t.Context(), socket, allow)
	if err != nil {
		t.Fatalf("same executable on the host mount: %v", err)
	}
	conn.Close()
	conn, err = dialSnajpagentStartPortal(t.Context(), socket, func(peer operatorPeer) bool {
		// The correct binary from another service is still the wrong peer.
		return allow(peer) && installedPortalGroup(peer.cgroup, "wrong-workspace")
	})
	if conn != nil || !errors.Is(err, errSnajpagentStartPeer) {
		t.Fatal("the dial returned a connection to a different service")
	}
}

func TestSnajpagentStartWorkspaceModels(t *testing.T) {
	lead := agentteams.Role{Purpose: "lead", Model: "gpt-6.1-sol", Effort: "high", Instructions: "test"}
	team := agentteams.Team{TeamDigest: strings.Repeat("b", 64), Roles: map[string]agentteams.Role{"team_lead": lead}}
	catalog := agentteams.Catalog{DefaultTeam: "delegated", CatalogDigest: strings.Repeat("c", 64), Teams: map[string]agentteams.Team{"delegated": team}}
	base := providerconfig.LaunchMenu{
		AuthorityRevision: strings.Repeat("a", 64),
		Initial:           providerconfig.Selection{Profile: providerconfig.Gateway, Model: providerconfig.Model{ID: "first", Effort: "high"}},
		Profiles: []providerconfig.LaunchProfile{
			{HostProvider: "gateway", Label: "Gateway", Native: providerconfig.Gateway, BaseURL: "https://gateway.invalid/v1", KeyFile: "/keys/gateway", Protocol: providerconfig.ProtocolResponses},
			{HostProvider: "openai", Label: "Subscription", Native: providerconfig.Subscription, BaseURL: "https://chatgpt.com/backend-api/codex", Protocol: providerconfig.ProtocolCodex},
		}}
	for i := range base.Profiles {
		profile := &base.Profiles[i]
		profile.Models = []providerconfig.LaunchModel{{ID: "first", Efforts: []string{"high"}}}
		profile.EndpointSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(profile.BaseURL)))
	}
	offers := base.Clone()
	offers.AuthorityRevision = strings.Repeat("d", 64)
	for i := range offers.Profiles {
		offers.Profiles[i].Models = append(offers.Profiles[i].Models, providerconfig.LaunchModel{ID: "gpt-6.1-sol", Efforts: []string{"high", "ultra"}})
	}
	for _, profile := range base.Profiles {
		for _, input := range []snajpagentStartInput{{Slug: startTestSlug}, {Slug: startTestSlug, Model: "gpt-6.1-sol", Effort: "ultra"}} {
			if _, err := snajpagentStartForm(input, catalog, profile.HostProvider, &base, ""); err == nil {
				t.Fatal("legacy menu accepted new model")
			}
			menu := providerconfig.WithModels(&base, &offers)
			if menu == nil {
				t.Fatal("workspace model list refused")
			}
			form, err := snajpagentStartForm(input, catalog, profile.HostProvider, menu, "")
			if err != nil || form.Get("model") != "gpt-6.1-sol" || form.Get("provider") != profile.HostProvider || form.Get("team") != "delegated" || input.Effort != "" && form.Get("effort") != input.Effort {
				t.Fatal("CLI and Web New disagree", err)
			}
		}
	}
}
