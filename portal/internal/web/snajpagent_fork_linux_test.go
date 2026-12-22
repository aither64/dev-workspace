//go:build linux

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

func TestSnajpagentWholeForkFullBudgetRequiresExactReadyTeam(t *testing.T) {
	team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	source := snajpagentNewFixture()
	source.Schema, source.Request.Team, source.Snajpagent.IRCControlVersion = snajpagentTeamNewReceiptSchema, team, 2
	source.Request.HostProvider = "fixture-gateway"
	source.Request.InitialInput.AttachmentIDs = []string{}
	source.Request.InitialInput.PayloadDigest = source.Request.InitialInput.digest()
	data, err := source.encode()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		config:         Config{Workspace: source.Workspace, WorkspaceName: source.WorkspaceName},
		operationStore: &lifecycleOperationStore{directory: t.TempDir()},
	}
	if err := os.Mkdir(s.creationDirectory(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.creationPath(source.Request.Slug), data, 0600); err != nil {
		t.Fatal(err)
	}
	binding := session.BackendBinding{
		Backend: snajpagentNewBackend, Slug: source.Request.Slug, State: "ready",
		CreationReceiptID: source.ReceiptID, SessionIncarnation: source.Snajpagent.SessionIncarnation,
	}
	for _, address := range team.addresses() {
		binding.Conversations = append(binding.Conversations, session.BackendConversation{Address: address, State: "ready"})
	}
	grant := &snajpagentHistoryGrant{audience: snajpagentHistoryAudience{receiptSHA256: planDigest(string(data))}}
	if got := s.snajpagentForkTimeout(binding, grant, true); got != 360*time.Second {
		t.Fatalf("exact ready Full binding gets %v", got)
	}
	if got := s.snajpagentForkTimeout(binding, grant, false); got != 90*time.Second {
		t.Fatalf("legacy Fork got Full budget %v", got)
	}
	partial := binding
	partial.Conversations = slices.Clone(binding.Conversations)
	partial.Conversations[1].State = "creating"
	if got := s.snajpagentForkTimeout(partial, grant, true); got != 90*time.Second {
		t.Fatalf("unready cohort got Full budget %v", got)
	}
	grant.audience.receiptSHA256 = strings.Repeat("0", 64)
	if got := s.snajpagentForkTimeout(binding, grant, true); got != 90*time.Second {
		t.Fatalf("crossed source receipt got Full budget %v", got)
	}
	if snajpagentReceiptProviderTimeout(wholeForkReceiptFixture(t, true)) != 60*time.Second ||
		snajpagentReceiptProviderTimeout(wholeForkReceiptFixture(t, false)) != 20*time.Second ||
		snajpagentReceiptProviderTimeout(source) != 20*time.Second {
		t.Fatal("provider budget changed outside Whole Full Fork")
	}
}

func TestSnajpagentWholeForkSoloBudgetRequiresExactReadyLead(t *testing.T) {
	source := snajpagentNewFixture()
	source.Request.Profile, source.Request.HostProvider = providerconfig.Subscription, "openai"
	source.Request.InitialInput.AttachmentIDs = []string{}
	source.Request.InitialInput.WireSHA256 = planDigest(source.Request.InitialInput.Text)
	source.Request.InitialInput.PayloadDigest = source.Request.InitialInput.digest()
	source.Snajpagent.NativeDirect, source.Snajpagent.IRCControlVersion = true, 1
	data, err := source.encode()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		config:         Config{Workspace: source.Workspace, WorkspaceName: source.WorkspaceName},
		operationStore: &lifecycleOperationStore{directory: t.TempDir()},
	}
	if err := os.Mkdir(s.creationDirectory(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.creationPath(source.Request.Slug), data, 0600); err != nil {
		t.Fatal(err)
	}
	binding := session.BackendBinding{
		Backend: snajpagentNewBackend, Slug: source.Request.Slug, State: "ready", Revision: 3,
		CreationReceiptID: source.ReceiptID, SessionIncarnation: source.Snajpagent.SessionIncarnation,
		Conversations: []session.BackendConversation{{Address: "lead", State: "ready"}},
	}
	grant := &snajpagentHistoryGrant{audience: snajpagentHistoryAudience{receiptSHA256: planDigest(string(data))}}
	if got := s.snajpagentForkTimeout(binding, grant, true); got != 180*time.Second {
		t.Errorf("exact ready Solo binding gets %v", got)
	}
	if got := s.snajpagentForkTimeout(binding, grant, false); got != 90*time.Second {
		t.Errorf("legacy Solo Fork gets %v", got)
	}
	unready := binding
	unready.Conversations = []session.BackendConversation{{Address: "lead", State: "creating"}}
	if got := s.snajpagentForkTimeout(unready, grant, true); got != 90*time.Second {
		t.Errorf("unready Solo lead gets %v", got)
	}
	grant.audience.receiptSHA256 = strings.Repeat("0", 64)
	if got := s.snajpagentForkTimeout(binding, grant, true); got != 90*time.Second {
		t.Errorf("crossed Solo receipt gets %v", got)
	}
}

func TestSnajpagentWholeForkResultAfterContinuation(t *testing.T) {
	receipt := wholeForkReceiptFixture(t, false)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/source/fork", nil)
	s := &Server{}
	expired, cancelExpired := context.WithDeadline(req.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()
	canceled, cancel := context.WithCancel(req.Context())
	cancel()
	for _, test := range []struct {
		name            string
		ctx             context.Context
		continuationErr error
		status          int
		state           string
	}{
		{name: "ready", ctx: req.Context(), status: http.StatusAccepted, state: "ready"},
		{name: "held", ctx: req.Context(), continuationErr: sessionlaunch.ErrHeld, status: http.StatusAccepted, state: "held"},
		{name: "deadline", ctx: expired, continuationErr: context.DeadlineExceeded, status: http.StatusGatewayTimeout},
		{name: "canceled", ctx: canceled, continuationErr: context.Canceled, status: http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			s.writeSnajpagentWholeForkResult(test.ctx, res, req, receipt, test.continuationErr)
			if res.Code != test.status {
				t.Fatalf("Fork status = %d, want %d", res.Code, test.status)
			}
			want := map[string]string{"error": "Session fork is unavailable."}
			if test.state != "" {
				slug := receipt.Request.Slug
				want = map[string]string{
					"slug": slug, "receiptId": receipt.ReceiptID, "state": test.state, "url": "/" + slug + "/",
				}
			}
			var body map[string]string
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || !maps.Equal(body, want) {
				t.Fatalf("Fork response = %q, want %v", res.Body.String(), want)
			}
		})
	}
}

func TestSnajpagentWholeForkHoldLogsClosedStage(t *testing.T) {
	var output bytes.Buffer
	s := &Server{config: Config{Logger: log.New(&output, "", 0)}}
	err := errors.Join(context.DeadlineExceeded, errors.New("synthetic private cause"))
	err = wholeForkHold("receipt-admission", wholeForkHold("source-member", err))
	s.reportWholeForkHold(t.Context(), "acceptance", time.Now(), err)
	if line := output.String(); !strings.HasPrefix(line, "whole_fork_hold phase=acceptance stage=source-member outcome=deadline elapsed_ms=") ||
		strings.Contains(line, "synthetic private cause") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected Fork hold diagnostic: %q", line)
	}
}

func TestSnajpagentWholeForkSeatRetainsOriginalAnchorAndIdleCut(t *testing.T) {
	anchor := sessionview.StartupAnchor{Sequence: 1, End: 64, SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	state := sessionview.State{Sequence: anchor.Sequence, End: anchor.End, SHA256: anchor.SHA256,
		Provider: "gateway", Model: "fixture", Effort: "high", Startup: anchor}
	peer := snajpagentForkSeat{startup: &anchor, state: state}
	if !peer.matchesState(state) {
		t.Fatal("an unused peer with its exact Startup anchor was denied")
	}
	for name, change := range map[string]func(*sessionview.State){
		"working":  func(s *sessionview.State) { s.Active = true },
		"advanced": func(s *sessionview.State) { s.Sequence++ },
		"settings": func(s *sessionview.State) { s.Effort = "low" },
		"startup":  func(s *sessionview.State) { s.Startup.ContextSHA256 = strings.Repeat("c", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			current := state
			change(&current)
			if peer.matchesState(current) {
				t.Fatal("changed seat matched the original cut")
			}
		})
	}
	leadState := state
	leadState.Startup = sessionview.StartupAnchor{}
	leadState.Sequence = 3
	lead := snajpagentForkSeat{state: leadState, initial: sessionview.Receipt{
		RequestID: strings.Repeat("d", 32), Status: sessionview.Committed, Event: "input_received", Sequence: 2,
	}}
	if !lead.matchesState(leadState) {
		t.Fatal("the lead's committed initial input was denied")
	}
	peer.initial = lead.initial
	if peer.matchesState(state) {
		t.Fatal("a Startup peer accepted an unrelated initial input")
	}
}

func TestSnajpagentForkMountedSourceAndPermission(t *testing.T) {
	for _, writer := range []string{"original", "paired", "selectable"} {
		t.Run(writer, func(t *testing.T) {
			peer := newSnajpagentCompositionPeer()
			if writer == "paired" {
				peer.launchAppStorePath = t.TempDir()
			}
			peer.selectable = writer == "selectable"
			f := newPrivateProtectedPagingFixtureWithPeer(t, "", peer)
			s, scope := f.server, f.audience.receipt
			runtime := s.snajpagentHistory
			services := runtime.services.protected
			app := s.config.PackageRoot
			if writer == "paired" {
				app = peer.launchAppStorePath
				s.config.SnajpagentNew = &SnajpagentNewServices{
					PairedWriter: &SnajpagentPairedWriter{PackageRoot: app, Check: func(ctx context.Context) error { return ctx.Err() }},
				}
			}
			index := "/" + scope.Slug + "/"
			f.mountedLanding(t)
			lead, err := s.openProtectedHistoryLead(t.Context(), scope)
			if err != nil {
				t.Fatal(err)
			}
			executable := lead.forkSourceExecutable()
			lead.release()
			expected := filepath.Join(app, "bin", "snajpagent")
			if peer.selectable {
				expected = ""
			}
			if executable != expected {
				t.Fatal("Fork did not select the admitted source executable")
			}

			allowed, checks := true, 0
			services.admitForkTransfer = func(ctx context.Context, got SnajpagentReceiptScope, custody sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
				checks++
				if got != scope || custody.Spec.Descriptor.AppStorePath != app || custody.Owner != peer.owner || selection != lead.selection {
					t.Fatal("Fork admission did not use the exact source")
				}
				if !allowed {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			}
			landing := f.mountedRequest(t, index, "", nil)
			body := landing.Body.String()
			if landing.Code != http.StatusOK {
				t.Fatalf("landing returned %d", landing.Code)
			}
			offered := !peer.selectable
			for _, control := range []string{`id="session-actions-toggle"`, `id="session-actions"`, `id="fork-open"`, `id="fork-dialog"`, `data-inherits-settings="true"`} {
				if count := strings.Count(body, control); offered && count != 1 || !offered && count != 0 {
					t.Errorf("rendered %d instances of %s, offered=%t", count, control, offered)
				}
			}
			if strings.Contains(body, `id="fork-disabled-reason"`) {
				t.Error("rendered a disabled Fork hint on an eligible or read-only page")
			}
			grant, _ := runtime.observedHistoryGrant(scope)
			if grant == nil || (checks == 1) != offered || f.opens.Load() != 0 {
				t.Fatal("landing ran the wrong capability checks")
			}
			allowed = false
			starts := f.host.started
			post := func(origin, token string, fields ...string) int {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, s.config.BaseURL+"/api/sessions/"+scope.Slug+"/fork",
					strings.NewReader(`{"name":"fork","creationDate":"2026-12-11"`+strings.Join(fields, "")+`}`))
				req.Header.Set("Origin", origin)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(snajpagentConversationScopeHeader, token)
				res := httptest.NewRecorder()
				s.Handler().ServeHTTP(res, req)
				return res.Code
			}
			before := checks
			if status := post("https://untrusted.invalid", grant.scope); status != http.StatusForbidden {
				t.Errorf("cross-origin Fork returned %d", status)
			}
			if status := post(s.config.BaseURL, strings.Repeat("0", 64)); status != http.StatusNotFound {
				t.Errorf("stale-scope Fork returned %d", status)
			}
			if checks != before {
				t.Fatal("unbound Fork reached transfer admission")
			}
			if got := post(s.config.BaseURL, grant.scope, `,"wholeSession":true`); got != http.StatusConflict || checks != before {
				t.Fatalf("unqualified whole-session Fork fell through to legacy transfer: status %d, checks %d -> %d", got, before, checks)
			}
			if got := post(s.config.BaseURL, grant.scope); got != http.StatusConflict || (checks == before+1) != offered {
				t.Fatalf("unavailable Fork returned %d, admission checks %d -> %d", got, before, checks)
			}
			f.mountedLanding(t)
			if f.host.started != starts || f.opens.Load() != 0 {
				t.Fatal("unavailable Fork reached history or started a host")
			}
			if _, err := os.Stat(s.creationPath("2026-12-11-fork")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unavailable Fork wrote a destination receipt: %v", err)
			}
		})
	}
}

func TestSnajpagentPairedWholeForkDispatchAndPermission(t *testing.T) {
	f := newPrivateProtectedPagingFixture(t, "")
	token := f.mountedLanding(t)
	scope := f.audience.receipt
	s := f.server
	destination := "/nix/store/fresh"
	reads := 0
	s.config.SnajpagentNew = &SnajpagentNewServices{
		PairedWriter: &SnajpagentPairedWriter{
			PackageRoot: destination,
			Fresh:       func(context.Context) (func(), error) { return func() {}, nil },
			CheckWholeFork: func(ctx context.Context) error {
				reads++
				return ctx.Err()
			},
		},
	}
	if err := s.checkSnajpagentWholeForkPermission(t.Context(), destination); err != nil {
		t.Fatal(err)
	}
	if err := s.checkSnajpagentWholeForkPermission(t.Context(), "/nix/store/retained"); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("crossed destination returned %v", err)
	}
	s.config.SnajpagentNew.CheckForkTransfer = func(context.Context) error { return sessionlaunch.ErrHeld }
	if err := s.checkSnajpagentWholeForkPermission(t.Context(), destination); !errors.Is(err, sessionlaunch.ErrHeld) || reads != 1 {
		t.Fatalf("configured global refusal fell through to the companion: %v, reads=%d", err, reads)
	}
	s.config.SnajpagentNew.CheckForkTransfer = nil
	starts, opens := f.host.started, f.opens.Load()
	for _, test := range []struct {
		form string
		want int
	}{
		{`{"name":"fork","creationDate":"2026-12-11"}`, http.StatusNotFound},
		{`{"name":"fork","creationDate":"2026-12-11","wholeSession":true}`, http.StatusConflict},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, s.config.BaseURL+"/api/sessions/"+scope.Slug+"/fork",
			strings.NewReader(test.form))
		req.Header.Set("Origin", s.config.BaseURL)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(snajpagentConversationScopeHeader, token)
		res := httptest.NewRecorder()
		s.Handler().ServeHTTP(res, req)
		if res.Code != test.want {
			t.Errorf("Fork %s returned %d, want %d", test.form, res.Code, test.want)
		}
	}
	// This fixture has no qualified writer. Whole reaches its own admission;
	// neither form may read its source or create a destination.
	if reads != 1 || f.opens.Load() != opens || f.host.started != starts {
		t.Fatalf("unqualified Fork reached a side effect: %d permission reads, history %d -> %d, starts %d -> %d",
			reads, opens, f.opens.Load(), starts, f.host.started)
	}
	if _, err := os.Stat(s.creationPath("2026-12-11-fork")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unqualified Fork wrote a destination receipt: %v", err)
	}
}

func TestSnajpagentPreviousPrimaryWholeForkPermission(t *testing.T) {
	const primary, previous, retained = "/primary", "/previous", "/retained"
	s := &Server{}
	checks := 0
	destination := &SnajpagentPairedWriter{
		PackageRoot: previous,
		Fresh:       func(context.Context) (func(), error) { return func() {}, nil },
		CheckWholeFork: func(ctx context.Context) error {
			checks++
			return ctx.Err()
		},
	}
	s.config.SnajpagentNew = &SnajpagentNewServices{
		PairedWriter:          &SnajpagentPairedWriter{PackageRoot: primary},
		PreviousPrimaryWriter: destination,
		RetainedPairedWriter:  &SnajpagentPairedWriter{PackageRoot: retained},
		CheckForkTransfer: func(context.Context) error {
			t.Fatal("previous primary Fork used the global permission")
			return nil
		},
	}
	if app := s.freshSnajpagentWholeForkApp(); app != previous {
		t.Fatalf("Fork destination = %q", app)
	}
	if err := s.checkSnajpagentWholeForkPermission(t.Context(), previous); err != nil || checks != 1 {
		t.Fatalf("previous primary Fork permission = %v, checks = %d", err, checks)
	}
	for _, app := range []string{primary, retained} {
		if err := s.checkSnajpagentWholeForkPermission(t.Context(), app); !errors.Is(err, sessionlaunch.ErrHeld) {
			t.Fatalf("crossed Fork permission for %q = %v", app, err)
		}
	}
	destination.CheckWholeFork = nil
	if err := s.checkSnajpagentWholeForkPermission(t.Context(), previous); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("missing previous primary companion = %v", err)
	}
	destination.Fresh = nil
	if app := s.freshSnajpagentWholeForkApp(); app != "" {
		t.Fatalf("missing D intake selected %q", app)
	}
}

// The protected fixture models host inspection. The installed check proves
// the complete child launch and its inherited seed against the native owner.
func TestSnajpagentForkContinuationKeepsRequestBudget(t *testing.T) {
	f := newPrivateProtectedPagingFixture(t, "")
	f.mountedLanding(t)
	s := f.server
	source := f.audience.receipt
	lead, err := s.openProtectedHistoryLead(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	frozen := snajpagentForkSource{scope: source, audience: lead.audience, custody: lead.custody, selection: lead.selection, receipt: lead.receipt}
	lead.release()
	authority := true
	s.snajpagentHistory.services.protected.admitForkTransfer = func(ctx context.Context, scope SnajpagentReceiptScope, custody sessionlaunch.LeadCustody, selection snajpagentFrontierSelection) error {
		if !authority || scope != frozen.scope || custody.Owner != frozen.custody.Owner || selection != frozen.selection {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	receipt := snajpagentForkFixture()
	receipt.WorkspaceName, receipt.Workspace = source.WorkspaceName, source.Workspace
	receipt.Request.Sensitive = false
	fork := receipt.Request.Fork
	fork.SourceSlug, fork.SourceReceiptID = source.Slug, frozen.receipt.ReceiptID
	fork.SourceDeletionHistorySHA256 = frozen.receipt.DeletionHistorySHA256
	fork.SourceSessionIncarnation = frozen.receipt.Snajpagent.SessionIncarnation
	fork.SourceLeadIncarnation = frozen.receipt.Snajpagent.LeadIncarnation
	fork.SourceConfigDigest = frozen.custody.Spec.Worker.ConfigDigest
	fork.SourceOwner, fork.Seed.Source = frozen.custody.Owner, frozen.custody.Owner.SessionID
	slug := receipt.Request.Slug
	receipt.DeletionHistorySHA256, err = session.CompletedRemovalHistory(source.Workspace, slug, source.UserStateRoot)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), snajpagentForkRequestTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	tr, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		t.Fatal(err)
	}
	accepted, provision, err := func() (accepted snajpagentCreationReceipt, provision *snajpagentProvisionGrant, err error) {
		defer unlock()
		if err = s.uploadCreationMu.Lock(ctx); err != nil {
			return
		}
		defer s.uploadCreationMu.Unlock()
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		err = s.withSnajpagentDestinationLocks(ctx, tr, receipt, func(_, _ *session.RuntimeLock) error {
			accepted, provision, err = s.acceptSnajpagentReceiptLockedPolicy(ctx, tr, receipt, nil, func(ctx context.Context, _ snajpagentCreationReceipt) error {
				return s.checkSnajpagentForkGrant(ctx, f.grant, frozen)
			})
			return err
		})
		return
	}()
	if err != nil || provision == nil || !accepted.sameRequest(receipt) {
		t.Fatalf("fixture receipt acceptance = %v, grant=%t", err, provision != nil)
	}
	_, original, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.checkSnajpagentForkGrant(ctx, f.grant, frozen); err != nil {
		t.Fatalf("healthy final grant on accepted receipt: %v", err)
	}

	// Enter the last source inspection with enough time under the request
	// budget, but too late to complete it under the old 15-second cap.
	wait := time.NewTimer(snajpagentForkAcceptanceTimeout - time.Second)
	defer wait.Stop()
	select {
	case <-wait.C:
	case <-ctx.Done():
		t.Fatal("request expired before the delayed continuation")
	}
	hostReached := false
	var hostErr error
	f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
		if fresh.RequestRef != frozen.custody.Host {
			t.Fatal("delay reached a different host")
		}
		hostReached = true
		hostErr = delayProtectedHostInspect(ctx)
		return fresh, hostErr
	}
	starts := f.host.started
	runtime := snajpagentNewRuntime{
		AppStorePath: s.config.PackageRoot, HostStateRoot: s.snajpagentHistory.services.HostStateRoot,
		host: f.host, provision: provision,
		withDestinationLocks: func(ctx context.Context, tr *os.File, got snajpagentCreationReceipt, run func(*session.RuntimeLock, *session.RuntimeLock) error) error {
			return s.withSnajpagentForkDestinationLocks(ctx, tr, f.grant, frozen, got, run)
		},
	}
	progress, runErr := s.runTrackedSnajpagentNew(ctx, accepted, runtime)
	if !hostReached || hostErr != nil || ctx.Err() != nil ||
		time.Until(deadline) >= snajpagentForkRequestTimeout-snajpagentForkAcceptanceTimeout ||
		!errors.Is(runErr, sessionlaunch.ErrHeld) || progress.Phase != "" ||
		provision.used.Load() || f.host.started != starts || f.grant.ctx.Err() != nil {
		t.Fatalf("delayed source inspect: host reached %t, host error %v, request error %v, continuation error %v, phase %s",
			hostReached, hostErr, ctx.Err(), runErr, progress.Phase)
	}
	if err := s.checkSnajpagentForkGrant(ctx, f.grant, frozen); err != nil {
		t.Fatalf("live authority did not survive the delayed Inspect: %v", err)
	}
	authority = false
	if err := s.checkSnajpagentForkGrant(ctx, f.grant, frozen); !errors.Is(err, sessionlaunch.ErrHeld) {
		t.Fatalf("lost authority after receipt was not held: %v", err)
	}
	_, after, err := s.readSnajpagentCreationReceipt(slug)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("post-link hold did not retain the exact receipt")
	}
	store := session.BackendBindingStore{Root: source.UserStateRoot, Workspace: source.Workspace}
	if _, err := store.LoadRetained(slug); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected destination binding: %v", err)
	}
	path := filepath.Join(userstate.WorkspaceDirectory(source.UserStateRoot, "snajpagent", source.Workspace), "creation", slug+".json")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected destination continuation: %v", err)
	}
}

func TestSnajpagentForkRequestCancellation(t *testing.T) {
	for _, owner := range []string{"caller", "caller-deadline", "shutdown", "grant", "accept-deadline"} {
		t.Run(owner, func(t *testing.T) {
			f := newPrivateProtectedPagingFixture(t, "")
			scope := f.mountedLanding(t)
			s := f.server
			s.snajpagentHistory.services.protected.admitForkTransfer = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
				return ctx.Err()
			}
			starts := f.host.started
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if owner == "caller-deadline" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 600*time.Millisecond)
				defer stop()
			}
			reached := false
			f.host.inspect = func(inspectCtx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
				reached = true
				deadline, ok := inspectCtx.Deadline()
				left := time.Until(deadline)
				switch owner {
				case "caller":
					if !ok || left <= snajpagentForkAcceptanceTimeout || left > snajpagentForkRequestTimeout {
						t.Fatalf("unexpected request budget %s", left)
					}
					cancel()
				case "caller-deadline":
					parent, _ := ctx.Deadline()
					if !ok || !deadline.Equal(parent) {
						t.Fatal("Fork extended the caller deadline")
					}
				case "shutdown":
					s.cancelOperations()
				case "grant":
					f.grant.cancel()
				case "accept-deadline":
					if !ok || left <= 0 || left > snajpagentForkAcceptanceTimeout {
						t.Fatalf("unexpected acceptance budget %s", left)
					}
					cancel()
				}
				return fresh, delayProtectedHostInspect(inspectCtx)
			}
			slug := "2026-12-11-fork"
			if owner == "accept-deadline" {
				lead, err := s.openProtectedHistoryLead(ctx, f.audience.receipt)
				if err != nil {
					t.Fatal(err)
				}
				frozen := snajpagentForkSource{scope: f.audience.receipt, audience: lead.audience, custody: lead.custody, selection: lead.selection}
				lead.release()
				receipt := snajpagentForkFixture()
				receipt.WorkspaceName, receipt.Workspace = s.config.WorkspaceName, s.config.Workspace
				_, provision, err := s.acceptSnajpagentFork(ctx, f.grant, frozen, receipt)
				if !errors.Is(err, sessionlaunch.ErrHeld) || provision != nil {
					t.Fatalf("canceled acceptance returned %v, provision %t", err, provision != nil)
				}
			} else {
				path := "/api/sessions/" + f.audience.receipt.Slug + "/fork"
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, s.config.BaseURL+path,
					strings.NewReader(`{"name":"fork","creationDate":"2026-12-11"}`))
				req.Header.Set("Origin", s.config.BaseURL)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(snajpagentConversationScopeHeader, scope)
				res := httptest.NewRecorder()
				s.Handler().ServeHTTP(res, req)
				if res.Code != http.StatusConflict || strings.TrimSpace(res.Body.String()) != `{"error":"Conversation backend is unavailable."}` {
					t.Fatalf("canceled Fork = %d %q", res.Code, res.Body.String())
				}
			}
			if !reached || s.snajpagentHistory == nil || f.host.started != starts {
				t.Fatalf("unexpected Fork effects: inspect %t, starts %d -> %d", reached, starts, f.host.started)
			}
			if _, err := os.Stat(s.creationPath(slug)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("canceled Fork published a receipt: %v", err)
			}
		})
	}
}
