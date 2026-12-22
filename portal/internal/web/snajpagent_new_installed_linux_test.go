package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

func TestInstalledSnajpagentWebDeclarationComposition(t *testing.T) {
	original, _, runtime := managedNewFixture(t)
	config := original.config
	original.Close()
	config.BaseURL = "https://workspace.example.test"
	const gateway = "fixture-gateway"
	root := t.TempDir()
	auth, key := filepath.Join(root, "auth"), filepath.Join(root, "key")
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("disposable fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog := codexproviders.Catalog{Schema: 1, InitialProvider: "openai", Providers: []codexproviders.Provider{
		{ID: "openai", Label: "OpenAI", Kind: "subscription"},
		{ID: gateway, Label: "Fixture gateway", Kind: "codex-lb", BaseURL: runtime.Provider.GatewayBaseURL, TokenFile: key},
	}}
	raw, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	catalogPath := filepath.Join(root, "providers.json")
	if err := os.WriteFile(catalogPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", catalogPath)
	modelCalls := filepath.Join(root, "model-calls")
	t.Setenv("SNAJPAGENT_FIXTURE_MODEL_CALLS", modelCalls)
	gate := filepath.Join(root, "model-gate")
	winnerGate := filepath.Join(root, "winner-gate")
	t.Setenv("SNAJPAGENT_FIXTURE_MODEL_GATE", gate)
	t.Setenv("SNAJPAGENT_FIXTURE_WINNER_GATE", winnerGate)
	t.Setenv("SNAJPAGENT_FIXTURE_TRANSITION", config.TransitionLock)
	t.Cleanup(func() { _ = os.Remove(gate); _ = os.Remove(winnerGate) })
	cmd := filepath.Join(config.HostProfile, "bin", "workspace-host")
	if err := os.MkdirAll(filepath.Dir(cmd), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmd, []byte(`#!/bin/sh
exec ruby - "$@" <<'RUBY'
exit 2 unless ARGV == %w[provider models example fixture-gateway]
gate = ENV.fetch('SNAJPAGENT_FIXTURE_MODEL_GATE')
winner = ENV.fetch('SNAJPAGENT_FIXTURE_WINNER_GATE')
def claim(path)
  Dir.mkdir(path)
  true
rescue Errno::EEXIST
  false
end
File.open(ENV.fetch('SNAJPAGENT_FIXTURE_TRANSITION'), File::RDWR) do |transition|
  transition.flock(File::LOCK_SH)
  File.open(ENV.fetch('SNAJPAGENT_FIXTURE_MODEL_CALLS'), 'a') { |log| log.puts 'model' }
  if File.exist?(gate) && claim("#{gate}.started")
    child = fork do
      transition.close
      File.open("#{gate}.child", File::RDWR | File::CREAT, 0600) do |proof|
        proof.flock(File::LOCK_EX)
        Dir.mkdir("#{gate}.entered")
        sleep
      end
    end
    begin
      sleep(0.01) while File.exist?(gate)
    ensure
      Process.kill('TERM', child)
      Process.waitpid(child)
    end
    exit 9
  end
  if File.exist?(winner) && !claim("#{winner}.http")
    Dir.mkdir("#{winner}.entered")
    sleep(0.01) while File.exist?(winner)
    exit 9
  end
  puts '[{"model":"fixture-model","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]'
end
RUBY
`), 0700); err != nil {
		t.Fatal(err)
	}
	var catalogReads, enrollmentReads atomic.Int32
	var withdrawDuringModel atomic.Bool
	installed := &SnajpagentNewServices{
		HostStateRoot: runtime.HostStateRoot, AuthDirectory: auth, GatewayProvider: gateway,
		HostHelper:     "/nix/store/" + strings.Repeat("x", 32) + "-fixture/bin/workspace-snajpagent-host",
		GatewayTextV1:  true,
		CheckAuthority: func(ctx context.Context) error { return ctx.Err() },
		CheckHistoryPair: func(ctx context.Context) error {
			if withdrawDuringModel.Load() {
				if _, err := os.Stat(modelCalls); !errors.Is(err, os.ErrNotExist) {
					return sessionlaunch.ErrHeld
				}
			}
			return ctx.Err()
		},
		readProviderCatalog: func() (codexproviders.Catalog, error) {
			catalogReads.Add(1)
			return catalog, nil
		},
		CheckSubscriptionEnrollment: func(context.Context) (EnrollmentState, error) {
			enrollmentReads.Add(1)
			return EnrollmentUnknown, nil
		},
	}
	config.SnajpagentNew = installed
	s := reopenManagedNewServer(t, config)
	get := func(s *Server, path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, s.config.BaseURL+path, nil))
		return response
	}
	form := func(id, name, effort string) url.Values {
		return url.Values{
			"backend": {"snajpagent"}, "clientRequestId": {id}, "name": {name}, "creation_date": {"2026-12-11"},
			"goal": {"Private first input"}, "provider": {gateway}, "model": {"fixture-model"}, "effort": {effort},
			"automaticGoals": {"false"}, "uploadScope": {""},
		}
	}
	post := func(s *Server, input url.Values, origin string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, s.config.BaseURL+"/sessions", strings.NewReader(input.Encode()))
		request.Header.Set("Origin", origin)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		s.Handler().ServeHTTP(response, request)
		return response
	}
	waitForGate := func(path string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, err := os.Stat(path + ".entered"); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
				t.Fatalf("model helper did not reach fixture gate %s: %v", path, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	startBlocked := func(s *Server, input url.Values) <-chan *httptest.ResponseRecorder {
		t.Helper()
		if err := os.WriteFile(gate, nil, 0600); err != nil {
			t.Fatal(err)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- post(s, input, s.config.BaseURL) }()
		waitForGate(gate)
		return done
	}
	receive := func(done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		select {
		case result := <-done:
			return result
		case <-time.After(3 * time.Second):
			t.Fatal("request blocked behind the model helper")
			return nil
		}
	}
	assertNoPreparation := func(s *Server, id, name string) {
		t.Helper()
		if _, err := s.readManagedPreparation(id); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("denied ID left preparation evidence: %v", err)
		}
		if _, err := os.Stat(s.creationPath("2026-12-11-" + name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("denied destination left a receipt: %v", err)
		}
	}
	if page := get(s, "/"); page.Code != 200 || !strings.Contains(page.Body.String(), `value="snajpagent"`) ||
		catalogReads.Load() != 0 || enrollmentReads.Load() != 0 {
		t.Fatalf("installed qualified form did not open passively: %d", page.Code)
	}
	bad := form(preparationTestID(1), "wrong-origin", "low")
	if response := post(s, bad, "https://foreign.example.test"); response.Code != http.StatusForbidden {
		t.Fatalf("foreign Origin response: %d", response.Code)
	}
	assertNoPreparation(s, bad.Get("clientRequestId"), bad.Get("name"))
	if catalogReads.Load() != 0 {
		t.Fatal("foreign Origin opened the gateway catalog")
	}
	bad = form(preparationTestID(2), "wrong-effort", "high")
	assertPreparationUnconfirmed(t, post(s, bad, s.config.BaseURL), bad.Get("clientRequestId"))
	assertNoPreparation(s, bad.Get("clientRequestId"), bad.Get("name"))
	if err := os.Remove(modelCalls); err != nil {
		t.Fatal(err)
	}
	withdrawDuringModel.Store(true)
	bad = form(preparationTestID(3), "withdrawn", "low")
	assertPreparationUnconfirmed(t, post(s, bad, s.config.BaseURL), bad.Get("clientRequestId"))
	assertNoPreparation(s, bad.Get("clientRequestId"), bad.Get("name"))
	withdrawDuringModel.Store(false)
	good := form(preparationTestID(4), "qualified", "low")
	response := post(s, good, s.config.BaseURL)
	var accepted preparationStatus
	if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &accepted) != nil ||
		accepted.Backend != snajpagentNewBackend || accepted.RequestID != good.Get("clientRequestId") || accepted.ReceiptID == "" ||
		accepted.Attempt != 1 || accepted.Slug != "" || accepted.CanonicalURL != "" ||
		strings.Contains(response.Body.String(), "Private first input") {
		t.Fatalf("installed text confirmation = %d %s", response.Code, response.Body.String())
	}
	record, err := s.readManagedPreparation(accepted.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := record.managedReceipt()
	selection, err := projectSnajpagentProvider(catalog, gateway, receipt.Request)
	if err != nil {
		t.Fatal(err)
	}
	selection.GatewayExactTokenCountOff = true
	if config, err := snajpagentAcceptedProvider(selection, receipt, nil); err != nil ||
		!strings.Contains(string(config), "exact_token_count = false") {
		t.Fatalf("accepted config did not freeze counting off: %v", err)
	}
	spec := newSnajpagentLaunchSpec(receipt, s.snajpagentWebRuntime())
	if spec.Worker.ManagedNewV1 != planDigest(receipt.Request.InitialInput.OperationID+receipt.Request.InitialInput.WireSHA256) {
		t.Fatal("accepted operation and rendered text did not bind the worker")
	}
	s.operationWG.Wait() // The original non-store fixture cannot launch.
	// Let the accepted worker enter the actual destination locks. The second
	// model gate holds it before provisioning, with a retained handoff.
	peer := newSnajpagentCompositionPeer()
	s.config.snajpagentWebNew.runtime.host = peer
	var uncertainSync atomic.Bool
	s.preparationSync = func(directory string) error {
		if uncertainSync.Load() {
			return errors.New("fixture cannot confirm directory sync")
		}
		return syncPreparationDirectory(directory)
	}
	defer func() { _ = os.Remove(winnerGate) }()
	unblock := func() { _ = os.Remove(gate) }
	defer unblock()
	readAccepted := func(response *httptest.ResponseRecorder, requestID string) preparationStatus {
		t.Helper()
		var status preparationStatus
		if response.Code != http.StatusAccepted || json.Unmarshal(response.Body.Bytes(), &status) != nil ||
			status.RequestID != requestID || status.ReceiptID == "" || status.Attempt != 1 ||
			status.Slug != "" || status.CanonicalURL != "" || strings.Contains(response.Body.String(), "Private first input") {
			t.Fatalf("exact confirmation = %d %s", response.Code, response.Body.String())
		}
		return status
	}
	assertReceipt := func(response *httptest.ResponseRecorder, winner preparationStatus) {
		t.Helper()
		if status := readAccepted(response, winner.RequestID); status.ReceiptID != winner.ReceiptID {
			t.Fatalf("exact confirmation changed receipt: %d %s", response.Code, response.Body.String())
		}
	}
	var cancelledWinner string
	for _, tc := range []struct {
		name string
		id   int
		code int
	}{
		{"exact-winner", 6, http.StatusAccepted},
		{"different-winner", 8, http.StatusConflict},
		{"uncertain-winner", 9, http.StatusServiceUnavailable},
	} {
		if err := os.WriteFile(winnerGate, nil, 0600); err != nil {
			t.Fatal(err)
		}
		id := preparationTestID(tc.id)
		raceForm := form(id, tc.name, "low")
		first := startBlocked(s, raceForm)
		other := make(chan *httptest.ResponseRecorder, 1)
		if tc.code == http.StatusAccepted {
			go func(server *Server) {
				request := httptest.NewRequest(http.MethodGet, server.config.BaseURL+"/api/session-creations/"+accepted.RequestID, nil)
				request.Header.Set("X-Workspace-Preparation-Receipt", accepted.ReceiptID)
				status := httptest.NewRecorder()
				server.Handler().ServeHTTP(status, request)
				other <- status
			}(s)
			if status := receive(other); status.Code != http.StatusOK {
				t.Fatalf("unrelated status held behind model discovery: %d %s", status.Code, status.Body.String())
			}
			if _, release, err := s.acquireTransitionContext(t.Context(), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
				if err == nil {
					release()
				}
				t.Fatalf("model helper did not retain transition SH: %v", err)
			}
		}
		winnerForm := form(id, tc.name, "low")
		if tc.code == http.StatusConflict {
			winnerForm.Set("goal", "Different private input")
		}
		go func(server *Server) { other <- post(server, winnerForm, server.config.BaseURL) }(s)
		winner := readAccepted(receive(other), id)
		waitForGate(winnerGate)
		slug := "2026-12-11-" + tc.name
		if lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, slug); !errors.Is(err, unix.EWOULDBLOCK) {
			if err == nil {
				lock.Close()
			}
			t.Fatalf("winner did not hold the destination: %v", err)
		}
		readRetained := func() [2]string {
			t.Helper()
			var retained [2]string
			for i, path := range []string{s.preparationPath(id, false), s.creationPath(slug)} {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				retained[i] = string(raw)
			}
			return retained
		}
		retained := readRetained()
		uncertainSync.Store(tc.code == http.StatusServiceUnavailable)
		unblock() // The first discovery fails while the winner still holds its locks.
		response := receive(first)
		uncertainSync.Store(false)
		switch tc.code {
		case http.StatusAccepted:
			assertReceipt(response, winner)
		case http.StatusServiceUnavailable:
			assertPreparationUnconfirmed(t, response, id)
		case http.StatusConflict:
			if response.Code != http.StatusConflict {
				t.Fatalf("different body redecision = %d %s", response.Code, response.Body.String())
			}
		}
		if readRetained() != retained {
			t.Fatal("redecision modified the winner's preparation or receipt")
		}
		for _, suffix := range []string{".entered", ".started"} {
			if err := os.Remove(gate + suffix); err != nil {
				t.Fatal(err)
			}
		}
		if tc.code == http.StatusServiceUnavailable {
			cancelledWinner = slug // Close must join this still-active worker too.
			break
		}
		if err := os.Remove(winnerGate); err != nil {
			t.Fatal(err)
		}
		s.operationWG.Wait()
		for _, suffix := range []string{".entered", ".http"} {
			if err := os.Remove(winnerGate + suffix); err != nil {
				t.Fatal(err)
			}
		}
		if tc.code == http.StatusAccepted {
			checkForeignManagedNewHolder(t, s.config.AuthorityDir, slug, func() {
				assertPreparationUnconfirmed(t, post(s, raceForm, s.config.BaseURL), id)
			})
			assertReceipt(post(s, raceForm, s.config.BaseURL), winner)
		}
	}
	if calls, err := os.ReadFile(modelCalls); err != nil || strings.Count(string(calls), "\n") != 11 {
		t.Fatalf("model calls for withdrawal, acceptance and three rounds with two contenders and one worker = %q, %v", calls, err)
	}
	cancelled := form(preparationTestID(7), "shutdown-discovery", "low")
	blocked := startBlocked(s, cancelled)
	childProof, err := os.OpenFile(gate+".child", os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer childProof.Close()
	if err := unix.Flock(int(childProof.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("model helper did not start a live same-group descendant: %v", err)
	}
	// This selected app is disposable and outside /nix/store. Reopen
	// cold with schema 1, without claiming native startup from the fixture.
	closed := make(chan struct{})
	go func(server *Server) { server.Close(); close(closed) }(s)
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("Close blocked behind the model helper")
	}
	assertPreparationUnconfirmed(t, receive(blocked), cancelled.Get("clientRequestId"))
	assertNoPreparation(s, cancelled.Get("clientRequestId"), cancelled.Get("name"))
	_, releaseTransition, err := s.acquireTransitionContext(t.Context(), unix.LOCK_EX|unix.LOCK_NB)
	if err != nil {
		t.Fatalf("model child retained transition SH after shutdown: %v", err)
	}
	releaseTransition()
	// The leader and its descendant receive SIGKILL together. Allow the
	// kernel to close the descendant's descriptor after the leader joins.
	deadline := time.Now().Add(3 * time.Second)
	if err := unix.Flock(int(childProof.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		for errors.Is(err, unix.EWOULDBLOCK) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			err = unix.Flock(int(childProof.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		}
		if err != nil {
			t.Fatalf("same-process-group descendant survived shutdown: %v", err)
		}
	}
	lock, err := session.TryLockExistingRuntimeShared(s.config.AuthorityDir, cancelledWinner)
	if err != nil {
		t.Fatalf("cancelled winner retained its destination locks: %v", err)
	}
	lock.Close()
	if peer.started != 0 || peer.workersStarted != 0 {
		t.Fatal("the model fixture reached provisioning or worker start")
	}
	unblock()
	disabled := *installed
	disabled.GatewayTextV1 = false
	config.SnajpagentNew = &disabled
	if err := os.Remove(catalogPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(modelCalls); err != nil {
		t.Fatal(err)
	}
	before := catalogReads.Load()
	s = reopenManagedNewServer(t, config)
	if page := get(s, "/"); page.Code != 200 || strings.Contains(page.Body.String(), `value="snajpagent"`) {
		t.Fatalf("withdrawn form still offered the backend: %d", page.Code)
	}
	bad = form(preparationTestID(5), "actions-off", "low")
	assertPreparationUnconfirmed(t, post(s, bad, s.config.BaseURL), bad.Get("clientRequestId"))
	assertNoPreparation(s, bad.Get("clientRequestId"), bad.Get("name"))
	replay := post(s, good, s.config.BaseURL)
	var confirmed preparationStatus
	if replay.Code != http.StatusAccepted || json.Unmarshal(replay.Body.Bytes(), &confirmed) != nil ||
		confirmed.ReceiptID != accepted.ReceiptID || confirmed.RequestID != accepted.RequestID ||
		confirmed.Attempt != accepted.Attempt || confirmed.Slug != "" || confirmed.CanonicalURL != "" {
		t.Fatalf("schema-1 exact confirmation lost the saved receipt: %d %s", replay.Code, replay.Body.String())
	}
	progressURL := s.config.BaseURL + "/api/session-creations/" + accepted.RequestID
	progressRequest := httptest.NewRequest(http.MethodGet, progressURL, nil)
	progressRequest.Header.Set("X-Workspace-Preparation-Receipt", accepted.ReceiptID)
	status := httptest.NewRecorder()
	s.Handler().ServeHTTP(status, progressRequest)
	var paused preparationStatus
	if status.Code != 200 || json.Unmarshal(status.Body.Bytes(), &paused) != nil ||
		paused.ReceiptID != accepted.ReceiptID || paused.State != "paused" || paused.CanRetry == nil || *paused.CanRetry ||
		paused.Slug != "" || paused.CanonicalURL != "" ||
		strings.Contains(status.Body.String(), "Private first input") {
		t.Fatalf("schema-1 progress did not retain the unissued hold: %d %s", status.Code, status.Body.String())
	}
	retry := httptest.NewRequest(http.MethodPost, progressURL+"/retry", strings.NewReader(
		fmt.Sprintf(`{"receiptId":%q,"attempt":%d}`, accepted.ReceiptID, accepted.Attempt),
	))
	retry.Header.Set("Content-Type", "application/json")
	retry.Header.Set("Origin", s.config.BaseURL)
	refusal := httptest.NewRecorder()
	s.Handler().ServeHTTP(refusal, retry)
	assertPreparationUnconfirmed(t, refusal, accepted.RequestID)
	if catalogReads.Load() != before || enrollmentReads.Load() != 0 {
		t.Fatal("action-off requests opened a provider or subscription check")
	}
	if _, err := os.Stat(modelCalls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("action-off requests started model discovery: %v", err)
	}
	if _, err := os.Stat(runtime.HostStateRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the disclosure fixture reached native provisioning: %v", err)
	}
}

func checkForeignManagedNewHolder(t *testing.T, authority, slug string, observe func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ruby", "-e", `
File.open(ARGV[0], File::RDWR) do |creation|
  creation.flock(File::LOCK_EX)
  File.open(ARGV[1], File::RDWR) do |destination|
    destination.flock(File::LOCK_EX)
    STDOUT.write('locked')
    STDOUT.flush
    STDIN.read
  end
end
`, filepath.Join(authority, slug+".creation.lock"), filepath.Join(authority, slug+".lock"))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			input.Close()
			_ = cmd.Wait()
		}
	}()
	status := make([]byte, len("locked"))
	if _, err := io.ReadFull(output, status); err != nil || string(status) != "locked" {
		t.Fatalf("foreign process did not hold destination locks: %q, %v", status, err)
	}
	observe()
	input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("foreign process did not release its locks: %v", err)
	}
}

func TestInstalledSnajpagentProviderProjection(t *testing.T) {
	auth := filepath.Join(t.TempDir(), "auth")
	key := filepath.Join(t.TempDir(), "fixture-key")
	gateway := codexproviders.Provider{ID: "test-gateway", Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{
		{ID: "openai", Kind: "subscription"}, gateway,
		{ID: "other-gateway", Kind: "codex-lb", BaseURL: gateway.BaseURL, TokenFile: key},
	}}
	for _, test := range []struct {
		host    string
		profile providerconfig.ProfileID
		want    error
	}{
		{"openai", providerconfig.Subscription, nil},
		{"test-gateway", providerconfig.Gateway, nil},
		{"openai", providerconfig.Gateway, sessionlaunch.ErrConflict},
		{"other-gateway", providerconfig.Gateway, sessionlaunch.ErrHeld},
		{"", providerconfig.Subscription, sessionlaunch.ErrHeld},
	} {
		request := snajpagentNewRequest{HostProvider: test.host, Profile: test.profile, Model: "fixture-model", Effort: "low"}
		config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
		if !errors.Is(err, test.want) {
			t.Fatalf("project %q to %q = %v, want %v", test.host, test.profile, err, test.want)
		}
		if test.want != nil {
			continue
		}
		if config.Primary != (providerconfig.Selection{Profile: test.profile, Model: providerconfig.Model{ID: "fixture-model", Effort: "low"}}) ||
			config.GatewayBaseURL != gateway.BaseURL || config.GatewayKeyFile != key || config.Fallback != nil {
			t.Fatalf("projection = %+v", config)
		}
		ini, err := providerconfig.Prepare(config)
		if err != nil {
			t.Fatal(err)
		}
		receipt := snajpagentCreationReceipt{Request: request, Snajpagent: snajpagentCreationIdentity{ConfigDigest: planDigest(string(ini.INI))}}
		if _, err := snajpagentAcceptedProvider(config, receipt, nil); err != nil {
			t.Fatal(err)
		}
		config.GatewayBaseURL = "http://127.0.0.1:41235/v1"
		if _, err := snajpagentAcceptedProvider(config, receipt, nil); !errors.Is(err, sessionlaunch.ErrConflict) {
			t.Fatalf("changed effective configuration = %v", err)
		}
	}
	if _, err := projectSnajpagentProvider(catalog, "openai", snajpagentNewRequest{}); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("accepted subscription as the host gateway: %v", err)
	}
	request := snajpagentNewRequest{HostProvider: gateway.ID, Profile: providerconfig.Gateway, Model: "fixture-model", Effort: "low"}
	config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	services := &SnajpagentNewServices{AuthDirectory: auth}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing workspace auth = %v", err)
	}
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing gateway credential file = %v", err)
	}
	if err := os.WriteFile(key, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
		t.Fatal("gateway-only or unsupported fallback queried enrollment")
		return EnrollmentUnknown, nil
	}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); err != nil {
		t.Fatal(err)
	}
	config.Fallback = &providerconfig.SubscriptionFallback{}
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("fallback without approved enrollment = %v", err)
	}
	config.Fallback = nil
	config.Primary.Profile = providerconfig.Subscription
	services.CheckSubscriptionEnrollment = nil
	if err := checkInstalledSnajpagentEnrollment(t.Context(), config, services); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("subscription without approved enrollment = %v", err)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		state EnrollmentState
		err   error
	}{
		{EnrollmentValid, nil},
		{EnrollmentAbsent, nil},
		{EnrollmentExpired, nil},
		{EnrollmentRefreshDue, nil},
		{EnrollmentUnknown, nil},
		{"private-fixture-canary", nil},
		{EnrollmentValid, errors.New("private-fixture-canary")},
	} {
		calls := 0
		services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
			calls++
			return tt.state, tt.err
		}
		err := checkInstalledSnajpagentEnrollment(t.Context(), config, services)
		wantValid := tt.state == EnrollmentValid && tt.err == nil
		if calls != 1 || (err == nil) != wantValid || (err != nil && (!errors.Is(err, sessionlaunch.ErrHeld) || strings.Contains(err.Error(), "private-fixture-canary"))) {
			t.Fatalf("subscription observation: %v, %d calls", err, calls)
		}
	}
}

func TestInstalledSnajpagentEnrollmentFencesNewAndPreservesColdIssuance(t *testing.T) {
	ctx := t.Context()
	s, prepared, receipt, spec := snajpagentTextCompositionFixture(t)
	spec.Descriptor.AppStorePath = s.config.PackageRoot
	request := &receipt.Request
	request.HostProvider, request.Profile = "openai", providerconfig.Subscription
	snapshot := prepared.Preparation.Snapshot
	snapshot.Input.Provider = request.HostProvider
	prepared.Preparation.InputDigest = versionedPreparationDigest(snapshot.Input, prepared.Preparation.InputVersion)
	prepared.Preparation.SnapshotDigest = preparationDigest(snapshot)
	request.PreparationDigest = prepared.Preparation.SnapshotDigest
	const gateway = "fixture-gateway"
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{
		{ID: "openai", Kind: "subscription"},
		{ID: gateway, Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: filepath.Join(t.TempDir(), "unused-gateway-key")},
	}}
	projected, err := projectSnajpagentProvider(catalog, gateway, *request)
	if err != nil {
		t.Fatal(err)
	}
	ini, err := providerconfig.Prepare(projected)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Snajpagent.ConfigDigest = planDigest(string(ini.INI))
	spec.Worker.ConfigDigest = receipt.Snajpagent.ConfigDigest
	modelCmd := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
	if err := os.MkdirAll(filepath.Dir(modelCmd), 0700); err != nil {
		t.Fatal(err)
	}
	modelCalls := filepath.Join(t.TempDir(), "models-called")
	t.Setenv("SNAJPAGENT_FIXTURE_MODEL_CALLS", modelCalls)
	t.Setenv("SNAJPAGENT_FIXTURE_MODELS", fmt.Sprintf(`[{"model":%q,"supportedReasoningEfforts":[{"reasoningEffort":%q}]}]`, request.Model, request.Effort))
	if err := os.WriteFile(modelCmd, []byte(`#!/bin/sh
[ "$#" -eq 4 ] && [ "$1 $2 $3 $4" = "provider models example openai" ] || exit 2
printf 'model\n' >> "$SNAJPAGENT_FIXTURE_MODEL_CALLS"
printf '%s\n' "$SNAJPAGENT_FIXTURE_MODELS"
`), 0700); err != nil {
		t.Fatal(err)
	}

	state, reads := EnrollmentExpired, 0
	expireAfterQuery := false
	catalogReads := 0
	var withdrawn atomic.Bool
	installed := &SnajpagentNewServices{
		GatewayProvider: gateway,
		CheckAuthority: func(context.Context) error {
			if withdrawn.Load() {
				return sessionlaunch.ErrHeld
			}
			return nil
		},
		readProviderCatalog: func() (codexproviders.Catalog, error) {
			catalogReads++
			return catalog, nil
		},
		CheckSubscriptionEnrollment: func(context.Context) (EnrollmentState, error) {
			reads++
			if expireAfterQuery {
				if _, err := os.Stat(modelCalls); err == nil {
					return EnrollmentRefreshDue, nil
				}
			}
			return state, nil
		},
	}
	s.config.SnajpagentNew = installed
	assertHeldBeforeAcceptance := func() {
		t.Helper()
		if _, grant, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt); grant != nil || !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("unproved enrollment accepted = %v, %v", grant, err)
		}
		if _, err := os.Stat(s.creationPath(request.Slug)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("held enrollment wrote an accepted receipt: %v", err)
		}
	}
	assertHeldBeforeAcceptance()
	if reads != 1 {
		t.Fatalf("pre-effect hold used %d enrollment observations", reads)
	}
	if _, err := os.Stat(modelCalls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unproved enrollment queried models: %v", err)
	}
	state, expireAfterQuery = EnrollmentValid, true
	assertHeldBeforeAcceptance()
	if _, err := os.Stat(modelCalls); err != nil {
		t.Fatalf("fixture did not exercise the post-model recheck: %v", err)
	}
	expireAfterQuery = false
	foreign := receipt
	foreign.Snajpagent.ConfigDigest = planDigest("foreign config")
	before := reads
	if _, err := s.authorizeInstalledSnajpagentProvider(ctx, foreign, func(ctx context.Context) error { return ctx.Err() }); !errors.Is(err, sessionlaunch.ErrConflict) || reads != before {
		t.Fatalf("stale config could sample enrollment: %v, probes=%d", err, reads-before)
	}

	peer := newSnajpagentCompositionPeer()
	if _, err := s.acceptSnajpagentCreation(ctx, prepared, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil {
		t.Fatal(err)
	}
	socket, finished := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
			return err
		}
		if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
			return err
		}
		return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": request.InitialInput.OperationID, "text": prepared.Wire},
			initialInputFrame{"type": "result", "id": request.InitialInput.OperationID, "status": "pending"})
	})
	// Exercise an issuance retained from before the installed worker guard.
	s.config.SnajpagentNew = nil
	err = s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, initialInputFixtureEndpoint(t, receipt, peer, socket))
	s.config.SnajpagentNew = installed
	if !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("pending input = %v", err)
	}
	awaitInitialInputPeer(t, finished)
	paths := []string{s.creationPath(request.Slug), s.snajpagentInitialInputPath(receipt), modelCalls}
	original := make([][]byte, len(paths))
	for i, path := range paths {
		original[i], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	config := s.config
	s.Close()
	state = EnrollmentRefreshDue
	before = reads
	s = reopenManagedNewServer(t, config)
	if reads != before {
		t.Fatal("startup sampled enrollment")
	}
	// Exercise the real Codex profile admission, not only the installed
	// enrollment adapter. The unrelated retained provider state is valid.
	statePath, err := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0700); err != nil {
		t.Fatal(err)
	}
	rawState := fmt.Sprintf(`{"schema":1,"workspace":%q,"root":%q,"socket":%q,"active":"openai"}`,
		s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket)
	if err := os.WriteFile(statePath, []byte(rawState), 0600); err != nil {
		t.Fatal(err)
	}
	catalog.InitialProvider = "openai"
	if _, err := codexproviders.ReadState(s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.CodexSocket, catalog); err != nil {
		t.Fatalf("invalid unrelated Codex provider fixture: %v", err)
	}
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(t.TempDir(), "missing-catalog"))
	if err := s.requireCurrentHostProfile(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary profile gate did not hold on missing catalog: %v", err)
	}
	ownerChecks := 0
	noOwner := func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error) {
		ownerChecks++
		return nil, nil, sessionlaunch.ErrHeld
	}
	if _, err := s.reconcileSnajpagentInitialInput(ctx, receipt, spec, peer, peer, noOwner); !errors.Is(err, sessionlaunch.ErrHeld) || reads != before || ownerChecks != 1 {
		t.Fatalf("cold issued lookup = %v, probes=%d, original owner checks=%d", err, reads-before, ownerChecks)
	}
	for i, path := range paths {
		assertManagedNewFile(t, path, original[i])
	}
	// Exercise the tracked driver's same locked entry before touching
	// rendering, action policy or provider state. The original owner is
	// only allowed to answer a passive receipt request.
	runtime := snajpagentNewRuntime{AppStorePath: s.config.PackageRoot}
	runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
		if root != spec.PackageRoot || app != s.config.PackageRoot || register {
			t.Fatal("issued replay attempted provisioning")
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(spec.PackageRoot), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.config.PackageRoot, spec.PackageRoot); err != nil {
		t.Fatal(err)
	}
	renders, policyChecks := 0, 0
	runtime.Render = func(context.Context, snajpagentCreationReceipt) (string, error) {
		renders++
		return "", sessionlaunch.ErrHeld
	}
	runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
		policyChecks++
		return sessionlaunch.ErrHeld
	}
	run := func(endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
		return s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer,
			func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
				return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, "", endpoint, endpoint, snajpagentTrackingLocks{}, locks.receiptSHA256, locks.transition)
			})
	}
	beforeCatalog := catalogReads
	withdrawn.Store(true)
	if _, err := run(noOwner); !errors.Is(err, sessionlaunch.ErrHeld) || ownerChecks != 1 {
		t.Fatalf("withdrawn read authority reached the original owner: %v, checks=%d", err, ownerChecks)
	}
	withdrawn.Store(false)
	issuePath := s.snajpagentInitialInputPath(receipt)
	if err := os.WriteFile(issuePath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(noOwner); !errors.Is(err, sessionlaunch.ErrHeld) || ownerChecks != 1 {
		t.Fatalf("ambiguous issuance reached the original owner: %v, checks=%d", err, ownerChecks)
	}
	if err := os.WriteFile(issuePath, original[1], 0600); err != nil {
		t.Fatal(err)
	}

	sample := installed.CheckSubscriptionEnrollment
	for _, mode := range []string{"valid", "missing", "unavailable", "late authority loss", "changed"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "unavailable" {
				t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", t.TempDir())
				if err := s.requireCurrentHostProfile(); err == nil || errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ordinary profile gate accepted an unreadable catalog: %v", err)
				}
			}
			installed.CheckSubscriptionEnrollment = sample
			switch mode {
			case "valid":
				state = EnrollmentValid
			case "missing":
				state = EnrollmentAbsent
			case "unavailable":
				installed.CheckSubscriptionEnrollment = nil
			case "changed":
				state = EnrollmentRefreshDue
			}
			socket, finished := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
					return err
				}
				id := request.InitialInput.OperationID
				reply := initialInputFrame{"type": "result", "id": id, "status": "pending"}
				if mode == "late authority loss" || mode == "changed" {
					reply = initialInputFrame{"type": "result", "id": id, "status": "committed", "seq": 25, "event": "input_received", "draft_cleared": 0}
				}
				if err := w.expect(initialInputFrame{"type": "receipt", "id": id}); err != nil {
					return err
				}
				if mode == "late authority loss" {
					withdrawn.Store(true)
				}
				if err := w.reply(reply); err != nil {
					return err
				}
				return w.closed()
			})
			progress, err := run(initialInputFixtureEndpoint(t, receipt, peer, socket))
			if mode == "changed" {
				if err != nil || progress.Phase != sessionlaunch.Ready || progress.Input.Sequence != 25 {
					t.Fatalf("original issued passive proof = %s, %v", progress.Phase, err)
				}
			} else if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved {
				t.Fatalf("pending receipt no longer held: %s, %v", progress.Phase, err)
			}
			awaitInitialInputPeer(t, finished)
			withdrawn.Store(false)
			for i, path := range paths {
				assertManagedNewFile(t, path, original[i])
			}
		})
	}
	if reads != before || catalogReads != beforeCatalog || renders != 0 || policyChecks != 0 {
		t.Fatalf("issued replay used action authority: enrollment=%d catalog=%d render=%d policy=%d",
			reads-before, catalogReads-beforeCatalog, renders, policyChecks)
	}
	if peer.started != 1 || peer.workersStarted != 1 {
		t.Fatal("issued replay advanced host or worker")
	}
}

func TestManagedNewLateEnrollmentWithdrawal(t *testing.T) {
	for _, cut := range []int{1, 2} {
		t.Run(fmt.Sprintf("sample-%d", cut), func(t *testing.T) {
			s, input, runtime := managedNewFixture(t)
			input.Provider = "openai"
			request := snajpagentNewRequest{HostProvider: input.Provider, Profile: providerconfig.Subscription, Model: input.Model.Value, Effort: input.Effort.Value}
			installed, _, _ := installedWorkerFixture(t, s, request)
			installed.HostStateRoot = runtime.HostStateRoot
			s.config.SnajpagentNew = installed
			models := filepath.Join(t.TempDir(), "models-called")
			modelCmd := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
			body, err := os.ReadFile(modelCmd)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("SNAJPAGENT_FIXTURE_MODEL_CALLS", models)
			body = []byte(strings.Replace(string(body), "#!/bin/sh\n", "#!/bin/sh\nprintf 'models\\n' >> \"$SNAJPAGENT_FIXTURE_MODEL_CALLS\"\n", 1))
			if err := os.WriteFile(modelCmd, body, 0700); err != nil {
				t.Fatal(err)
			}
			probes := 0
			installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				probes++
				return EnrollmentValid, nil
			}
			runtime.managedPolicy = func(context.Context, snajpagentCreationReceipt) error {
				if probes >= cut {
					return sessionlaunch.ErrHeld
				}
				return nil
			}
			_, grant, err := s.handoffManagedNew(t.Context(), managedTestRequestID, input, runtime)
			if !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil || probes != cut {
				t.Errorf("late withdrawal: probes=%d grant=%v err=%v", probes, grant, err)
			}
			for _, absent := range []string{models, s.preparationPath(managedTestRequestID, false), runtime.HostStateRoot} {
				if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("withdrawn attempt reached %s: %v", absent, err)
				}
			}
		})
	}
}

func TestInstalledSnajpagentExactIndirectRoot(t *testing.T) {
	app := "/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-test-app"
	for _, mode := range []string{"fresh", "adopted", "missing", "unregistered", "foreign", "substituted", "ambiguous", "replaced during query"} {
		t.Run(mode, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "runtime")
			request := filepath.Join(state, "instances", "11111111-1111-4111-8111-111111111111",
				"requests", "22222222-2222-4222-8222-222222222222")
			if err := os.MkdirAll(request, 0700); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(request, "package-root")
			target := app
			if mode == "substituted" {
				target += "-foreign"
			}
			if mode != "missing" && mode != "fresh" {
				if err := os.Symlink(target, root); err != nil {
					t.Fatal(err)
				}
			}
			queries, writes := 0, 0
			store := snajpagentRootStore{stateRoot: state, root: root, app: app}
			store.run = func(_ context.Context, args ...string) ([]byte, error) {
				if slices.Equal(args, []string{"--query", "--roots", app}) {
					queries++
					exact := fmt.Sprintf("%s -> %s\n", root, app)
					switch mode {
					case "fresh":
						if writes == 0 {
							return nil, nil
						}
					case "unregistered":
						return nil, nil
					case "foreign":
						return []byte(fmt.Sprintf("%s/other-root -> %s\n", request, app)), nil
					case "ambiguous":
						return []byte(exact + exact), nil
					case "replaced during query":
						if err := os.Remove(root); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(app+"-foreign", root); err != nil {
							t.Fatal(err)
						}
					}
					return []byte(exact), nil
				}
				if !slices.Equal(args, []string{"--option", "substituters", "", "--option", "builders", "", "--option", "max-jobs", "0",
					"--realise", app, "--add-root", root, "--indirect"}) {
					t.Fatalf("unexpected store call %q", args)
				}
				writes++
				return nil, os.Symlink(app, root)
			}
			err := store.verify(t.Context(), root, app, mode == "fresh" || mode == "unregistered")
			if mode == "fresh" || mode == "adopted" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("inexact root accepted")
			}
			if mode == "fresh" {
				if writes != 1 || queries != 2 {
					t.Fatalf("fresh store calls: %d writes, %d queries", writes, queries)
				}
			} else if writes != 0 {
				t.Fatalf("retained or invalid root caused %d writes", writes)
			}
			if (mode == "missing" || mode == "substituted") && queries != 0 {
				t.Fatalf("rejected local root reached store: %d queries", queries)
			}
		})
	}
}

type installedEnrollmentPeer struct {
	*snajpagentCompositionPeer
	authDirectory string
	opened        *os.File
	startError    error
	inspections   int
}

func (p *installedEnrollmentPeer) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	p.inspections++
	return p.snajpagentCompositionPeer.Inspect(ctx, ref)
}

func (p *installedEnrollmentPeer) ExchangeWorker(ctx context.Context, host hostcontroller.HostObservation, ready supervisor.Observation, uid uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef) (supervisor.WorkerWireReply, error) {
	if op == supervisor.WorkerWireStart {
		var err error
		p.opened, err = os.Open(p.authDirectory)
		if err != nil {
			return supervisor.WorkerWireReply{}, err
		}
	}
	reply, err := p.snajpagentCompositionPeer.ExchangeWorker(ctx, host, ready, uid, op, ref)
	if err == nil && op == supervisor.WorkerWireStart {
		err = p.startError
	}
	return reply, err
}

func TestInstalledSnajpagentHoldsUnissuedWorkerWithoutDirectoryProof(t *testing.T) {
	for _, mode := range []string{"replacement", "unchanged", "uncertain start", "missing binding", "cold before worker", "fresh launch", "gateway"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, prepared, receipt, _ := snajpagentTextCompositionFixture(t)
			if mode == "gateway" {
				receipt.Request.HostProvider = "fixture-gateway"
			} else {
				receipt.Request.HostProvider, receipt.Request.Profile = "openai", providerconfig.Subscription
			}
			snapshot := prepared.Preparation.Snapshot
			snapshot.Input.Provider = receipt.Request.HostProvider
			prepared.Preparation.InputDigest = versionedPreparationDigest(snapshot.Input, prepared.Preparation.InputVersion)
			prepared.Preparation.SnapshotDigest = preparationDigest(snapshot)
			receipt.Request.PreparationDigest = prepared.Preparation.SnapshotDigest
			services, provider, ini := installedWorkerFixture(t, s, receipt.Request)
			receipt.Snajpagent.ConfigDigest = planDigest(string(ini))
			s.config.SnajpagentNew = services
			probes := 0
			expired := false
			services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
				probes++
				if expired {
					return EnrollmentExpired, nil
				}
				if _, err := os.Stat(services.AuthDirectory); err != nil {
					return EnrollmentUnknown, err
				}
				return EnrollmentValid, nil
			}
			runtime := snajpagentNewRuntime{AppStorePath: s.config.PackageRoot, HostStateRoot: services.HostStateRoot, Provider: provider}
			spec := newSnajpagentLaunchSpec(receipt, runtime)
			peer := &installedEnrollmentPeer{snajpagentCompositionPeer: newSnajpagentCompositionPeer(), authDirectory: services.AuthDirectory}
			t.Cleanup(func() {
				if peer.opened != nil {
					peer.opened.Close()
				}
			})
			rootCalls, renders := 0, 0
			runtime.PackageRoot = func(_ context.Context, root, app string, register bool) error {
				rootCalls++
				if register {
					return os.Symlink(app, root)
				}
				return nil
			}
			runtime.Render = func(context.Context, snajpagentCreationReceipt) (string, error) {
				renders++
				return prepared.Wire, nil
			}
			_, grant, err := s.acceptSnajpagentCreationWithProvision(ctx, prepared, receipt)
			if err != nil || grant == nil {
				t.Fatalf("fixture acceptance: %v, %v", grant, err)
			}
			runtime.provision = grant
			work := spec.Worker.WorkingDirectory
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			dotdir := filepath.Join(spec.InstanceDirectory, "members/lead/dotdir")
			run := func(endpoint snajpagentInitialInputEndpoint) (sessionlaunch.Progress, error) {
				return s.withSnajpagentCreationControllerLocks(ctx, receipt, spec, peer, peer,
					func(ctx context.Context, controller *sessionlaunch.Controller, locks snajpagentTrackingLocks) (sessionlaunch.Progress, error) {
						return s.runSnajpagentNewLocked(ctx, controller, receipt, spec, runtime, dotdir, endpoint, endpoint, snajpagentTrackingLocks{}, locks.receiptSHA256, locks.transition)
					})
			}
			contacted := 0
			endpoint := func(context.Context, sessionlaunch.InitialInputRef, string) (*sessionview.Client, func(context.Context) error, error) {
				contacted++
				return nil, nil, errors.New("fixture endpoint must not be resolved")
			}
			path := s.snajpagentInitialInputPath(receipt)
			if mode == "gateway" {
				socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
					if err := w.hello(peer.owner.SessionID, peer.owner.InstanceID); err != nil {
						return err
					}
					if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 7}); err != nil {
						return err
					}
					if err := w.exchange(initialInputFrame{"type": "commit", "generation": 7}, initialInputFrame{"type": "bound", "generation": 7, "unrouted_drafts": true}); err != nil {
						return err
					}
					id := receipt.Request.InitialInput.OperationID
					return w.exchange(initialInputFrame{"type": "submit", "generation": 7, "id": id, "text": prepared.Wire}, initialInputFrame{"type": "result", "id": id, "status": "pending"})
				})
				_, err := run(initialInputFixtureEndpoint(t, receipt, peer.snajpagentCompositionPeer, socket))
				if !errors.Is(err, sessionlaunch.ErrHeld) || probes != 0 {
					t.Fatalf("ordinary gateway = %v, %d enrollment probes", err, probes)
				}
				awaitInitialInputPeer(t, done)
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("gateway did not issue the original input: %v", err)
				}
				return
			}
			if mode == "cold before worker" {
				config := s.config
				s.Close()
				s = reopenManagedNewServer(t, config)
				runtime.provision = nil
				expired = true
				before := probes
				progress, err := run(endpoint)
				if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != "" || probes != before+1 ||
					renders != 0 || rootCalls != 0 || contacted != 0 || peer.started != 0 {
					t.Fatalf("unproved cold pre-worker path: phase=%s err=%v probe=%d render=%d root=%d owner=%d",
						progress.Phase, err, probes-before, renders, rootCalls, contacted)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("held pre-worker path wrote issuance: %v", err)
				}
				return
			}
			if mode == "fresh launch" {
				progress, err := run(endpoint)
				if !errors.Is(err, sessionlaunch.ErrHeld) || progress.Phase != sessionlaunch.LeadProved ||
					peer.started != 1 || peer.workersStarted != 1 || renders != 1 || rootCalls != 1 || contacted != 0 {
					t.Fatalf("fresh launch crossed unproved input fence: phase=%s err=%v host=%d worker=%d render=%d root=%d owner=%d",
						progress.Phase, err, peer.started, peer.workersStarted, renders, rootCalls, contacted)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fresh worker has new issuance: %v", err)
				}
				return
			}

			if err := provisionSnajpagentNew(ctx, runtime, spec, dotdir, ini, true, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			want := sessionlaunch.LeadProved
			if mode == "uncertain start" {
				peer.startError = errors.New("lost worker reply")
				want = sessionlaunch.WorkerIssued
			}
			progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer)
			if progress.Phase != want || (err != nil) != (mode == "uncertain start") {
				t.Fatalf("fixture worker: phase=%s, %v", progress.Phase, err)
			}
			retainedDirectory, err := peer.opened.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "replacement" {
				if err := os.Rename(services.AuthDirectory, services.AuthDirectory+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(services.AuthDirectory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			canonical, err := os.Stat(services.AuthDirectory)
			if err != nil || os.SameFile(retainedDirectory, canonical) == (mode == "replacement") {
				t.Fatalf("fixture retained the wrong directory: %v", err)
			}
			stateRoot := s.config.UserStateRoot
			continuation := filepath.Join(userstate.WorkspaceDirectory(stateRoot, "snajpagent", receipt.Workspace), "creation", receipt.Request.Slug+".json")
			binding := filepath.Join(stateRoot, "session-backends", fmt.Sprintf("%x", sha256.Sum256([]byte(receipt.Workspace))), receipt.Request.Slug+".json")
			retained := []string{s.creationPath(receipt.Request.Slug), continuation, filepath.Join(filepath.Dir(dotdir), "config.ini")}
			if mode == "missing binding" {
				if err := os.Remove(binding); err != nil {
					t.Fatal(err)
				}
			} else {
				retained = append(retained, binding)
			}
			before := make(map[string][]byte, len(retained))
			for _, name := range retained {
				before[name], err = os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
			}
			config := s.config
			s.Close()
			s = reopenManagedNewServer(t, config)
			beforeReads, beforeInspect, beforeRoots := probes, peer.inspections, rootCalls
			_, err = run(endpoint)
			if !errors.Is(err, sessionlaunch.ErrHeld) || renders != 0 || rootCalls != beforeRoots ||
				contacted != 0 || peer.inspections != beforeInspect || peer.started != 1 || peer.workersStarted != 1 {
				t.Fatalf("cold worker crossed unproved input fence: err=%v render=%d root=%d host-inspects=%d owner=%d",
					err, renders, rootCalls-beforeRoots, peer.inspections-beforeInspect, contacted)
			}
			if probes != beforeReads {
				t.Fatal("retained worker or ambiguous binding reached enrollment")
			}
			if mode == "replacement" {
				if _, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); !errors.Is(err, sessionlaunch.ErrHeld) || peer.inspections != beforeInspect {
					t.Fatalf("standalone continuation reopened the retained worker: %v", err)
				}
				if err := s.dispatchSnajpagentInitialInput(ctx, receipt, spec, peer, peer, prepared.Wire, endpoint); !errors.Is(err, sessionlaunch.ErrHeld) || contacted != 0 {
					t.Fatalf("standalone dispatch reached the retained worker: %v", err)
				}
			}
			for name, raw := range before {
				assertManagedNewFile(t, name, raw)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("cold worker has new issuance: %v", err)
			}
		})
	}
}

func TestInstalledSnajpagentHoldsContradictoryHandoffBeforeRewrite(t *testing.T) {
	s, input, runtime := managedNewFixture(t)
	ctx := t.Context()
	input.Provider = "openai"
	request := snajpagentNewRequest{
		HostProvider: input.Provider, Profile: providerconfig.Subscription, Model: input.Model.Value, Effort: input.Effort.Value,
	}
	services, _, _ := installedWorkerFixture(t, s, request)
	services.HostStateRoot = runtime.HostStateRoot
	services.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) { return EnrollmentValid, nil }
	s.config.SnajpagentNew = services
	record, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime)
	if err != nil || grant == nil || record.State != "handed_off" {
		t.Fatalf("fixture handoff: %s %v", record.State, err)
	}
	receipt := record.managedReceipt()
	reserving := record
	reserving.State, reserving.Phase = "running", "reserving"
	if err := s.savePreparation(reserving); err != nil {
		t.Fatal(err)
	}
	if replay, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime); err != nil || grant != nil || replay.State != "handed_off" {
		t.Fatalf("valid exact handoff did not complete: %s %v %v", replay.State, grant, err)
	}
	spec := newSnajpagentLaunchSpec(receipt, runtime)
	peer := newSnajpagentCompositionPeer()
	if progress, err := s.continueSnajpagentCreation(ctx, receipt, spec, peer, peer); err != nil || progress.Phase != sessionlaunch.LeadProved {
		t.Fatalf("fixture worker: %s, %v", progress.Phase, err)
	}
	record.State, record.Phase = "running", "reserving"
	if err := s.savePreparation(record); err != nil {
		t.Fatal(err)
	}
	path := s.preparationPath(record.RequestID, false)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	config := s.config
	s.Close()
	s = reopenManagedNewServer(t, config)
	got, grant, err := s.handoffManagedNew(ctx, managedTestRequestID, input, runtime)
	if !errors.Is(err, sessionlaunch.ErrHeld) || grant != nil || got.State != "running" {
		t.Fatalf("contradictory worker advanced handoff: %s %v %v", got.State, grant, err)
	}
	assertManagedNewFile(t, path, before)
}

func installedWorkerFixture(t *testing.T, s *Server, request snajpagentNewRequest) (*SnajpagentNewServices, providerconfig.Config, []byte) {
	t.Helper()
	root := t.TempDir()
	auth, key := filepath.Join(root, "auth"), filepath.Join(root, "gateway-key")
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	gateway := codexproviders.Provider{ID: "fixture-gateway", Kind: "codex-lb", BaseURL: "http://127.0.0.1:41234/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{{ID: "openai", Kind: "subscription"}, gateway}}
	config, err := projectSnajpagentProvider(catalog, gateway.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	modelCmd := filepath.Join(s.config.PackageRoot, "bin", "workspace-host")
	if err := os.MkdirAll(filepath.Dir(modelCmd), 0700); err != nil {
		t.Fatal(err)
	}
	result := fmt.Sprintf(`[{"model":%q,"supportedReasoningEfforts":[{"reasoningEffort":%q}]}]`, request.Model, request.Effort)
	model := "#!/bin/sh\n[ \"$1 $2 $3 $4\" = 'provider models example " + request.HostProvider + "' ] || exit 2\nprintf '%s\n' '" + result + "'\n"
	if err := os.WriteFile(modelCmd, []byte(model), 0700); err != nil {
		t.Fatal(err)
	}
	return &SnajpagentNewServices{
		HostStateRoot: filepath.Join(root, "runtime"), AuthDirectory: auth, GatewayProvider: gateway.ID,
		CheckAuthority:      func(context.Context) error { return nil },
		readProviderCatalog: func() (codexproviders.Catalog, error) { return catalog, nil },
	}, config, prepared.INI
}

func TestInstalledSnajpagentPairedProviderProjection(t *testing.T) {
	s, _, receipt, _ := snajpagentCompositionFixture(t)
	request := receipt.Request
	request.HostProvider = "fixture-gateway"
	s.config.SnajpagentNew, _, _ = installedWorkerFixture(t, s, request)
	for _, test := range []struct {
		name      string
		mode      GatewayTurnsMode
		legacy    bool
		alternate string
		automatic bool
		wantHold  bool
	}{
		{name: "unset"},
		{name: "read", mode: GatewayTurnsRead},
		{name: "write", mode: GatewayTurnsWrite},
		{name: "mixed", mode: GatewayTurnsWrite, legacy: true, wantHold: true},
		{name: "malformed", mode: "invalid", wantHold: true},
		{name: "foreign gateway", mode: GatewayTurnsRead, alternate: "foreign", wantHold: true},
		{name: "automatic goal", mode: GatewayTurnsWrite, automatic: true, wantHold: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s.config.SnajpagentNew.GatewayTurns = test.mode
			s.config.SnajpagentNew.GatewayTextV1 = test.legacy
			selected := request
			if test.alternate != "" {
				selected.HostProvider = test.alternate
			}
			selected.AutomaticGoal = test.automatic
			config, err := s.installedSnajpagentSelection(selected)
			if test.wantHold {
				if !errors.Is(err, sessionlaunch.ErrHeld) || config != (providerconfig.Config{}) {
					t.Fatalf("invalid paired provider projection = %+v, %v", config, err)
				}
				return
			}
			ini, prepareErr := providerconfig.Prepare(config)
			if err != nil || prepareErr != nil || config.Fallback != nil ||
				strings.Contains(string(ini.INI), "\nexact_token_count = false\n") != (test.mode != "") {
				t.Fatalf("paired INI projection = %v, %v", err, prepareErr)
			}
		})
	}
}
