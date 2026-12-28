package web

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

func TestSnajpagentScopeRecoveryBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run mounted scope recovery")
	}
	t.Run("lead", func(t *testing.T) {
		web := httptest.NewUnstartedServer(nil)
		f := newProtectedDirectHTTPFixture(t, true)
		f.config.BaseURL = "https://" + web.Listener.Addr().String()
		f.reopenDirect(t)
		pairedAttachmentFixture(t, f)
		pair := f.server.config.SnajpagentNew.PairedWriter
		pair.CheckDirectUpload = func(ctx context.Context) error { return ctx.Err() }
		runSnajpagentScopeRecoveryBrowser(t, web, f.server, f.audience.receipt.Slug, "lead")
	})
	t.Run("update", func(t *testing.T) {
		web := httptest.NewUnstartedServer(nil)
		f := newProtectedDirectHTTPFixture(t, true)
		f.config.BaseURL = "https://" + web.Listener.Addr().String()
		f.reopenDirect(t)
		runSnajpagentScopeRecoveryBrowser(t, web, f.server, f.audience.receipt.Slug, "update")
	})
	t.Run("member", func(t *testing.T) {
		web := httptest.NewUnstartedServer(nil)
		f := protectedMemberLandingFixture(t)
		f.server.config.BaseURL = "https://" + web.Listener.Addr().String()
		runSnajpagentScopeRecoveryBrowser(t, web, f.server, f.audience.receipt.Slug, "member")
	})
}

func runSnajpagentScopeRecoveryBrowser(t *testing.T, web *httptest.Server, server *Server, slug, mode string) {
	t.Helper()
	portal := server.Handler()
	var fixture sync.RWMutex
	denyLanding := false
	web.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/fixture/") {
			fixture.Lock()
			defer fixture.Unlock()
			runtime := server.snajpagentHistory
			switch r.URL.Path {
			case "/fixture/restart":
				// Reproduce a new portal's empty grant map and fresh key under
				// a gate that excludes all fixture requests.
				runtime.clearHistoryGrants(0, false)
				if _, err := rand.Read(runtime.key[:]); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			case "/fixture/deny":
				runtime.clearHistoryGrants(0, false)
				denyLanding = true
			default:
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fixture.RLock()
		defer fixture.RUnlock()
		if denyLanding && r.URL.Path == "/"+slug+"/" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		portal.ServeHTTP(w, r)
	})
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "scope_recovery_browser_test.cjs", web.URL, slug, mode)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mounted scope recovery: %v\n%s", err, output)
	}
}
