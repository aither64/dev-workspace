package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestCodexMessageDiscoveryHTTP(t *testing.T) {
	const route = "/codex/conversations/example/message/discovery"
	for _, mode := range []string{"cold Send", "scoped Send", "fast", "slow", "one slow page", "short parent expiry",
		"late slow page", "late authority loss", "canceled", "late cancellation",
		"reconnect", "reconnect with replaced rollout", "same generation replaced rollout", "reconnect local denial",
		"reconnect member held", "disconnect during authority loss"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanDeliveryFixture(t)
			lock, err := session.LockRuntimeShared(f.s.config.AuthorityDir, "example")
			if err != nil {
				t.Fatal(err)
			}
			lock.Close()
			summary, err := session.Find(f.s.config.Workspace, "example")
			if err != nil {
				t.Fatal(err)
			}
			owner, err := monitorViewIdentity(summary)
			if err != nil {
				t.Fatal(err)
			}
			f.s.config.VerifyThread = f.client.VerifyThread
			if err := f.client.VerifyThread(t.Context(), "thread-1", f.wire.cwd); err != nil {
				t.Fatal(err)
			}
			handler := f.s.Handler()
			request := func(ctx context.Context, method, path, body, origin, cursor string, conditions ...string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				for _, value := range conditions {
					r.Header.Add("X-Workspace-Worker-Condition", value)
				}
				if cursor != "" {
					r.Header.Set(codexMessageDiscoveryCursor, cursor)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			readPath, thread := route, "thread-1"
			memberCase := mode == "reconnect member held"
			memberAccess := func(active bool) {
				t.Helper()
				if err := f.s.recoveryStore().Update(t.Context(), "example", func(record *session.Recovery) error {
					record.ActiveThreads = []string{"thread-1"}
					if active {
						record.ActiveThreads = append(record.ActiveThreads, "member-thread")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if memberCase {
				f.s.config.RecoverSessions = true
				readPath, thread = strings.Replace(route, "/example/", "/example~implementer0/", 1), "member-thread"
				teams, err := teamruntime.NewStore(f.s.config.UserStateRoot, f.s.config.Workspace)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := teams.Update(t.Context(), "example", "thread-1", true, func(roster *teamruntime.Roster) error {
					roster.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Thread: thread,
						Model: "gpt-6.1-sol", Effort: "xhigh", Behavior: "implementer", Access: "workspace_write",
						State: "ready", AddedAt: time.Now().UTC()}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				memberAccess(true)
			}
			condition := owner + "/" + thread
			read := func(ctx context.Context, cursor string) *httptest.ResponseRecorder {
				return request(ctx, http.MethodGet, readPath, "", f.s.config.BaseURL, cursor, condition)
			}
			send := func(id, text string) *httptest.ResponseRecorder {
				// Only the cold case tests expiry. For a warm Send we count
				// pages directly, independent of the runner's scheduling delay.
				timeout := 5 * time.Second
				if mode == "cold Send" {
					timeout = time.Second
				}
				ctx, cancel := context.WithTimeout(t.Context(), timeout)
				defer cancel()
				return request(ctx, http.MethodPost, strings.TrimSuffix(route, "/discovery"),
					fmt.Sprintf(`{"message":%q,"clientUserMessageId":%q,"retry":false}`, text, id), f.s.config.BaseURL, "")
			}
			page := request(t.Context(), http.MethodGet, "/example/", "", "", "")
			if page.Code != http.StatusOK || strings.Contains(page.Body.String(), "data-codex-message-discovery") != f.client.SupportsMessageDiscovery() {
				t.Fatalf("page advertised the wrong serving pair: %d", page.Code)
			}
			if !f.client.SupportsMessageDiscovery() {
				if w := read(t.Context(), ""); w.Code != http.StatusNotFound {
					t.Fatalf("old pair discovery: %d", w.Code)
				}
				return
			}
			f.wire.mu.Lock()
			f.wire.mode, f.wire.latest = "default", "completed-fixture"
			f.wire.expectedInput = "manual message"
			f.wire.writeMode()
			f.wire.mu.Unlock()
			var pageMu sync.Mutex
			var seen []string
			cursors := func() []string {
				pageMu.Lock()
				defer pageMu.Unlock()
				return slices.Clone(seen)
			}
			budget := 10 * time.Second
			singleSlow := mode == "one slow page"
			reconnect := strings.HasPrefix(mode, "reconnect")
			replaced := strings.HasSuffix(mode, "replaced rollout")
			partial := singleSlow || mode == "slow" || mode == "late slow page" || reconnect || replaced
			if partial {
				budget = 4100 * time.Millisecond
			}
			if singleSlow {
				budget = 35 * time.Second
			}
			if mode == "short parent expiry" {
				budget = 4 * time.Second
			}
			ctx, stop := context.WithTimeout(t.Context(), budget)
			defer stop()
			pageEntered, answerPage := make(chan struct{}), make(chan struct{})
			f.wire.mu.Lock()
			f.wire.discoveryPage = func(cursor string) ([]any, any) {
				pageMu.Lock()
				seen = append(seen, cursor)
				call := len(seen)
				pageMu.Unlock()
				if call == 1 && mode != "cold Send" && mode != "scoped Send" {
					// Withdrawal can take the runtime while the read is on the wire.
					exclusive, lockErr := session.LockRuntimeExclusive(f.s.config.AuthorityDir, "example")
					if lockErr != nil {
						t.Error("discovery held runtime ownership during native paging", lockErr)
					} else if mode != "disconnect during authority loss" {
						defer exclusive.Close()
					}
					if mode == "late authority loss" || mode == "disconnect during authority loss" {
						if err := os.Remove(filepath.Join(f.s.config.AuthorityDir, "example.json")); err != nil {
							t.Error(err)
						}
					}
					if mode == "disconnect during authority loss" {
						// The reconnect's scope check must see the withdrawal after runtime EX ends.
						if lockErr == nil {
							if err := exclusive.Close(); err != nil {
								t.Error("release runtime ownership before closing the discovery socket", err)
							}
						}
						f.wire.mu.Lock()
						conn := f.wire.discoveryConn
						f.wire.mu.Unlock()
						if err := conn.CloseNow(); err != nil {
							t.Error(err)
						}
					}
					if mode == "canceled" {
						stop()
					}
				}
				if call == 2 && mode == "late cancellation" {
					stop()
				}
				if call == 2 && mode == "late slow page" {
					deadline, _ := ctx.Deadline()
					time.Sleep(time.Until(deadline.Add(-codexMessageDiscoveryScopeTime)) + 100*time.Millisecond)
				}
				if call == 1 && singleSlow {
					close(pageEntered)
					select {
					case <-answerPage:
					case <-ctx.Done():
					}
				}
				if call == 1 && mode == "short parent expiry" {
					deadline, _ := ctx.Deadline()
					time.Sleep(time.Until(deadline.Add(-codexMessageDiscoveryScopeTime)) + 100*time.Millisecond)
				}
				if mode == "slow" || (call == 1 && (reconnect || replaced)) {
					time.Sleep(650 * time.Millisecond)
				} else if mode == "fast" || mode == "cold Send" || mode == "scoped Send" {
					time.Sleep(350 * time.Millisecond)
				}
				for i, prior := range []string{"", "old-1", "old-2", "old-3"} {
					if cursor == prior {
						id := fmt.Sprintf("old-%d", i+1)
						var next any = id
						if i == 3 {
							next = nil
						}
						return []any{map[string]any{"turnId": "completed-fixture", "item": map[string]any{
							"id": id, "type": "assistantMessage",
						}}}, next
					}
				}
				t.Errorf("unexpected cursor %q", cursor)
				return nil, nil
			}
			f.wire.mu.Unlock()

			if mode == "fast" {
				for _, tc := range []struct {
					method, path, body, origin string
					conditions                 []string
					status                     int
				}{
					{http.MethodPost, route, "", "", []string{condition}, http.StatusNotFound},
					{http.MethodGet, route + "?", "", "", []string{condition}, http.StatusNotFound},
					{http.MethodGet, route, "unused", "", []string{condition}, http.StatusNotFound},
					{http.MethodGet, route, "", "https://foreign.example", []string{condition}, http.StatusForbidden},
					{http.MethodGet, route, "", "", []string{condition, condition}, http.StatusNotFound},
					{http.MethodGet, route, "", "", []string{owner + "/another-thread"}, http.StatusPreconditionFailed},
					{http.MethodGet, route, "", "", []string{strings.Repeat("a", 64) + "/thread-1"}, http.StatusPreconditionFailed},
					{http.MethodGet, strings.Replace(route, "/example/", "/example~other/", 1), "", "", []string{condition}, http.StatusPreconditionFailed},
				} {
					w := request(t.Context(), tc.method, tc.path, tc.body, tc.origin, "", tc.conditions...)
					if w.Code != tc.status {
						t.Fatalf("%s %s: %d want %d", tc.method, tc.path, w.Code, tc.status)
					}
				}
				if len(cursors()) != 0 {
					t.Fatal("invalid request reached the native item reader")
				}
			}
			if mode == "scoped Send" {
				const body = `{"message":"manual message","clientUserMessageId":"` + planDeliveryID + `","retry":false}`
				post := func(ctx context.Context, worker string) *httptest.ResponseRecorder {
					return request(ctx, http.MethodPost, strings.TrimSuffix(route, "/discovery"),
						body, f.s.config.BaseURL, "send", worker)
				}
				for _, rejected := range []*httptest.ResponseRecorder{
					request(ctx, http.MethodPost, strings.TrimSuffix(route, "/discovery"), body, f.s.config.BaseURL, "send"),
					request(ctx, http.MethodPost, strings.TrimSuffix(route, "/discovery"),
						strings.Replace(body, "false", "true", 1), f.s.config.BaseURL, "send", condition),
				} {
					if rejected.Code != http.StatusPreconditionFailed || len(cursors()) != 0 {
						t.Fatalf("mixed lookup/Send headers: %d", rejected.Code)
					}
				}
				if got := post(ctx, owner+"/changed"); got.Code == http.StatusAccepted || len(cursors()) != 0 ||
					got.Header().Get(codexMessageDiscoveryCursor) != "" {
					t.Fatalf("changed worker reached discovery or Send: %d", got.Code)
				}
				short, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				first := post(short, condition)
				if first.Code != http.StatusConflict || first.Header().Get(codexMessageDiscoveryCursor) != "continue/"+planDeliveryID ||
					!strings.Contains(first.Body.String(), "message_delivery_unknown") || len(cursors()) == 0 {
					t.Fatalf("preflight deadline lost its identity: %d %v %s", first.Code, first.Header(), first.Body)
				}
				f.wire.mu.Lock()
				early := f.wire.starts + f.wire.resumes + f.wire.queues
				f.wire.mu.Unlock()
				if early != 0 {
					t.Fatal("read-only deadline reached a writer")
				}
				if warmed := read(ctx, ""); warmed.Code != http.StatusOK || warmed.Body.String() != "{\"complete\":true}\n" {
					t.Fatalf("could not resume discovery: %d %s", warmed.Code, warmed.Body)
				}
				sent := post(ctx, condition)
				late := post(ctx, condition)
				f.wire.mu.Lock()
				defer f.wire.mu.Unlock()
				if sent.Code != http.StatusAccepted || late.Code != http.StatusAccepted ||
					sent.Body.String() != late.Body.String() || f.wire.starts != 1 || f.wire.messageID != planDeliveryID ||
					sent.Header().Get(codexMessageDiscoveryCursor) != "" || late.Header().Get(codexMessageDiscoveryCursor) != "" {
					t.Fatalf("resumed and delayed POST: %d %s / %d %s inputs=%d", sent.Code, sent.Body, late.Code, late.Body, f.wire.starts)
				}
				return
			}
			if mode == "cold Send" {
				w := send(planDeliveryID, "manual message")
				f.wire.mu.Lock()
				starts, resumes, queue := f.wire.starts, f.wire.resumes, f.wire.queues
				f.wire.mu.Unlock()
				if w.Code != http.StatusServiceUnavailable || len(cursors()) == 0 || starts != 0 || resumes != 0 || queue != 0 {
					t.Fatalf("cold Send did not expire while reading: %d %s, input=%d resume=%d queue=%d, cursors=%v",
						w.Code, w.Body, starts, resumes, queue, cursors())
				}
				return
			}
			noSubmission := func() {
				t.Helper()
				f.wire.mu.Lock()
				loads, starts, resumes, queue := f.wire.loads, f.wire.starts, f.wire.resumes, f.wire.queues
				f.wire.mu.Unlock()
				if _, err := os.Stat(f.ledger); !errors.Is(err, os.ErrNotExist) ||
					loads != 0 || starts != 0 || resumes != 0 || queue != 0 {
					t.Fatalf("discovery had submission effects: storage=%v load=%d send=%d resume=%d queue=%d",
						err, loads, starts, resumes, queue)
				}
			}
			var w *httptest.ResponseRecorder
			if singleSlow {
				readResult := make(chan *httptest.ResponseRecorder, 1)
				go func() { readResult <- read(ctx, "") }()
				select {
				case <-pageEntered:
				case <-ctx.Done():
					t.Fatal("scoped discovery did not reach the native page")
				}
				// The first native page can finish after the old 7 s window
				// for starting work. Release this same outstanding request.
				<-time.After(7*time.Second + 150*time.Millisecond)
				noSubmission()
				if !slices.Equal(cursors(), []string{""}) {
					t.Fatalf("held GET made extra calls: %v", cursors())
				}
				close(answerPage)
				select {
				case w = <-readResult:
				case <-ctx.Done():
					t.Fatal("released native discovery did not finish")
				}
				if w.Code != http.StatusOK {
					t.Fatalf("one late native page: HTTP %d %s, cursors=%v", w.Code, w.Body, cursors())
				}
			} else {
				w = read(ctx, "")
			}
			stop()
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("discovery response is cacheable")
			}
			cursor := w.Header().Get(codexMessageDiscoveryCursor)
			if (cursor != "") != partial {
				t.Fatal("only a successful partial read may return a cursor")
			}
			if reconnect || replaced {
				if w.Code != http.StatusOK || w.Body.String() != "{\"complete\":false}\n" ||
					!slices.Equal(cursors(), []string{""}) {
					t.Fatalf("warm checkpoint: %d %s, cursors=%v", w.Code, w.Body, cursors())
				}
				if reconnect {
					reconnecting, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					generation, _ := f.client.ObserverGeneration()
					f.wire.mu.Lock()
					conn := f.wire.discoveryConn
					f.wire.mu.Unlock()
					if conn == nil {
						t.Fatal("native fixture has no serving socket")
					}
					if memberCase {
						memberAccess(false)
						closed := false
						f.s.config.VerifyThread = func(ctx context.Context, id, cwd string) error {
							if id == thread {
								closed = true
								_ = conn.CloseNow()
							}
							return f.client.VerifyThread(ctx, id, cwd)
						}
						w := read(t.Context(), cursor)
						f.s.config.VerifyThread = f.client.VerifyThread
						if w.Code != http.StatusPreconditionFailed || w.Header().Get(codexMessageDiscoveryCursor) != "" || !closed {
							t.Errorf("held member must refuse despite transport loss: HTTP=%d socket closed=%t", w.Code, closed)
						}
						if !closed {
							_ = conn.CloseNow()
						}
						w = read(t.Context(), cursor)
						if w.Code != http.StatusPreconditionFailed || w.Header().Get(codexMessageDiscoveryCursor) != "" {
							t.Errorf("disconnected held member: HTTP=%d", w.Code)
						}
						memberAccess(true)
					} else if err := conn.CloseNow(); err != nil {
						t.Fatal(err)
					}
					if mode == "reconnect local denial" {
						for _, denied := range []struct{ name, path string }{
							{"revoked", filepath.Join(f.s.config.AuthorityDir, "example.json")},
							{"stopped", f.s.config.Tmux},
						} {
							t.Run(denied.name, func(t *testing.T) {
								if err := os.Rename(denied.path, denied.path+".original"); err != nil {
									t.Fatal(err)
								}
								defer func() {
									if err := os.Rename(denied.path+".original", denied.path); err != nil {
										t.Fatal(err)
									}
								}()
								w := read(t.Context(), cursor)
								if w.Code != http.StatusPreconditionFailed || w.Header().Get(codexMessageDiscoveryCursor) != "" ||
									!slices.Equal(cursors(), []string{""}) {
									t.Fatalf("disconnected local denial yielded HTTP=%d, cursors=%v", w.Code, cursors())
								}
							})
						}
					}
					waiting := read(t.Context(), cursor)
					if current, _ := f.client.ObserverGeneration(); waiting.Code != http.StatusServiceUnavailable ||
						waiting.Header().Get(codexMessageDiscoveryCursor) != "" || current != generation {
						t.Fatalf("disconnected discovery: HTTP=%d generation=%d; want 503 and unchanged generation",
							waiting.Code, current)
					}
					for _, crossed := range []string{owner + "/other-thread", strings.Repeat("a", 64) + "/" + thread} {
						w := request(t.Context(), http.MethodGet, readPath, "", f.s.config.BaseURL, cursor, crossed)
						if w.Code != http.StatusPreconditionFailed || w.Header().Get(codexMessageDiscoveryCursor) != "" {
							t.Fatalf("crossed worker during disconnect: %d %s", w.Code, w.Body)
						}
					}
					for {
						probe, cancel := context.WithTimeout(reconnecting, time.Second)
						err := f.client.VerifyThread(probe, "thread-1", f.wire.cwd)
						cancel()
						if current, _ := f.client.ObserverGeneration(); err == nil && current != generation {
							t.Logf("same SDK client reconnected from generation %d to %d", generation, current)
							break
						}
						select {
						case <-reconnecting.Done():
							t.Fatal("fixture did not reconnect")
						case <-time.After(10 * time.Millisecond):
						}
					}
				}
				if replaced {
					if err := os.Rename(f.wire.rollout, f.wire.rollout+".previous"); err != nil {
						t.Fatal(err)
					}
					f.wire.writeMode()
				}
				if reconnect {
					// Confirm that an old cursor cannot pass the current worker check.
					w := request(t.Context(), http.MethodGet, readPath, "", f.s.config.BaseURL, cursor,
						strings.Repeat("a", 64)+"/"+thread)
					if w.Code != http.StatusPreconditionFailed || w.Header().Get(codexMessageDiscoveryCursor) != "" ||
						!slices.Equal(cursors(), []string{""}) {
						t.Fatalf("crossed worker admitted after reconnect: %d %s", w.Code, w.Body)
					}
				}
				w := read(t.Context(), cursor)
				if replaced {
					f.wire.mu.Lock()
					starts, resumes, queue := f.wire.starts, f.wire.resumes, f.wire.queues
					f.wire.mu.Unlock()
					if w.Code != http.StatusConflict || w.Header().Get(codexMessageDiscoveryCursor) != "" ||
						!slices.Equal(cursors(), []string{""}) || starts != 0 || resumes != 0 || queue != 0 {
						t.Fatalf("replaced source accepted as progress: %d %s, cursors=%v", w.Code, w.Body, cursors())
					}
					return
				}
				if w.Code != http.StatusOK || w.Body.String() != "{\"complete\":true}\n" ||
					!slices.Equal(cursors(), []string{"", "", "old-1", "old-2", "old-3", ""}) {
					t.Fatalf("reconnected discovery: %d %s, cursors=%v", w.Code, w.Body, cursors())
				}
			}
			switch mode {
			case "canceled", "late cancellation", "short parent expiry":
				if w.Code != http.StatusServiceUnavailable {
					t.Fatalf("expired or canceled discovery: %d %s", w.Code, w.Body)
				}
			case "late authority loss", "disconnect during authority loss":
				if w.Code != http.StatusPreconditionFailed {
					t.Fatalf("late authority loss: %d %s", w.Code, w.Body)
				}
			case "slow", "one slow page", "late slow page", "fast":
				expected := "{\"complete\":true}\n"
				if partial {
					expected = "{\"complete\":false}\n"
				}
				if w.Code != http.StatusOK || w.Body.String() != expected {
					t.Fatalf("discovery: %d %s want %s", w.Code, w.Body, expected)
				}
				want := []string{"", "old-1", "old-2", "old-3", ""}
				if partial {
					prefix := []string{""}
					if mode == "late slow page" {
						prefix = append(prefix, "old-1")
						want = slices.Insert(want, 1, "old-1")
					}
					if !slices.Equal(cursors(), prefix) {
						t.Fatalf("partial read consumed %v; want %v", cursors(), prefix)
					}
					if w := read(t.Context(), cursor); w.Code != http.StatusOK || w.Body.String() != "{\"complete\":true}\n" ||
						w.Header().Get(codexMessageDiscoveryCursor) != "" {
						t.Fatalf("slow continuation: %d %s", w.Code, w.Body)
					}
				}
				if !slices.Equal(cursors(), want) {
					t.Fatalf("one backfill across successful reads: %v", cursors())
				}
			}
			noSubmission()
			if memberCase || mode != "fast" && !partial {
				return
			}
			// A normal Send must refresh just the head after the backfill.
			warmPages := len(cursors())
			if singleSlow {
				f.wire.mu.Lock()
				nativePage := f.wire.discoveryPage
				f.wire.discoveryPage = func(cursor string) ([]any, any) {
					time.Sleep(350 * time.Millisecond)
					return nativePage(cursor)
				}
				f.wire.mu.Unlock()
			}
			w = send(planDeliveryID, "manual message")
			f.wire.mu.Lock()
			starts, queue := f.wire.starts, f.wire.queues
			f.wire.mu.Unlock()
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), planDeliveryID) || starts != 1 || queue != 0 {
				t.Fatalf("ordinary Send: %d %s, input=%d queue=%d, cursors=%v", w.Code, w.Body, starts, queue, cursors())
			}
			if !slices.Equal(cursors()[warmPages:], []string{""}) {
				t.Fatalf("Send must check the fresh head without another backfill: %v", cursors())
			}
			if singleSlow {
				again := request(t.Context(), http.MethodPost, strings.TrimSuffix(route, "/discovery"),
					fmt.Sprintf(`{"message":"manual message","clientUserMessageId":%q,"retry":true}`, planDeliveryID),
					f.s.config.BaseURL, "")
				f.wire.mu.Lock()
				inputs, nativeID, nativeText := f.wire.starts, f.wire.messageID, f.wire.message
				f.wire.mu.Unlock()
				if again.Code != http.StatusAccepted || again.Body.String() != w.Body.String() ||
					inputs != 1 || nativeID != planDeliveryID || nativeText != "manual message" {
					t.Fatalf("guarded receipt did not confirm the same original: HTTP=%d inputs=%d", again.Code, inputs)
				}
			}
			if reconnect {
				// Validate the exact receipt and confirm an identical request
				// does not issue the original a second time.
				again := send(planDeliveryID, "manual message")
				f.wire.mu.Lock()
				inputs, nativeID, nativeText := f.wire.starts, f.wire.messageID, f.wire.message
				f.wire.mu.Unlock()
				if again.Code != http.StatusAccepted || again.Body.String() != w.Body.String() ||
					inputs != 1 || nativeID != planDeliveryID || nativeText != "manual message" {
					t.Fatalf("reconnected original did not settle once: HTTP=%d inputs=%d", again.Code, inputs)
				}
			}
			t.Logf("%s: four backfill pages, one stability page, one Send head page, one native input", mode)
		})
	}
}

type boundSendClient struct {
	*boundRecoveryTestCodex
	sends []string
}

func (c *boundSendClient) Send(_ context.Context, thread, text, id, action string) (codex.SendReceipt, error) {
	c.sends = append(c.sends, thread)
	return codex.SendReceipt{TurnID: "turn-1", ClientUserMessageID: id}, nil
}

func (c *boundSendClient) SendWithOptions(ctx context.Context, thread, text, id, action string, _ codex.TurnOptions) (codex.SendReceipt, error) {
	return c.Send(ctx, thread, text, id, action)
}

func TestCodexFreshSendAfterProviderSwitch(t *testing.T) {
	s, _, summary, _ := lifecycleBoundCaptureFixture(t)
	client := &boundSendClient{boundRecoveryTestCodex: s.config.Codex.(*boundRecoveryTestCodex)}
	s.config.Codex = client
	owner, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	send := func(conversation, thread string, want int) {
		t.Helper()
		body := `{"message":"fresh input","clientUserMessageId":"00000000-0000-4000-8000-000000000003","retry":false}`
		r := httptest.NewRequest(http.MethodPost, "/codex/conversations/"+conversation+"/message", strings.NewReader(body))
		r.Header.Set("Origin", s.config.BaseURL)
		r.Header.Set("X-Workspace-Worker-Condition", owner+"/"+thread)
		r.Header.Set(codexMessageDiscoveryCursor, "send")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("send to %s: got %d, want %d: %s", thread, w.Code, want, w.Body)
		}
	}
	send("example", "thread-1", http.StatusNotFound)
	send("example", "root-child", http.StatusAccepted)
	send("example~implementer0", "member-child", http.StatusNotFound)
	if err := s.recoveryStore().Update(t.Context(), summary.Slug, func(r *session.Recovery) error {
		r.ActiveThreads = []string{"member-child"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	send("example", "root-child", http.StatusNotFound)
	send("example~implementer0", "member-origin", http.StatusNotFound)
	send("example~implementer0", "member-child", http.StatusAccepted)
	if !slices.Equal(client.sends, []string{"root-child", "member-child"}) || len(client.native.calls) != 0 {
		t.Fatalf("sends=%v recovery=%v", client.sends, client.native.calls)
	}
}

func TestCodexFreshSendHTTP(t *testing.T) {
	const route = "/codex/conversations/example/message"
	f := newPlanDeliveryFixture(t)
	lock, err := session.LockRuntimeShared(f.s.config.AuthorityDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	lock.Close()
	summary, err := session.Find(f.s.config.Workspace, "example")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := monitorViewIdentity(summary)
	if err != nil {
		t.Fatal(err)
	}
	f.s.config.VerifyThread = f.client.VerifyThread
	if err := f.client.VerifyThread(t.Context(), "thread-1", f.wire.cwd); err != nil {
		t.Fatal(err)
	}
	var pages atomic.Int32
	f.wire.mu.Lock()
	f.wire.mode, f.wire.latest = "default", "completed-fixture"
	f.wire.expectedInput = "manual message"
	f.wire.writeMode()
	f.wire.discoveryPage = func(string) ([]any, any) {
		pages.Add(1)
		return []any{map[string]any{"turnId": "completed-fixture", "item": map[string]any{
			"id": "unrelated-fixture-item", "type": "assistantMessage",
		}}}, nil
	}
	f.wire.mu.Unlock()
	handler := f.s.Handler()
	request := func(method, path, mode, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(t.Context())
		r.Header.Set("Origin", f.s.config.BaseURL)
		if mode != "legacy" {
			r.Header.Set("X-Workspace-Worker-Condition", owner+"/thread-1")
		}
		if mode != "" && mode != "legacy" {
			r.Header.Set(codexMessageDiscoveryCursor, mode)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		return out
	}
	offeredAt := time.Now()
	offered := request(http.MethodGet, route+"/discovery", "fresh", "")
	offeredIn := time.Since(offeredAt)
	var offer struct {
		ClientUserMessageIDs []string `json:"clientUserMessageIds"`
	}
	if offered.Code != http.StatusOK || json.Unmarshal(offered.Body.Bytes(), &offer) != nil ||
		(len(offer.ClientUserMessageIDs) != 20 || !validPreparationID(offer.ClientUserMessageIDs[0])) || pages.Load() != 0 {
		t.Fatalf("first-use offer must return a canonical ID before any native item page: status=%d offered=%t pages=%d",
			offered.Code, len(offer.ClientUserMessageIDs) > 0, pages.Load())
	}
	f.wire.mu.Lock()
	if f.wire.starts != 0 || f.wire.resumes != 0 || f.wire.queues != 0 {
		f.wire.mu.Unlock()
		t.Fatal("ID allocation entered a writer")
	}
	f.wire.mu.Unlock()
	body := func(id string, retry bool) string {
		return fmt.Sprintf(`{"message":"manual message","clientUserMessageId":%q,"retry":%t}`, id, retry)
	}
	id := offer.ClientUserMessageIDs[0]
	postedAt := time.Now()
	sent := request(http.MethodPost, route, "send", body(id, false))
	postedIn := time.Since(postedAt)
	if sent.Code != http.StatusAccepted || pages.Load() != 0 {
		t.Fatalf("fresh send: status=%d pages=%d", sent.Code, pages.Load())
	}
	recovered := request(http.MethodPost, route, "", body(id, true))
	f.wire.mu.Lock()
	inputs, nativeID := f.wire.starts, f.wire.messageID
	f.wire.mu.Unlock()
	if recovered.Code != http.StatusAccepted || sent.Body.String() != recovered.Body.String() ||
		inputs != 1 || nativeID != id {
		t.Fatalf("receipt recovery: status=%d writes=%d", recovered.Code, inputs)
	}
	t.Logf("offer=%s HTTP accepted=%s inputs=%d", offeredIn.Round(time.Microsecond), postedIn.Round(time.Microsecond), inputs)

	// A browser can spend a sibling through a legacy entry. Even after ACK
	// retires its local row, that UUID cannot gain fresh admission.
	legacyID := offer.ClientUserMessageIDs[1]
	if used := request(http.MethodPost, route, "legacy", body(legacyID, false)); used.Code != http.StatusAccepted {
		t.Fatalf("legacy send: status=%d", used.Code)
	}
	f.wire.mu.Lock()
	actual := slices.Clone(f.wire.items)
	f.wire.discoveryPage = func(string) ([]any, any) {
		pages.Add(1)
		return actual, nil
	}
	f.wire.mu.Unlock()
	digest := sha256.Sum256([]byte("manual message"))
	confirmed, err := f.client.AcknowledgeSends(t.Context(), "thread-1", []codex.SendAcknowledgement{
		{ClientUserMessageID: legacyID, Digest: hex.EncodeToString(digest[:])},
	})
	if err != nil || len(confirmed) != 1 || confirmed[0] != legacyID {
		t.Fatalf("acknowledging the earlier input: %v", err)
	}
	previousReads := pages.Load()
	request(http.MethodPost, route, "send", body(legacyID, false))
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	if f.wire.starts != 2 || pages.Load() <= previousReads {
		t.Fatalf("spent ID did not use guarded history: starts=%d pages=%d", f.wire.starts, pages.Load()-previousReads)
	}
}
