package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
)

func TestCodexMessageDiscoveryHTTP(t *testing.T) {
	const route = "/codex/conversations/example/message/discovery"
	for _, mode := range []string{"cold Send", "fast", "slow", "late authority loss", "canceled"} {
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
			request := func(ctx context.Context, method, path, body, origin string, conditions ...string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				for _, value := range conditions {
					r.Header.Add("X-Workspace-Worker-Condition", value)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				return w
			}
			condition := owner + "/thread-1"
			read := func(ctx context.Context) *httptest.ResponseRecorder {
				return request(ctx, http.MethodGet, route, "", f.s.config.BaseURL, condition)
			}
			send := func() *httptest.ResponseRecorder {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				return request(ctx, http.MethodPost, strings.TrimSuffix(route, "/discovery"),
					fmt.Sprintf(`{"message":"manual message","clientUserMessageId":%q,"retry":false}`, planDeliveryID), f.s.config.BaseURL)
			}
			page := request(t.Context(), http.MethodGet, "/example/", "", "")
			if page.Code != http.StatusOK || strings.Contains(page.Body.String(), "data-codex-message-discovery") != f.client.SupportsMessageDiscovery() {
				t.Fatalf("page advertised the wrong serving pair: %d", page.Code)
			}
			if !f.client.SupportsMessageDiscovery() {
				if w := read(t.Context()); w.Code != http.StatusNotFound {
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
			if mode == "slow" {
				budget = 4100 * time.Millisecond
			}
			ctx, stop := context.WithTimeout(t.Context(), budget)
			defer stop()
			f.wire.mu.Lock()
			f.wire.discoveryPage = func(cursor string) ([]any, any) {
				pageMu.Lock()
				seen = append(seen, cursor)
				first := len(seen) == 1
				pageMu.Unlock()
				if first && mode != "cold Send" {
					// Withdrawal can take the runtime while the read is on the wire.
					exclusive, err := session.LockRuntimeExclusive(f.s.config.AuthorityDir, "example")
					if err != nil {
						t.Error("discovery held runtime ownership during native paging", err)
					} else {
						defer exclusive.Close()
					}
					if mode == "late authority loss" {
						if err := os.Remove(filepath.Join(f.s.config.AuthorityDir, "example.json")); err != nil {
							t.Error(err)
						}
					}
					if mode == "canceled" {
						stop()
					}
				}
				if mode == "slow" {
					time.Sleep(650 * time.Millisecond)
				} else if mode == "fast" || mode == "cold Send" {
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
					w := request(t.Context(), tc.method, tc.path, tc.body, tc.origin, tc.conditions...)
					if w.Code != tc.status {
						t.Fatalf("%s %s: %d want %d", tc.method, tc.path, w.Code, tc.status)
					}
				}
				if len(cursors()) != 0 {
					t.Fatal("invalid request reached the native item reader")
				}
			}
			if mode == "cold Send" {
				w := send()
				f.wire.mu.Lock()
				starts, resumes, queue := f.wire.starts, f.wire.resumes, f.wire.queues
				f.wire.mu.Unlock()
				if w.Code != http.StatusServiceUnavailable || len(cursors()) == 0 || starts != 0 || resumes != 0 || queue != 0 {
					t.Fatalf("cold Send did not expire while reading: %d %s, input=%d resume=%d queue=%d, cursors=%v",
						w.Code, w.Body, starts, resumes, queue, cursors())
				}
				return
			}
			w := read(ctx)
			stop()
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("discovery response is cacheable")
			}
			switch mode {
			case "canceled":
				if w.Code != http.StatusServiceUnavailable {
					t.Fatalf("canceled discovery: %d %s", w.Code, w.Body)
				}
			case "late authority loss":
				if w.Code != http.StatusPreconditionFailed {
					t.Fatalf("late authority loss: %d %s", w.Code, w.Body)
				}
			case "slow", "fast":
				expected := "{\"complete\":true}\n"
				if mode == "slow" {
					expected = "{\"complete\":false}\n"
				}
				if w.Code != http.StatusOK || w.Body.String() != expected {
					t.Fatalf("discovery: %d %s want %s", w.Code, w.Body, expected)
				}
				if mode == "slow" {
					if !slices.Equal(cursors(), []string{""}) {
						t.Fatalf("slow step consumed %v", cursors())
					}
					if w := read(t.Context()); w.Code != http.StatusOK || w.Body.String() != "{\"complete\":true}\n" {
						t.Fatalf("slow continuation: %d %s", w.Code, w.Body)
					}
				}
				if !slices.Equal(cursors(), []string{"", "old-1", "old-2", "old-3", ""}) {
					t.Fatalf("one backfill across successful reads: %v", cursors())
				}
			}
			f.wire.mu.Lock()
			loads, starts, resumes, queue := f.wire.loads, f.wire.starts, f.wire.resumes, f.wire.queues
			f.wire.mu.Unlock()
			if _, err := os.Stat(f.ledger); !errors.Is(err, os.ErrNotExist) || loads != 0 || starts != 0 || resumes != 0 || queue != 0 {
				t.Fatalf("discovery had submission effects: storage=%v load=%d send=%d resume=%d queue=%d", err, loads, starts, resumes, queue)
			}
			if mode != "fast" && mode != "slow" {
				return
			}
			// A normal Send must refresh the native head; the final request
			// can only complete within its budget if it reuses the full fill.
			w = send()
			f.wire.mu.Lock()
			starts, queue = f.wire.starts, f.wire.queues
			f.wire.mu.Unlock()
			if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), planDeliveryID) || starts != 1 || queue != 0 {
				t.Fatalf("ordinary Send: %d %s, input=%d queue=%d, cursors=%v", w.Code, w.Body, starts, queue, cursors())
			}
			if !slices.Equal(cursors()[5:], []string{""}) {
				t.Fatalf("Send must check the fresh head without another backfill: %v", cursors())
			}
			t.Logf("%s: four backfill pages, one stability page, one Send head page, one native input", mode)
		})
	}
}
