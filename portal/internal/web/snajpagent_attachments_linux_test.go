package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestProtectedAttachmentHTTPLostReply(t *testing.T) {
	peer := newSnajpagentCompositionPeer()
	// Use a real same-UID mount view for path visibility. The protocol is
	// still the existing scripted original native endpoint.
	peer.owner.PID = int32(os.Getpid())
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
	grant := f.server.snajpagentHistory.services.protected
	allowUpload, allowDownload, allowRecovery := true, true, true
	check := func(allow *bool) func(context.Context) error {
		return func(ctx context.Context) error {
			if !*allow {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
	}
	grant.checkUpload = check(&allowUpload)
	grant.checkFileDownload = check(&allowDownload)
	grant.checkFileRecovery = check(&allowRecovery)
	scope := f.directLanding(t)
	frontier := f.newestFrontier(t, scope)
	base := "/uploads/s-" + f.audience.receipt.Slug
	request := func(method, suffix, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), method, f.config.BaseURL+base+suffix, strings.NewReader(body))
		r.Header.Set("Origin", f.config.BaseURL)
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		f.server.Handler().ServeHTTP(w, r)
		return w
	}
	scoped := map[string]string{snajpagentConversationScopeHeader: scope}
	if w := request(http.MethodGet, "", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unscoped upload listing: %d", w.Code)
	}
	if w := request(http.MethodGet, "", "", scoped); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"files":[]`) {
		t.Fatalf("empty scoped upload listing: %d %s", w.Code, w.Body)
	}
	payload := "original attachment"
	w := request(http.MethodPost, "", fmt.Sprintf(`{"clientId":"00000000-0000-4000-8000-000000000057","name":"readme.txt","size":%d}`, len(payload)), scoped)
	var file conversation.Upload
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &file) != nil || file.ID == "" {
		t.Fatalf("create upload: %d %s", w.Code, w.Body)
	}
	headers := map[string]string{snajpagentConversationScopeHeader: scope, "Upload-Offset": "0", "Upload-Checksum": planDigest(payload)}
	if w := request(http.MethodPatch, "/"+file.ID, payload, headers); w.Code != http.StatusOK {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodPost, "/"+file.ID, "", scoped); w.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", w.Code, w.Body)
	}
	contentURL := "/" + file.ID + "/content?conversationScope=" + scope
	allowDownload = false
	if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusNotFound || bytes.Contains(w.Body.Bytes(), []byte(payload)) {
		t.Fatalf("upload authority granted download: %d %s", w.Code, w.Body)
	}
	allowDownload = true
	if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusOK || w.Body.String() != payload ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}

	const attempt = "00000000-0000-4000-8000-000000000058"
	post := func(caption, id string, retry bool) *protectedHistoryResponse {
		body, err := json.Marshal(map[string]any{"clientUserMessageId": attempt, "message": caption, "attachmentIds": []string{id}, "retry": retry})
		if err != nil {
			t.Fatal(err)
		}
		return f.post(t, scope, frontier, string(body), nil, nil)
	}
	if w := post("/retry", file.ID, false); w.Code == http.StatusAccepted || f.pins.Load() != 0 || f.connects.Load() != 0 {
		t.Fatalf("command-like caption reached native Send: %d", w.Code)
	}
	var proved snajpagentDirectFixture
	f.peer = func(w *initialInputWirePeer) error {
		// Compare the native prompt against the catalog's actual frozen
		// wire, with no second claim or re-render in the test.
		path := filepath.Join(f.server.uploadStore.Directory, "files", file.ID, "file.txt")
		wire, err := f.readAttachmentWire(attempt)
		if err != nil {
			return err
		}
		if !strings.Contains(wire, path) || !strings.Contains(wire, file.Name) {
			return fmt.Errorf("generated wire did not contain the exact file reference")
		}
		proved, err = f.directFixture(wire).acceptWebSubmit(w)
		return err // Close after the frame, leaving native delivery uncertain.
	}
	sent := post("", file.ID, false)
	awaitInitialInputPeer(t, f.done)
	if sent.Code != http.StatusConflict || proved.claim.RequestID == "" || f.pins.Load() != 1 || f.connects.Load() != 1 {
		t.Fatalf("file-only Send: %d %s", sent.Code, sent.Body)
	}
	if err := os.Remove(filepath.Join(f.server.uploadStore.Directory, "files", file.ID, "file.txt")); err != nil {
		t.Fatal(err)
	}
	allowUpload = false
	f.send.Store(false)
	allowRecovery = false
	if w := post("", file.ID, true); w.Code == http.StatusAccepted || f.connects.Load() != 1 {
		t.Fatalf("withdrawn recovery: %d %s", w.Code, w.Body)
	}
	allowRecovery = true
	if w := post("different caption", file.ID, true); w.Code == http.StatusAccepted || f.connects.Load() != 1 {
		t.Fatalf("changed caption recovered: %d %s", w.Code, w.Body)
	}
	f.peer = func(w *initialInputWirePeer) error {
		if err := w.expect(initialInputFrame{"type": "receipt", "id": proved.claim.RequestID}); err != nil {
			return err
		}
		if err := w.reply(proved.reply(sessionview.Committed, proved.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	sent = post("", file.ID, true)
	awaitInitialInputPeer(t, f.done)
	if sent.Code != http.StatusAccepted || !strings.Contains(sent.Body.String(), attempt) || f.pins.Load() != 1 || f.connects.Load() != 2 {
		t.Fatalf("passive attachment lookup: %d %s", sent.Code, sent.Body)
	}
}

func (f *protectedDirectHTTPFixture) readAttachmentWire(attempt string) (string, error) {
	// The catalog is authoritative for the generated path and wire. Read
	// the retained test fixture independently of the delivery code.
	raw, err := os.ReadFile(filepath.Join(f.server.uploadStore.Directory, "catalog.json"))
	if err != nil {
		return "", err
	}
	var data struct {
		Submissions map[string]struct {
			Attempt string
			Kind    string
			Wire    string
		}
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", err
	}
	for _, sub := range data.Submissions {
		if sub.Kind == "send" && (attempt == "" || sub.Attempt == attempt) {
			return sub.Wire, nil
		}
	}
	return "", inputdelivery.ErrNotFound
}

func TestProtectedAttachmentMountedBrowser(t *testing.T) {
	if os.Getenv("PORTAL_BROWSER_TEST") != "1" {
		t.Skip("set PORTAL_BROWSER_TEST=1 to run mounted attachment delivery")
	}
	host := newSnajpagentCompositionPeer()
	host.owner.PID = int32(os.Getpid())
	web := httptest.NewUnstartedServer(nil)
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, host)
	f.config.BaseURL = "https://" + web.Listener.Addr().String()
	f.reopenDirect(t)
	permissions := f.server.snajpagentHistory.services.protected
	permissions.checkUpload = func(ctx context.Context) error { return ctx.Err() }
	permissions.checkFileRecovery = func(ctx context.Context) error { return ctx.Err() }

	f.directLanding(t)

	submissions := make(chan snajpagentDirectFixture, 1)
	var cases atomic.Int32
	f.peer = func(peer *initialInputWirePeer) error {
		switch cases.Add(1) {
		case 1:
			wire, err := f.readAttachmentWire("")
			if err != nil {
				return err
			}
			proved, err := f.directFixture(wire).acceptWebSubmit(peer)
			if err == nil {
				submissions <- proved
				f.send.Store(false)
			}
			return err
		case 2:
			select {
			case proved := <-submissions:
				if err := peer.exchange(initialInputFrame{"type": "receipt", "id": proved.claim.RequestID},
					proved.reply(sessionview.Committed, proved.intent.Frontier.Sequence+1, "input_received")); err != nil {
					return err
				}
				return peer.closed()
			default:
				return fmt.Errorf("passive recovery ran before the original frame")
			}
		default:
			return fmt.Errorf("unexpected native attachment connection")
		}
	}
	web.Config.Handler = f.server.Handler()
	web.StartTLS()
	defer web.Close()
	cmd := exec.CommandContext(t.Context(), "node", "paging_browser_live_test.cjs", web.URL, f.audience.receipt.Slug, "direct-files")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mounted attachment delivery: %v\n%s", err, output)
	}
	t.Log(string(output))
	web.Close()
	if f.done == nil || f.pins.Load() != 1 || cases.Load() != 2 {
		t.Fatal("mounted delivery did not use exactly one send and one passive contact")
	}
	awaitInitialInputPeer(t, f.done)
}
