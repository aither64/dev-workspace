package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

type memberHistoryStatusContext struct{}

// Keep the wire collision deterministic. The private supervisor control proves
// its real generation change independently of this HTTP fixture.
type memberHistoryStatusHost struct {
	*protectedHistoryHostFixture
	ready        teamruntime.SnajpagentReadyMember
	historyPause func(context.Context)
	statusPause  func(context.Context)
	inspected    chan struct{}
	statusActive atomic.Bool
	generation   atomic.Uint64
	historyStart atomic.Uint64
	crossed      atomic.Bool
}

func (h *memberHistoryStatusHost) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	if ctx.Value(memberHistoryStatusContext{}) != nil {
		h.inspected <- struct{}{}
	}
	return h.protectedHistoryHostFixture.Inspect(ctx, ref)
}

func (h *memberHistoryStatusHost) ExchangeWorker(ctx context.Context, fresh hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, operation supervisor.WorkerOperation, ref supervisor.WorkerRequestRef,
) (supervisor.WorkerWireReply, error) {
	if ctx.Value(memberHistoryStatusContext{}) != nil {
		h.historyStart.Store(h.generation.Load())
		h.historyPause(ctx)
	}
	return h.protectedHistoryHostFixture.ExchangeWorker(ctx, fresh, ready, uid, operation, ref)
}

func (h *memberHistoryStatusHost) ExchangeMember(ctx context.Context, _ hostcontroller.HostObservation,
	_ supervisor.Observation, _ uint32, operation supervisor.WorkerOperation,
	ref supervisor.WorkerRequestRef, _ ...ownerlaunch.Owner,
) (supervisor.WorkerWireReply, error) {
	if operation != supervisor.WorkerWireInspect || ref != h.ready.WorkerRef || ctx.Err() != nil ||
		h.statusActive.Load() || h.generation.Load() != h.historyStart.Load() {
		return supervisor.WorkerWireReply{Outcome: supervisor.WorkerHeld}, nil
	}
	receipt := h.ready.Worker
	if h.crossed.Load() {
		receipt.Owner.PID++
	}
	return supervisor.WorkerWireReply{Outcome: supervisor.WorkerFound, Receipt: &receipt}, nil
}

func (h *memberHistoryStatusHost) ExchangeIRC(ctx context.Context, _ hostcontroller.HostObservation, _ supervisor.Observation,
	_ uint32, request supervisor.IRCWireRequest,
) (supervisor.IRCWireReply, error) {
	if request.Operation != supervisor.IRCRoomStatus {
		return supervisor.IRCWireReply{}, hostcontroller.ErrIdentity
	}
	h.statusActive.Store(true)
	defer h.statusActive.Store(false)
	h.statusPause(ctx)
	h.generation.Add(1)
	return supervisor.IRCWireReply{Outcome: "running"}, ctx.Err()
}

func (h *memberHistoryStatusHost) BeginMemberOfferStatus(ctx, serving context.Context, fresh hostcontroller.HostObservation,
	ready supervisor.Observation, uid uint32, request supervisor.IRCWireRequest,
) (func() (supervisor.IRCWireReply, error), error) {
	return func() (supervisor.IRCWireReply, error) {
		return h.ExchangeIRC(serving, fresh, ready, uid, request)
	}, ctx.Err()
}

func TestSnajpagentMemberReadyOrdersRoomStatus(t *testing.T) {
	for _, order := range []struct {
		name        string
		statusFirst bool
		otherSeat   bool
		endOffer    string
	}{
		{name: "Status first, H primary, same seat", statusFirst: true},
		{name: "History first, H saved primary, different seat", otherSeat: true},
		{name: "admitted Status survives canceled offer", statusFirst: true, endOffer: "cancel"},
		{name: "admitted Status survives expired offer", statusFirst: true, otherSeat: true, endOffer: "timeout"},
		{name: "serving close joins admitted Status", statusFirst: true, endOffer: "shutdown"},
	} {
		t.Run(order.name, func(t *testing.T) {
			f, _, lead, roster, _ := fullNewLeadRetirementFixture(t)
			s, ctx := f.server, t.Context()
			installed := s.config.SnajpagentNew
			installed.DurableSend = false
			installed.CheckNativeTeam = context.Context.Err
			s.config.EnableInternalSnajpagentCreation = true
			s.config.snajpagentWebNew = nil
			s.composeInstalledSnajpagentWebNew()
			installed.PreviousPrimaryWriter = &SnajpagentPairedWriter{PackageRoot: t.TempDir(), Check: context.Context.Err}
			if order.otherSeat {
				installed.SavedPrimaryWriter = installed.PairedWriter
				installed.PairedWriter = &SnajpagentPairedWriter{PackageRoot: t.TempDir(), Check: context.Context.Err}
			}
			if len(roster.Members) < 2 {
				t.Fatal("fixture needs two Ready seats")
			}
			member, activity := roster.Members[0], roster.Members[0]
			if order.otherSeat {
				activity = roster.Members[1]
			}
			var picked, offer teamruntime.SnajpagentReadyMember
			f.withStore(t, func(store *inputdelivery.ManagedStore) error {
				var err error
				picked, err = teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), member)
				if err != nil {
					return err
				}
				offer, err = teamruntime.ReadSnajpagentReadyMember(ctx, store, roster.Scope(), activity)
				return err
			})
			landing := f.mountedRequest(t, "/"+roster.Slug+"/", "", nil)
			grant, _ := s.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
			if landing.Code != http.StatusOK || grant == nil {
				t.Fatalf("Full landing did not issue a History grant: status %d", landing.Code)
			}
			scope := s.snajpagentTeamMemberScope(&roster, member, lead.Owner.InstanceID)
			offerScope := s.snajpagentTeamMemberScope(&roster, activity, lead.Owner.InstanceID)
			client, state := memberReadyOfferView(t, installed, offer, activity)
			path := s.config.BaseURL + "/api/sessions/" + roster.Slug + "/team-thread?member=" + member.Selection.Address
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Origin", s.config.BaseURL)
			req.Header.Set(snajpagentConversationScopeHeader, scope)
			lock, err := os.Open(filepath.Join(s.config.UserStateRoot, "transition.lock"))
			if err != nil {
				t.Fatal(err)
			}
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				lock.Close()
				t.Fatal(err)
			}
			busy := httptest.NewRecorder()
			s.Handler().ServeHTTP(busy, req.Clone(ctx))
			lock.Close()
			if busy.Code != http.StatusServiceUnavailable || busy.Header().Get("Retry-After") != "1" {
				t.Fatalf("busy team retired the member scope: %d", busy.Code)
			}
			op, err := OpenSnajpagentTeamScope(ctx, s.snajpagentTeamRequestConfig(req, roster.Slug), false, false, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer op.Close(ctx)
			fresh, err := f.host.Inspect(ctx, op.Custody.Host)
			if err != nil {
				t.Fatal(err)
			}
			services := s.snajpagentHistory.services.protected
			bound := history.Watermark{Sequence: 4, End: 640, SHA256: planDigest("member history cut")}
			var pages, publicOpens atomic.Int32
			writer := filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
			reader := filepath.Join(t.TempDir(), "retained-reader")
			services.openReader = func(ctx context.Context, executable string) (string, error) {
				if executable != writer {
					t.Error("selected another seat's writer")
				}
				return reader, ctx.Err()
			}
			services.open = func(ctx context.Context, _ *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
				if req.owner != picked.Worker.Owner || req.ref.Member != member.Selection.Address || req.startup != *picked.Startup || req.reader != reader {
					t.Error("page opened with a different Ready owner or anchor")
				}
				if req.memberDirect == nil {
					publicOpens.Add(1)
				} else {
					pages.Add(1)
				}
				// The pinned Startup matches. This fixture has no public
				// observer, so the existing strict fallback supplies the page.
				return snajpagentPinnedHistory{bound: bound, state: sessionview.State{Startup: req.startup},
					close: func() {}, recheck: context.Context.Err,
					source: protectedHistorySourceFunc(func(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
						return history.NativePage{Target: req.Target, Watermark: req.Watermark, Rows: []history.Row{
							{ID: "turn/0", Role: "assistant", Text: "member fixture"},
						}}, ctx.Err()
					}),
				}, nil
			}

			started, release := make(chan struct{}), make(chan struct{})
			unpause := sync.OnceFunc(func() { close(release) })
			defer unpause()
			paused := func(ctx context.Context) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			host := &memberHistoryStatusHost{protectedHistoryHostFixture: f.host, ready: picked, inspected: make(chan struct{}, 4),
				historyPause: func(context.Context) {}, statusPause: func(context.Context) {}}
			if order.statusFirst {
				host.statusPause = paused
			} else {
				host.historyPause = paused
			}
			services.host = host
			historyResult := make(chan *protectedHistoryResponse, 1)
			statusResult := make(chan *protectedHistoryResponse, 1)
			handler := s.Handler()
			historyGET := func(ctx context.Context, request *http.Request) {
				resp := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				handler.ServeHTTP(resp, request.WithContext(context.WithValue(ctx, memberHistoryStatusContext{}, true)))
				historyResult <- resp
			}
			guard := &s.snajpagentHistory.memberReady
			checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			offerCtx, cancelOffer := context.WithCancel(checkCtx)
			defer cancelOffer()
			if order.endOffer == "timeout" {
				var timeout context.CancelFunc
				offerCtx, timeout = context.WithTimeout(offerCtx, 800*time.Millisecond)
				defer timeout()
			}
			roomStatus := func() {
				frontier, checkDirectory := s.snajpagentMemberDirectOffer(offerCtx, host, op, offer, fresh, client, state, offerScope)
				snapshot, ok := snajpagentActivitySnapshot(state, client.Identity(), offerScope)
				if !ok {
					t.Error("fixture did not admit its selected idle state")
				}
				resp := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				s.publishSnajpagentMemberActivity(checkCtx, resp, teamActivity{Address: activity.Selection.Address, Snapshot: &snapshot},
					"0", frontier, "", op.Check, func(context.Context) bool {
						return !checkDirectory || ownerlaunch.MatchesManagedAuthDirectory(installed.AuthDirectory, state.AuthDirectory)
					})
				statusResult <- resp
			}
			if order.statusFirst {
				go roomStatus()
			} else {
				go historyGET(checkCtx, req)
			}
			select {
			case <-started:
			case <-checkCtx.Done():
				unpause()
				t.Fatal("first request did not enter its wire phase")
			}
			if order.endOffer == "shutdown" {
				cancelOffer()
				select {
				case activityResult := <-statusResult:
					if activityResult.Header().Get(snajpagentSendFrontierHeader) != "" || !host.statusActive.Load() {
						t.Fatal("canceled Activity kept an offer or lost the admitted exchange")
					}
				case <-checkCtx.Done():
					t.Fatal("canceled Activity waited for its shutdown cleanup")
				}
				closed := make(chan struct{})
				go func() {
					s.Close()
					close(closed)
				}()
				select {
				case <-closed:
				case <-checkCtx.Done():
					t.Fatal("serving close did not join the admitted exchange")
				}
				guard.mu.Lock()
				defer guard.mu.Unlock()
				if len(guard.hosts) != 0 || host.statusActive.Load() {
					t.Fatal("serving close left an admitted exchange or retained exclusion")
				}
				return
			}
			if order.statusFirst {
				go historyGET(checkCtx, req)
			} else {
				go roomStatus()
			}
			// Wait for the second request at the guard or at an incorrect
			// early exit. The original host lookup must precede the guard.
			select {
			case <-host.inspected:
			case early := <-historyResult:
				unpause()
				t.Fatalf("History missed its host lookup: status %d", early.Code)
			case <-checkCtx.Done():
				unpause()
				t.Fatal("History never reached its host lookup")
			}
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				guard.mu.Lock()
				window := guard.hosts[op.Custody.Supervisor]
				waiting := window != nil && window.users == 2
				guard.mu.Unlock()
				if waiting {
					break
				}
				select {
				case early := <-historyResult:
					unpause()
					t.Fatalf("History escaped the Status window: status %d", early.Code)
				case earlyActivity := <-statusResult:
					// Complete History before failing to record the pre-fix
					// result after Status advances the real proof boundary.
					unpause()
					early := <-historyResult
					t.Fatalf("Status escaped the History window: Activity %d, History %d", earlyActivity.Code, early.Code)
				case <-checkCtx.Done():
					unpause()
					t.Fatal("second request did not reach the contested wire phase")
				case <-tick.C:
				}
			}
			var activityResult *protectedHistoryResponse
			var wantFrontier string
			if order.endOffer != "" {
				if order.endOffer == "cancel" {
					cancelOffer()
				}
				select {
				case activityResult = <-statusResult:
				case <-checkCtx.Done():
					t.Fatal("canceled Activity waited for the Status reply")
				}
				guard.mu.Lock()
				window := guard.hosts[op.Custody.Supervisor]
				protected := window != nil && window.status && window.users == 2
				guard.mu.Unlock()
				if !protected || !host.statusActive.Load() || host.historyStart.Load() != 0 {
					t.Fatal("canceled Activity released the admitted wire window")
				}
				ref := snajpagentMemberDirectRef(offer)
				acquireCtx, cancelAcquire := context.WithCancel(checkCtx)
				unlock, err := op.teams.LockConversationOnContention(acquireCtx, ref.Session.Slug,
					ref.Session.Incarnation+"/"+ref.Incarnation, cancelAcquire)
				cancelAcquire()
				if unlock != nil {
					unlock()
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("exclusive conversation escaped while Status was active: %v", err)
				}
				if order.endOffer == "timeout" {
					limited, cancel := context.WithTimeout(checkCtx, 100*time.Millisecond)
					historyGET(limited, req)
					cancel()
					expired := <-historyResult
					if expired.Code != http.StatusNotFound || host.historyStart.Load() != 0 || pages.Load() != 0 {
						t.Fatalf("expired scoped waiter reached History wire or publication: %d", expired.Code)
					}
				}
			} else {
				wantFrontier = s.snajpagentMemberDirectSelection(op, offer, offerScope, state)
			}
			unpause()
			response := <-historyResult
			if activityResult == nil {
				activityResult = <-statusResult
			}
			if activityResult.Code != http.StatusOK || activityResult.flushes != 1 ||
				activityResult.Header().Get(snajpagentSendFrontierHeader) != wantFrontier {
				t.Fatalf("concurrent Activity lost its eligible frontier: status %d, flushes %d", activityResult.Code, activityResult.flushes)
			}
			var result struct {
				Member     string
				Transcript backend.TranscriptPage
			}
			if response.Code != http.StatusOK || response.flushes != 1 || pages.Load() != 1 || publicOpens.Load() != 1 ||
				json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Member != member.Selection.Address ||
				result.Transcript.ThreadID != scope || len(result.Transcript.Entries) != 1 {
				t.Fatalf("first scoped History = %d, flushes %d, display opens %d, strict opens %d, rows %d",
					response.Code, response.flushes, publicOpens.Load(), pages.Load(), len(result.Transcript.Entries))
			}
			host.historyPause = func(context.Context) {}
			wrong := req.Clone(ctx)
			wrong.Header.Set(snajpagentConversationScopeHeader, s.snajpagentTeamMemberScope(&roster, roster.Members[1], lead.Owner.InstanceID))
			historyGET(ctx, wrong)
			if got := <-historyResult; got.Code != http.StatusNotFound || pages.Load() != 1 {
				t.Fatal("wrong scope reached the first page")
			}
			host.crossed.Store(true)
			historyGET(ctx, req)
			if got := <-historyResult; got.Code != http.StatusNotFound || pages.Load() != 1 {
				t.Fatal("crossed Member receipt reached the first page")
			}
			guard.mu.Lock()
			defer guard.mu.Unlock()
			if len(guard.hosts) != 0 {
				t.Fatal("idle supervisor window survived both responses")
			}
		})
	}
}

func memberReadyOfferView(t *testing.T, installed *SnajpagentNewServices, proof teamruntime.SnajpagentReadyMember,
	member teamruntime.SnajpagentRosterMember,
) (*sessionview.Client, sessionview.State) {
	t.Helper()
	ctx := t.Context()
	var stat unix.Stat_t
	if err := unix.Stat(installed.AuthDirectory, &stat); err != nil {
		t.Fatal(err)
	}
	auth := sessionview.ManagedAuthDirectory{Device: uint64(stat.Dev), Inode: stat.Ino}
	installed.OpenSubscriptionEnrollment = func(context.Context) (*SnajpagentEnrollmentPin, error) {
		t.Error("eligible idle fixed-gateway offer unexpectedly contacted enrollment")
		return nil, errors.New("unexpected enrollment")
	}
	state := sessionview.State{Sequence: proof.Startup.Sequence, End: proof.Startup.End, SHA256: proof.Startup.SHA256,
		Startup: *proof.Startup, AuthDirectory: auth, Provider: string(providerconfig.Gateway),
		Model: member.Selection.Model, Effort: member.Selection.Effort}
	identity := sessionview.Identity{SessionID: proof.Worker.Owner.SessionID, InstanceID: proof.Worker.Owner.InstanceID}
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1},
			initialInputFrame{"type": "capabilities", "version": 1, "session": identity.SessionID, "instance": identity.InstanceID,
				"features": []string{"observe", sessionview.DirectSubmitCapability, "receipts"}}); err != nil {
			return err
		}
		return w.closed()
	})
	client, err := sessionview.Dial(ctx, socket, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		awaitInitialInputPeer(t, done)
	})
	return client, state
}

func TestSnajpagentMemberReadyParallelAndCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		guard := &snajpagentMemberReadyGuard{}
		ctx := t.Context()
		host, other := supervisor.Observation{PID: 1}, supervisor.Observation{PID: 2}
		first, err := guard.acquire(ctx, host, false)
		if err != nil {
			t.Fatal(err)
		}
		second, err := guard.acquire(ctx, host, false)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		wait, cancel := context.WithCancel(ctx)
		go func() {
			release, err := guard.acquire(wait, host, true)
			if err == nil {
				release()
			}
			result <- err
		}()
		synctest.Wait()
		unrelated, err := guard.acquire(ctx, other, true)
		if err != nil {
			t.Fatal(err)
		}
		unrelated()
		first()
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("Status entered while the second Inspect was active")
		}
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled Status wait: %v", err)
		}
		second()
		if len(guard.hosts) != 0 {
			t.Fatal("canceled waiter retained an idle supervisor")
		}
	})
}
