//go:build linux

package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func TestSnajpagentDurableMemberSend(t *testing.T) {
	t.Run("H", func(t *testing.T) { testSnajpagentDurableMemberSend(t, false, "", "") })
	t.Run("H saved beside N", func(t *testing.T) { testSnajpagentDurableMemberSend(t, false, "", "saved_h") })
	t.Run("D", func(t *testing.T) { testSnajpagentDurableMemberSend(t, true, "", "") })
}

func TestSnajpagentDurableMemberWriterSelection(t *testing.T) {
	h := &SnajpagentPairedWriter{PackageRoot: "/original-h", OriginalH: true, AllowsDirectReadmission: true}
	n := &SnajpagentPairedWriter{PackageRoot: "/new-n", AllowsDirectReadmission: true}
	d := &SnajpagentPairedWriter{PackageRoot: "/original-d", DurableDirectSnapshotReady: true}
	b := &SnajpagentPairedWriter{PackageRoot: "/retained-b"}
	unproved := &SnajpagentPairedWriter{PackageRoot: h.PackageRoot, OriginalH: true}
	for _, tc := range []struct {
		name           string
		primary, saved *SnajpagentPairedWriter
		enabled        bool
		want           bool
	}{
		{"primary H", h, nil, true, true},
		{"saved H", n, h, true, true},
		{"stock H", h, nil, false, false},
		{"unproved H", n, unproved, true, false},
		{"N lead readmission", n, nil, true, false},
		{"crossed saved slot", h, n, true, false},
		{"D", d, nil, true, false},
		{"retained B", b, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installed := SnajpagentNewServices{DurableSend: tc.enabled, PairedWriter: tc.primary,
				PreviousPrimaryWriter: d, RetainedPairedWriter: b}
			installed.EnableDurableMemberSend(tc.saved)
			if installed.DurableMemberSend != tc.want || installed.qualifiedDurableMemberWriter(h.PackageRoot) != tc.want ||
				installed.qualifiedDurableMemberWriter(n.PackageRoot) || installed.qualifiedDurableMemberWriter(d.PackageRoot) ||
				installed.qualifiedDurableMemberWriter(b.PackageRoot) || installed.qualifiedDurableMemberWriter("") {
				t.Fatal("member activation did not require the exact selected H slot")
			}
		})
	}
}

func TestSnajpagentDurableMemberNoFrame(t *testing.T) {
	for _, veto := range []string{"final_admission", "frame_recheck", "before_proof", "retired_proof", "drop_requeued", "before_callback"} {
		t.Run(veto, func(t *testing.T) { testSnajpagentDurableMemberSend(t, false, "", veto) })
	}
}

func TestSnajpagentDurableMemberReplacementInbox(t *testing.T) {
	testSnajpagentDurableMemberSend(t, false, "", "replacement_inbox")
}

func TestSnajpagentDurableMemberAdmissionTiming(t *testing.T) {
	for _, mode := range []string{"uncontended", "writer_wait", "post_lock_proof", "sqlite_begin", "drop",
		"post_lock_refusal", "canceled", "revoked", "replaced_directory", "crossed_token"} {
		t.Run(mode, func(t *testing.T) { testSnajpagentDurableMemberSend(t, false, "", "admission_"+mode) })
	}
}

func TestSnajpagentDurableMemberReplacedThenRemoved(t *testing.T) {
	testSnajpagentDurableMemberSend(t, false, "", "removed_replacement")
}

func TestSnajpagentDurableMemberJoinedBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to mount the joined member inbox")
	}
	for _, mode := range []string{"enabled", "legacy", "replacement"} {
		t.Run(mode, func(t *testing.T) { testSnajpagentDurableMemberSend(t, false, mode, "") })
	}
}

func TestSnajpagentDurableLeadBrowserContinuity(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to mount the joined lead inbox")
	}
	for _, mode := range []string{"lead-capability", "lead-renewal", "lead-replacement", "lead-replacement-recent", "lead-damaged", "lead-denied"} {
		t.Run(mode, func(t *testing.T) { testSnajpagentDurableMemberSend(t, false, mode, "") })
	}
}

func testSnajpagentDurableMemberSend(t *testing.T, originalD bool, browser, veto string) {
	t.Helper()
	savedH := veto == "saved_h"
	if savedH {
		veto = ""
	}
	app := t.TempDir()
	if veto == "removed_replacement" {
		app = "/nix/store/" + strings.Repeat("a", 32) + "-fixture"
	}
	f, _ := retainedFullComposerFixtureForApp(t, app, false)
	s, ctx := f.server, t.Context()
	installed := s.config.SnajpagentNew
	installed.DurableSend = true
	installed.PairedWriter.AllowsDirectReadmission = !originalD
	installed.PairedWriter.OriginalH = !originalD
	installed.PairedWriter.DurableDirectSnapshotReady = originalD
	installed.EnableDurableMemberSend(nil)
	if originalD {
		// Keep the original D test-only adapter exercise separate from startup.
		installed.DurableMemberSend = true
	}
	var operatorCalls int
	operatorAllowed := true
	installed.CheckOperator = func(ctx context.Context) error {
		operatorCalls++
		if !operatorAllowed {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	installed.CheckNativeTeam = context.Context.Err
	var authStat unix.Stat_t
	if err := unix.Stat(installed.AuthDirectory, &authStat); err != nil {
		t.Fatal(err)
	}
	auth := sessionview.ManagedAuthDirectory{Device: uint64(authStat.Dev), Inode: authStat.Ino}
	enrollmentOpens, connections, pinReads := 0, 0, 0
	vetoReached := false
	var cancelIssue context.CancelFunc
	var vetoErr = errors.New("test post-link veto")
	installed.OpenSubscriptionEnrollment = func(ctx context.Context) (*SnajpagentEnrollmentPin, error) {
		enrollmentOpens++
		recheck := func(ctx context.Context) error {
			if (veto == "frame_recheck" || veto == "retired_proof") && !vetoReached && connections == 1 && pinReads == 2 {
				vetoReached = true
				return vetoErr
			}
			return ctx.Err()
		}
		return &SnajpagentEnrollmentPin{Directory: auth, Recheck: recheck, Close: func() error { return nil },
			Sample: func(ctx context.Context) (EnrollmentState, error) { return EnrollmentValid, ctx.Err() }}, ctx.Err()
	}
	s.config.EnableInternalSnajpagentCreation = true
	s.config.snajpagentWebNew = nil
	s.composeInstalledSnajpagentWebNew()
	// The production startup owns this wake channel. Drive one worker pass
	// at a time here through the same adapter, independent of HTTP requests.
	s.snajpagentDurableSendWake = make(chan struct{}, 1)
	scope := f.audience.receipt
	lead, err := s.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	custody, receipt, original := lead.custody, lead.receipt, lead.originalBinding
	lead.release()
	transition := filepath.Join(scope.UserStateRoot, "transition.lock")
	if err := os.WriteFile(transition, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.config.TransitionLock = transition

	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	bindings := session.BackendBindingStore{Root: scope.UserStateRoot, Workspace: scope.Workspace}
	roster := teamruntime.NewSnajpagentRoster(original)
	current, err := f.host.Inspect(ctx, custody.Host)
	if err != nil {
		t.Fatal(err)
	}
	host := &forkFullProofHost{snajpagentCompositionPeer: f.host.snajpagentCompositionPeer, current: current,
		proofs: make(map[supervisor.WorkerRequestRef]supervisor.WorkerReceipt)}
	s.snajpagentHistory.services.protected.host = host
	room := teamruntime.SnajpagentIRCRoom{State: "enabled", Generation: planDigest("durable member room")[:32],
		Endpoint: snajpagentTeamIRCEndpoint(roster), SupervisorSHA256: inputdelivery.Digest(custody.Supervisor.WorkerHost()),
		Owners: []teamruntime.SnajpagentIRCRoomOwner{{Address: "lead", WorkerSHA256: inputdelivery.Digest(custody.Worker),
			Session: custody.Owner.SessionID, Instance: custody.Owner.InstanceID}}}
	states := make(map[ownerlaunch.Owner]sessionview.State)
	menu := installed.SelectionMenu
	addresses := []string{"lead"}
	for _, selected := range receipt.Request.Team.Preset.Members {
		addresses = append(addresses, selected.Address)
	}
	team := &SnajpagentTeamScope{Custody: custody}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		if err := store.InitializeIntake(ctx); err != nil {
			return err
		}
		unlock, err := teams.LockOperation(ctx, scope.Slug)
		if err != nil {
			return err
		}
		defer unlock()
		admit := func(ctx context.Context, ref agentbackend.SessionRef, id string) error {
			if ref != roster.Scope() || id != original.CreationReceiptID {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		prove := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error { return ctx.Err() }
		for i, selected := range receipt.Request.Team.Preset.Members {
			config := selectableProviderConfig(*menu)
			config.Primary.Model = providerconfig.Model{ID: selected.Model, Effort: selected.Effort}
			ini, err := prepareSnajpagentFullRoleConfig(config, selected.Address, receipt.Snajpagent, menu)
			if err != nil {
				return err
			}
			member := teamruntime.SnajpagentRosterMember{Selection: selected, AddID: receipt.Request.Team.AddIDs[i],
				Incarnation: planDigest(selected.Address), AddedAt: time.Now().UTC(), PriorRosterRevision: roster.Revision,
				PriorBindingRevision: roster.Revision + 3, GrantDigest: planDigest("grant"), CatalogDigest: planDigest("catalog"),
				PackageRoot: custody.Spec.Descriptor.AppStorePath, ExecutionAccess: "full_access", ConfigDigest: planDigest(string(ini)),
				HostContextSHA256: planDigest("startup context " + selected.Address)}
			if veto == "removed_replacement" {
				_, digest, err := supervisor.TeamHostContext(selected.Instructions, addresses)
				if err != nil {
					return err
				}
				member.HostContextSHA256 = digest
			}
			added := roster
			added.Revision++
			added.Members = append(append([]teamruntime.SnajpagentRosterMember(nil), roster.Members...), member)
			var prior *teamruntime.SnajpagentRoster
			if i != 0 {
				prior = &roster
			}
			if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, prior, added, admit, prove); err != nil {
				return err
			}
			worker := supervisor.WorkerRequestRef{RequestID: member.AddID, AddID: member.AddID,
				Member: selected.Address, MemberIncarnation: member.Incarnation, Digest: planDigest("worker " + selected.Address)}
			owner := custody.Owner
			owner.SessionID, owner.InstanceID, owner.PID = fmt.Sprintf("%032x", i+16), fmt.Sprintf("%032x", i+32), owner.PID+int32(i+1)
			proof := supervisor.WorkerReceipt{RequestID: worker.RequestID, State: supervisor.WorkerReady, Owner: owner}
			anchor := sessionview.StartupAnchor{Sequence: 1, End: 560, SHA256: planDigest(selected.Address), ContextSHA256: member.HostContextSHA256}
			startup, err := teamruntime.NewSnajpagentPeerStartup(team.leadCaller(), custody.Supervisor, member, worker)
			if err != nil {
				return err
			}
			save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
				t.Helper()
				if won, err := store.CAS(ctx, prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error {
					return ctx.Err()
				}); err != nil || !won {
					t.Fatalf("retain peer startup: %v", err)
				}
			}
			save(nil, startup)
			issued := startup
			issued.WorkerIssued = true
			save(&startup, issued)
			observed, err := teamruntime.ObserveSnajpagentPeerStartup(issued, proof, anchor)
			if err != nil {
				return err
			}
			save(&issued, observed)
			published := observed
			published.ReadyPublished = true
			save(&observed, published)
			roster = added
			roster.Revision++
			roster.Members = append([]teamruntime.SnajpagentRosterMember(nil), added.Members...)
			member.Ready = &teamruntime.SnajpagentRosterReady{RosterRevision: roster.Revision, BindingRevision: roster.Revision + 3,
				SessionID: owner.SessionID, InstanceID: owner.InstanceID, Startup: &anchor}
			roster.Members[i] = member
			if err := teams.CompleteSnajpagentRoster(ctx, bindings, original, &added, roster, admit, prove); err != nil {
				return err
			}
			host.proofs[worker] = proof
			room.Owners = append(room.Owners, teamruntime.SnajpagentIRCRoomOwner{Address: selected.Address,
				WorkerSHA256: inputdelivery.Digest(worker), Session: owner.SessionID, Instance: owner.InstanceID})
			states[owner] = sessionview.State{Sequence: anchor.Sequence, End: anchor.End, SHA256: anchor.SHA256, Startup: anchor,
				Provider: string(providerconfig.Gateway), Model: selected.Model, Effort: selected.Effort, AuthDirectory: auth}
		}
		room.RosterRevision = roster.Revision
		roster, err = teams.WriteSnajpagentIRCRoom(ctx, roster, room, context.Context.Err)
		return err
	})

	if browser != "" {
		leadBrowser := strings.HasPrefix(browser, "lead-")
		installed.DurableMemberSend = !leadBrowser && browser != "legacy"
		web := httptest.NewUnstartedServer(nil)
		s.config.BaseURL = "https://" + web.Listener.Addr().String()
		s.trustedOrigins = []string{s.config.BaseURL}
		handler, err := conversation.NewHandler(conversation.Options{
			AllowedOrigins: s.trustedOrigins, BasePath: "/codex", Shutdown: s.stopping,
			Resolver: conversation.ResolverFunc(s.resolveConversation),
		})
		if err != nil {
			t.Fatal(err)
		}
		s.conversation, err = s.piConversationHandler(handler)
		if err != nil {
			t.Fatal(err)
		}
		portal := s.Handler()
		var traffic sync.Mutex
		web.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Only compare activity within the delivery routes. Other page
			// readers legitimately observe their own fixture owner.
			traffic.Lock()
			defer traffic.Unlock()
			if browser == "lead-capability" && r.Method == http.MethodGet && r.URL.Path == "/"+scope.Slug+"/" &&
				r.Header.Get("X-Fixture-Enable-Member") == "1" {
				installed.DurableMemberSend = true
			}
			if strings.Contains(r.URL.Path, "/deliveries") {
				inspects, members, rooms, enrollments := host.inspects, host.members, host.rooms, enrollmentOpens
				defer func() {
					if host.inspects != inspects || host.members != members || host.rooms != rooms || enrollmentOpens != enrollments {
						t.Error("member delivery HTTP reached native readiness")
					}
				}()
			}
			portal.ServeHTTP(w, r)
		})
		web.StartTLS()
		defer web.Close()
		cmd := exec.CommandContext(ctx, "node", "paging_browser_live_test.cjs", web.URL, scope.Slug,
			"durable-member-joined", browser, roster.Members[0].Selection.Address, roster.Members[1].Selection.Address)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("mounted member inbox: %v\n%s", err, output)
		}
		t.Log(strings.TrimSpace(string(output)))
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			if leadBrowser {
				ref := f.audience.handle.Conversation
				key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member,
					Conversation: ref.Incarnation, ID: "01234567-89ab-4cde-8f00-0123456789ab"}
				original, err := store.LoadIntake(ctx, key)
				if err != nil || original.State != inputdelivery.ManagedIntakeQueued || !original.Head || original.Attempt != 0 {
					t.Fatalf("the real first admission changed: %s %v", original.State, err)
				}
				key.ID = "01234567-89ab-4cde-8f00-0123456789ac"
				next, err := store.LoadIntake(ctx, key)
				if browser == "lead-capability" || browser == "lead-renewal" {
					if err != nil || next.State != inputdelivery.ManagedIntakeQueued || next.Head || next.Attempt != 0 ||
						next.Sequence <= original.Sequence || next.Destination != original.Destination {
						t.Fatalf("same-owner follower did not preserve the real FIFO: %s %v", next.State, err)
					}
				} else if !errors.Is(err, inputdelivery.ErrNotFound) {
					t.Fatal("scripted replacement wrote to the old real inbox")
				}
				return nil
			}
			for i, member := range roster.Members[:2] {
				key := inputdelivery.ManagedIntakeKey{Session: roster.Scope(), Member: member.Selection.Address,
					Conversation: member.Incarnation, ID: "01234567-89ab-4cde-8f00-0123456789ab"}
				row, err := store.LoadIntake(ctx, key)
				if browser == "legacy" || browser == "replacement" && i == 1 {
					if !errors.Is(err, inputdelivery.ErrNotFound) {
						return fmt.Errorf("default-off browser wrote a delivery row: %v", err)
					}
					continue
				}
				want := inputdelivery.ManagedIntakeQueued
				if i == 1 {
					want = inputdelivery.ManagedIntakeDropped
				}
				if err != nil || row.State != want || row.Attempt != 0 || row.Key != key {
					return fmt.Errorf("joined browser row %d: state %s, error %v", i, row.State, err)
				}
			}
			return nil
		})
		return
	}

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, s.config.BaseURL, nil)
	member := roster.Members[0]
	tokenFor := func(member teamruntime.SnajpagentRosterMember) string {
		return s.snajpagentTeamMemberScope(&roster, member, custody.Owner.InstanceID)
	}
	token := tokenFor(member)
	requestCtx := ctx
	var beforeReply func()
	call := func(seat, token, method, suffix, body string, loseAck bool) *protectedHistoryResponse {
		t.Helper()
		path := s.config.BaseURL + "/codex/conversations/" + teamConversationID(scope.Slug, seat) + "/deliveries" + suffix
		r := httptest.NewRequestWithContext(requestCtx, method, path, strings.NewReader(body))
		r.Header.Set("Origin", s.config.BaseURL)
		r.Header.Set(snajpagentConversationScopeHeader, token)
		if method != http.MethodPost {
			r.Body = http.NoBody
		}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: beforeReply}
		if loseAck {
			response.before = func() { operatorAllowed = false }
		}
		aborted := recordProtectedHistoryAbort(s.Handler(), &protectedDirectHTTPResponse{response}, r)
		if wantAbort := loseAck || requestCtx.Err() != nil; aborted != wantAbort {
			t.Fatalf("delivery HTTP abort = %t, want %t (status %d)", aborted, wantAbort, response.Code)
		}
		t.Logf("%s member delivery, item=%t lost=%t: %d", method, suffix != "", loseAck, response.Code)
		return response
	}
	collection := func(member teamruntime.SnajpagentRosterMember) backend.DeliveryCollectionV2 {
		t.Helper()
		res := call(member.Selection.Address, tokenFor(member), http.MethodGet, "", "", false)
		var got backend.DeliveryCollectionV2
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != http.StatusOK ||
			!got.CanEnqueue || got.Scope == tokenFor(member) || len(got.Modes) != 1 || got.Modes[0] != backend.DeliverySend {
			t.Fatalf("member collection = %d, %s", res.Code, res.Body)
		}
		return got
	}
	request := func(id, text, selection string) string {
		raw, err := json.Marshal(backend.DeliveryRequestV2{
			Version: 2, ClientUserMessageID: id, Message: text, Selection: selection, Mode: backend.DeliverySend,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	checkHTTP := func(res *protectedHistoryResponse, code int, state backend.DeliveryState, id, scope string) backend.DeliveryStatusV2 {
		t.Helper()
		var got backend.DeliveryStatusV2
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != code || got.State != state ||
			got.ClientUserMessageID != id || got.Scope != scope || strings.Contains(res.Body.String(), directHTTPText) {
			t.Fatalf("member delivery = %d, %s", res.Code, res.Body)
		}
		return got
	}
	landing := func() string {
		r := f.mountedRequest(t, "/"+scope.Slug+"/", "", nil)
		if r.Code != http.StatusOK {
			t.Fatalf("member landing status = %d", r.Code)
		}
		return r.Body.String()
	}
	advertised := func() bool {
		return strings.Contains(landing(), `data-member-durable-delivery="2"`)
	}
	busy := 0
	if originalD {
		if advertised() || call(member.Selection.Address, token, http.MethodGet, "", "", false).Code != http.StatusNotFound {
			t.Fatal("D's lead timer qualification enabled member delivery HTTP")
		}
		if op, err := s.openSnajpagentDurableMemberWrite(ctx, req, scope.Slug, member.Selection.Address, token); err == nil {
			_ = op.close(ctx)
			t.Fatal("D's lead timer qualification enabled member Send")
		}
		installed.DurableMemberSendD = true
		installed.HoldPairedQueue = true
		if op, err := s.openSnajpagentDurableMemberWrite(ctx, req, scope.Slug, member.Selection.Address, token); err == nil {
			_ = op.close(ctx)
			t.Fatal("the retained D pair authorized a fresh member Send")
		}
		installed.HoldPairedQueue = false
		busy = 2
	} else {
		installed.DurableMemberSend = false
		if advertised() || call(member.Selection.Address, token, http.MethodGet, "", "", false).Code != http.StatusNotFound {
			t.Fatal("default-off member intake was advertised or readable")
		}
		installed.DurableMemberSend = true
		if !advertised() {
			t.Fatal("admitted H Ready members had no member delivery marker")
		}
	}
	if admission, ok := strings.CutPrefix(veto, "admission_"); ok {
		inbox := collection(member)
		database := inputdelivery.ManagedPath(scope.UserStateRoot, scope.Workspace)
		writerDir := filepath.Dir(database)
		writerHeld := func() bool {
			err := probeSnajpagentClaimsExclusive(s)
			if err != nil && !errors.Is(err, unix.EWOULDBLOCK) {
				t.Fatal(err)
			}
			return err != nil
		}
		for _, address := range roster.Members[:2] {
			op, err := s.openSnajpagentDurableMemberRead(ctx, req, scope.Slug, address.Selection.Address, tokenFor(address))
			if err != nil {
				t.Fatal(err)
			}
			ref := op.destination.Handle.Conversation
			if err := op.close(ctx); err != nil {
				t.Fatal(err)
			}
			unlock, err := s.lockSnajpagentDeliveryConversation(ctx, ref, false)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
		}
		if writerHeld() {
			t.Fatal("conversation exclusions held the separate writer-claim slot")
		}
		const delay = 275 * time.Millisecond
		var cancel context.CancelFunc
		if admission == "canceled" {
			requestCtx, cancel = context.WithCancel(ctx)
			defer cancel()
		}
		var proofStarted, proofDone, admitAt time.Duration
		var preProofs int
		var sqliteRelease chan error
		var sqliteConn *sql.Conn
		if admission == "writer_wait" {
			exclusion, err := openCreationDirectory(writerDir)
			if err != nil {
				t.Fatal(err)
			}
			defer exclusion.Close()
			if err := unix.Flock(int(exclusion.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatal(err)
			}
		}
		if admission == "sqlite_begin" {
			db, err := sql.Open("sqlite", database)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			sqliteConn, err = db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer sqliteConn.Close()
		}
		start := time.Now()
		fallback := installed.CheckNativeTeamFallback
		installed.CheckNativeTeamFallback = func(checkCtx context.Context) error {
			if admission == "writer_wait" || !writerHeld() {
				preProofs++
				return fallback(checkCtx)
			}
			if proofStarted != 0 {
				return fallback(checkCtx)
			}
			proofStarted = time.Since(start)
			defer func() { proofDone = time.Since(start) }()
			switch admission {
			case "post_lock_proof", "drop":
				time.Sleep(delay)
			case "post_lock_refusal":
				return sessionlaunch.ErrHeld
			case "canceled":
				cancel()
				return checkCtx.Err()
			case "revoked":
				operatorAllowed = false
			case "sqlite_begin":
				if _, err := sqliteConn.ExecContext(checkCtx, "BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				sqliteRelease = make(chan error, 1)
				go func() {
					time.Sleep(delay)
					_, err := sqliteConn.ExecContext(ctx, "ROLLBACK")
					sqliteRelease <- err
				}()
			}
			return fallback(checkCtx)
		}
		checkOperator := installed.CheckOperator
		var restoreDirectory func()
		defer func() {
			if restoreDirectory != nil {
				restoreDirectory()
			}
		}()
		installed.CheckOperator = func(checkCtx context.Context) error {
			if proofDone != 0 && admitAt == 0 && writerHeld() {
				admitAt = time.Since(start)
				if admission == "replaced_directory" {
					moved := writerDir + ".original"
					if err := os.Rename(writerDir, moved); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(writerDir, 0700); err != nil {
						t.Fatal(err)
					}
					restoreDirectory = func() {
						if err := os.Remove(writerDir); err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(moved, writerDir); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			return checkOperator(checkCtx)
		}
		const id = "77777777-7777-4777-8777-777777777777"
		sendToken := token
		if admission == "crossed_token" {
			sendToken = tokenFor(roster.Members[1])
		}
		key := inputdelivery.ManagedIntakeKey{Session: roster.Scope(), Member: member.Selection.Address,
			Conversation: member.Incarnation, ID: id}
		beforeReply = func() {
			if admission != "writer_wait" && writerHeld() {
				t.Error("writer slot was still held during HTTP publication")
			}
			if admission == "post_lock_proof" || admission == "sqlite_begin" || admission == "drop" {
				f.withStore(t, func(store *inputdelivery.ManagedStore) error {
					_, err := store.LoadIntake(ctx, key)
					return err
				})
			}
		}
		method, suffix, body := http.MethodPost, "", request(id, directHTTPText, inbox.Selection)
		if admission == "drop" {
			method, suffix, body = http.MethodDelete, "/"+id, ""
		}
		res := call(member.Selection.Address, sendToken, method, suffix, body, false)
		elapsed := time.Since(start)
		if restoreDirectory != nil {
			restoreDirectory()
			restoreDirectory = nil
		}
		if admission != "writer_wait" && writerHeld() {
			t.Fatal("writer slot survived the HTTP operation")
		}
		if admission == "drop" {
			changed := call(member.Selection.Address, token, http.MethodPost, "", request(id, directHTTPText, inbox.Selection), false)
			dropped := checkHTTP(res, http.StatusOK, backend.DeliveryWithdrawn, id, inbox.Scope)
			if late := checkHTTP(changed, http.StatusAccepted, backend.DeliveryWithdrawn, id, inbox.Scope); late != dropped {
				t.Fatal("late POST changed the dropped identity")
			}
		}
		if sqliteRelease != nil {
			if err := <-sqliteRelease; err != nil {
				t.Fatal(err)
			}
		}
		var wire struct {
			Code string `json:"code"`
		}
		status := res.Code
		if admission == "canceled" {
			if res.Body.Len() != 0 || res.flushes != 0 {
				t.Fatal("canceled request published a delivery response")
			}
			status = 0
		} else if err := json.Unmarshal(res.Body.Bytes(), &wire); err != nil {
			t.Fatal(err)
		}
		var queued, attempts int
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			rows, err := store.ListIntake(ctx, key, 100)
			if err != nil {
				return err
			}
			queued = len(rows)
			for _, row := range rows {
				attempts += int(row.Attempt)
				want := inputdelivery.ManagedIntakeQueued
				if admission == "drop" {
					want = inputdelivery.ManagedIntakeDropped
				}
				if row.Key.ID != id || row.Head != (want == inputdelivery.ManagedIntakeQueued) || row.State != want || row.Native != nil ||
					want == inputdelivery.ManagedIntakeQueued && (row.Request == nil || row.Request.Message != directHTTPText ||
						row.Request.SelectionSHA256 != inbox.Selection) || want == inputdelivery.ManagedIntakeDropped && row.Request != nil {
					t.Fatal("unexpected saved row in the admission fixture")
				}
			}
			return store.ReadDirect(ctx, key.Session, func(row inputdelivery.ManagedAttempt) bool {
				if row.Key.Member == key.Member {
					attempts++
				}
				return true
			})
		})
		t.Logf("case=%s status=%d code=%q bytes=%d elapsed=%v preproofs=%d locked_proof_start=%v locked_proof_done=%v transaction_operator=%v rows=%d attempts=%d native=%d",
			admission, status, wire.Code, res.Body.Len(), elapsed.Round(time.Millisecond), preProofs, proofStarted.Round(time.Millisecond),
			proofDone.Round(time.Millisecond), admitAt.Round(time.Millisecond), queued, attempts, connections)
		if attempts != 0 || connections != 0 || host.members != 0 || host.rooms != 0 || enrollmentOpens != 0 {
			t.Fatal("HTTP admission reached a native or worker gate")
		}
		wantStatus, wantCode, wantRows := http.StatusServiceUnavailable, "delivery_unavailable", 0
		switch admission {
		case "uncontended":
			wantStatus, wantCode, wantRows = http.StatusAccepted, "", 1
			if proofDone == 0 || admitAt < proofDone {
				t.Fatal("uncontended control missed the post-lock gate")
			}
		case "writer_wait":
			wantCode = ""
			if proofStarted != 0 || admitAt != 0 || elapsed < 200*time.Millisecond {
				t.Fatal("the genuine writer wait did not stop before the post-lock proof")
			}
		case "post_lock_proof", "drop":
			wantStatus, wantCode, wantRows = http.StatusAccepted, "", 1
			if admission == "drop" {
				wantStatus = http.StatusOK
			}
			if proofStarted == 0 || proofDone-proofStarted < delay || admitAt < proofDone {
				t.Fatal("the delayed proof did not complete successfully under the held lock before transaction admission")
			}
		case "sqlite_begin":
			wantStatus, wantCode, wantRows = http.StatusAccepted, "", 1
			if proofDone == 0 || admitAt-proofDone < 250*time.Millisecond {
				t.Fatal("the independent SQLite writer did not delay transaction admission")
			}
		case "post_lock_refusal":
			wantStatus, wantCode = http.StatusForbidden, "delivery_forbidden"
			if proofStarted == 0 || admitAt != 0 {
				t.Fatal("a rejected post-lock proof reached the transaction")
			}
		case "canceled":
			wantStatus, wantCode = 0, ""
			if proofStarted == 0 || admitAt != 0 || !errors.Is(requestCtx.Err(), context.Canceled) {
				t.Fatal("canceled authority reached transaction admission")
			}
		case "revoked", "replaced_directory":
			wantStatus, wantCode = http.StatusForbidden, "delivery_forbidden"
			if admitAt == 0 {
				t.Fatal("the test did not revoke authority during the transaction")
			}
		case "crossed_token":
			wantStatus, wantCode = http.StatusNotFound, ""
			if proofStarted != 0 || admitAt != 0 {
				t.Fatal("the crossed token reached the post-lock proof")
			}
		}
		if status != wantStatus || wire.Code != wantCode || queued != wantRows {
			t.Fatalf("status/code/rows = %d/%s/%d, expected %d/%s/%d", status, wire.Code, queued, wantStatus, wantCode, wantRows)
		}
		return
	}
	var firstCollection backend.DeliveryCollectionV2
	rowFor := func(member teamruntime.SnajpagentRosterMember, id string) inputdelivery.ManagedIntake {
		t.Helper()
		token := tokenFor(member)
		op, err := s.openSnajpagentDurableMemberWrite(ctx, req, scope.Slug, member.Selection.Address, token)
		if err != nil {
			t.Fatal(err)
		}
		dest := op.destination
		if dest.BindingRevision != roster.Revision+3 || dest.StopOperationID != "" || dest.OwnerInstance != member.Ready.InstanceID {
			_ = op.close(ctx)
			t.Fatal("member admission did not bind the exact current revision and member owner")
		}
		ref := dest.Handle.Conversation
		key := inputdelivery.ManagedIntakeKey{Session: ref.Session, Member: ref.Member, Conversation: ref.Incarnation, ID: id}
		var row inputdelivery.ManagedIntake
		if originalD {
			row, err = op.store.AdmitIntake(ctx, key, dest, inputdelivery.ManagedIntakeRequest{
				Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText, SelectionSHA256: snajpagentDurableSendSelection(dest),
			}, context.Context.Err)
			_ = op.close(ctx)
		} else {
			_ = op.close(ctx)
			inbox := collection(member)
			loseAck := member.Selection.Address == roster.Members[0].Selection.Address && id == directHTTPBrowserID
			response := call(member.Selection.Address, token, http.MethodPost, "", request(id, directHTTPText, inbox.Selection), loseAck)
			if loseAck {
				firstCollection = inbox
				operatorAllowed = true
			} else {
				checkHTTP(response, http.StatusAccepted, backend.DeliveryQueued, id, inbox.Scope)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err = store.LoadIntake(ctx, key)
				return err
			})
		}
		if err != nil || row.State != inputdelivery.ManagedIntakeQueued {
			t.Fatalf("member intake: %s %v", row.State, err)
		}
		return row
	}
	if veto == "replacement_inbox" {
		seat := member.Selection.Address
		other := roster.Members[1]
		const currentReceiptID = "11111111-1111-4111-8111-111111111111"
		currentInbox := collection(member)
		currentReceipt := checkHTTP(call(seat, token, http.MethodDelete, "/"+currentReceiptID, "", false),
			http.StatusOK, backend.DeliveryWithdrawn, currentReceiptID, currentInbox.Scope)
		op, err := s.openSnajpagentDurableMemberRead(ctx, req, scope.Slug, seat, token)
		if err != nil {
			t.Fatal(err)
		}
		current := op.destination
		if err := op.close(ctx); err != nil {
			t.Fatal(err)
		}
		// A replacement retains the logical seat but changes the execution
		// owner. Seed the outgoing owner's rows behind a real Ready-member
		// route for the current custody, without invoking lifecycle actions.
		old := current
		old.OwnerInstance = strings.Repeat("a", 32)
		old.Handle.Generation = old.OwnerInstance
		old.BindingRevision--
		oldScope := snajpagentDurableMemberScope(old.Handle, old.OwnerInstance, old.ReceiptID, old.ReceiptSHA256, old.DeletionEpoch)
		if currentInbox.Scope == oldScope || !strings.Contains(landing(), `data-member-delivery-scope="`+currentInbox.Scope+`"`) {
			t.Fatal("the current member landing and collection did not bind the same execution")
		}
		key := inputdelivery.ManagedIntakeKey{Session: roster.Scope(), Member: seat, Conversation: member.Incarnation}
		const oldHeadID = "22222222-2222-4222-8222-222222222222"
		var oldHead inputdelivery.ManagedIntake
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			for i := range 101 {
				key.ID = fmt.Sprintf("33333333-3333-4333-8333-%012x", i)
				if _, err := store.DropIntake(ctx, key, old, context.Context.Err); err != nil {
					return err
				}
			}
			key.ID = oldHeadID
			var err error
			oldHead, err = store.AdmitIntake(ctx, key, old, inputdelivery.ManagedIntakeRequest{
				Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText,
				SelectionSHA256: snajpagentDurableSendSelection(old),
			}, context.Context.Err)
			return err
		})
		staleReceipt := "/33333333-3333-4333-8333-000000000000"
		for _, suffix := range []string{staleReceipt, "/" + oldHeadID} {
			if get := call(seat, token, http.MethodGet, suffix, "", false); get.Code != http.StatusForbidden {
				t.Fatalf("replacement owner read stale item %s: %d", suffix, get.Code)
			}
			if drop := call(seat, token, http.MethodDelete, suffix, "", false); drop.Code != http.StatusConflict {
				t.Fatalf("replacement owner dropped stale item %s: %d", suffix, drop.Code)
			}
		}
		if call(seat, tokenFor(other), http.MethodGet, "", "", false).Code != http.StatusNotFound ||
			call(seat, tokenFor(other), http.MethodPost, "", request(oldHeadID, directHTTPText, currentInbox.Selection), false).Code != http.StatusNotFound {
			t.Fatal("crossed seat token reached the replacement collection or POST")
		}
		replacement := collection(member)
		if replacement.Scope != currentInbox.Scope || replacement.Selection != currentInbox.Selection ||
			!reflect.DeepEqual(replacement.Entries, []backend.DeliveryStatusV2{currentReceipt}) {
			t.Fatal("the current receipt was displaced by obsolete terminal rows or the old FIFO head was disclosed")
		}
		newHead := rowFor(member, "44444444-4444-4444-8444-444444444444")
		follower := rowFor(member, "55555555-5555-4555-8555-555555555555")
		sibling := rowFor(other, newHead.Key.ID)
		replacement = collection(member)
		if len(replacement.Entries) != 3 || replacement.Entries[0] != currentReceipt ||
			replacement.Entries[1].ClientUserMessageID != newHead.Key.ID || replacement.Entries[2].ClientUserMessageID != follower.Key.ID ||
			replacement.Entries[1].Sequence >= replacement.Entries[2].Sequence || newHead.Destination != current ||
			newHead.Head || follower.Head || !sibling.Head || sibling.Key.Member == newHead.Key.Member {
			t.Fatal("replacement collection or enqueue changed FIFO order or crossed seats")
		}
		if crossed := collection(other); len(crossed.Entries) != 1 || crossed.Scope == replacement.Scope ||
			crossed.Entries[0].Sequence != uint64(sibling.Sequence) {
			t.Fatal("the sibling seat did not retain an independent inbox")
		}
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			got, err := store.LoadIntake(ctx, oldHead.Key)
			if err != nil || !reflect.DeepEqual(got, oldHead) || !got.Head || got.Attempt != 0 ||
				got.Sequence >= newHead.Sequence || newHead.Sequence >= follower.Sequence {
				t.Fatalf("collection, enqueue or denied Drop changed the retained worker head: %v", err)
			}
			return nil
		})
		if host.inspects != 0 || host.members != 0 || host.rooms != 0 || connections != 0 || enrollmentOpens != 0 {
			t.Fatal("replacement inbox reached native readiness or issued a frame")
		}
		return
	}
	if veto == "removed_replacement" {
		first := rowFor(member, "11111111-1111-4111-8111-111111111111")
		follower := rowFor(member, "22222222-2222-4222-8222-222222222222")
		if !first.Head || follower.Head || first.Sequence >= follower.Sequence {
			t.Fatal("original seat FIFO did not retain both requests")
		}
		pins, nativeConnections := f.pins.Load(), f.connects.Load()
		testSnajpagentDurableMemberRemoval(t, f, receipt, custody, roster, first, follower)
		if call(member.Selection.Address, token, http.MethodGet, "/"+first.Key.ID, "", false).Code != http.StatusNotFound ||
			f.pins.Load() != pins || f.connects.Load() != nativeConnections || enrollmentOpens != 0 || host.members != 0 || host.rooms != 0 {
			t.Fatal("removed seat exposed delivery state or reached native issue gates")
		}
		return
	}
	first, second := rowFor(roster.Members[0], directHTTPBrowserID), rowFor(roster.Members[1], directHTTPBrowserID)
	waiting := rowFor(roster.Members[1], "22222222-2222-4222-8222-222222222222")
	var dropped inputdelivery.ManagedIntake
	if originalD {
		dropped = waiting
		waiting = rowFor(roster.Members[1], "33333333-3333-4333-8333-333333333333")
	}
	if !first.Head || !second.Head || waiting.Head || first.Key.ID != second.Key.ID ||
		inputdelivery.ManagedIntakeAttemptID(first) == inputdelivery.ManagedIntakeAttemptID(second) ||
		host.inspects != 0 || host.members != 0 || host.rooms != 0 || enrollmentOpens != 0 {
		t.Fatal("local acknowledgments did not isolate the two seats")
	}
	if !originalD {
		seat := member.Selection.Address
		if call(seat, tokenFor(roster.Members[1]), http.MethodGet, "/"+first.Key.ID, "", false).Code != http.StatusNotFound {
			t.Fatal("a crossed seat token disclosed delivery status")
		}
		const droppedID = "33333333-3333-4333-8333-333333333333"
		res := call(seat, token, http.MethodDelete, "/"+droppedID, "", false)
		drop := checkHTTP(res, http.StatusOK, backend.DeliveryWithdrawn, droppedID, firstCollection.Scope)
		res = call(seat, token, http.MethodPost, "", request(droppedID, directHTTPText, firstCollection.Selection), false)
		if delayed := checkHTTP(res, http.StatusAccepted, backend.DeliveryWithdrawn, droppedID, firstCollection.Scope); delayed != drop {
			t.Fatal("the late POST changed the exact Drop")
		}
		const staleID = "44444444-4444-4444-8444-444444444444"
		res = call(seat, token, http.MethodPost, "", request(staleID, directHTTPText, collection(roster.Members[1]).Selection), false)
		refusal := checkHTTP(res, http.StatusAccepted, backend.DeliveryNotSent, staleID, firstCollection.Scope)
		res = call(seat, token, http.MethodPost, "", request(staleID, directHTTPText, firstCollection.Selection), false)
		if res.Code != http.StatusConflict || refusal.Receipt != nil {
			t.Fatal("a different selector revived the saved terminal nonissue")
		}
		teamsConfig := s.installedTeams
		f.reopenPaired(t, GatewayTurnsWrite)
		s = f.server
		s.installedTeams, s.config.SnajpagentNew = teamsConfig, installed
		s.config.TransitionLock = transition
		s.config.EnableInternalSnajpagentCreation = true
		s.config.snajpagentWebNew = nil
		s.composeInstalledSnajpagentWebNew()
		s.snajpagentHistory.services.protected.host = host
		s.snajpagentDurableSendWake = make(chan struct{}, 1)
		if call(seat, token, http.MethodGet, "/"+first.Key.ID, "", false).Code != http.StatusNotFound {
			t.Fatal("restarted portal accepted the old member token")
		}
		token = tokenFor(member)
		if savedH {
			original := installed.PairedWriter
			n := *original
			n.OriginalH = false
			otherH := *original
			otherH.PackageRoot = t.TempDir()
			// The fixture's locked package now stands for a primary N. H is
			// still available as a different saved slot, so the global member
			// gate is open and the writer check must refuse this context.
			installed.PairedWriter = &n
			installed.EnableDurableMemberSend(&otherH)
			const heldID = "55555555-5555-4555-8555-555555555555"
			if !installed.DurableMemberSend || !installed.allowsDirectReadmission(n.PackageRoot) || advertised() ||
				call(seat, token, http.MethodGet, "", "", false).Code != http.StatusNotFound ||
				call(seat, token, http.MethodPost, "", request(heldID, directHTTPText, firstCollection.Selection), false).Code != http.StatusNotFound {
				t.Fatal("N lead readmission authorized member offer, lookup or POST")
			}
			if err := s.dispatchSnajpagentDurableHead(ctx, first); !errors.Is(err, sessionlaunch.ErrHeld) ||
				host.members != 0 || host.rooms != 0 || enrollmentOpens != 0 || connections != 0 || f.pins.Load() != 0 {
				t.Fatalf("N dispatched the saved member intake: %v", err)
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.LoadIntake(ctx, first.Key)
				if err != nil || !reflect.DeepEqual(row, first) {
					t.Fatal("N changed the original queued row")
				}
				key := first.Key
				key.ID = heldID
				if _, err := store.LoadIntake(ctx, key); !errors.Is(err, inputdelivery.ErrNotFound) {
					t.Fatalf("N POST created a member row: %v", err)
				}
				return nil
			})
			n.PackageRoot = otherH.PackageRoot
			// The short viewer fixture has no saved-primary routing field.
			// Keep its existing writer lookup able to open the original H.
			installed.PreviousPrimaryWriter = original
			installed.EnableDurableMemberSend(original)
			if !advertised() {
				t.Fatal("the now-saved original H lost its member offer")
			}
		}
		checkHTTP(call(seat, token, http.MethodGet, "/"+first.Key.ID, "", false),
			http.StatusOK, backend.DeliveryQueued, first.Key.ID, firstCollection.Scope)
		checkHTTP(call(seat, token, http.MethodPost, "", request(first.Key.ID, directHTTPText, firstCollection.Selection), false),
			http.StatusAccepted, backend.DeliveryQueued, first.Key.ID, firstCollection.Scope)
	}
	for _, wrong := range []string{"", s.snajpagentTeamMemberScope(&roster, roster.Members[1], custody.Owner.InstanceID)} {
		if op, err := s.openSnajpagentDurableMemberRead(ctx, req, scope.Slug, member.Selection.Address, wrong); err == nil {
			_ = op.close(ctx)
			t.Fatal("read accepted an empty or foreign member token")
		}
	}
	read, err := s.openSnajpagentDurableMemberRead(ctx, req, scope.Slug, member.Selection.Address, token)
	if err != nil {
		t.Fatal(err)
	}
	operatorAllowed = false
	if err := read.check(ctx); err == nil {
		t.Fatal("publication accepted a withdrawn operator")
	}
	_ = read.close(ctx)
	operators := operatorCalls

	var firstWire, secondWire snajpagentDirectFixture
	var refusedIDs []string
	var done <-chan error
	f.native.pin = func(ctx context.Context, dotdir, _ string, owner ownerlaunch.Owner, group string) (snajpagentDirectPin, error) {
		state, ok := states[owner]
		address := member.Selection.Address
		if owner.InstanceID == second.Destination.OwnerInstance {
			address = second.Key.Member
		}
		if !ok || filepath.Base(filepath.Dir(dotdir)) != address || group != custody.Supervisor.ControlGroup {
			return snajpagentDirectPin{}, sessionview.ErrIdentity
		}
		return snajpagentDirectPin{snapshot: ownerlaunch.JournalSnapshot{Owner: owner, Sequence: state.Sequence, End: state.End, SHA256: state.SHA256},
			initial: state, observe: func(ctx context.Context) (sessionview.State, error) {
				pinReads++
				if (veto == "final_admission" || veto == "before_proof" || veto == "drop_requeued") && connections == 1 && pinReads == 2 {
					vetoReached = true
					return sessionview.State{}, vetoErr
				}
				return state, ctx.Err()
			}, close: func() {}}, nil
	}
	f.native.connect = func(ctx context.Context, _, _ string, owner ownerlaunch.Owner, _ string) (*sessionview.Client, func(context.Context) error, error) {
		want := first.Destination.OwnerInstance
		if veto == "" && connections >= busy+3 {
			want = second.Destination.OwnerInstance
		}
		if owner.InstanceID != want {
			return nil, nil, sessionview.ErrIdentity
		}
		connections++
		phase := connections - busy
		state := states[owner]
		socket, completed := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
				initialInputFrame{"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
					"features": []string{"observe", "control", sessionview.DirectSubmitCapability, "receipts"}}); err != nil {
				return err
			}
			if phase <= 1 || phase == 4 || veto != "" && veto != "before_proof" && (phase == 2 || phase == 3) {
				wire := snajpagentDirectFixture{deliveryClaimFixture: deliveryClaimFixture{claim: snajpagentDeliveryClaim{Owner: owner}},
					intent: snajpagentDirectIntent{Text: directHTTPText,
						Frontier: sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}}}
				if err := wire.bindWire(w); err != nil {
					return err
				}
				frame, err := w.read()
				id, _ := frame["id"].(string)
				if err != nil || frame["type"] != "receipt" || len(frame) != 2 || !snajpagentNativeID.MatchString(id) {
					return errors.New("missing initial exact member receipt query")
				}
				wire.claim.RequestID = id
				if err := w.reply(initialInputFrame{"type": "result", "id": id, "status": "unknown"}); err != nil {
					return err
				}
				if veto != "" && phase == 1 {
					firstWire = wire
					if veto == "frame_recheck" || veto == "retired_proof" || veto == "before_callback" {
						if err := wire.lookupMiss(w); err != nil {
							return err
						}
					}
					return w.closed()
				}
				if err := wire.lookupMiss(w); err != nil {
					return err
				}
				if err := w.expect(wire.submit()); err != nil {
					return err
				}
				if phase <= 0 {
					refusedIDs = append(refusedIDs, id)
					if err := w.reply(wire.reply(sessionview.Rejected, 0, "owner is busy")); err != nil {
						return err
					}
					return w.closed()
				}
				if phase == 1 {
					// Closing after the exact frame loses the response.
					firstWire = wire
					return nil
				}
				secondWire = wire
				if err := w.reply(wire.reply(sessionview.Committed, state.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			}
			switch phase {
			case 2:
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": firstWire.claim.RequestID},
					initialInputFrame{"type": "result", "id": firstWire.claim.RequestID, "status": "unknown"}); err != nil {
					return err
				}
				return w.closed()
			case 3:
				if err := w.exchange(initialInputFrame{"type": "receipt", "id": firstWire.claim.RequestID},
					firstWire.reply(sessionview.Committed, state.Sequence+1, "input_received")); err != nil {
					return err
				}
				return w.closed()
			default:
				return errors.New("unexpected member peer connection")
			}
		})
		done = completed
		client, dialErr := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		peer := context.Context.Err
		if veto == "before_callback" && phase == 1 {
			checks := 0
			peer = func(ctx context.Context) error {
				if pinReads == 2 {
					checks++
					if checks == 2 {
						vetoReached = true
						cancelIssue()
						return nil
					}
				}
				return ctx.Err()
			}
		}
		return client, peer, dialErr
	}
	load := func(row inputdelivery.ManagedIntake, state inputdelivery.ManagedIntakeState) inputdelivery.ManagedIntake {
		t.Helper()
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			current, err := store.LoadIntake(ctx, row.Key)
			if err != nil {
				return err
			}
			if current.State != state {
				t.Fatalf("member state %s, want %s", current.State, state)
			}
			row = current
			return nil
		})
		return row
	}
	if veto != "" {
		operatorAllowed = true
		follower := rowFor(member, "55555555-5555-4555-8555-555555555555")
		operatorAllowed = false
		if follower.Head {
			t.Fatal("same-seat follower overtook the original head")
		}
		checkAuthority := installed.CheckAuthority
		installed.CheckAuthority = func(ctx context.Context) error {
			if veto == "before_proof" && vetoReached {
				return sessionlaunch.ErrHeld
			}
			return checkAuthority(ctx)
		}
		config := s.snajpagentTeamConfig(scope.Slug)
		check := config.Check
		config.Check = func(ctx context.Context, transition *os.File, write bool) error {
			return errors.Join(installed.CheckAuthority(ctx), check(ctx, transition, write))
		}
		op, err := s.openSnajpagentDurableMember(ctx, config, member.Selection.Address, false, nil)
		if err != nil {
			t.Fatalf("open original member under worker authority: %v", err)
		}
		unlock, err := s.lockSnajpagentDeliveryConversation(ctx, first.Destination.Handle.Conversation, true)
		if err != nil {
			_ = op.close(ctx)
			t.Fatal(err)
		}
		issueCtx, cancel := context.WithCancel(ctx)
		cancelIssue = cancel
		err = op.issue(issueCtx, first)
		cancel()
		installed.CheckAuthority = checkAuthority
		unlock()
		_ = op.close(ctx)
		if !vetoReached || err == nil {
			t.Fatalf("expected the post-link veto, got %v (pin observations %d)", err, pinReads)
		}
		awaitInitialInputPeer(t, done)
		wantAfterVeto := inputdelivery.ManagedIntakeQueued
		if veto == "before_proof" {
			wantAfterVeto = inputdelivery.ManagedIntakeDispatching
		}
		original := first
		first = load(first, wantAfterVeto)
		if first.Key != original.Key || first.Sequence != original.Sequence || !first.Head || first.Attempt != 1 ||
			load(follower, inputdelivery.ManagedIntakeQueued).Head {
			t.Fatal("post-link veto changed the original FIFO position")
		}
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			attempt, err := store.LoadIntakeAttempt(ctx, first)
			if err != nil || !attempt.InputIssued || attempt.Claim == nil || attempt.Claim.RequestID != firstWire.claim.RequestID {
				t.Fatalf("post-link veto did not retain the acknowledged link: %v", err)
			}
			if veto == "before_proof" {
				if attempt.InputProof.State != "" {
					t.Fatal("the worker recorded proof after losing read authority")
				}
				return nil
			}
			if attempt.InputProof.State != inputdelivery.ManagedProofRefused || attempt.InputProof.RequestID != firstWire.claim.RequestID ||
				attempt.InputProof.Sequence != 0 || string(attempt.InputProof.Detail) != `{"portal_no_frame":true,"schema":1}` {
				t.Fatalf("post-link veto did not preserve the exact local refusal: state=%s, error=%v", attempt.InputProof.State, err)
			}
			return nil
		})
		teamsConfig := s.installedTeams
		f.reopenPaired(t, GatewayTurnsWrite)
		s = f.server
		s.installedTeams, s.config.SnajpagentNew = teamsConfig, installed
		s.config.TransitionLock = transition
		s.config.EnableInternalSnajpagentCreation = true
		s.config.snajpagentWebNew = nil
		s.composeInstalledSnajpagentWebNew()
		s.snajpagentHistory.services.protected.host = host
		if veto == "before_proof" {
			if err := s.dispatchSnajpagentDurableHead(ctx, first); err != nil {
				t.Fatal(err)
			}
			awaitInitialInputPeer(t, done)
			first = load(first, inputdelivery.ManagedIntakeDispatching)
			if first.Native.RequestID != firstWire.claim.RequestID || connections != 2 || load(follower, inputdelivery.ManagedIntakeQueued).Head {
				t.Fatal("a bare miss released the unproved head after reopen")
			}
			return
		}
		if veto == "retired_proof" {
			room.State = "closing"
			if _, err := teams.WriteSnajpagentIRCRoom(ctx, roster, room, context.Context.Err); err != nil {
				t.Fatal(err)
			}
		}
		if veto == "final_admission" || veto == "frame_recheck" || veto == "before_callback" {
			host.changed = first.Key.Member
			if err := s.dispatchSnajpagentDurableHead(ctx, first); err == nil || connections != 1 ||
				!reflect.DeepEqual(load(first, inputdelivery.ManagedIntakeQueued), first) {
				t.Fatalf("a reopened head issued without freshly proved Ready: %v", err)
			}
			host.changed = ""
		}
		if veto == "drop_requeued" {
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				row, err := store.DropIntake(ctx, first.Key, first.Destination, context.Context.Err)
				if err == nil && row.State != inputdelivery.ManagedIntakeDropped {
					t.Fatal("Drop did not win the requeued head")
				}
				return err
			})
			if err := s.dispatchSnajpagentDurableHead(ctx, first); err != nil || connections != 1 {
				t.Fatalf("the stale due snapshot did not yield to Drop: %v", err)
			}
		} else if err := s.dispatchSnajpagentDurableHead(ctx, first); err != nil {
			t.Fatalf("reopen did not advance the exact original head: %v", err)
		}
		var originalSent inputdelivery.ManagedIntake
		switch veto {
		case "retired_proof":
			load(first, inputdelivery.ManagedIntakeNotSent)
		case "drop_requeued":
			load(first, inputdelivery.ManagedIntakeDropped)
		default:
			awaitInitialInputPeer(t, done)
			originalSent = load(first, inputdelivery.ManagedIntakeSent)
			if originalSent.Key != first.Key || originalSent.Sequence != first.Sequence || originalSent.Attempt != 2 ||
				originalSent.Native.RequestID != secondWire.claim.RequestID || originalSent.Native.RequestID == firstWire.claim.RequestID {
				t.Fatal("the original did not issue once after complete admission was restored")
			}
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				prior, err := store.Load(ctx, first.AttemptKey())
				if err != nil || prior.Claim == nil || prior.Claim.RequestID != firstWire.claim.RequestID || !snajpagentIssuedNonissue(prior) {
					t.Fatal("the new attempt did not preserve the original linked local refusal")
				}
				return nil
			})
			owner := secondWire.claim.Owner
			state := states[owner]
			state.Sequence += 2
			state.End += 64
			state.SHA256 = strings.Repeat("d", 64)
			states[owner] = state
		}
		follower = load(follower, inputdelivery.ManagedIntakeQueued)
		if !follower.Head {
			t.Fatal("settlement did not advance the exact same-seat FIFO")
		}
		if veto == "retired_proof" {
			if err := s.dispatchSnajpagentDurableHead(ctx, follower); err != nil || connections != 1 {
				t.Fatalf("retired follower was not settled locally: %v", err)
			}
			load(follower, inputdelivery.ManagedIntakeNotSent)
			return
		}
		if err := s.dispatchSnajpagentDurableHead(ctx, follower); err != nil {
			t.Fatal(err)
		}
		awaitInitialInputPeer(t, done)
		follower = load(follower, inputdelivery.ManagedIntakeSent)
		wantConnections := 3
		if veto == "drop_requeued" {
			wantConnections = 2
		}
		if connections != wantConnections || follower.Native.RequestID != secondWire.claim.RequestID || follower.Native.RequestID == firstWire.claim.RequestID ||
			originalSent.Native != nil && follower.Native.RequestID == originalSent.Native.RequestID {
			t.Fatal("the follower did not issue exactly once on its own claim")
		}
		load(second, inputdelivery.ManagedIntakeQueued)
		return
	}
	host.changed = second.Key.Member
	if err := s.dispatchSnajpagentDurableHead(ctx, second); err == nil || connections != 0 || host.rooms != 0 {
		t.Fatal("a different Ready worker reached the Room or native peer")
	}
	load(second, inputdelivery.ManagedIntakeQueued)
	host.changed = ""

	originalKey, order := first.Key, first.Sequence
	var refusedKeys []inputdelivery.ManagedKey
	for i := 1; i <= busy; i++ {
		start := time.Now()
		if err := s.dispatchSnajpagentDurableHead(ctx, first); err != nil {
			t.Fatal(err)
		}
		awaitInitialInputPeer(t, done)
		first = load(first, inputdelivery.ManagedIntakeQueued)
		refusedKeys = append(refusedKeys, first.AttemptKey())
		delay := time.Second << i
		if first.Key != originalKey || first.Sequence != order || !first.Head || first.Attempt != int64(i) ||
			first.Native == nil || first.Native.RequestID != refusedIDs[i-1] ||
			first.NextAttemptMS < start.Add(delay).UnixMilli() || first.NextAttemptMS > time.Now().Add(delay).UnixMilli() {
			t.Fatal("D busy did not retain the same FIFO head and persist exponential backoff")
		}
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			for _, now := range []int64{first.NextAttemptMS - 1, first.NextAttemptMS} {
				rows, err := store.DueIntake(ctx, now, inputdelivery.ManagedIntakeCursor{}, 8)
				if err != nil {
					return err
				}
				found := false
				for _, row := range rows {
					found = found || row.Key == originalKey
				}
				if found != (now == first.NextAttemptMS) {
					t.Fatal("a reopened store lost the exact D retry deadline")
				}
			}
			return nil
		})
	}
	for _, want := range []inputdelivery.ManagedIntakeState{
		inputdelivery.ManagedIntakeDispatching, inputdelivery.ManagedIntakeDispatching, inputdelivery.ManagedIntakeSent,
	} {
		if err := s.dispatchSnajpagentDurableHead(ctx, first); err != nil {
			if done != nil {
				awaitInitialInputPeer(t, done)
			}
			t.Fatalf("member pass for %s: %v (member checks %d, Room checks %d, enrollment opens %d, connections %d)", want,
				err, host.members, host.rooms, enrollmentOpens, connections)
		}
		awaitInitialInputPeer(t, done)
		first = load(first, want)
		if first.Native == nil || first.Native.RequestID != firstWire.claim.RequestID ||
			first.Attempt != int64(busy+1) || first.Key != originalKey || first.Sequence != order {
			t.Fatal("the lost reply changed the original native claim")
		}
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		for i, key := range refusedKeys {
			saved, err := store.Load(ctx, key)
			if err != nil {
				return err
			}
			if saved.InputProof.State != inputdelivery.ManagedProofRefused || saved.InputProof.Sequence != 0 ||
				saved.Claim.RequestID != refusedIDs[i] || saved.Claim.RequestID == first.Native.RequestID ||
				key == first.AttemptKey() {
				t.Fatal("a D retry overwrote or reused an earlier native refusal")
			}
		}
		return nil
	})
	if err := s.processSnajpagentDurableMember(ctx, first); err != nil {
		t.Fatal(err)
	}
	if connections != busy+3 || host.rooms != busy+1 || enrollmentOpens != busy+1 || operatorCalls != operators {
		t.Fatal("member recovery used issue-only gates or an HTTP operator")
	}
	load(second, inputdelivery.ManagedIntakeQueued)
	if err := s.dispatchSnajpagentDurableHead(ctx, second); err != nil {
		t.Fatal(err)
	}
	awaitInitialInputPeer(t, done)
	second = load(second, inputdelivery.ManagedIntakeSent)
	if second.Native == nil || second.Attempt != 1 || second.Native.RequestID != secondWire.claim.RequestID ||
		second.Native.RequestID == first.Native.RequestID || second.Native.InstanceID == first.Native.InstanceID {
		t.Fatal("the second seat did not retain an independent native receipt")
	}
	if !originalD {
		operatorAllowed = true
		firstMember, secondMember := roster.Members[0], roster.Members[1]
		firstStatus := checkHTTP(call(firstMember.Selection.Address, tokenFor(firstMember), http.MethodGet, "/"+first.Key.ID, "", false),
			http.StatusOK, backend.DeliverySent, first.Key.ID, firstCollection.Scope)
		secondStatus := checkHTTP(call(secondMember.Selection.Address, tokenFor(secondMember), http.MethodGet, "/"+second.Key.ID, "", false),
			http.StatusOK, backend.DeliverySent, second.Key.ID, collection(secondMember).Scope)
		if firstStatus.Receipt == nil || secondStatus.Receipt == nil || firstStatus.Scope == secondStatus.Scope ||
			firstStatus.Sequence == secondStatus.Sequence || connections != busy+4 {
			t.Fatal("member status did not reconcile two independent original receipts passively")
		}
	}
	if originalD {
		due := load(dropped, inputdelivery.ManagedIntakeQueued)
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			row, err := store.DropIntake(ctx, due.Key, due.Destination, context.Context.Err)
			if err == nil && row.State != inputdelivery.ManagedIntakeDropped {
				t.Fatal("Drop did not withdraw the exact queued member row")
			}
			return err
		})
		if err := s.processSnajpagentDurableMember(ctx, due); err != nil || connections != busy+4 {
			t.Fatalf("a stale D due row passed its winning Drop: %v", err)
		}
	}

	var crossed inputdelivery.ManagedIntake
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		key, dest := first.Key, first.Destination
		key.ID = "66666666-6666-4666-8666-666666666666"
		dest.PolicySHA256 = planDigest("different retained Room")
		var err error
		crossed, err = store.AdmitIntake(ctx, key, dest, inputdelivery.ManagedIntakeRequest{
			Mode: inputdelivery.ManagedIntakeSend, Message: directHTTPText, SelectionSHA256: snajpagentDurableSendSelection(dest),
		}, context.Context.Err)
		return err
	})
	room.State = "closing"
	if _, err := teams.WriteSnajpagentIRCRoom(ctx, roster, room, context.Context.Err); err != nil {
		t.Fatal(err)
	}
	waiting = load(waiting, inputdelivery.ManagedIntakeQueued)
	if err := s.processSnajpagentDurableMember(ctx, waiting); err == nil || connections != busy+4 {
		t.Fatal("a closing Room admitted another member issue")
	}
	if !originalD && call(member.Selection.Address, token, http.MethodGet, "/"+first.Key.ID, "", false).Code != http.StatusNotFound {
		t.Fatal("a closed Room disclosed prior member status")
	}
	if err := s.dispatchSnajpagentDurableHead(ctx, waiting); err != nil || connections != busy+4 {
		t.Fatalf("the exact retired Room did not settle its untouched row: %v", err)
	}
	retired := load(waiting, inputdelivery.ManagedIntakeNotSent)
	if retired.Attempt != 0 || retired.Native != nil || retired.Sequence != waiting.Sequence || !reflect.DeepEqual(retired.Request, waiting.Request) {
		t.Fatal("Room retirement changed the frozen request")
	}
	if err := s.dispatchSnajpagentDurableHead(ctx, crossed); err == nil || connections != busy+4 {
		t.Fatal("a closing Room settled a row from a different Room")
	}
	load(crossed, inputdelivery.ManagedIntakeQueued)
}

func TestSnajpagentDurableMemberDBackoff(t *testing.T) {
	for _, trial := range []struct {
		attempt int64
		delay   time.Duration
	}{{1, 2 * time.Second}, {2, 4 * time.Second}, {5, 32 * time.Second}, {6, time.Minute}, {math.MaxInt64, time.Minute}} {
		if got := snajpagentDurableMemberDBackoff(trial.attempt); got != trial.delay {
			t.Errorf("attempt %d backoff = %s, want %s", trial.attempt, got, trial.delay)
		}
	}
}
