package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

func mountResourceFixture(t *testing.T, pair func(context.Context) error) *resourceFixture {
	t.Helper()
	f := newResourceFixture(t)
	f.release()
	protected := f.config.SnajpagentHistory.protected
	protected.requireCommittedLead = true
	protected.resources = &f.reader
	f.openMounted(t, pair, func(ctx context.Context) error { return ctx.Err() })
	f.path = "/api/sessions/" + f.lead.Binding.Slug + "/details?section=resources"
	return f
}

func resourceFixtureAllow(ctx context.Context) error { return ctx.Err() }

func checkResourcePayload(t *testing.T, status int, body []byte, scope string) string {
	t.Helper()
	var got map[string]string
	if status != http.StatusOK || json.Unmarshal(body, &got) != nil || len(got) != 3 ||
		got["sessionBackend"] != "snajpagent" || got["conversationScope"] != scope || got["resourcesHTML"] == "" {
		t.Fatalf("Resources response %d: %s", status, body)
	}
	return got["resourcesHTML"]
}

func TestSnajpagentResourcesCompletedWork(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	writeWebTrackingFiles(t, filepath.Join(f.config.Workspace, "work", f.audience.receipt.Slug), "complete")
	w := f.mountedRequest(t, f.path, scope, nil)
	checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
	if f.mountedLanding(t) != scope {
		t.Fatal("reading resources retired the completed conversation")
	}
}

func TestSnajpagentResourcesHTTPAdmissionAndCosts(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	slug := f.audience.receipt.Slug
	for i := 0; i < 16; i++ {
		name := f.config.Workspace + "/work/2026-12-10-other-" + strings.Repeat("x", i+1)
		if err := os.MkdirAll(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.mountedRequest(t, "/", "", nil)
	scope := f.mountedLanding(t)
	if again := f.mountedLanding(t); again != scope {
		t.Fatal("two tabs did not share the exact grant")
	}
	shell := f.mountedRequest(t, "/"+slug+"/", "", nil)
	if shell.Code != 200 || !strings.Contains(shell.Body.String(), "id=\"session-tab-resources\"") ||
		!strings.Contains(shell.Body.String(), `aria-labelledby="resource-tab-clusters"`) ||
		!strings.Contains(shell.Body.String(), `aria-labelledby="resource-tab-reservations"`) ||
		!strings.Contains(shell.Body.String(), `aria-labelledby="resource-tab-monitors"`) ||
		strings.Contains(shell.Body.String(), `id="session-tab-monitors"`) ||
		strings.Contains(shell.Body.String(), `id="resource-tab-services"`) ||
		strings.Contains(shell.Body.String(), "session-resources-refresh") ||
		strings.Contains(shell.Body.String(), "9007199254740993") || f.host.hostReads != 0 {
		t.Fatal("landing failed to advertise Resources without sampling")
	}
	for i, tc := range []struct {
		path, scope string
		edit        func(*http.Request)
	}{
		{f.path, "", nil},
		{f.path, strings.Repeat("e", 64), nil},
		{f.path + "&member=lead", scope, nil},
		{f.path + ";member=lead", scope, nil},
		{strings.Replace(f.path, "section", "s%65ction", 1), scope, nil},
		{strings.Replace(f.path, "/details", "/%64etails", 1), scope, nil},
		{strings.Replace(f.path, slug+"/", slug+"x/", 1), scope, nil},
		{f.path, scope, func(r *http.Request) { r.Host = "workspace-alias.example.test" }},
		{f.path, scope, func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") }},
		{f.path, scope, func(r *http.Request) { r.Header.Add(snajpagentConversationScopeHeader, scope) }},
		{f.path, scope, func(r *http.Request) { r.ProtoMajor = 2 }},
		{f.path, scope, func(r *http.Request) { r.Method = http.MethodHead }},
		{f.path, scope, func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("private")); r.ContentLength = 7 }},
	} {
		w := f.mountedRequest(t, tc.path, tc.scope, tc.edit)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "resourcesHTML") {
			t.Fatalf("refusal %d = %d %s", i, w.Code, w.Body)
		}
	}
	if f.host.hostReads != 0 || f.connects != 0 {
		t.Fatal("denied requests sampled resources")
	}

	w := f.mountedRequest(t, f.path, scope, nil)
	fragment := checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
	for _, want := range []string{"Observed at", "UTC", "246µs", `title="9007199254740993 bytes">8 PiB`, "13", "Processes", "8 B (Partial)", "Unavailable", "<dd>0</dd>"} {
		if !strings.Contains(fragment, want) {
			t.Errorf("missing %q in %s", want, fragment)
		}
	}
	for _, private := range []string{f.lead.Owner.SessionID, f.lead.Running.ControlGroup, f.config.Workspace, "prompt", f.tmp} {
		if strings.Contains(fragment, private) {
			t.Fatalf("display leaked %q", private)
		}
	}
	if w.flushes != 1 || w.Header().Get("Cache-Control") != "no-store" || f.host.validations != 2 || f.host.hostReads != 2 ||
		f.connects != 1 || f.rechecks != 1 {
		t.Fatal("unexpected cold read work or transport")
	}

	if err := os.WriteFile(filepath.Join(f.cgroup, "cpu.stat"), []byte("usage_usec 999\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cache := f.grant.resources
	expiry := cache.expires
	requireNoRetainedReadyOpens(t, []string{f.cgroup, f.tmp, f.varTmp}, func() {
		w = f.mountedRequest(t, f.path, scope, nil)
		if checkResourcePayload(t, w.Code, w.Body.Bytes(), scope) != fragment {
			t.Fatal("warm response changed measurements")
		}
	})
	if cache.expires != expiry || f.host.validations != 3 || f.host.hostReads != 3 || f.connects != 2 || f.rechecks != 2 {
		t.Fatal("warm refresh extended TTL or repeated cold work")
	}

	cache.expires = time.Now().Add(-time.Second)
	w = f.mountedRequest(t, f.path, scope, nil)
	fragment = checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
	if !strings.Contains(fragment, "<dd>999µs</dd>") || f.host.hostReads != 5 || f.connects != 3 {
		t.Fatal("expired warm sample did not refresh")
	}
	cache.expires = time.Now().Add(-time.Second)
	f.host.inspect = func(_ int, seen *hostcontroller.HostObservation) error {
		seen.Outcome, seen.MainPID = hostcontroller.Stopped, 0
		return nil
	}
	requireNoRetainedReadyOpens(t, []string{f.cgroup, f.tmp, f.varTmp}, func() {
		w = f.mountedRequest(t, f.path, scope, nil)
		historical := checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
		if !strings.Contains(historical, "Last observation before the session stopped") || !strings.Contains(historical, "<dd>999µs</dd>") {
			t.Fatalf("stopped historical display: %s", historical)
		}
	})
	if f.host.hostReads != 6 || f.connects != 3 {
		t.Fatal("stopped replay performed running work")
	}
}

func TestSnajpagentResourcesHTTPReadyTeam(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	f.server.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	f.server.config.SnajpagentNew = &SnajpagentNewServices{ManagedSessionV1: true, CheckTeam: resourceFixtureAllow}
	retained := retainReadySnajpagentTestTeam(t, f.audience.receipt, f.lead.Binding, f.config.PackageRoot)
	if retained.Revision != 5 || len(retained.Conversations) != 2 || retained.Conversations[1].State != "ready" {
		t.Fatal("fixture did not publish an exact ready Team binding")
	}
	scope := f.mountedLanding(t)
	for _, wantHostReads := range []int{2, 3} {
		w := f.mountedRequest(t, f.path, scope, nil)
		fragment := checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
		if !strings.Contains(fragment, "<dt>CPU time</dt><dd>246µs</dd>") || !strings.Contains(fragment, `Logical scratch</dt><dd title="3 bytes">3 B</dd>`) ||
			w.flushes != 1 || f.host.hostReads != wantHostReads {
			t.Fatalf("wrong Team measurements or read costs: reads=%d fragment=%s", f.host.hostReads, fragment)
		}
	}
	f.server.config.SnajpagentNew.CheckTeam = func(context.Context) error { return sessionlaunch.ErrHeld }
	w := f.mountedRequest(t, f.path, scope, nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation_scope_retired") ||
		strings.Contains(w.Body.String(), "resourcesHTML") || f.host.hostReads != 3 {
		t.Fatalf("withdrawn Team published an observation: %d %s", w.Code, w.Body)
	}
}

func TestSnajpagentResourcesHTTPWarmScratchReplacement(t *testing.T) {
	for leaf := 0; leaf < 2; leaf++ {
		t.Run([]string{"tmp", "var-tmp"}[leaf], func(t *testing.T) {
			f := mountResourceFixture(t, resourceFixtureAllow)
			scope := f.mountedLanding(t)
			w := f.mountedRequest(t, f.path, scope, nil)
			checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
			backing := [2]string{f.tmp, f.varTmp}[leaf]
			heldPath := backing + ".original"
			if err := os.Rename(backing, heldPath); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(backing, 0700); err != nil {
				t.Fatal(err)
			}
			f.mounts[leaf] = heldPath
			requireNoRetainedReadyOpens(t, []string{f.cgroup, heldPath, backing}, func() {
				w = f.mountedRequest(t, f.path, scope, nil)
				if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "resourcesHTML") {
					t.Fatalf("changed backing name: %d %s", w.Code, w.Body)
				}
			})
			if f.grant.resources.sample != nil {
				t.Fatal("changed source left a historical sample")
			}
			if err := os.Remove(backing); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(heldPath, backing); err != nil {
				t.Fatal(err)
			}
			f.mounts[leaf] = backing
			w = f.mountedRequest(t, f.path, scope, nil)
			checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
		})
	}
}

func TestSnajpagentResourcesHTTPCanceledWarmMismatchInvalidatesStoppedSample(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	w := f.mountedRequest(t, f.path, scope, nil)
	checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
	cache := f.grant.resources
	if cache.sample == nil {
		t.Fatal("cold read did not seed the grant cache")
	}
	cache.expires = time.Now().Add(time.Minute)

	// Replace the backing name while the live bind retains the old directory.
	original := f.tmp + ".original"
	if err := os.Rename(f.tmp, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.tmp, 0700); err != nil {
		t.Fatal(err)
	}
	f.mounts[0] = original

	// Pause in deferred owner close, after the reader has compared sources
	// and before it can return its result to the flight cache.
	checked, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	connect := f.reader.connectOwner
	f.reader.connectOwner = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (func(context.Context) error, func(), error) {
		recheck, closePeer, err := connect(ctx, dotdir, executable, owner, group)
		if err != nil {
			return nil, nil, err
		}
		return recheck, func() {
			closePeer()
			close(checked)
			<-release
		}, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := f.startResourceRequest(ctx, scope)
	awaitProtectedHistorySignal(t, checked)
	cache.mu.Lock()
	flight := cache.flight
	cache.mu.Unlock()
	if flight == nil {
		t.Fatal("warm flight closed before cancellation")
	}
	cancel()
	select {
	case w = <-request:
		if strings.Contains(w.Body.String(), "resourcesHTML") {
			t.Fatal("canceled tab received a sample")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled waiter did not leave the flight")
	}
	unblock()
	awaitProtectedHistorySignal(t, flight.done)

	f.host.inspect = func(_ int, seen *hostcontroller.HostObservation) error {
		seen.Outcome, seen.MainPID = hostcontroller.Stopped, 0
		return nil
	}
	w = f.mountedRequest(t, f.path, scope, nil)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "resourcesHTML") {
		t.Fatalf("exact stopped read published a sample after the mismatch: %d %s", w.Code, w.Body)
	}
	if cache.sample != nil || !cache.expires.IsZero() {
		t.Fatal("canceled mismatch retained the old sample or warm expiry")
	}
	if f.host.hostReads != 4 || f.connects != 2 || f.rechecks != 2 {
		t.Fatal("canceled warm or stopped read did unexpected observation work")
	}
}

func TestSnajpagentResourcesHTTPFlushAndWithdrawal(t *testing.T) {
	var withdrawn atomic.Bool
	f := mountResourceFixture(t, func(ctx context.Context) error {
		if withdrawn.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	})
	scope := f.mountedLanding(t)
	client, pipe := startProtectedHistoryHTTP(t, f.protectedHistoryFixture, 0, nil)
	awaitProtectedHistorySignal(t, pipe.writing)
	if _, unlock, err := f.server.acquireTransition(unix.LOCK_EX | unix.LOCK_NB); err == nil {
		unlock()
		t.Error("transition released before Resources flush")
	}
	if lock, err := session.LockRuntimeExclusive(f.config.AuthorityDir, f.audience.receipt.Slug); err == nil {
		_ = lock.Close()
		t.Error("runtime exclusion released before Resources flush")
	}
	if f.server.snajpagentHistory.publication.TryLock() {
		f.server.snajpagentHistory.publication.Unlock()
		t.Error("publication released before Resources flush")
	}
	withdrawn.Store(true)
	status, body := readProtectedHistoryHTTP(t, client)
	checkResourcePayload(t, status, body, scope)
	w := f.mountedRequest(t, f.path, scope, nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation_scope_retired") ||
		strings.Contains(w.Body.String(), "resourcesHTML") || f.host.hostReads != 2 {
		t.Fatalf("withdrawn read: %d %s", w.Code, w.Body)
	}
	if grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt); grant != nil {
		t.Fatal("withdrawal left a history grant")
	}
}

func TestSnajpagentResourcesHTTPWithdrawalAfterObservation(t *testing.T) {
	var withdrawn atomic.Bool
	f := mountResourceFixture(t, func(ctx context.Context) error {
		if withdrawn.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	})
	scope := f.mountedLanding(t)
	connect := f.reader.connectOwner
	f.reader.connectOwner = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (func(context.Context) error, func(), error) {
		recheck, closePeer, err := connect(ctx, dotdir, executable, owner, group)
		if err != nil {
			return nil, nil, err
		}
		return recheck, func() {
			closePeer()
			withdrawn.Store(true)
		}, nil
	}
	w := f.mountedRequest(t, f.path, scope, nil)
	// The bounded JSON transport flushes the retirement error itself once.
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation_scope_retired") ||
		strings.Contains(w.Body.String(), "resourcesHTML") || w.flushes != 1 ||
		f.host.hostReads != 2 || f.grant.resources.sample != nil {
		t.Fatalf("withdrawn after observation: %d %s (flushes=%d, host reads=%d, sample retained=%t)",
			w.Code, w.Body, w.flushes, f.host.hostReads, f.grant.resources.sample != nil)
	}
}

func TestSnajpagentResourcesHTTPSensitivityChangeRetires(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	w := f.mountedRequest(t, f.path, scope, nil)
	checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
	f.writePrivacyMarker(t)
	w = f.mountedRequest(t, f.path, scope, nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation_scope_retired") ||
		strings.Contains(w.Body.String(), "resourcesHTML") || f.host.hostReads != 2 {
		t.Fatalf("sensitivity change: %d %s", w.Code, w.Body)
	}
}

func TestSnajpagentResourcesHTTPNoCapability(t *testing.T) {
	f := newProtectedHistoryFixtureWithCommitment(t, false, false, true)
	f.openMounted(t, resourceFixtureAllow, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	slug := f.audience.receipt.Slug
	w := f.mountedRequest(t, "/"+slug+"/", "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "session-tab-resources") {
		t.Fatal("ordinary protected shell advertised a private reader")
	}
	w = f.mountedRequest(t, "/api/sessions/"+slug+"/details?section=resources", scope, nil)
	if w.Code != http.StatusNotFound || f.grant.resources != nil {
		t.Fatalf("absent resource capability: %d", w.Code)
	}
}

func TestSnajpagentResourcesHTTPMultitabCancellation(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	finish := make(chan struct{})
	started := make(chan struct{}, 1)
	connect := f.reader.connectOwner
	f.reader.connectOwner = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (func(context.Context) error, func(), error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-finish:
			return connect(ctx, dotdir, executable, owner, group)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := f.startResourceRequest(ctx, scope)
	awaitProtectedHistorySignal(t, started)
	var peers []<-chan *protectedHistoryResponse
	for i := 1; i < snajpagentResourceMaxWaiters; i++ {
		peers = append(peers, f.startResourceRequest(t.Context(), scope))
	}
	cache := f.grant.resources
	deadline := time.Now().Add(4 * time.Second)
	for {
		cache.mu.Lock()
		n := 0
		if cache.flight != nil {
			for _, waiter := range cache.flight.waiters {
				if waiter != nil {
					n++
				}
			}
		}
		cache.mu.Unlock()
		if n == snajpagentResourceMaxWaiters {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shared flight has %d waiters", n)
		}
		runtime.Gosched()
	}
	overflow := f.mountedRequest(t, f.path, scope, nil)
	if overflow.Code != http.StatusServiceUnavailable || strings.Contains(overflow.Body.String(), "resourcesHTML") {
		t.Fatalf("overflow did not hold: %d %s", overflow.Code, overflow.Body)
	}
	cancel()
	if w := <-first; strings.Contains(w.Body.String(), "resourcesHTML") {
		t.Fatal("canceled tab received a sample")
	}
	close(finish)
	for _, peer := range peers {
		w := <-peer
		checkResourcePayload(t, w.Code, w.Body.Bytes(), scope)
	}
	if f.host.hostReads != 2 || f.connects != 1 {
		t.Fatal("tabs repeated cold observation work")
	}
}

func (f *resourceFixture) startResourceRequest(ctx context.Context, scope string) <-chan *protectedHistoryResponse {
	done := make(chan *protectedHistoryResponse, 1)
	go func() {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, f.config.BaseURL+f.path, nil)
		req.Header.Set(snajpagentConversationScopeHeader, scope)
		w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(w, req)
		done <- w
	}()
	return done
}

func TestSnajpagentResourcesHTTPShutdownJoinsFlight(t *testing.T) {
	f := mountResourceFixture(t, resourceFixtureAllow)
	scope := f.mountedLanding(t)
	started, canceled, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	f.reader.connectOwner = func(ctx context.Context, _, _ string, _ ownerlaunch.Owner, _ string) (func(context.Context) error, func(), error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, nil, ctx.Err()
	}
	request := f.startResourceRequest(t.Context(), scope)
	awaitProtectedHistorySignal(t, started)
	go func() {
		f.server.Close()
		close(closed)
	}()
	awaitProtectedHistorySignal(t, canceled)
	select {
	case <-closed:
		t.Fatal("shutdown returned before its resource flight exited")
	default:
	}
	w := <-request
	if (w.Code != http.StatusNotFound && w.Code != http.StatusServiceUnavailable) ||
		strings.Contains(w.Body.String(), "resourcesHTML") {
		t.Fatalf("shutdown left an open scope: %d %s", w.Code, w.Body)
	}
	awaitProtectedHistorySignal(t, f.grant.ctx.Done())
	w = f.mountedRequest(t, f.path, scope, nil)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation_scope_retired") {
		t.Fatalf("removed grant did not report retirement: %d %s", w.Code, w.Body)
	}
	unblock()
	awaitProtectedHistorySignal(t, closed)
	if f.grant.resources.flight != nil || f.grant.resources.sample != nil {
		t.Fatal("shutdown retained resource work or a sample")
	}
}

func TestSnajpagentResourcesCanceledFlightDoesNotCache(t *testing.T) {
	parent, stop := context.WithCancel(t.Context())
	defer stop()
	tests := []struct {
		name string
		end  func(context.CancelFunc, context.CancelFunc)
	}{
		{"last waiter", func(cancel, _ context.CancelFunc) { cancel() }},
		{"grant retirement", func(_, retire context.CancelFunc) { retire() }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			grantCtx, retire := context.WithCancel(parent)
			defer retire()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cache := &snajpagentResourceGrant{}
			started, replied := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(replied)
				got, err := cache.read(ctx, grantCtx, sessionlaunch.LeadCustody{},
					func(ctx context.Context, prior *snajpagentResourceSample, reuse bool) (snajpagentResourceObservation, error) {
						close(started)
						<-ctx.Done()
						return snajpagentResourceObservation{sample: snajpagentResourceSample{
							values: snajpruntime.ResourceSample{ObservedAt: time.Now()},
						}}, nil // An interrupted transport can settle with a late observation.
					})
				if !errors.Is(err, sessionlaunch.ErrHeld) || !got.sample.values.ObservedAt.IsZero() {
					t.Error("canceled flight returned a sample")
				}
			}()
			awaitProtectedHistorySignal(t, started)
			cache.mu.Lock()
			flight := cache.flight
			cache.mu.Unlock()
			tc.end(cancel, retire)
			awaitProtectedHistorySignal(t, replied)
			awaitProtectedHistorySignal(t, flight.done)
			if cache.flight != nil || cache.sample != nil || !cache.expires.IsZero() {
				t.Fatal("canceled flight cached a late success")
			}
		})
	}
}

func TestSnajpagentResourcesBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run Playwright")
	}
	f := mountResourceFixture(t, resourceFixtureAllow)
	f.allowHistory = true
	handler := f.server.Handler()
	httpServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/codex-resources" {
			f.server.render(w, "session", pageData{
				Session: &session.Summary{Manifest: session.Manifest{Schema: 1, Slug: "codex-resources", Codex: session.Codex{ThreadID: "fixture-thread"}},
					ObservationIdentity: "fixture-codex-observation"},
				SessionBackend: "codex", HasConversation: true, ConversationReady: true,
			})
			return
		}
		handler.ServeHTTP(w, r)
	}))
	f.server.config.BaseURL = "https://" + httpServer.Listener.Addr().String()
	httpServer.StartTLS()
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "protected_resources_browser_test.cjs",
		httpServer.URL+"/"+f.audience.receipt.Slug+"/")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mounted Resources browser: %v\n%s", err, output)
	} else {
		t.Logf("%s", output)
	}
}
