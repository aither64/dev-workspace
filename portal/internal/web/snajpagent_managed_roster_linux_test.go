//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestManagedSnajpagentRosterRead(t *testing.T) {
	f, _, lead, roster, _ := fullNewLeadRetirementFixture(t)
	s := f.server
	s.config.SnajpagentNew.CheckOperator = RequireWorkspaceOperator
	scope := f.audience.receipt
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	binding, err := bindings.LoadRetained(scope.Slug)
	if err != nil {
		t.Fatal(err)
	}
	scopeKey := SnajpagentTeamScopeKey(binding)
	origin := CommunicationLeadOrigin{PID: int(lead.Owner.PID), StartTicks: lead.Owner.StartTicks,
		BootID: lead.Owner.BootID, Cgroup: lead.Running.ControlGroup}
	path := "/api/sessions/" + scope.Slug + "/team"
	checks := 0
	peer := WithManagedTeamRosterPeer(t.Context(), func(ctx context.Context, got CommunicationLeadOrigin) error {
		checks++
		if got != origin {
			t.Fatalf("checked wrong lead origin: %+v", got)
		}
		return ctx.Err()
	})
	request := func(ctx context.Context, method, route string, body io.Reader) *http.Request {
		r := httptest.NewRequestWithContext(ctx, method, s.config.BaseURL+route, body)
		r.Header.Set("Origin", s.config.BaseURL)
		r.Header.Set(SnajpagentTeamScopeHeader, scopeKey)
		return r
	}
	read := func(r *http.Request) *protectedHistoryResponse {
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		s.Handler().ServeHTTP(w, r)
		return w
	}
	before := f.host.hostInspects.Load()
	w := read(request(peer, http.MethodGet, path, nil))
	if w.Code != http.StatusOK || w.flushes != 1 || checks < 2 ||
		f.host.hostInspects.Load() != before+1 || f.connects.Load() != 0 {
		t.Fatalf("roster status=%d flushes=%d peer checks=%d host checks=%d native connections=%d",
			w.Code, w.flushes, checks, f.host.hostInspects.Load()-before, f.connects.Load())
	}
	var got map[string]map[string][]map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := make([]map[string]string, 0, len(roster.Members))
	for _, member := range roster.Members {
		pick := member.Selection
		want = append(want, map[string]string{
			"address": pick.Address, "role": pick.Role, "purpose": pick.Purpose,
			"access": pick.Access, "state": "ready",
			"provider": teamWorkerProvider(lead.Spec.Worker), "model": pick.Model, "reasoningEffort": pick.Effort,
		})
	}
	if !reflect.DeepEqual(got, map[string]map[string][]map[string]string{"roster": {"members": want}}) {
		t.Fatal("managed response changed saved member order, fields or envelope")
	}
	operator := WithWorkspaceOperator(t.Context(), context.Context.Err)
	w = read(request(operator, http.MethodGet, path, nil))
	var operatorResponse map[string]json.RawMessage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &operatorResponse) != nil ||
		len(operatorResponse) != 4 || operatorResponse["presets"] == nil ||
		operatorResponse["roleDefaults"] == nil || string(operatorResponse["executionAccess"]) != `"full_access"` {
		t.Fatalf("operator response lost its existing envelope (status %d)", w.Code)
	}
	var rows struct{ Members []map[string]json.RawMessage }
	if json.Unmarshal(operatorResponse["roster"], &rows) != nil || len(rows.Members) != len(want) ||
		len(rows.Members) == 0 || rows.Members[0]["scope"] == nil || rows.Members[0]["model"] == nil {
		t.Fatal("operator response lost member metadata")
	}
	if RequireWorkspaceOperator(peer) == nil || communicationLeadPeer(peer) != nil {
		t.Fatal("managed roster context granted unrelated authority")
	}

	reportPeer := WithCommunicationLeadPeer(t.Context(), func(ctx context.Context, _ CommunicationLeadOrigin) error {
		return ctx.Err()
	})
	before = f.host.hostInspects.Load()
	checked := checks
	for _, test := range []struct {
		name string
		r    *http.Request
		code int
	}{
		{"missing peer", request(t.Context(), http.MethodGet, path, nil), http.StatusConflict},
		{"report peer", request(reportPeer, http.MethodGet, path, nil), http.StatusNotFound},
		{"crossed slug", request(peer, http.MethodGet, "/api/sessions/2026-12-21-different/team", nil), http.StatusNotFound},
		{"query", request(peer, http.MethodGet, path+"?compact=1", nil), http.StatusNotFound},
		{"body", request(peer, http.MethodGet, path, strings.NewReader("body")), http.StatusNotFound},
		{"missing origin", request(peer, http.MethodGet, path, nil), http.StatusNotFound},
		{"crossed scope", request(peer, http.MethodGet, path, nil), http.StatusNotFound},
		{"duplicated scope", request(peer, http.MethodGet, path, nil), http.StatusNotFound},
		{"add", request(peer, http.MethodPost, path, strings.NewReader(`{"action":"add"}`)), http.StatusConflict},
		{"assign", request(peer, http.MethodPost, path, strings.NewReader(`{"action":"assign"}`)), http.StatusConflict},
		{"irc", request(peer, http.MethodPost, path, strings.NewReader(`{"action":"irc-disable"}`)), http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			switch test.name {
			case "missing origin":
				test.r.Header.Del("Origin")
			case "crossed scope":
				test.r.Header.Set(SnajpagentTeamScopeHeader, strings.Repeat("0", 64))
			case "duplicated scope":
				test.r.Header.Add(SnajpagentTeamScopeHeader, scopeKey)
			}
			if w := read(test.r); w.Code != test.code || strings.Contains(w.Body.String(), "members") {
				t.Fatalf("status=%d, expected=%d, flushes=%d", w.Code, test.code, w.flushes)
			}
		})
	}
	if f.host.hostInspects.Load() != before || checks != checked {
		t.Fatal("request exclusion reached lead proof")
	}

	t.Run("configure", func(t *testing.T) {
		defer func() { checked = checks }()
		address := roster.Members[0].Selection.Address
		configure := func(ctx context.Context, address string) *protectedHistoryResponse {
			return read(request(ctx, http.MethodPost, path, strings.NewReader(`{"action":"configure","address":"`+address+`","model":"gpt-6.1-sol","reasoningEffort":"xhigh"}`)))
		}
		if w := configure(peer, "lead"); w.Code != http.StatusBadRequest {
			t.Fatalf("lead target status %d", w.Code)
		}
		denied := WithManagedTeamRosterPeer(t.Context(), func(context.Context, CommunicationLeadOrigin) error { return errors.New("adjacent lead") })
		if w := configure(denied, address); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "newer runtime") {
			t.Fatalf("adjacent lead status %d", w.Code)
		}
		// Inspect opens a second read scope in the supervisor while the
		// authorized configure request still holds its own scope.
		inspect := WithManagedTeamRosterPeer(t.Context(), func(ctx context.Context, _ CommunicationLeadOrigin) error {
			ctx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			op, err := OpenSnajpagentTeamScope(ctx, s.snajpagentTeamConfig(scope.Slug), false, false, "", nil)
			if err != nil {
				t.Fatalf("supervisor inspection during configure: %v", err)
			}
			return op.Close(ctx)
		})
		for _, caller := range []context.Context{peer, inspect, WithTeamConfigureOperator(t.Context(), context.Context.Err), operator} {
			if w := configure(caller, address); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "newer runtime") {
				t.Fatalf("legacy worker status %d: %s", w.Code, w.Body.String())
			}
		}
		if checks == checked || f.connects.Load() != 0 {
			t.Fatal("missing lead proof or unexpected legacy mutation")
		}
	})
	t.Run("adjacent caller", func(t *testing.T) {
		denied := WithManagedTeamRosterPeer(t.Context(), func(context.Context, CommunicationLeadOrigin) error {
			return errors.New("adjacent caller")
		})
		if w := read(request(denied, http.MethodGet, path, nil)); w.Code != http.StatusConflict ||
			strings.Contains(w.Body.String(), "members") {
			t.Fatalf("adjacent caller status=%d", w.Code)
		}
	})
	t.Run("stale worker", func(t *testing.T) {
		f.host.replaced.Store(true)
		defer f.host.replaced.Store(false)
		if w := read(request(peer, http.MethodGet, path, nil)); w.Code != http.StatusConflict || checks != checked {
			t.Fatalf("stale worker status=%d, peer checks=%d", w.Code, checks-checked)
		}
	})
	t.Run("pending lifecycle", func(t *testing.T) {
		root := filepath.Join(scope.Workspace, "worktrees", ".locks")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(root, scope.Slug+".archive.json")
		if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(file) })
		if w := read(request(peer, http.MethodGet, path, nil)); w.Code != http.StatusConflict || checks != checked {
			t.Fatalf("pending lifecycle status=%d, peer checks=%d", w.Code, checks-checked)
		}
	})
	t.Run("completed work", func(t *testing.T) {
		tracking := filepath.Join(scope.Workspace, "work", scope.Slug)
		writeWebTrackingFiles(t, tracking, "complete")
		defer writeWebTrackingFiles(t, tracking, "active")
		for _, caller := range []context.Context{peer, operator} {
			if w := read(request(caller, http.MethodGet, path, nil)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "members") {
				t.Fatalf("completed roster status=%d", w.Code)
			}
			if w := read(request(caller, http.MethodPost, path, strings.NewReader(`{"action":"configure","address":"lead","model":"gpt-6.1-sol"}`))); w.Code != http.StatusBadRequest {
				t.Fatalf("completed configure skipped target validation: %d", w.Code)
			}
		}
		writeWebTrackingFiles(t, tracking, "abandoned")
		if w := read(request(peer, http.MethodGet, path, nil)); w.Code != http.StatusNotFound {
			t.Fatalf("abandoned roster status=%d", w.Code)
		}
	})
	t.Run("withdrawn at publication", func(t *testing.T) {
		checks := 0
		withdrawn := WithManagedTeamRosterPeer(t.Context(), func(context.Context, CommunicationLeadOrigin) error {
			checks++
			if checks > 1 {
				return errors.New("peer withdrawn before publication")
			}
			return nil
		})
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		defer func() {
			if caught := recover(); caught != http.ErrAbortHandler || checks != 2 || w.Body.Len() != 0 || w.flushes != 0 {
				t.Fatalf("withdrawn response: panic=%v checks=%d bytes=%d flushes=%d", caught, checks, w.Body.Len(), w.flushes)
			}
		}()
		s.Handler().ServeHTTP(w, request(withdrawn, http.MethodGet, path, nil))
	})
}

func TestManagedSnajpagentRosterRequiresSavedFull(t *testing.T) {
	for _, full := range []bool{false, true} {
		name := "Solo"
		if full {
			name = "missing saved roster"
		}
		t.Run(name, func(t *testing.T) {
			var f *protectedDirectHTTPFixture
			if full {
				f = retainedFullComposerFixture(t)
			} else {
				f = newProtectedDirectHTTPFixture(t, true)
				f.reopenPaired(t, GatewayTurnsWrite)
				f.server.installedTeams = &agentteams.Installed{
					Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"},
				}
				installed := f.server.config.SnajpagentNew
				installed.ManagedSessionV1, installed.CheckTeam = true, context.Context.Err
			}
			s, scope := f.server, f.audience.receipt
			transition := filepath.Join(scope.UserStateRoot, "transition.lock")
			if err := os.WriteFile(transition, nil, 0600); err != nil {
				t.Fatal(err)
			}
			s.config.TransitionLock = transition
			binding, err := (session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}).LoadRetained(scope.Slug)
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithManagedTeamRosterPeer(t.Context(), func(context.Context, CommunicationLeadOrigin) error {
				t.Fatal("unproved roster reached live peer")
				return nil
			})
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, s.config.BaseURL+"/api/sessions/"+scope.Slug+"/team", nil)
			r.Header.Set("Origin", s.config.BaseURL)
			r.Header.Set(SnajpagentTeamScopeHeader, SnajpagentTeamScopeKey(binding))
			w := httptest.NewRecorder()
			before := f.host.hostInspects.Load()
			s.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusConflict || f.host.hostInspects.Load() != before {
				t.Fatalf("unproved roster status=%d", w.Code)
			}
		})
	}
}

func TestTeamWorkerSettingsStayOnLaunchProvider(t *testing.T) {
	menu := testSnajpagentSelectionMenu()
	gateway := teamWorkerModels(&menu, "codex-lb")
	if !teamWorkerAllows(gateway, "gateway-model", "high") || teamWorkerAllows(gateway, "subscription-model", "high") || teamWorkerAllows(gateway, "gateway-model", "xhigh") {
		t.Fatal("wrong gateway offer")
	}
	menu.Profiles[1].Models[0].ID = "gateway-model"
	menu.Profiles[1].Models[0].Efforts = []string{"high", "xhigh"}
	direct := teamWorkerModels(&menu, "codex")
	if !teamWorkerAllows(direct, "gateway-model", "high") || teamWorkerAllows(direct, "gateway-model", "low") || teamWorkerAllows(direct, "gateway-model", "xhigh") {
		t.Fatal("subscription offer must support private dispatch too")
	}
}
