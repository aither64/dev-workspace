package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestProtectedComposerEnrollmentFencesDependentEffects(t *testing.T) {
	dir := t.TempDir()
	var info unix.Stat_t
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lstat(dir, &info); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	state := sessionview.State{AuthDirectory: sessionview.ManagedAuthDirectory{Device: uint64(info.Dev), Inode: info.Ino}}
	installed := &SnajpagentNewServices{AuthDirectory: dir}
	selection := snajpagentFrontierSelection{Provider: string(providerconfig.Gateway)}
	check := func(ctx context.Context) error { return ctx.Err() }
	samples := 0
	value := EnrollmentValid
	installed.CheckSubscriptionEnrollment = func(context.Context) (EnrollmentState, error) {
		samples++
		return value, nil
	}
	for _, action := range []inputdelivery.ComposerAction{inputdelivery.ComposerEnqueue, inputdelivery.ComposerSteer, inputdelivery.ComposerEdit} {
		if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, action, check, supervisor.WorkerRequest{}, snajpagentCreationReceipt{}); err != nil {
			t.Fatalf("gateway %s required enrollment: %v", action, err)
		}
	}
	if samples != 0 {
		t.Fatalf("gateway sampled enrollment %d times", samples)
	}
	installed.SelectionMenu = &providerconfig.LaunchMenu{Fallback: &providerconfig.SubscriptionFallback{}}
	for _, action := range []inputdelivery.ComposerAction{inputdelivery.ComposerEnqueue, inputdelivery.ComposerSteer, inputdelivery.ComposerEdit} {
		if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, action, check, supervisor.WorkerRequest{}, snajpagentCreationReceipt{}); err != nil {
			t.Fatalf("enrolled fallback %s held: %v", action, err)
		}
	}
	if samples != 3 {
		t.Fatalf("fallback actions sampled enrollment %d times", samples)
	}
	value = EnrollmentExpired
	if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, inputdelivery.ComposerEdit, check, supervisor.WorkerRequest{}, snajpagentCreationReceipt{}); err == nil || samples != 4 {
		t.Fatalf("expired enrollment qualified edit: %v, samples %d", err, samples)
	}
	state.AuthDirectory.Inode++
	if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, inputdelivery.ComposerSteer, check, supervisor.WorkerRequest{}, snajpagentCreationReceipt{}); err == nil || samples != 4 {
		t.Fatalf("changed live enrollment directory was sampled: %v, samples %d", err, samples)
	}
	if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, inputdelivery.ComposerWithdraw, check, supervisor.WorkerRequest{}, snajpagentCreationReceipt{}); err != nil || samples != 4 {
		t.Fatalf("withdrawal sampled or required provider enrollment: %v, samples %d", err, samples)
	}
	full := supervisor.WorkerRequest{HostContextSHA256: strings.Repeat("a", 64)}
	if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, inputdelivery.ComposerEdit, check, full, snajpagentCreationReceipt{}); err != nil || samples != 4 {
		t.Fatalf("installed mixed menu reinterpreted the old fixed Full worker: %v, samples %d", err, samples)
	}
	full.NativeTeamFallback = true
	if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, inputdelivery.ComposerEdit, check, full, snajpagentCreationReceipt{}); err == nil || samples != 4 {
		t.Fatalf("mixed Full action accepted the wrong live auth directory: %v, samples %d", err, samples)
	}
	value = EnrollmentValid
	state.AuthDirectory.Inode--
	if err := recheckSnajpagentComposerEnrollment(ctx, installed, state, selection, inputdelivery.ComposerEdit, check, full, snajpagentCreationReceipt{}); err != nil || samples != 5 {
		t.Fatalf("mixed Full action did not check its exact enrollment: %v, samples %d", err, samples)
	}
}

func TestProtectedComposerFixedGatewayAllowsOnlyTimeExpiry(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	var info unix.Stat_t
	if err := unix.Lstat(directory, &info); err != nil {
		t.Fatal(err)
	}
	state := sessionview.State{AuthDirectory: sessionview.ManagedAuthDirectory{Device: uint64(info.Dev), Inode: info.Ino}}
	digest := strings.Repeat("a", 64)
	worker := supervisor.WorkerRequest{Member: "lead", HostContextSHA256: digest, ConfigDigest: digest,
		FixedPrimarySelection: true, NativeTeamFallback: true}
	receipt := snajpagentCreationReceipt{
		Request:    snajpagentNewRequest{Team: &snajpagentNewTeam{}, HostProvider: "fixture-gateway", Profile: providerconfig.Gateway},
		Snajpagent: snajpagentCreationIdentity{ConfigDigest: digest, FixedPrimarySelection: true, NativeTeamFallback: true},
	}
	selection := snajpagentFrontierSelection{HostProvider: receipt.Request.HostProvider, Provider: string(providerconfig.Gateway), ConfigDigest: digest}
	check := func(ctx context.Context) error { return ctx.Err() }
	for _, tc := range []struct {
		name    string
		state   EnrollmentState
		mutate  func(*supervisor.WorkerRequest, *snajpagentCreationReceipt, *snajpagentFrontierSelection, *sessionview.State)
		allowed bool
	}{
		{name: "expired", state: EnrollmentExpired, allowed: true},
		{name: "refresh due", state: EnrollmentRefreshDue, allowed: true},
		{name: "absent", state: EnrollmentAbsent},
		{name: "unknown", state: EnrollmentUnknown},
		{name: "foreign host", state: EnrollmentExpired, mutate: func(_ *supervisor.WorkerRequest, _ *snajpagentCreationReceipt, selection *snajpagentFrontierSelection, _ *sessionview.State) {
			selection.HostProvider = "other-gateway"
		}},
		{name: "selectable primary", state: EnrollmentExpired, mutate: func(worker *supervisor.WorkerRequest, _ *snajpagentCreationReceipt, _ *snajpagentFrontierSelection, _ *sessionview.State) {
			worker.AllowPrimarySelection = true
		}},
		{name: "subscription primary", state: EnrollmentExpired, mutate: func(worker *supervisor.WorkerRequest, receipt *snajpagentCreationReceipt, selection *snajpagentFrontierSelection, _ *sessionview.State) {
			worker.NativeDirect, receipt.Snajpagent.NativeDirect = true, true
			selection.Provider = string(providerconfig.Subscription)
		}},
		{name: "Solo", state: EnrollmentExpired, mutate: func(_ *supervisor.WorkerRequest, receipt *snajpagentCreationReceipt, _ *snajpagentFrontierSelection, _ *sessionview.State) {
			receipt.Request.Team = nil
		}},
		{name: "changed auth directory", state: EnrollmentExpired, mutate: func(_ *supervisor.WorkerRequest, _ *snajpagentCreationReceipt, _ *snajpagentFrontierSelection, state *sessionview.State) {
			state.AuthDirectory.Inode++
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker, receipt, selection, state := worker, receipt, selection, state
			if tc.mutate != nil {
				tc.mutate(&worker, &receipt, &selection, &state)
			}
			installed := &SnajpagentNewServices{AuthDirectory: directory, CheckSubscriptionEnrollment: func(ctx context.Context) (EnrollmentState, error) {
				return tc.state, ctx.Err()
			}}
			err := recheckSnajpagentComposerEnrollment(t.Context(), installed, state, selection, inputdelivery.ComposerSteer, check, worker, receipt)
			if (err == nil) != tc.allowed {
				t.Fatalf("Steer enrollment = %v", err)
			}
		})
	}
}

func TestProtectedComposerHTTPKeepsOriginalAdmission(t *testing.T) {
	for _, test := range []struct {
		action string
		event  string
		text   string
	}{
		{"followUp", "future_turn_queued", "queue work"},
		{"steer", "steering_added", "steer current work"},
		{"edit", "future_turn_edited", "replacement"},
		{"withdraw", "future_turn_cancelled", ""},
	} {
		t.Run(test.action, func(t *testing.T) {
			testProtectedComposerHTTP(t, test.action, test.event, test.text, "", "")
		})
	}
}

func TestProtectedSteerRecoversOriginalSend(t *testing.T) {
	for _, mode := range []string{"lost-dispatch", "lost-pending", "canceled-http", "disconnected-reply", "wrong-turn", "still-pending"} {
		t.Run(mode, func(t *testing.T) {
			testProtectedComposerHTTP(t, "steer", "steering_added", "steer current work", "", mode)
		})
	}
}

func TestProtectedFollowUpDisconnectStopsBeforeIssue(t *testing.T) {
	testProtectedComposerHTTP(t, "followUp", "future_turn_queued", "queue work", "", "disconnected-probe")
}

func TestProtectedSteerHTTPSharedLockWait(t *testing.T) {
	for _, lock := range []string{"transition-lock", "runtime-lock"} {
		t.Run(lock, func(t *testing.T) {
			testProtectedComposerHTTP(t, "steer", "steering_added", "steer current work", "", lock)
		})
	}
}

func postProtectedSteerWithHeldLock(t *testing.T, f *protectedDirectHTTPFixture, lock string, post func() *protectedHistoryResponse) *protectedHistoryResponse {
	t.Helper()
	var release func()
	if lock == "transition-lock" {
		_, unlock, err := f.server.acquireTransitionContext(t.Context(), unix.LOCK_EX)
		if err != nil {
			t.Fatal(err)
		}
		release = unlock
	} else {
		file, err := session.LockRuntimeExclusive(f.config.AuthorityDir, f.audience.receipt.Slug)
		if err != nil {
			t.Fatal(err)
		}
		release = func() { _ = file.Close() }
	}
	unlock := sync.OnceFunc(release)
	defer unlock()
	// Release after the old shared-lock window but within the plain Send window.
	timer := time.AfterFunc(350*time.Millisecond, unlock)
	defer timer.Stop()
	return post()
}

func TestProtectedSteerHTTPFinishedTurn(t *testing.T) {
	for _, writer := range []string{"original", "previous-primary"} {
		t.Run(writer, func(t *testing.T) {
			testProtectedComposerHTTP(t, "steer", "steering_added", "steer current work", writer, "finished-turn")
		})
	}
	t.Run("malformed-idle", func(t *testing.T) {
		testProtectedComposerHTTP(t, "steer", "steering_added", "steer current work", "", "malformed-idle")
	})
}

func TestProtectedDirectHTTPBecomesSteer(t *testing.T) {
	testProtectedComposerHTTP(t, "steer", "steering_added", "steer current work", "original", "direct-active")
}

func TestProtectedComposerHTTPDuringActivity(t *testing.T) {
	for _, writer := range []string{"original", "paired"} {
		t.Run(writer, func(t *testing.T) {
			t.Run("queue next", func(t *testing.T) {
				testProtectedComposerHTTP(t, "followUp", "future_turn_queued", "queue work", writer, "")
			})
			t.Run("edit", func(t *testing.T) {
				testProtectedComposerHTTP(t, "edit", "future_turn_edited", "replacement", writer, "")
			})
			t.Run("list and remove", func(t *testing.T) {
				testProtectedComposerHTTP(t, "withdraw", "future_turn_cancelled", "", writer, "")
			})
		})
	}
}

func TestProtectedComposerBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run mounted protected composer")
	}
	for _, scenario := range []string{
		"normal-return-link", "normal-return-back", "normal-return-copy",
		"composer", "selected-stop", "durable-composer", "durable-composer-foreground", "durable-composer-owner-order",
		"durable-composer-active", "durable-composer-discovery-order", "durable-composer-discovery-reload",
		"durable-composer-discovery-ended", "durable-composer-discovery-deferred-ended",
		"durable-composer-discovery-deferred-idle", "durable-composer-discovery-posted-ended",
		"durable-composer-earlier-history", "durable-composer-recovered-send",
		"durable-composer-passive-activity", "durable-composer-passive-retry", "durable-composer-history-denial",
		"public-v1", "tool-details", "ordinary-recovery", "renewable-fifo", "automatic-send", "member",
		"member-irc", "irc-lookup", "member-direct", "member-caption", "tabs", "tabs-history-hold", "tabs-member-return-hold", "tabs-seat-return", "tabs-earlier-history-hold", "tabs-room-clock", "tabs-room-reconnect", "read-steps", "whole-fork", "peer-status",
		"automatic-send-manual-first", "automatic-send-retained-steer",
		"automatic-send-denied-401", "automatic-send-denied-403", "automatic-send-denied-404", "automatic-send-denied-owner",
		"automatic-send-member-lead", "automatic-send-member-lead-retained", "automatic-send-denied-capability",
		"automatic-send-receipt-fairness", "automatic-send-receipt-drop",
		"automatic-send-reservation", "automatic-send-reservation-drop", "automatic-send-reservation-race",
		"timer-wake-send", "timer-wake-send-drop", "timer-wake-pinned",
		"layout-loading", "layout-queue-wait", "layout-queue-receipt-first", "layout-queue-history-first", "layout-composer-offer-order",
		"layout-browser-return", "layout-queue-return",
		"layout-browser-return-working-narrow", "layout-browser-return-working-wide",
		"steady-transcript-short", "steady-transcript-long",
		"send-departure-hidden", "send-departure-section", "send-departure-navigate",
		"send-departure-pinned", "send-departure-pinned-hidden",
	} {
		t.Run(scenario, func(t *testing.T) {
			if strings.HasPrefix(scenario, "layout-browser-return") && os.Getenv("FIREFOX_BINARY") == "" {
				t.Skip("set FIREFOX_BINARY to check an actual Firefox tab return")
			}
			testProtectedComposerBrowser(t, scenario)
		})
	}
}

func testProtectedComposerBrowser(t *testing.T, scenario string) {
	t.Helper()
	web := httptest.NewUnstartedServer(nil)
	f := newProtectedDirectHTTPFixture(t, true)
	f.config.BaseURL = "https://" + web.Listener.Addr().String()
	f.reopenPaired(t, GatewayTurnsWrite)
	if strings.HasPrefix(scenario, "send-departure-") {
		enableSnajpagentSendLookupRenewal(f, true)
	}
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	services.admitStop = func(context.Context, SnajpagentReceiptScope, sessionlaunch.LeadCustody, snajpagentFrontierSelection) error {
		// The browser controls supply Activity and Stop responses. Refuse any
		// attempts to reach the native Stop path through this fixture.
		return context.Canceled
	}
	installed := f.server.config.SnajpagentNew
	installed.ManagedSessionV1 = true
	installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	switch scenario {
	case "renewable-fifo", "composer", "selected-stop", "layout-queue-receipt-first", "layout-queue-history-first",
		"timer-wake-send", "timer-wake-send-drop", "timer-wake-pinned",
		"automatic-send-reservation", "automatic-send-reservation-drop", "automatic-send-reservation-race":
		enableSnajpagentSendLookupRenewal(f, true)
	}
	portal := f.server.Handler()
	durableComposer := strings.HasPrefix(scenario, "durable-composer")
	if durableComposer {
		sdk := httptest.NewRecorder()
		portal.ServeHTTP(sdk, httptest.NewRequest(http.MethodGet, "/codex/assets/conversation.js", nil))
		if sdk.Code != http.StatusOK {
			t.Fatalf("read embedded conversation SDK: HTTP %d", sdk.Code)
		}
		if !strings.Contains(sdk.Body.String(), "admitDeliveryV2:") {
			t.Skip("mounted durable composer requires the v2 conversation SDK")
		}
	}
	memberLead := strings.HasPrefix(scenario, "automatic-send-member-lead")
	queueReturn := scenario == "layout-queue-return"
	offerOrder := scenario == "layout-composer-offer-order"
	roomTabs := strings.HasPrefix(scenario, "tabs") || scenario == "read-steps"
	foregroundLayout := strings.HasPrefix(scenario, "layout-browser-return")
	steadyTranscript := strings.HasPrefix(scenario, "steady-transcript-")
	recoveryNavigation := scenario == "durable-composer-earlier-history" || scenario == "tabs-earlier-history-hold"
	web.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if recoveryNavigation {
			// These fixtures supply a synthetic scope. The unrelated installed-owner
			// handlers would retire it before the mocked History reply could paint.
			switch r.URL.Path {
			case "/api/sessions/" + f.audience.receipt.Slug + "/provider-limits":
				http.NotFound(w, r)
				return
			case "/api/sessions/" + f.audience.receipt.Slug + "/details":
				if r.URL.Query().Get("section") == "repository-count" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"conversationScope":%q,"repositoryCountSnapshot":{"known":true,"value":0}}`, strings.Repeat("e", 64))
					return
				}
			}
		}
		if scenario == "tabs-seat-return" && r.URL.Path == "/fixture/seat-reading" {
			serveSeatReadingPage(t, f.server, w, r.URL.Query().Get("cursor"))
			return
		}
		if scenario == "composer" && r.URL.Path == "/fixture/ordinary-composer" {
			f.server.render(w, "session", pageData{
				Session:        &session.Summary{Manifest: session.Manifest{Slug: "ordinary-fixture"}},
				SessionBackend: "codex", HasConversation: true, ConversationReady: true,
				ConversationInteractive: true, MaxMessageBytes: session.MaxMessageBytes,
			})
			return
		}
		if (scenario == "member" || scenario == "member-irc" || scenario == "member-direct" || scenario == "member-caption" || roomTabs ||
			scenario == "whole-fork" || scenario == "peer-status" || scenario == "tool-details" || scenario == "irc-lookup" ||
			scenario == "layout-loading" || foregroundLayout || steadyTranscript || memberLead || queueReturn || offerOrder || durableComposer) && r.URL.Path == "/"+f.audience.receipt.Slug+"/" {
			team := &teamManagementView{Rows: []teamMemberView{
				{Address: "lead", State: "ready", StateLabel: "ready"},
				{Address: "implementer0", State: "ready", StateLabel: "ready", ProtectedHistory: true, Scope: strings.Repeat("a", 64)},
				{Address: "implementer1", State: "ready", StateLabel: "ready", ProtectedHistory: true, Scope: strings.Repeat("b", 64)},
				{Address: "reviewer0", State: "creating", StateLabel: "Awaiting first assignment"},
			}}
			if scenario == "member-direct" {
				team.Rows[1].DirectKey, team.Rows[2].DirectKey = strings.Repeat("1", 64), strings.Repeat("2", 64)
			}
			if scenario == "peer-status" {
				team.RosterRevision = 6
				team.Rows[1].Stats, team.Rows[1].CanSettings = true, true
				team.WorkerModels = []teamWorkerModel{{"gpt-6.2-sol", []string{"high", "xhigh"}}, {"gpt-6.1-sol", []string{"low", "xhigh"}}}
			}
			wholeFork := scenario == "whole-fork"
			data := pageData{
				Session:        &session.Summary{Manifest: session.Manifest{Slug: f.audience.receipt.Slug, Sensitive: wholeFork}},
				SessionBackend: "snajpagent", ProtectedLead: true, ProtectedPaging: true, ProtectedTurns: true,
				ProtectedActivity: true, ProtectedStop: true, ProtectedSend: r.URL.Query().Get("member-send-only") == "", ProtectedComposer: true,
				ProtectedMemberSend: scenario == "member-direct",
				ProtectedTeam:       true, ProtectedDirectKey: strings.Repeat("d", 64), ConversationScope: strings.Repeat("e", 64),
				ProtectedSettingsModel: "fixture-model", ProtectedSettingsEffort: "high", MaxMessageBytes: session.MaxMessageBytes,
				GoalPolicySupported: true,
				TeamOperatorScope:   strings.Repeat("b", 64), CommunicationScope: "fixture-contact-scope",
				TeamIRCAutomatic: true, TeamIRCGeneration: strings.Repeat("c", 32),
				TeamView: team, ForkAvailable: wholeFork, ForkInheritsSettings: wholeFork, ForkWholeSession: wholeFork,
				CreationDate: "2026-12-18",
			}
			if scenario == "member" {
				team.CanAdd = true
				team.WorkerModels = []teamWorkerModel{{"gpt-6.2-sol", []string{"high", "xhigh"}}, {"gpt-6.1-sol", []string{"low", "xhigh"}}}
				data.TeamRoles = []teamRoleOption{{"implementer", "Implementer"}, {"reviewer", "Reviewer"}}
				data.TeamRoleDefaults = []teamRoleDefault{{Role: "implementer", Model: "gpt-6.2-sol", Effort: "xhigh"}, {Role: "reviewer", Model: "gpt-6.1-sol", Effort: "low"}}
			}
			if scenario == "irc-lookup" {
				data.TeamIRCLookupGeneration = data.TeamIRCGeneration
				if r.URL.Query().Get("legacy") == "1" {
					// Revoked legacy grant still permits the original lookup.
					data.TeamIRCGeneration, data.TeamIRCAutomatic = "", false
					data.TeamIRCLookupGeneration = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
					data.TeamIRCLookupMember = "implementer0"
				}
			}
			if memberLead {
				data.SelectedMember = r.URL.Query().Get("member")
				data.ProtectedContinuity = strings.Repeat("b", 64)
				data.ProtectedSendLookupRenewal = data.SelectedMember == "" && scenario == "automatic-send-member-lead"
			}
			if scenario == "member-direct" || scenario == "tabs-member-return-hold" ||
				scenario == "tabs-seat-return" || scenario == "tabs-earlier-history-hold" || scenario == "tabs-room-clock" ||
				scenario == "tabs-room-reconnect" || scenario == "read-steps" {
				data.ProtectedContinuity = strings.Repeat("b", 64)
			}
			if scenario == "tabs-room-reconnect" {
				team.RosterRevision = 6
				data.ProtectedAttachments = true
			}
			if queueReturn {
				data.SelectedMember = r.URL.Query().Get("member")
				data.ProtectedContinuity = strings.Repeat("b", 64)
				if r.URL.Query().Has("changed") {
					data.ProtectedContinuity = strings.Repeat("f", 64)
				}
				data.TeamIRCAutomatic, data.TeamIRCGeneration, data.CommunicationScope = false, "", ""
			}
			if foregroundLayout || steadyTranscript || offerOrder {
				// Use the nondefault All filter without mounting the separate Room
				// and session-message readers. Their read-only POSTs have their own fixture.
				data.TeamIRCAutomatic, data.TeamIRCGeneration, data.CommunicationScope = false, "", ""
			}
			if durableComposer {
				data.ProtectedContinuity = strings.Repeat("b", 64)
				data.TeamIRCAutomatic, data.TeamIRCGeneration, data.CommunicationScope = false, "", ""
			}
			if recoveryNavigation {
				data.ProtectedNavigation = true
				if !r.URL.Query().Has("no-attach") {
					data.ProtectedAttachCLI, data.ProtectedAttachWorkspace = "/fixture/dev-session", "fixture-workspace"
				}
			}
			if scenario == "tabs-earlier-history-hold" {
				data.TeamIRCClosing = r.URL.Query().Get("room") == "closing"
				if data.TeamIRCClosing {
					data.TeamIRCGeneration = ""
				}
			}
			if scenario == "durable-composer-recovered-send" {
				data.ProtectedDirectKey = ""
				data.ProtectedComposer, data.ProtectedSend = false, false
				data.ProtectedRecoveryInterval = true
				data.ProtectedRecoveredDeliveryKey = strings.Repeat("9", 64)
				data.ProtectedReadSteps = true
				data.GoalReadSupported, data.ProtectedGoalField, data.ProtectedGoalObjectiveAuto = true, true, true
				data.TeamIRCAutomatic, data.TeamIRCGeneration = true, strings.Repeat("c", 32)
			}
			if scenario == "durable-composer-earlier-history" {
				data.GoalReadSupported, data.GoalWriteSupported = true, true
				data.ProtectedGoalField, data.ProtectedGoalAccounting = true, true
			}
			if scenario == "layout-loading" {
				team.RosterRevision = 6
				data.ProtectedContinuity = strings.Repeat("1", 64)
				data.TeamCount = countSnapshot{Known: true, Value: len(team.Rows), ObservedAt: time.Now().UTC().Format(time.RFC3339)}
			}
			f.server.render(w, "session", data)
			return
		}
		if (roomTabs || scenario == "member-irc" || scenario == "durable-composer-recovered-send") &&
			r.URL.Path == "/api/sessions/"+f.audience.receipt.Slug+"/team" {
			serveTeamRoomBrowserPage(f, w, r, scenario == "tabs-room-reconnect")
			return
		}
		if scenario == "public-v1" && r.URL.Path == "/codex/conversations/"+f.audience.receipt.Slug+"/thread/page" {
			servePublicHistoryBrowserPage(t, f, w, r)
			return
		}
		delay := r.Header.Get("X-Fixture-Activity-Delay")
		if r.URL.Path != "/codex/conversations/"+f.audience.receipt.Slug+"/activity" || delay == "" {
			portal.ServeHTTP(w, r)
			return
		}
		// Split the real HTTP response to put the delay before headers or
		// during JSON consumption. The browser owns the actual timeout.
		wait := func(duration time.Duration) bool {
			timer := time.NewTimer(duration)
			defer timer.Stop()
			select {
			case <-timer.C:
				return true
			case <-r.Context().Done():
				return false
			}
		}
		if delay == "delayed-headers" && !wait(5250*time.Millisecond) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Workspace-Stop-Frontier", strings.Repeat("c", 32))
		_, _ = io.WriteString(w, "{")
		w.(http.Flusher).Flush()
		if delay == "delayed-body" && !wait(5250*time.Millisecond) ||
			delay == "expired" && !wait(6250*time.Millisecond) {
			return
		}
		_, _ = fmt.Fprintf(w, `"currentState":"working","currentTurnId":%q}`, strings.Repeat("a", 32))
	})
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug, scenario)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mounted protected composer: %v\n%s", err, output)
	}
	t.Log(strings.TrimSpace(string(output)))
}

// Sign the route and watermark separately as in the live IRC reader. The
// browser test advances the fixture journal through unrelated and room events.
func serveTeamRoomBrowserPage(f *protectedDirectHTTPFixture, w http.ResponseWriter, r *http.Request, reconnect bool) {
	var input teamRequestBody
	generation := strings.Repeat("c", 32)
	stream := strings.Repeat("1", 32)
	if reconnect {
		switch r.Header.Get("X-Fixture-IRC-Epoch") {
		case "1":
		case "2":
			generation, stream = strings.Repeat("d", 32), strings.Repeat("2", 32)
		case "3":
			generation, stream = strings.Repeat("e", 32), strings.Repeat("3", 32)
		default:
			http.NotFound(w, r)
			return
		}
	}
	maxSequence := uint64(70)
	if reconnect {
		maxSequence = 160
	}
	sequence, err := strconv.ParseUint(r.Header.Get("X-Fixture-IRC-Sequence"), 10, 64)
	if err != nil || sequence < 40 || sequence > maxSequence || r.Method != http.MethodPost ||
		r.Header.Get("X-Workspace-Team-Scope") != strings.Repeat("b", 64) ||
		json.NewDecoder(r.Body).Decode(&input) != nil || input.Address != "lead" || input.IRC == nil ||
		input.IRC.Generation != generation || input.IRC.Retained {
		http.NotFound(w, r)
		return
	}
	irc := input.IRC
	room := sessionview.IRCRoute{Endpoint: "team/browser-fixture", Room: "#team", Identity: "operator"}
	owner := f.host.owner
	session := f.audience.handle.Conversation.Session
	mode := r.Header.Get("X-Fixture-IRC-Mode")
	if mode == "replacement" {
		room.Endpoint += "-replacement"
	}
	watermark := sessionview.DirectWatermark{Sequence: sequence, End: sequence * 16, SHA256: snajpagentHistoryTestDigest}
	route := f.server.signedSnajpagentIRC([]any{session, session.Incarnation, owner, generation, room})
	boundary := f.server.signedSnajpagentIRC([]any{owner, generation, watermark})
	w.Header().Set("Content-Type", "application/json")
	if input.Action == "irc-status" {
		routes := []snajpagentIRCRouteView{{Peer: "saved-private", Token: "private", Connected: true}}
		if mode != "closed" {
			routes = append(routes, snajpagentIRCRouteView{Room: room.Room, Token: route, Connected: true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"routes": routes, "boundary": boundary})
		return
	}
	if input.Action != "irc-read" || mode == "closed" || mode == "denied" || irc.Route != route || irc.Before > sequence {
		f.server.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
		return
	}
	if irc.Boundary != boundary {
		if err := f.server.publishSnajpagentRoomBoundaryStale(r.Context(), w, irc.Boundary, func(ctx context.Context) error {
			return ctx.Err()
		}); err != nil {
			f.server.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
		}
		return
	}
	last := uint64(40)
	if sequence >= 45 {
		last = sequence
	}
	if mode == "stream-change" || mode == "reset" {
		stream = strings.Repeat("2", 32)
	}
	if irc.Before != 0 {
		last = min(last, irc.Before-1)
	}
	first := uint64(1)
	if last > 10 {
		first = last - 9
	}
	page := sessionview.IRCPage{More: first > 1, StreamReset: mode == "reset"}
	if page.More {
		page.NextBefore = first
	}
	for seq := first; seq <= last; seq++ {
		rowStream := stream
		if page.StreamReset && seq != first {
			rowStream = strings.Repeat("3", 32)
		}
		page.Rows = append(page.Rows, sessionview.IRCRow{Seq: seq, Sequence: seq, Stream: rowStream,
			Timestamp: time.Unix(int64(seq), 0).UTC().Format(time.RFC3339),
			Kind:      "message", Nick: "fixture-operator", Text: fmt.Sprintf("Shared content %02d", seq)})
	}
	_ = json.NewEncoder(w).Encode(snajpagentLiveIRCPage(page, boundary, true))
}

// Use the runtime History reader to project native rows and issue frozen cursors
// for the mounted browser. The fixture controls the native snapshots only.
func servePublicHistoryBrowserPage(t *testing.T, f *protectedDirectHTTPFixture, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	scopes := r.Header.Values(snajpagentConversationScopeHeader)
	if r.Method != http.MethodGet || grant == nil || len(scopes) != 1 || scopes[0] != grant.scope {
		http.NotFound(w, r)
		return
	}
	status, sequence, answer := "active", uint64(100),
		"**Working preview** \ue200cite\ue202turn123view0\ue202turn456view1\ue201 `inline code` [docs](https://example.com/docs) ![image label](/markdown-unrequested.png)\n\n<div id=\"markdown-raw\">Raw HTML</div>"
	stage := r.Header.Get("X-Fixture-Public-Stage")
	switch stage {
	case "working":
	case "closed":
		status, sequence, answer = "idle", 101, "Completed answer [masked]"
	case "sent":
		sequence, answer = 108, "Completed answer [masked]"
	case "strict":
		status, sequence, answer = "idle", 110, "**Strict answer** after `queued` input"
	default:
		http.NotFound(w, r)
		return
	}
	ref := grant.audience.handle.Conversation
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: grant.scope, ConversationID: ref.NativeID,
		Directory: ref.Session.Workspace, Generation: grant.audience.handle.Generation}
	bound := history.Watermark{Sequence: sequence, End: sequence * 16, SHA256: snajpagentHistoryTestDigest}
	source := protectedHistorySourceFunc(func(_ context.Context, request history.PageRequest) (history.NativePage, error) {
		page := history.NativePage{Target: request.Target, Watermark: request.Watermark}
		if stage == "strict" {
			turn := strings.Repeat("b", 32)
			if request.Before == sequence+1 {
				page.More, page.NextBefore = true, 31
				page.Rows = []history.Row{
					{ID: "event/31/input_received", Role: "user", Text: "**Original prompt**", TurnID: turn, TurnStatus: "completed"},
					{ID: turn + "/0", Role: "assistant", Text: "Completed answer [masked]", TurnID: turn, TurnStatus: "completed"},
					{ID: "event/105/future_turn_queued", Role: "user", Text: "Queued input", TurnID: turn, TurnStatus: "completed"},
					{ID: turn + "/1", Role: "assistant", Text: answer, TurnID: turn, TurnStatus: "completed"},
				}
			} else if request.Before == 31 {
				page.Rows = []history.Row{{ID: "event/19/input_received", Role: "user", Text: "Strict older row",
					TurnID: strings.Repeat("f", 32), TurnStatus: "completed"}}
			} else {
				return history.NativePage{}, history.ErrInvalidPage
			}
			return page, nil
		}
		switch request.Before {
		case 30:
			page.NextBefore = 20
			page.Rows = []history.Row{
				{ID: strings.Repeat("d", 32) + "/0", Role: "assistant", Text: "Earlier answer [masked]"},
				{ID: "event/27/tool_finished", Role: "tool", Text: "Tool finished"},
			}
		case 20:
			page.NextBefore = 10
			page.Rows = []history.Row{{ID: "event/15/input_received", Role: "user", Text: "Another older prompt"}}
		case 10:
			page.Rows = []history.Row{{ID: "event/7/input_received", Role: "user", Text: "Oldest prompt"}}
		case sequence + 1:
			page.NextBefore = 30
			page.Rows = []history.Row{
				{ID: "event/31/input_received", Role: "user", Text: "**Original prompt**"},
				{ID: "event/35/tool_started", Role: "tool", Text: "Tool started"},
				{ID: strings.Repeat("b", 32) + "/0", Role: "assistant", Text: answer},
			}
			if stage == "sent" {
				page.Rows = append(page.Rows,
					history.Row{ID: "event/102/input_received", Role: "user", Text: "Follow up"},
					history.Row{ID: "event/105/steering_added", Role: "user", Text: "Steered [masked]"},
					history.Row{ID: strings.Repeat("e", 32) + "/0", Role: "assistant", Text: "Next reply"})
			}
		default:
			return history.NativePage{}, history.ErrInvalidPage
		}
		page.More = page.NextBefore != 0
		return page, nil
	})
	key := f.server.snajpagentHistory.key
	if stage == "strict" {
		key[0] ^= 1
	}
	reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: status, Watermark: bound}, source, key)
	if err != nil {
		t.Error(err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	cursor := backend.HistoryCursor(r.URL.Query().Get("cursor"))
	protected := &snajpagentProtectedHistoryPage{Reader: reader, ctx: r.Context(), paging: true, turns: true,
		present: f.server.presentSnajpagentHistory, publish: func(bool, *backend.TranscriptPage) error { return nil }}
	page, err := protected.ReadPage(r.Context(), id, cursor)
	if err != nil {
		var cursorErr *backend.CursorError
		if errors.As(err, &cursorErr) {
			f.server.writeJSON(w, http.StatusConflict, map[string]string{"code": cursorErr.Code})
			return
		}
		t.Error(err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if stage == "strict" {
		if cursor == "" {
			w.Header().Set(snajpagentPublicHistoryHeader, snajpagentStrictHistoryVersion)
		}
	} else {
		w.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
	}
	if cursor == "" && status == "idle" && stage != "strict" {
		w.Header().Set(snajpagentSendFrontierHeader, strings.Repeat("c", 64))
	}
	w.Header().Set(snajpagentHistoryMarkdownHeader, "1")
	f.server.writeJSON(w, http.StatusOK, page)
}

func serveSeatReadingPage(t *testing.T, server *Server, w http.ResponseWriter, cursor string) {
	t.Helper()
	rows, items := 11, 400
	switch cursor {
	case "reading-crowd":
	case "reading-under":
		rows, items = 1, 4000
	case "reading-over":
		rows, items = 1, 4095
	case "reading-neighbor":
		rows, items = 2, 4095
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	turn := strings.Repeat("6", 32)
	page := backend.TranscriptPage{Transcript: backend.Transcript{ThreadID: strings.Repeat("a", 64), Status: "unknown"}}
	for i := range rows {
		listItems := items
		if cursor == "reading-crowd" && i == rows-1 {
			listItems = 96
		}
		if cursor == "reading-neighbor" && i == 0 {
			listItems = 1
		}
		page.Entries = append(page.Entries, backend.TranscriptEntry{
			ItemID: fmt.Sprintf("%s/%d", turn, i), Kind: "agentMessage", TurnID: turn, TurnStatus: "completed",
			Text: strings.Repeat("- x\n", listItems),
		})
	}
	server.presentSnajpagentHistory(&page)
	payload := map[string]any{"member": "implementer0", "transcript": page}
	data, err := json.Marshal(payload)
	if err != nil || len(data)+1 > history.MaxPageBytes || page.Entries[0].HTML == "" {
		t.Errorf("rendered Older fixture: %d bytes, HTML present %t, %v", len(data), page.Entries[0].HTML != "", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set(snajpagentHistoryMarkdownHeader, "1")
	server.writeJSON(w, http.StatusOK, payload)
}

func TestProtectedComposerHTTPRetainedFullQueue(t *testing.T) {
	for _, writer := range []string{"retained-full", "display-full"} {
		t.Run(writer, func(t *testing.T) {
			testProtectedComposerHTTP(t, "followUp", "future_turn_queued", "queue work", writer, "")
		})
	}
}

func TestDisplayPairHoldsQueueForIncumbent(t *testing.T) {
	services := SnajpagentNewServices{
		PairedWriter:    &SnajpagentPairedWriter{PackageRoot: "/incumbent"},
		HoldPairedQueue: true,
	}
	var lead sessionlaunch.LeadCustody
	lead.Spec.Descriptor.AppStorePath = "/incumbent"
	if !services.composerEnqueueAllowed(lead) {
		t.Fatal("the display pair held an incumbent Solo writer")
	}
	lead.Spec.Worker.FixedPrimarySelection = true
	lead.Spec.Worker.NativeTeamFallback = true
	if services.composerEnqueueAllowed(lead) {
		t.Fatal("the display pair offered Queue for its incumbent fixed gateway Full writer")
	}
	lead.Spec.Descriptor.AppStorePath = "/runtime"
	if !services.composerEnqueueAllowed(lead) {
		t.Fatal("the display pair held a separate runtime writer")
	}
}

func retainedFullComposerFixture(t *testing.T) *protectedDirectHTTPFixture {
	t.Helper()
	f, _ := retainedFullComposerFixtureWithConfig(t)
	return f
}

func retainedFullComposerFixtureWithConfig(t *testing.T, extraModels ...string) (*protectedDirectHTTPFixture, []byte) {
	t.Helper()
	return retainedFullComposerFixtureWithGoals(t, false, extraModels...)
}

func retainedFullComposerFixtureWithGoals(t *testing.T, goals bool, extraModels ...string) (*protectedDirectHTTPFixture, []byte) {
	t.Helper()
	return retainedFullComposerFixtureForApp(t, t.TempDir(), 1, goals, extraModels...)
}

func retainedFullComposerFixtureForApp(t *testing.T, app string, implementers int, goals bool, extraModels ...string) (*protectedDirectHTTPFixture, []byte) {
	t.Helper()
	peer := newSnajpagentCompositionPeer()
	peer.launchAppStorePath = app
	team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(implementers), nil)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "gateway-key")
	if err := os.WriteFile(key, []byte("offline fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	gateway := codexproviders.Provider{ID: "fixture-gateway", Kind: "codex-lb", BaseURL: "https://gateway.invalid/v1", TokenFile: key}
	catalog := codexproviders.Catalog{Providers: []codexproviders.Provider{{ID: "openai", Kind: "subscription"}, gateway}}
	var menu providerconfig.LaunchMenu
	var preparedConfig []byte
	peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
		receipt.Schema = snajpagentTeamNewReceiptSchema
		receipt.Request.Team = team
		receipt.Snajpagent.IRCControlVersion = 2
		receipt.Snajpagent.NativeTeamFallback = true
		receipt.Snajpagent.FixedPrimarySelection = true
		receipt.Snajpagent.GoalPolicyV1 = goals
		receipt.Snajpagent.OriginalEffortFallback = goals
		receipt.Request.AutomaticGoal = goals

		config, err := projectSnajpagentProvider(catalog, gateway.ID, receipt.Request)
		if err != nil {
			t.Fatal(err)
		}
		config.GatewayExactTokenCountOff = true
		menu = fullFallbackTestMenu(config, gateway.ID)
		if goals {
			menu.FallbackOriginalEffort = true
			menu.Fallback.Model.Effort = ""
			menu.Profiles[1].Models[0].Efforts = []string{"low", "high", "xhigh"}
		}
		for _, name := range extraModels {
			menu.Profiles[0].Models = append(menu.Profiles[0].Models, providerconfig.LaunchModel{ID: name, Efforts: []string{"high", "xhigh"}})
		}
		ini, err := prepareSnajpagentLeadConfig(config, receipt.Snajpagent, &menu)
		if err != nil {
			t.Fatal(err)
		}
		receipt.Snajpagent.ConfigDigest = planDigest(string(ini))
		preparedConfig = ini
		spec.Worker = newSnajpagentLaunchSpec(*receipt, snajpagentNewRuntime{installedWeb: true}).Worker
	}
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
	f.reopenPaired(t, GatewayTurnsWrite)
	f.server.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
	installed := f.server.config.SnajpagentNew
	allow := func(ctx context.Context) error { return ctx.Err() }
	installed.CheckTeam, installed.CheckProviderMenu, installed.CheckNativeTeamFallback = allow, allow, allow
	installed.CheckFixedPrimarySelection = func(ctx context.Context, app string) (bool, error) {
		return app == peer.launchAppStorePath, ctx.Err()
	}
	installed.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
		return EnrollmentValid, ctx.Err()
	}
	installed.AuthDirectory = t.TempDir()
	if err := os.Chmod(installed.AuthDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	installed.SelectionMenu = &menu
	if goals {
		installed.OriginalEffortFallbackMenu = &menu
		installed.CheckOriginalEffortFallbackMenu = allow
		installed.CheckNativeTeamGoals, installed.CheckGoalPolicy = allow, allow
	}
	installed.readProviderCatalog = func() (codexproviders.Catalog, error) { return catalog, nil }
	installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: peer.launchAppStorePath, Check: allow}
	installed.RetainedPairedWriter = &SnajpagentPairedWriter{PackageRoot: t.TempDir(), Check: allow}
	return f, preparedConfig
}

func testProtectedComposerHTTP(t *testing.T, action, event, text, overlapWriter, recovery string) {
	t.Helper()
	sharedLockWait := recovery == "transition-lock" || recovery == "runtime-lock"
	disconnectedReply := recovery == "disconnected-reply"
	disconnectedProbe := recovery == "disconnected-probe"
	immediateCommit := sharedLockWait || recovery == "direct-active" || disconnectedReply
	var f *protectedDirectHTTPFixture
	retainedFull := overlapWriter == "retained-full" || overlapWriter == "display-full" || overlapWriter == "previous-primary"
	if retainedFull {
		f = retainedFullComposerFixture(t)
		f.server.config.SnajpagentNew.CheckSubscriptionEnrollment = func(ctx context.Context) (EnrollmentState, error) {
			return EnrollmentExpired, ctx.Err()
		}
	} else {
		f = newProtectedDirectHTTPFixture(t, true)
		f.reopenPaired(t, GatewayTurnsWrite)
	}
	if sharedLockWait {
		prepareCompletedChat(t, f)
	}
	if overlapWriter == "paired" {
		pairSendQueueFixture(t, f)
	}
	services := f.server.snajpagentHistory.services.protected
	services.turns = true
	installed := f.server.config.SnajpagentNew
	if overlapWriter == "previous-primary" {
		installed.PreviousPrimaryWriter = installed.PairedWriter
		installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: t.TempDir(), Check: func(ctx context.Context) error { return ctx.Err() }}
	}
	installed.ManagedSessionV1 = true
	installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	if disconnectedReply || disconnectedProbe {
		enableSnajpagentSendLookupRenewal(f, true)
	}
	if overlapWriter == "original" {
		installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: f.config.PackageRoot, Check: installed.CheckOperator}
	}
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil || !strings.Contains(landing.Body.String(), "data-protected-composer") {
		t.Fatalf("protected composer landing = %d", landing.Code)
	}
	scope := f.grant.scope
	base := "/codex/conversations/" + f.audience.receipt.Slug + "/"
	turn := strings.Repeat("a", 32)
	overlap := func(request func() *protectedHistoryResponse) *protectedHistoryResponse {
		if overlapWriter != "original" && overlapWriter != "paired" {
			return request()
		}
		return duringMountedActivity(t, f, scope, turn, request)
	}
	queueID := strings.Repeat("b", 32)
	textSequence := 19
	isMode := action == "followUp" || action == "steer"
	var nativeID string
	var connections []<-chan error
	var run func(*initialInputWirePeer) error
	directConnect := f.native.connect
	await := func(phase string, response *protectedHistoryResponse) {
		t.Helper()
		if err := <-f.done; err != nil {
			t.Fatalf("%s peer: %v, HTTP %d %s", phase, err, response.Code, response.Body)
		}
	}
	var seq uint64 = 120
	queuePage := func(w *initialInputWirePeer, owner ownerlaunch.Owner) error {
		return w.exchange(initialInputFrame{"type": "queue_read", "session": owner.SessionID, "instance": owner.InstanceID, "after": 0},
			initialInputFrame{"type": "queue_page", "status": "ok", "session": owner.SessionID, "instance": owner.InstanceID,
				"watermark": initialInputFrame{"seq": seq, "end": 2000 + seq, "sha256": planDigest(fmt.Sprint(seq))},
				"armed":     false, "more": false, "entries": []initialInputFrame{
					{"queue_id": queueID, "queue_seq": 15, "text_seq": textSequence, "text": "old text", "editable": true},
				}})
	}
	services.direct.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		f.connects.Add(1)
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			features := []string{"observe", "control", "receipts", "queue", "steer", "queue_read", "queue_mutate"}
			if retainedFull {
				features = append(features, sessionview.SelectPrimaryCapability)
			}
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
			}); err != nil {
				return err
			}
			state := initialInputFrame{
				"seq": seq, "end": 2000 + seq, "sha256": planDigest(fmt.Sprint(seq)), "schema": 4,
				"active": turn != "", "active_turn_id": nil, "managed_new_off_v1": 1,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
			}
			if turn != "" {
				state["active_turn_id"] = turn
			} else if recovery == "malformed-idle" {
				state["active_turn_id"] = ""
			}
			if retainedFull {
				var auth unix.Stat_t
				if err := unix.Lstat(installed.AuthDirectory, &auth); err != nil {
					return err
				}
				state["settings_revision"] = planDigest("fixed composer selection")
				state["managed_auth_directory_v1"] = initialInputFrame{"dev": fmt.Sprint(auth.Dev), "ino": fmt.Sprint(auth.Ino)}
			}
			if err := w.reply(initialInputFrame{"type": "state", "state": state}); err != nil {
				return err
			}
			return run(w)
		})
		f.done = done
		connections = append(connections, done)
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	attempt := "f3a5e166-6ead-48f0-bc21-ff1996977b20"
	if recovery == "direct-active" {
		frontier := f.newestFrontier(t, scope)
		pin := f.native.pin
		f.native.pin = func(context.Context, string, string, ownerlaunch.Owner, string) (snajpagentDirectPin, error) {
			return snajpagentDirectPin{}, errSnajpagentDirectActivePin
		}
		reply := f.post(t, scope, frontier, directHTTPMessage(attempt, text, false), nil, nil)
		f.native.pin = pin
		if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), `"notSent":true`) ||
			!strings.Contains(reply.Body.String(), `"retryable":true`) || !strings.Contains(reply.Body.String(), `"code":"message_not_sent"`) ||
			reply.Header().Get(snajpagentSendRenewalHeader) != "1" || f.connects.Load() != 0 {
			t.Fatalf("Direct active-pin refusal = %d %v %s", reply.Code, reply.Header(), reply.Body)
		}
	}
	var selector, initialSteer string
	if isMode {
		run = (*initialInputWirePeer).closed
		reply := f.mountedRequest(t, base+"activity", scope, nil)
		await("activity", reply)
		header := snajpagentQueueFrontierHeader
		if action == "steer" {
			header = snajpagentSteerFrontierHeader
		}
		selector = reply.Header().Get(header)
		initialSteer = reply.Header().Get(snajpagentSteerFrontierHeader)
		if reply.Code != http.StatusOK || !messageDigestPattern.MatchString(selector) ||
			reply.Header().Get(snajpagentStopFrontierHeader) != "" {
			t.Fatalf("activity did not offer %s independently of Stop: %d %s", action, reply.Code, reply.Body)
		}
	} else {
		run = func(w *initialInputWirePeer) error {
			if err := queuePage(w, f.host.owner); err != nil {
				return err
			}
			return w.closed()
		}
		read := func() *protectedHistoryResponse { return f.mountedRequest(t, base+"queue", scope, nil) }
		var reply *protectedHistoryResponse
		if action == "withdraw" {
			reply = overlap(read)
		} else {
			reply = read()
		}
		if reply.Code != http.StatusOK {
			t.Fatalf("mounted queue list = %d (%d bytes)", reply.Code, reply.Body.Len())
		}
		await("queue list", reply)
		var queue []backend.QueueEntry
		if err := json.Unmarshal(reply.Body.Bytes(), &queue); err != nil || len(queue) != 1 || queue[0].Editable == nil || !*queue[0].Editable {
			t.Fatalf("queue did not offer exact entry: %d %s %v", reply.Code, reply.Body, err)
		}
		selector = queue[0].ID
	}
	seq++ // The selector outlives streaming W when the action target still matches.
	requestCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	postIn := func(ctx context.Context, retry bool) *protectedHistoryResponse {
		t.Helper()
		if isMode {
			body, _ := json.Marshal(map[string]any{"delivery": action, "message": text, "clientUserMessageId": attempt, "retry": retry})
			return f.post(t, scope, selector, string(body), func(req *http.Request) {
				*req = *req.WithContext(ctx)
			}, nil)
		}
		body := map[string]any{"action": action, "queuedSubmissionId": selector, "clientUserMessageId": attempt, "retry": retry}
		if action == "edit" {
			body["message"] = text
		}
		data, _ := json.Marshal(body)
		return f.mountedRequest(t, base+"queue/mutate", scope, func(req *http.Request) {
			req.Method = http.MethodPost
			req.Header.Set("Origin", f.config.BaseURL)
			req.Body, req.ContentLength = io.NopCloser(strings.NewReader(string(data))), int64(len(data))
		})
	}
	post := func(retry bool) *protectedHistoryResponse { return postIn(requestCtx, retry) }
	postWithHeldLock := func(ctx context.Context) *protectedHistoryResponse {
		return postProtectedSteerWithHeldLock(t, f, recovery, func() *protectedHistoryResponse {
			return postIn(ctx, false)
		})
	}
	terminal := func(status sessionview.ReceiptStatus) initialInputFrame {
		reply := initialInputFrame{"type": "result", "id": nativeID, "status": status}
		if action == "steer" {
			reply["turn_id"] = turn
		}
		if !isMode {
			reply["operation"] = "queue_mutate"
			expected := initialInputFrame{"session": f.host.owner.SessionID, "instance": f.host.owner.InstanceID, "generation": 7,
				"action": action, "queue_id": queueID, "queue_seq": 15, "text_seq": 19}
			if action == "edit" {
				expected["text_sha256"] = planDigest(text)
			}
			reply["expected"] = expected
		}
		if status == sessionview.Committed {
			reply["seq"], reply["event"], reply["draft_cleared"] = seq+10, event, 0
		}
		return reply
	}
	if recovery == "finished-turn" || recovery == "malformed-idle" {
		turn = ""
		// The original active offer is used after a proved idle STATE. No
		// controller or native issue may follow, even under the same owner.
		refused := post(false)
		await("finished turn", refused)
		status, code, notSent := http.StatusServiceUnavailable, "message_not_sent", true
		var renew string
		if recovery == "malformed-idle" {
			status, code, notSent = http.StatusConflict, "message_delivery_unknown", false
		} else {
			renew = "1"
		}
		if refused.Code != status || !strings.Contains(refused.Body.String(), fmt.Sprintf(`"code":%q`, code)) ||
			!strings.Contains(refused.Body.String(), fmt.Sprintf(`"notSent":%t`, notSent)) ||
			strings.Contains(refused.Body.String(), `"retryable":true`) != (renew != "") ||
			refused.Header().Get(snajpagentSendRenewalHeader) != renew ||
			refused.Header().Get("X-Workspace-Controller-Busy") != "" {
			t.Fatalf("finished turn was not a definite refusal: %d %s", refused.Code, refused.Body)
		}
		ref := f.audience.handle.Conversation
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			for _, kind := range []inputdelivery.ManagedKind{inputdelivery.ManagedDirect, inputdelivery.ManagedComposer} {
				key := inputdelivery.ManagedKey{Kind: kind, Session: ref.Session, Member: ref.Member,
					Conversation: ref.Incarnation, ExternalID: attempt}
				if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
					return fmt.Errorf("finished turn left a delivery row: %v", err)
				}
			}
			return nil
		})
		lookup := post(true)
		if lookup.Code != http.StatusConflict || !strings.Contains(lookup.Body.String(), `"code":"message_delivery_unknown"`) ||
			lookup.Header().Get(snajpagentSendRenewalHeader) != "" || f.connects.Load() != 2 {
			t.Fatalf("missing original receipt was not lookup-only: %d %s", lookup.Code, lookup.Body)
		}
		if overlapWriter == "original" {
			// Newest supplies the fresh idle offer for the same owner.
			services.direct.connect = directConnect
			frontier := f.newestFrontier(t, scope)
			wire := f.directFixture(text)
			f.peer = func(w *initialInputWirePeer) error {
				proved, err := wire.acceptWebSubmit(w)
				if err != nil {
					return err
				}
				if err := w.reply(proved.reply(sessionview.Committed, wire.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			accepted := f.post(t, scope, frontier, directHTTPMessage(attempt, text, false), nil, nil)
			await("renewed Direct", accepted)
			var receipt backend.SendReceipt
			if accepted.Code != http.StatusAccepted || json.Unmarshal(accepted.Body.Bytes(), &receipt) != nil ||
				receipt.ClientUserMessageID != attempt || receipt.Steered || receipt.TurnID != "" ||
				accepted.Header().Get(snajpagentInputEventHeader) != fmt.Sprintf("event/%d/input_received", wire.intent.Frontier.Sequence+1) ||
				accepted.Header().Get(snajpagentSendRenewalHeader) != "" ||
				f.connects.Load() != 3 {
				t.Fatalf("renewed Direct = %d %v %s", accepted.Code, accepted.Header(), accepted.Body)
			}
			key := wire.key()
			key.ExternalID = attempt
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.Load(t.Context(), key)
				if err != nil || row.InputProof.State != inputdelivery.ManagedProofAccepted {
					return fmt.Errorf("renewed Direct did not retain acceptance: %v", err)
				}
				return requireSnajpagentComposerKeyMiss(t.Context(), store, key)
			})
		}
		return
	}
	staleContacts := int32(0)
	switch action {
	case "followUp":
		body, _ := json.Marshal(map[string]any{"delivery": action, "message": text, "clientUserMessageId": attempt, "retry": false,
			"attachmentIds": []string{"11111111-1111-4111-8111-111111111111"}})
		refused := f.post(t, scope, selector, string(body), nil, nil)
		if refused.Code != http.StatusForbidden || f.connects.Load() != 1 {
			t.Fatalf("attachment-bearing delivery entered native custody: %d", refused.Code)
		}
		run = func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "reserve"},
				initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}); err != nil {
				return err
			}
			return w.closed()
		}
		busy := post(false)
		await("controller busy", busy)
		if busy.Code != http.StatusServiceUnavailable || !strings.Contains(busy.Body.String(), "message_not_sent") ||
			busy.Header().Get("X-Workspace-Controller-Busy") != "1" ||
			busy.Header().Get(snajpagentSendRenewalHeader) != "" {
			t.Fatalf("confirmed Composer contention = %d %v %s", busy.Code, busy.Header(), busy.Body)
		}
		staleContacts++
	case "steer":
		if immediateCommit {
			break
		}
		saved := turn
		turn = strings.Repeat("d", 32)
		run = (*initialInputWirePeer).closed
		stale := post(false)
		await("changed active turn", stale)
		if stale.Code != http.StatusServiceUnavailable || !strings.Contains(stale.Body.String(), "message_not_sent") ||
			stale.Header().Get("X-Workspace-Controller-Busy") != "" {
			t.Fatalf("stale steer was not fenced: %d %s", stale.Code, stale.Body)
		}
		if overlapWriter == "original" {
			if stale.Header().Get(snajpagentSendRenewalHeader) != "1" {
				t.Fatal("rolled Steer offer did not qualify for renewal")
			}
			activity := f.mountedRequest(t, base+"activity", scope, nil)
			await("new active turn", activity)
			current := activity.Header().Get(snajpagentSteerFrontierHeader)
			if activity.Code != http.StatusOK || !messageDigestPattern.MatchString(current) || current == selector {
				t.Fatalf("rolled Steer offer was not refreshed: %d", activity.Code)
			}
			selector = current
			staleContacts++
		} else {
			turn = saved
		}
		staleContacts++
	case "edit":
		textSequence++
		run = func(w *initialInputWirePeer) error {
			if err := f.directFixture(text).bindWire(w); err != nil {
				return err
			}
			if err := queuePage(w, f.host.owner); err != nil {
				return err
			}
			return w.closed()
		}
		stale := post(false)
		await("changed effective queue text", stale)
		if stale.Code != http.StatusServiceUnavailable || !strings.Contains(stale.Body.String(), "message_not_sent") ||
			stale.Header().Get("X-Workspace-Controller-Busy") != "" {
			t.Fatalf("changed queued entry was not fenced: %d %s", stale.Code, stale.Body)
		}
		textSequence--
		staleContacts++
	}
	issued := make(chan struct{})
	run = func(w *initialInputWirePeer) error {
		select {
		case <-issued:
			if action != "steer" {
				return errors.New("non-Steer unexpectedly entered automatic recovery")
			}
			var reply initialInputFrame
			switch recovery {
			case "lost-dispatch", "lost-pending", "canceled-http":
				reply = terminal(sessionview.Committed)
			case "wrong-turn":
				reply = terminal(sessionview.Committed)
				reply["turn_id"] = strings.Repeat("d", 32)
			case "still-pending":
				reply = terminal(sessionview.Pending)
			default:
				reply = initialInputFrame{"type": "result", "id": nativeID, "status": "unknown"}
			}
			if err := w.exchange(initialInputFrame{"type": "receipt", "id": nativeID}, reply); err != nil {
				return err
			}
			return w.closed()
		default:
		}
		if err := f.directFixture(text).bindWire(w); err != nil {
			return fmt.Errorf("controller: %w", err)
		}
		if action != "steer" {
			if err := queuePage(w, f.host.owner); err != nil {
				return fmt.Errorf("controller queue read: %w", err)
			}
		}
		lookup, err := w.read()
		if err != nil {
			return fmt.Errorf("before original receipt probe: %w", err)
		}
		nativeID, _ = lookup["id"].(string)
		if lookup["type"] != "receipt" || len(lookup) != 2 || !snajpagentNativeID.MatchString(nativeID) {
			return sessionlaunch.ErrConflict
		}
		if disconnectedProbe {
			cancel()
			// A canceled exchange can close before or after this reply.
			_ = w.reply(initialInputFrame{"type": "result", "id": nativeID, "status": "unknown"})
			if _, err := w.read(); !errors.Is(err, io.EOF) && !errors.Is(err, unix.ECONNRESET) {
				return fmt.Errorf("canceled Follow-up did not stop before dispatch: %v", err)
			}
			return nil
		}
		if err := w.reply(initialInputFrame{"type": "result", "id": nativeID, "status": "unknown"}); err != nil {
			return fmt.Errorf("original receipt probe: %w", err)
		}
		request := initialInputFrame{"type": action, "id": nativeID, "generation": 7, "text": text}
		switch action {
		case "followUp":
			request["type"] = "queue"
		case "steer":
			request["turn_id"] = turn
		default:
			request["type"], request["action"], request["session"], request["instance"] = "queue_mutate", action, f.host.owner.SessionID, f.host.owner.InstanceID
			request["queue_id"], request["queue_seq"], request["text_seq"] = queueID, 15, 19
			if action == "withdraw" {
				delete(request, "text")
			}
		}
		if err := w.expect(request); err != nil {
			return fmt.Errorf("after original receipt probe: %w", err)
		}
		close(issued)
		// Simulate the original socket closing immediately after native issue
		// or after the initial Pending frame has reached the portal.
		switch recovery {
		case "direct-active", "transition-lock", "runtime-lock":
			return w.reply(terminal(sessionview.Committed))
		case "disconnected-reply":
			cancel()
			if err := w.reply(terminal(sessionview.Committed)); err != nil {
				return err
			}
			return w.closed()
		case "canceled-http":
			cancel()
			return nil
		case "lost-dispatch":
			return nil
		default:
			return w.reply(terminal(sessionview.Pending))
		}
	}
	firstConnection := len(connections)
	var lost *protectedHistoryResponse
	if sharedLockWait {
		lost = postWithHeldLock(requestCtx)
	} else {
		lost = overlap(func() *protectedHistoryResponse { return post(false) })
	}
	fresh := connections[firstConnection:]
	// The overlap fixture opens its Activity client independently.
	if overlapWriter == "original" || overlapWriter == "paired" {
		await("fresh POST", lost)
	} else {
		for _, done := range fresh {
			awaitInitialInputPeer(t, done)
		}
	}
	if disconnectedProbe {
		if lost.Body.Len() != 0 || lost.flushes != 0 || len(fresh) != 1 {
			t.Fatalf("canceled Follow-up published or repeated work: HTTP %d, native connections %d", lost.Code, len(fresh))
		}
		ref := f.audience.handle.Conversation
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			_, err := store.Load(t.Context(), inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer,
				Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ExternalID: attempt})
			if !errors.Is(err, inputdelivery.ErrNotFound) {
				return fmt.Errorf("canceled Follow-up left a durable attempt: %v", err)
			}
			return nil
		})
		return
	}
	if sharedLockWait {
		checkChatLifecycle(t, f, "active")
	}
	settled := immediateCommit || recovery == "lost-dispatch" || recovery == "lost-pending" || recovery == "canceled-http"
	if recovery == "canceled-http" || disconnectedReply {
		if lost.Body.Len() != 0 || lost.flushes != 0 {
			t.Fatalf("published to a canceled request: %d %s", lost.Code, lost.Body)
		}
	} else if settled {
		var receipt backend.SendReceipt
		if lost.Code != http.StatusAccepted || json.Unmarshal(lost.Body.Bytes(), &receipt) != nil ||
			receipt.ClientUserMessageID != attempt || !receipt.Steered || receipt.TurnID != turn {
			t.Fatalf("original Send did not settle: %d %s", lost.Code, lost.Body)
		}
	} else if lost.Code != http.StatusConflict || !strings.Contains(lost.Body.String(), "message_delivery_unknown") ||
		lost.Header().Get(snajpagentSendRenewalHeader) != "" {
		t.Fatalf("lost initial response = %d %s", lost.Code, lost.Body)
	}
	wantInputEvent := ""
	if settled && recovery != "canceled-http" && !disconnectedReply {
		wantInputEvent = fmt.Sprintf("event/%d/%s", seq+10, event)
	}
	if got := lost.Header().Get("X-Workspace-Input-Event"); got != wantInputEvent {
		t.Fatalf("composer Send event anchor = %q, want %q", got, wantInputEvent)
	}
	if action == "steer" {
		if immediateCommit && len(fresh) != 1 {
			t.Fatalf("expected one Steer dispatch, got %d connections", len(fresh))
		}
		if !immediateCommit && len(fresh) != 2 {
			t.Fatalf("expected one dispatch and one passive connection, got %d", len(fresh))
		}
		staleContacts++ // The existing Check delivery assertion counts this lookup.
	}
	ref := f.audience.handle.Conversation
	key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session,
		Member: ref.Member, Conversation: ref.Incarnation, ExternalID: attempt}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		row, err := store.Load(t.Context(), key)
		wantState := inputdelivery.ManagedProofPending
		if settled {
			wantState = inputdelivery.ManagedProofAccepted
		}
		if err != nil || row.Claim == nil || row.Claim.RequestID != nativeID || !row.InputIssued || row.InputProof.State != wantState ||
			settled && (row.InputProof.Sequence != seq+10 || row.InputProof.Event != event || row.InputProof.TurnID != turn) {
			t.Fatalf("typed retained claim = %+v, %v", row, err)
		}
		return nil
	})
	if sharedLockWait {
		attempt = "e3a5e166-6ead-48f0-bc21-ff1996977b20"
		contacts := f.connects.Load()
		caller, cancelCaller := context.WithTimeout(requestCtx, 75*time.Millisecond)
		canceled := postWithHeldLock(caller)
		cancelCaller()
		if !errors.Is(caller.Err(), context.DeadlineExceeded) || canceled.flushes != 0 || canceled.Body.Len() != 0 {
			t.Fatalf("Steer exceeded caller deadline: HTTP %d, flushes %d, context %v", canceled.Code, canceled.flushes, caller.Err())
		}

		f.send.Store(false)
		denied := postWithHeldLock(requestCtx)
		if denied.Code != http.StatusForbidden || denied.Header().Get(snajpagentSendRenewalHeader) != "" || f.connects.Load() != contacts {
			t.Fatalf("canceled or denied Steer reached native admission: HTTP %d, connections %d to %d", denied.Code, contacts, f.connects.Load())
		}

		f.send.Store(true)
		turn = strings.Repeat("d", 32)
		run = (*initialInputWirePeer).closed
		crossed := postWithHeldLock(requestCtx)
		await("changed active turn after lock wait", crossed)
		if crossed.Code != http.StatusServiceUnavailable || !strings.Contains(crossed.Body.String(), "message_not_sent") ||
			f.connects.Load() != contacts+1 {
			t.Fatalf("Steer for a crossed turn = HTTP %d, connections %d", crossed.Code, f.connects.Load())
		}

		key.ExternalID = attempt
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
				t.Fatalf("refused Steer wrote a Composer claim: %v", err)
			}
			key.Kind = inputdelivery.ManagedDirect
			if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
				t.Fatalf("refused Steer wrote a Direct claim: %v", err)
			}
			return nil
		})
	}
	if recovery != "" {
		return
	}
	if retainedFull {
		// Preserve the same owner, its issued receipt and the old offer.
		if overlapWriter == "display-full" {
			installed.HoldPairedQueue = true
			installed.RetainedPairedWriter = nil
		} else {
			installed.PairedWriter, installed.RetainedPairedWriter = installed.RetainedPairedWriter, installed.PairedWriter
		}
		run = (*initialInputWirePeer).closed
		heldActivity := f.mountedRequest(t, base+"activity", scope, nil)
		await("retained activity", heldActivity)
		if heldActivity.Code != http.StatusOK || heldActivity.Header().Get(snajpagentQueueFrontierHeader) != "" ||
			!messageDigestPattern.MatchString(initialSteer) || heldActivity.Header().Get(snajpagentSteerFrontierHeader) != initialSteer {
			t.Fatalf("retained activity queue/Steer offers = %d %v", heldActivity.Code, heldActivity.Header())
		}
		retainedLanding := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		if retainedLanding.Code != http.StatusOK ||
			!strings.Contains(retainedLanding.Body.String(), "data-protected-composer") ||
			strings.Contains(retainedLanding.Body.String(), "data-send-lookup-renewal") {
			t.Fatalf("retained writer should offer manual recovery only: HTTP %d", retainedLanding.Code)
		}
		originalAttempt := attempt
		attempt = "e3a5e166-6ead-48f0-bc21-ff1996977b20"
		refused := post(false)
		await("retained stale Queue next offer", refused)
		if refused.Code != http.StatusServiceUnavailable || !strings.Contains(refused.Body.String(), "message_not_sent") ||
			refused.Header().Get("X-Workspace-Controller-Busy") != "" {
			t.Fatalf("previously valid Queue next offer was not refused: %d %s", refused.Code, refused.Body)
		}
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			refusedKey := key
			refusedKey.ExternalID = attempt
			if _, err := store.Load(t.Context(), refusedKey); !errors.Is(err, inputdelivery.ErrNotFound) {
				t.Fatalf("refused retained Queue next wrote a delivery claim: %v", err)
			}
			return nil
		})
		attempt = originalAttempt
		staleContacts += 2
	}
	f.send.Store(false)
	sendChecks := f.sendChecks.Load()
	run = func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "receipt", "id": nativeID}, terminal(sessionview.Committed)); err != nil {
			return err
		}
		return w.closed()
	}
	recovered := overlap(func() *protectedHistoryResponse { return post(true) })
	if recovered.Code != http.StatusAccepted {
		t.Fatalf("mounted queue receipt = %d (%d bytes)", recovered.Code, recovered.Body.Len())
	}
	await("Check delivery", recovered)
	wantInputEvent = ""
	if action == "steer" || action == "followUp" {
		wantInputEvent = fmt.Sprintf("event/%d/%s", seq+10, event)
	}
	if got := recovered.Header().Get("X-Workspace-Input-Event"); got != wantInputEvent {
		t.Fatalf("composer Check delivery event anchor = %q, want %q", got, wantInputEvent)
	}
	var receipt backend.SendReceipt
	if err := json.Unmarshal(recovered.Body.Bytes(), &receipt); err != nil || recovered.Code != http.StatusAccepted ||
		receipt.ClientUserMessageID != attempt || receipt.Steered != (action == "steer") ||
		(action == "steer" && receipt.TurnID != turn) || f.sendChecks.Load() != sendChecks || f.connects.Load() != 3+staleContacts {
		t.Fatalf("original passive receipt = %d %s, error %v, native contacts %d", recovered.Code, recovered.Body, err, f.connects.Load())
	}
}
