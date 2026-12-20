package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/cluster"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

const (
	resourceCurrentOwner = "11111111-1111-4111-8111-111111111111"
	resourceForeignOwner = "22222222-2222-4222-8222-222222222222"
	resourceSecret       = "resource-test-private-canary"
)

type resourceInventoryReply struct {
	SessionBackend, ConversationScope, Section, ResourcesHTML string
	Count                                                     countSnapshot
}

func checkResourceInventoryReply(t *testing.T, w *protectedHistoryResponse, section, scope string) resourceInventoryReply {
	t.Helper()
	var got resourceInventoryReply
	if w.Code != http.StatusOK || w.flushes != 1 || w.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(w.Body.Bytes(), &got) != nil || got.SessionBackend != "snajpagent" ||
		got.ConversationScope != scope || got.Section != section || got.ResourcesHTML == "" {
		t.Fatalf("%s inventory response: %d %s", section, w.Code, w.Body)
	}
	for _, private := range []string{resourceSecret, resourceCurrentOwner, resourceForeignOwner, "data-cluster-action", "<a ", "<button", "<input"} {
		if strings.Contains(got.ResourcesHTML, private) {
			t.Fatalf("%s inventory leaked %q", section, private)
		}
	}
	return got
}

func inventoryPath(f *resourceFixture, section string) string {
	return "/api/sessions/" + f.lead.Binding.Slug + "/details?section=" + section
}

func writeInventoryFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}

func inventoryCalls(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "call\n")
}

func TestSnajpagentResourceInventoryHTTPClusters(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	path := inventoryPath(f, "clusters")
	slug, workspace := f.lead.Binding.Slug, f.config.Workspace
	clock := coordinationClock(f.server.coordination)
	root := t.TempDir()
	helper, calls, mode := filepath.Join(root, "cluster"), filepath.Join(root, "calls"), filepath.Join(root, "mode")
	writeInventoryFixture(t, helper, fmt.Sprintf(`#!/bin/sh
[ "$#" = 3 ] && [ "$1" = status ] && [ "$2" = %q ] && [ "$3" = --json ] &&
  [ "$DEVCLUSTER_WORKSPACE" = %q ] || exit 9
printf 'call\n' >> %q
case "$(cat %q)" in
  busy) exit %d ;;
  unavailable) echo %q >&2; exit 9 ;;
esac
cat <<'JSON'
{"schema":2,"found":true,"kind":"fixture","state":"running","ready":true,"actions":["stop"],
 "topology":"resource-test-private-canary","commands":[{"label":"Connect","value":"resource-test-private-canary"}],
 "services":[{"label":"Portal","url":"https://resource-test-private-canary.example",
  "accounts":[{"label":"Admin","fields":[{"label":"Password","value":"resource-test-private-canary","secret":true}]}]}]}
JSON
`, slug, workspace, calls, mode, session.ClusterProvider().StatusBusyExitCode, resourceSecret))
	writeInventoryFixture(t, mode, "ready")
	f.server.clusters.Providers = []cluster.Provider{{Name: "fixture", Label: "Fixture <cluster>", Helper: helper}}
	f.server.clusters.Cache = &cluster.StatusCache{}

	for _, tc := range []struct {
		path, scope string
		edit        func(*http.Request)
	}{
		{path, "", nil},
		{path, strings.Repeat("a", 64), nil},
		{path + "&member=lead", scope, nil},
		{path + "&section=clusters", scope, nil},
		{strings.Replace(path, "section", "s%65ction", 1), scope, nil},
		{path, scope, func(r *http.Request) { r.Method = http.MethodHead }},
		{path, scope, func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = 1 }},
		{path, scope, func(r *http.Request) { r.Header.Add(snajpagentConversationScopeHeader, scope) }},
	} {
		w := f.mountedRequest(t, tc.path, tc.scope, tc.edit)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "resourcesHTML") {
			t.Fatalf("inventory refused route returned %d %s", w.Code, w.Body)
		}
	}
	absent := checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "clusters", scope)
	if !absent.Count.Known || absent.Count.Value != 0 || inventoryCalls(t, calls) != 0 {
		t.Fatal("configured but absent cluster did not settle without running the helper")
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".dev-clusters", "fixture", "clusters", slug), 0700); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(coordinationTTL))
	for range 3 {
		got := checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "clusters", scope)
		if !got.Count.Known || got.Count.Value != 1 || !strings.Contains(got.ResourcesHTML, "Fixture &lt;cluster&gt;") ||
			!strings.Contains(got.ResourcesHTML, "Observed") || !strings.Contains(got.ResourcesHTML, "<strong>yes</strong>") {
			t.Fatalf("running cluster was not projected: %+v", got)
		}
	}
	if inventoryCalls(t, calls) != 1 {
		t.Fatal("unchanged cluster inventory repeated the configured status pass")
	}
	for _, event := range []string{"busy", "unavailable"} {
		writeInventoryFixture(t, mode, event)
		clock.Add(int64(coordinationTTL))
		got := checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "clusters", scope)
		if got.Count.Known || !got.Count.Stale || strings.Contains(got.ResourcesHTML, "No development cluster state") ||
			!strings.Contains(got.ResourcesHTML, "Cluster status") {
			t.Fatalf("%s status invented presence or absence: %+v", event, got)
		}
	}
	f.server.coordination.mu.Lock()
	defer f.server.coordination.mu.Unlock()
	for _, entry := range f.server.coordination.entries {
		if strings.Contains(string(entry.payload), resourceSecret) {
			t.Fatal("cluster cache retained raw provider data")
		}
	}
	if inventoryCalls(t, calls) != 3 || f.host.hostReads != 0 || f.connects != 0 {
		t.Fatal("inventory used extra helper or native work")
	}
}

func installReservationInventoryFixture(t *testing.T, f *resourceFixture, blocked bool) (payload, calls, release string) {
	t.Helper()
	root := t.TempDir()
	payload, calls, release = filepath.Join(root, "payload"), filepath.Join(root, "calls"), filepath.Join(root, "release")
	executable := filepath.Join(root, "dev-session")
	hold := ""
	if blocked {
		hold = fmt.Sprintf("while [ ! -f %q ]; do sleep 0.01; done\n", release)
	}
	writeInventoryFixture(t, executable, fmt.Sprintf(`#!/bin/sh
[ "$*" = %q ] || exit 9
printf 'call\n' >> %q
%scat %q
`, "--workspace "+f.config.WorkspaceName+" coordination status "+f.lead.Binding.Slug+" --as-is --json --portal", calls, hold, payload))
	f.server.config.DevSession = executable
	return payload, calls, release
}

func inventoryObservation(t *testing.T, f *resourceFixture) string {
	t.Helper()
	slug := f.lead.Binding.Slug
	identity, err := session.ObservationIdentity(f.config.Workspace, slug, f.lead.Spec.Worker.WorkingDirectory, "")
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func reservationInventoryStatus(t *testing.T, slug, identity string, populated bool) map[string]any {
	t.Helper()
	owner := func(id, observation string) map[string]any {
		return map[string]any{"id": id, "slug": slug, "observationIdentity": observation, "bootstrap": true,
			"portalUrl": "https://" + resourceSecret + ".example/", "fence": nil}
	}
	machine := func(ownerID, canonical, short, state, mode string) map[string]any {
		times := map[string]string{"createdAt": "2026-12-19T13:00:00Z"}
		if state == "held" {
			times["heldAt"] = "2026-12-19T13:01:00Z"
		}
		return map[string]any{"id": "test-internal-id", "ownerId": ownerID, "machine": canonical, "shortName": short,
			"state": state, "mode": mode, "timestamps": times, "private": resourceSecret}
	}
	foreignIdentity := strings.Repeat("f", 64)
	owners := []map[string]any{owner(resourceCurrentOwner, identity), owner(resourceForeignOwner, foreignIdentity)}
	foreign := machine(resourceForeignOwner, "foreign-machine", resourceSecret, "held", "claim")
	reservations := []map[string]any{foreign}
	holders := []map[string]any{{"slug": slug, "ownerId": resourceForeignOwner, "observationIdentity": foreignIdentity,
		"machines": []map[string]any{foreign}}}
	if populated {
		claim := machine(resourceCurrentOwner, "machine:shared:"+resourceSecret, "Build <host>", "held", "claim")
		requested := machine(resourceCurrentOwner, "machine:shared:next", "Next host", "requested", "deploy_first")
		released := machine(resourceCurrentOwner, "released", resourceSecret, "released", "claim")
		reservations = append(reservations, claim, requested, released)
		holders = append(holders, map[string]any{"slug": slug, "ownerId": resourceCurrentOwner,
			"observationIdentity": identity, "machines": []map[string]any{claim, claim}})
	}
	return map[string]any{"schema": 1, "owners": owners, "reservations": reservations, "reservationHolders": holders,
		"counts":              map[string]int{"owners": len(owners), "reservations": len(reservations)},
		"foreignReservations": holders[:1], "jobs": []string{resourceSecret}, "notifications": []string{resourceSecret}}
}

func writeInventoryStatus(t *testing.T, path string, status map[string]any) {
	t.Helper()
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	writeInventoryFixture(t, path, string(raw))
}

func TestSnajpagentResourceInventoryHTTPReservations(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	slug, tracking := f.lead.Binding.Slug, inventoryObservation(t, f)
	payload, calls, _ := installReservationInventoryFixture(t, f, false)
	clock := coordinationClock(f.server.coordination)
	path := inventoryPath(f, "reservations")

	writeInventoryStatus(t, payload, reservationInventoryStatus(t, slug, tracking, true))
	for range 3 {
		got := checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "reservations", scope)
		if !got.Count.Known || got.Count.Value != 1 || strings.Count(got.ResourcesHTML, "Build &lt;host&gt;") != 1 ||
			!strings.Contains(got.ResourcesHTML, "Requested reservations") || !strings.Contains(got.ResourcesHTML, "Next host") ||
			!strings.Contains(got.ResourcesHTML, "2026-12-19T13:01:00Z") {
			t.Fatalf("wrong held claim or requested inventory: %+v", got)
		}
	}
	if inventoryCalls(t, calls) != 1 {
		t.Fatal("unchanged reservations repeated the status command")
	}

	writeInventoryStatus(t, payload, reservationInventoryStatus(t, slug, tracking, false))
	clock.Add(int64(coordinationTTL))
	zero := checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "reservations", scope)
	if !zero.Count.Known || zero.Count.Value != 0 || !strings.Contains(zero.ResourcesHTML, "does not hold any machines") {
		t.Fatalf("complete scoped zero = %+v", zero)
	}
	// The coordinator's exact-slug portal snapshot is empty before the session
	// registers any coordination work, and after it filters obsolete owners.
	empty := map[string]any{"schema": 1, "counts": map[string]int{"owners": 0, "reservations": 0},
		"owners": []any{}, "reservations": []any{}, "reservationHolders": []any{}}
	writeInventoryStatus(t, payload, empty)
	clock.Add(int64(coordinationTTL))
	zero = checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "reservations", scope)
	if !zero.Count.Known || zero.Count.Value != 0 || !strings.Contains(zero.ResourcesHTML, "does not hold any machines") {
		t.Fatalf("complete ownerless snapshot = %+v", zero)
	}

	for _, problem := range []string{"missing-owners", "wrong-identity", "truncated", "missing-holder", "unbound-holder", "ownerless-holder", "malformed", "failed-helper"} {
		t.Run(problem, func(t *testing.T) {
			status := reservationInventoryStatus(t, slug, tracking, true)
			switch problem {
			case "missing-owners":
				delete(status, "owners")
			case "wrong-identity":
				status = reservationInventoryStatus(t, slug, strings.Repeat("e", 64), true)
			case "truncated":
				status["counts"].(map[string]int)["reservations"]++
			case "missing-holder":
				status["reservationHolders"] = []any{}
			case "unbound-holder":
				status = reservationInventoryStatus(t, slug, tracking, false)
				status["reservationHolders"].([]map[string]any)[0]["observationIdentity"] = tracking
			case "ownerless-holder":
				status["counts"], status["owners"], status["reservations"] = empty["counts"], empty["owners"], empty["reservations"]
			}
			writeInventoryStatus(t, payload, status)
			if problem == "malformed" {
				writeInventoryFixture(t, payload, `{"schema":1,"schema":1}`)
			} else if problem == "failed-helper" {
				if err := os.Remove(payload); err != nil {
					t.Fatal(err)
				}
			}
			clock.Add(int64(coordinationTTL))
			w := f.mountedRequest(t, path, scope, nil)
			if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "count") ||
				strings.Contains(w.Body.String(), "resourcesHTML") || strings.Contains(w.Body.String(), resourceSecret) {
				t.Fatalf("uncertain reservations became inventory: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestSnajpagentResourceInventoryHTTPWaiters(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	payload, calls, release := installReservationInventoryFixture(t, f, true)
	writeInventoryStatus(t, payload, reservationInventoryStatus(t, f.lead.Binding.Slug, inventoryObservation(t, f), true))
	path := inventoryPath(f, "reservations")
	clock := coordinationClock(f.server.coordination)
	start := func(ctx context.Context) <-chan *protectedHistoryResponse {
		result := make(chan *protectedHistoryResponse, 1)
		go func() {
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, f.config.BaseURL+path, nil)
			req.Header.Set(snajpagentConversationScopeHeader, scope)
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			f.server.Handler().ServeHTTP(w, req)
			result <- w
		}()
		return result
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first, second := start(ctx), start(t.Context())
	waitCoordination(t, func() bool { return coordinationWaiters(f.server.coordination) == 2 })
	cancel()
	if w := <-first; w.Body.Len() != 0 || w.flushes != 0 {
		t.Fatal("canceled waiter published a response")
	}
	writeInventoryFixture(t, release, "")
	checkResourceInventoryReply(t, <-second, "reservations", scope)
	if inventoryCalls(t, calls) != 1 {
		t.Fatal("two waiters did not coalesce")
	}

	if err := os.Remove(release); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(coordinationTTL))
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	last := start(ctx)
	waitCoordination(t, func() bool { return coordinationWaiters(f.server.coordination) == 1 })
	cancel()
	if w := <-last; w.Body.Len() != 0 || w.flushes != 0 {
		t.Fatal("last canceled waiter published a response")
	}
	waitCoordination(t, func() bool {
		f.server.coordination.mu.Lock()
		defer f.server.coordination.mu.Unlock()
		return len(f.server.coordination.flights) == 0
	})
}

func TestSnajpagentResourceInventoryHTTPPublication(t *testing.T) {
	for _, change := range []string{"tracking", "authority"} {
		t.Run(change, func(t *testing.T) {
			var withdrawn atomic.Bool
			f := mountResourceFixture(t, func(ctx context.Context) error {
				if withdrawn.Load() {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
			scope := f.mountedLanding(t)
			payload, calls, _ := installReservationInventoryFixture(t, f, false)
			writeInventoryStatus(t, payload, reservationInventoryStatus(t, f.lead.Binding.Slug, inventoryObservation(t, f), true))
			path := inventoryPath(f, "reservations")
			checkResourceInventoryReply(t, f.mountedRequest(t, path, scope, nil), "reservations", scope)

			req := f.request(t.Context(), f.config.BaseURL+path, nil, scope)
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: func() {
				if change == "authority" {
					withdrawn.Store(true)
					return
				}
				dir := f.lead.Spec.Worker.WorkingDirectory
				previous := dir + ".previous"
				if err := os.Rename(dir, previous); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"portal.yml", "plan.md", "state.md"} {
					raw, err := os.ReadFile(filepath.Join(previous, name))
					if err != nil {
						t.Fatal(err)
					}
					writeInventoryFixture(t, filepath.Join(dir, name), string(raw))
				}
			}}
			if !recordProtectedHistoryAbort(f.server.Handler(), w, req) || w.flushes != 0 || inventoryCalls(t, calls) != 1 {
				t.Fatal("a warm inventory survived a pre-flush admission change")
			}
			out := f.mountedRequest(t, path, scope, nil)
			if change == "authority" {
				if out.Code != http.StatusNotFound || !strings.Contains(out.Body.String(), "conversation_scope_retired") {
					t.Fatalf("withdrawn authority = %d %s", out.Code, out.Body)
				}
			} else if out.Code != http.StatusServiceUnavailable || strings.Contains(out.Body.String(), "resourcesHTML") {
				t.Fatalf("replacement directory reused an old observation: %d %s", out.Code, out.Body)
			}
		})
	}
}
