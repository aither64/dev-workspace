package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

func TestProtectedAttachmentHTTPLostReply(t *testing.T) {
	checkProtectedAttachmentHTTPLostReply(t, false, false, false)
}

func TestPairedProtectedAttachmentHTTPLostReply(t *testing.T) {
	checkProtectedAttachmentHTTPLostReply(t, true, false, false)
}

func TestRetainedPairedProtectedAttachmentHTTPLostReply(t *testing.T) {
	checkProtectedAttachmentHTTPLostReply(t, true, false, true)
}

func TestPairedOriginalProtectedAttachmentHTTPLostReply(t *testing.T) {
	checkProtectedAttachmentHTTPLostReply(t, false, true, false)
}

func TestSnajpagentStagedFileLookup(t *testing.T) {
	const file = "00000000-0000-4000-8000-000000000057"
	const body = `{"retry":true,"message":"","clientUserMessageId":"00000000-0000-4000-8000-000000000058","attachmentIds":["` + file + `"]}`
	for _, sample := range []struct {
		name, body    string
		retry, lookup bool
	}{
		{"file lookup", body, true, true},
		{"explicit empty delivery", body[:len(body)-1] + `,"delivery":""}`, true, true},
		{"fresh Send", strings.Replace(body, "true", "false", 1), false, false},
		{"text retry", directHTTPBody(true), true, false},
		{"invalid ID", strings.Replace(body, file, "bad-id", 1), true, false},
		{"duplicate ID", strings.Replace(body, file, file+`","`+file, 1), true, false},
		{"duplicate retry", body[:len(body)-1] + `,"retry":false}`, true, false},
		{"duplicate files", body[:len(body)-1] + `,"attachmentIds":[]}`, true, false},
		{"delivery", body[:len(body)-1] + `,"delivery":"followUp"}`, true, false},
		{"unknown field", body[:len(body)-1] + `,"queue":true}`, true, false},
		{"truncated", body[:len(body)-1], true, false},
		{"trailing body", body + `{}`, true, false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			retry, fields := snajpagentStagedDirectFields([]byte(sample.body), false)
			lookup := retry && snajpagentStagedFileLookup(fields)
			if retry != sample.retry || lookup != sample.lookup {
				t.Fatalf("staged retry = %t, file lookup = %t", retry, lookup)
			}
		})
	}
}

func TestPairedProtectedAttachmentDestinationWait(t *testing.T) {
	for _, writer := range []string{"paired", "original"} {
		t.Run(writer, func(t *testing.T) {
			testProtectedAttachmentDestinationWait(t, writer == "paired")
		})
	}
}

func testProtectedAttachmentDestinationWait(t *testing.T, paired bool) {
	t.Helper()
	f := newProtectedDirectHTTPFixture(t, true)
	services := f.server.snajpagentHistory.services.protected
	var uploadAllowed, downloadAllowed atomic.Bool
	uploadAllowed.Store(true)
	downloadAllowed.Store(true)
	checkUpload := func(ctx context.Context) error {
		if !uploadAllowed.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	checkDownload := func(ctx context.Context) error {
		if !downloadAllowed.Load() {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	var continuity *atomic.Bool
	if paired {
		continuity = pairedAttachmentFixture(t, f)
		pair := f.server.config.SnajpagentNew.PairedWriter
		pair.CheckDirectUpload = checkUpload
		pair.CheckFileDownload = checkDownload
	} else {
		services.checkUpload = checkUpload
		services.checkFileDownload = checkDownload
	}
	services.turns = true
	scope := f.directLanding(t)
	base := f.config.BaseURL + "/uploads/s-" + f.audience.receipt.Slug
	payload := "original attachment"
	callScoped := func(ctx context.Context, method, suffix, body, requestScope string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, base+suffix, strings.NewReader(body))
		req.Header.Set("Origin", f.config.BaseURL)
		if !strings.HasSuffix(req.URL.Path, "/content") {
			req.Header.Set(snajpagentConversationScopeHeader, requestScope)
		}
		if method == http.MethodPatch {
			req.Header.Set("Upload-Offset", "0")
			req.Header.Set("Upload-Checksum", planDigest(body))
		}
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, req)
		return w
	}
	call := func(ctx context.Context, method, suffix, body string) *httptest.ResponseRecorder {
		return callScoped(ctx, method, suffix, body, scope)
	}
	upload := func(t *testing.T, w *httptest.ResponseRecorder, status int) conversation.Upload {
		t.Helper()
		var file conversation.Upload
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &file) != nil || file.ID == "" {
			t.Fatalf("upload status = %d, want %d", w.Code, status)
		}
		return file
	}
	stage := func(t *testing.T) string {
		t.Helper()
		body := fmt.Sprintf(`{"clientId":%q,"name":"readme.txt","size":%d}`, uuid.NewString(), len(payload))
		file := upload(t, call(t.Context(), http.MethodPost, "", body), http.StatusCreated)
		path := "/" + file.ID
		upload(t, call(t.Context(), http.MethodPatch, path, payload), http.StatusOK)
		return path
	}
	checkState := func(t *testing.T, path, state string, file conversation.Upload) {
		t.Helper()
		if "/"+file.ID != path || file.State != state || file.Offset != int64(len(payload)) ||
			state == "uploading" && (len(file.Checksums) != 1 || file.Checksums[0] != planDigest(payload)) {
			t.Fatalf("want same %s file at its full offset", state)
		}
	}
	lockDestination := func(t *testing.T) func() {
		t.Helper()
		lead, err := f.server.openProtectedHistoryLead(t.Context(), f.audience.receipt)
		if err != nil {
			t.Fatal(err)
		}
		unlock, err := lead.lockDeliveryDestination(t.Context(), f.server, lead.audience.handle.Conversation)
		if err != nil {
			lead.release()
			t.Fatal(err)
		}
		return sync.OnceFunc(func() { unlock(); lead.release() })
	}
	t.Run("collection yields to a transition", func(t *testing.T) {
		_, release, err := f.server.acquireTransition(unix.LOCK_EX | unix.LOCK_NB)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if got := call(t.Context(), http.MethodGet, "", "").Code; got != http.StatusLocked {
			t.Fatalf("collection during transition status = %d, want %d", got, http.StatusLocked)
		}
		if got := callScoped(t.Context(), http.MethodGet, "", "", strings.Repeat("0", 64)).Code; got != http.StatusNotFound {
			t.Fatalf("wrong scope during transition status = %d", got)
		}
	})
	t.Run("collection contention preserves staged file", func(t *testing.T) {
		path := stage(t)
		checkState(t, path, "ready", upload(t, call(t.Context(), http.MethodPost, path, ""), http.StatusOK))
		release := lockDestination(t)
		defer release()
		if got := call(t.Context(), http.MethodGet, "", "").Code; got != http.StatusLocked {
			t.Fatalf("busy collection status = %d, want %d", got, http.StatusLocked)
		}
		if got := callScoped(t.Context(), http.MethodGet, "", "", strings.Repeat("0", 64)).Code; got != http.StatusNotFound {
			t.Fatalf("wrong scope during contention status = %d", got)
		}
		release()
		var listing struct{ Files []conversation.Upload }
		w := call(t.Context(), http.MethodGet, "", "")
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listing) != nil {
			t.Fatalf("recovered collection status = %d", w.Code)
		}
		found := 0
		for _, file := range listing.Files {
			if "/"+file.ID == path {
				checkState(t, path, "ready", file)
				found++
			}
		}
		if found != 1 {
			t.Fatalf("original staged file occurrence count = %d", found)
		}
		uploadAllowed.Store(false)
		defer uploadAllowed.Store(true)
		if got := call(t.Context(), http.MethodGet, "", "").Code; got != http.StatusNotFound {
			t.Fatalf("denied collection status = %d", got)
		}
	})
	t.Run("other requests keep short wait", func(t *testing.T) {
		path := stage(t)
		type uploadRequest struct{ method, suffix string }
		requests := []uploadRequest{
			{http.MethodPost, ""}, {http.MethodGet, path},
			{http.MethodPatch, path}, {http.MethodPost, "/not-an-upload-id"},
		}
		if !paired {
			ready := stage(t)
			checkState(t, ready, "ready", upload(t, call(t.Context(), http.MethodPost, ready, ""), http.StatusOK))
			requests = []uploadRequest{
				{http.MethodPost, path}, {http.MethodGet, ready + "/content?conversationScope=" + scope},
			}
		}
		release := lockDestination(t)
		defer release()
		for _, request := range requests {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			got := call(ctx, request.method, request.suffix, payload).Code
			expired := ctx.Err() != nil
			cancel()
			if got != http.StatusNotFound || expired {
				t.Fatalf("%s outside Complete exceeded short wait or admitted: %d", request.method, got)
			}
		}
	})
	if !paired {
		return
	}

	withActivity := func(t *testing.T, request func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		services.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
			return ctx.Err()
		}
		defer func() { services.admitStop = nil }()
		entered, resume := make(chan struct{}), make(chan struct{})
		f.peer = func(peer *initialInputWirePeer) error {
			close(entered)
			<-resume
			if err := peer.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
				"seq": 70, "end": 7000, "schema": 4, "sha256": planDigest("70"), "active": false,
				"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
				"managed_new_off_v1": 1,
			}}); err != nil {
				return err
			}
			return peer.closed()
		}
		activity := make(chan *protectedHistoryResponse, 1)
		before := f.connects.Load()
		go func() {
			activity <- f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", scope, nil)
		}()
		select {
		case <-entered:
		case <-time.After(snajpagentSnapshotTimeout):
			close(resume)
			<-activity
			t.Fatal("Activity did not reach its native observation")
		}
		// Release a normal Activity sample after the former Complete budget.
		time.AfterFunc(350*time.Millisecond, func() { close(resume) })
		w := request()
		read := <-activity
		awaitInitialInputPeer(t, f.done)
		if read.Code != http.StatusOK || f.connects.Load() != before+1 {
			t.Fatalf("Activity status = %d, native contacts = %d", read.Code, f.connects.Load()-before)
		}
		return w
	}
	t.Run("first Complete during mounted Activity", func(t *testing.T) {
		path := stage(t)
		w := withActivity(t, func() *httptest.ResponseRecorder {
			return call(t.Context(), http.MethodPost, path, "")
		})
		checkState(t, path, "ready", upload(t, w, http.StatusOK))
		checkState(t, path, "ready", upload(t, call(t.Context(), http.MethodGet, path, ""), http.StatusOK))
	})
	t.Run("first download during mounted Activity with upload off", func(t *testing.T) {
		path := stage(t)
		checkState(t, path, "ready", upload(t, call(t.Context(), http.MethodPost, path, ""), http.StatusOK))
		uploadAllowed.Store(false)
		defer uploadAllowed.Store(true)
		continuity.Store(false)
		defer continuity.Store(true)
		download := path + "/content?conversationScope=" + scope
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := withActivity(t, func() *httptest.ResponseRecorder { return call(t.Context(), method, download, "") })
			if w.Code != http.StatusOK || w.Header().Get("Content-Length") != fmt.Sprint(len(payload)) ||
				!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("first %s content under Activity: status %d, want exact download metadata", method, w.Code)
			}
			if method == http.MethodGet && w.Body.String() != payload || method == http.MethodHead && w.Body.Len() != 0 {
				t.Fatalf("%s content returned wrong bytes", method)
			}
		}
	})

	t.Run("free destination and wrong ID", func(t *testing.T) {
		path := stage(t)
		if got := call(t.Context(), http.MethodPost, "/"+uuid.NewString(), "").Code; got != http.StatusNotFound {
			t.Fatalf("Complete admitted a missing ID: %d", got)
		}
		checkState(t, path, "uploading", upload(t, call(t.Context(), http.MethodGet, path, ""), http.StatusOK))
		checkState(t, path, "ready", upload(t, call(t.Context(), http.MethodPost, path, ""), http.StatusOK))
	})

	for _, earlier := range []bool{true, false} {
		name, timeout := "sustained contention", snajpagentSnapshotTimeout+time.Second
		if earlier {
			name, timeout = "earlier caller deadline", 350*time.Millisecond
		}
		t.Run(name, func(t *testing.T) {
			path := stage(t)
			release := lockDestination(t)
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			if got := call(ctx, http.MethodPost, path, "").Code; got != http.StatusNotFound || (ctx.Err() != nil) != earlier {
				t.Fatalf("Complete did not honor the first deadline: %d, %v", got, ctx.Err())
			}
			release()
			checkState(t, path, "uploading", upload(t, call(t.Context(), http.MethodGet, path, ""), http.StatusOK))
		})
	}

	for _, name := range []string{"upload withdrawal", "download withdrawal", "changed runtime custody"} {
		t.Run(name, func(t *testing.T) {
			path := stage(t)
			method, destination := http.MethodPost, path
			state := "uploading"
			if name == "download withdrawal" {
				checkState(t, path, "ready", upload(t, call(t.Context(), http.MethodPost, path, ""), http.StatusOK))
				method, destination = http.MethodGet, path+"/content?conversationScope="+scope
				state = "ready"
			}
			release := lockDestination(t)
			defer release()
			pair := f.server.config.SnajpagentNew.PairedWriter
			check := pair.Check
			defer func() { pair.Check = check }()
			opened := make(chan struct{})
			markOpened := sync.OnceFunc(func() { close(opened) })
			pair.Check = func(ctx context.Context) error {
				err := check(ctx)
				markOpened()
				return err
			}
			result := make(chan *httptest.ResponseRecorder, 1)
			ctx, cancel := context.WithTimeout(t.Context(), snajpagentSnapshotTimeout)
			defer cancel()
			go func() { result <- call(ctx, method, destination, "") }()
			select {
			case <-opened:
			case <-ctx.Done():
				<-result
				t.Fatal("Complete did not open the retained writer")
			}
			var restore func()
			switch name {
			case "upload withdrawal":
				uploadAllowed.Store(false)
				restore = func() { uploadAllowed.Store(true) }
			case "download withdrawal":
				downloadAllowed.Store(false)
				restore = func() { downloadAllowed.Store(true) }
			default:
				// Give the retained runtime lock a different named inode
				// while Complete is still waiting on the destination.
				lock := filepath.Join(f.server.config.AuthorityDir, f.audience.receipt.Slug+".lock")
				saved := lock + ".saved"
				if err := os.Rename(lock, saved); err != nil {
					t.Error(err)
				} else {
					if err := os.WriteFile(lock, nil, 0600); err != nil {
						t.Error(err)
					}
					restore = func() {
						if err := os.Rename(saved, lock); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			release()
			w := <-result
			if restore != nil {
				restore()
			}
			if w.Code != http.StatusNotFound || ctx.Err() != nil || bytes.Contains(w.Body.Bytes(), []byte(payload)) {
				t.Fatalf("file operation used admission obtained before %s: %d, %v", name, w.Code, ctx.Err())
			}
			checkState(t, path, state, upload(t, call(t.Context(), http.MethodGet, path, ""), http.StatusOK))
		})
	}
}

func pairedAttachmentFixture(t *testing.T, f *protectedDirectHTTPFixture) *atomic.Bool {
	t.Helper()
	runtime := t.TempDir()
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.Symlink(runtime, profile); err != nil {
		t.Fatal(err)
	}
	identity, err := readHostProfileIdentity(profile)
	if err != nil {
		t.Fatal(err)
	}
	var continuity atomic.Bool
	continuity.Store(true)
	f.server.config.PackageRoot, f.server.config.HostProfile, f.server.hostProfile = runtime, profile, identity
	f.server.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{
		PackageRoot: f.config.PackageRoot,
		Check:       func(ctx context.Context) error { return ctx.Err() },
		Fresh:       func(context.Context) (func(), error) { return nil, sessionlaunch.ErrHeld },
		CheckFileContinuity: func(ctx context.Context) error {
			if !continuity.Load() {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}}
	return &continuity
}

func pairOriginalAttachmentFixture(t *testing.T, f *protectedDirectHTTPFixture) {
	t.Helper()
	unexpected := func(context.Context) error {
		t.Error("original writer reached the paired file callback")
		return sessionlaunch.ErrHeld
	}
	f.server.config.SnajpagentNew = &SnajpagentNewServices{PairedWriter: &SnajpagentPairedWriter{
		PackageRoot:         t.TempDir(),
		Check:               func(ctx context.Context) error { return ctx.Err() },
		CheckDirectUpload:   unexpected,
		CheckFileRecovery:   unexpected,
		CheckFileDownload:   unexpected,
		CheckFileContinuity: unexpected,
	}}
}

func TestPairedProtectedAttachmentHoldsOriginalWriter(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	services := f.server.snajpagentHistory.services.protected
	services.checkUpload = func(ctx context.Context) error { return ctx.Err() }
	pairOriginalAttachmentFixture(t, f)
	page := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if page.Code != http.StatusOK || grant == nil || !strings.Contains(page.Body.String(), `id="message-form"`) ||
		strings.Contains(page.Body.String(), `id="message-upload-controls"`) {
		t.Fatalf("original writer's text and file controls: %d", page.Code)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, f.config.BaseURL+"/uploads/s-"+f.audience.receipt.Slug,
		strings.NewReader(`{"clientId":"00000000-0000-4000-8000-000000000057","name":"readme.txt","size":1}`))
	r.Header.Set("Origin", f.config.BaseURL)
	r.Header.Set(snajpagentConversationScopeHeader, grant.scope)
	w := httptest.NewRecorder()
	f.server.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("original writer admitted staging: %d", w.Code)
	}
}

func checkProtectedAttachmentHTTPLostReply(t *testing.T, paired, pairOriginal, retainedPair bool) {
	t.Helper()
	peer := newSnajpagentCompositionPeer()
	// Use a real same-UID mount view for path visibility. The protocol is
	// still the existing scripted original native endpoint.
	peer.owner.PID = int32(os.Getpid())
	f := newProtectedDirectHTTPFixtureWithPeer(t, true, peer)
	var continuity *atomic.Bool
	var pair *SnajpagentPairedWriter
	if paired {
		continuity = pairedAttachmentFixture(t, f)
		installed := f.server.config.SnajpagentNew
		pair = installed.PairedWriter
		if retainedPair {
			installed.RetainedPairedWriter = pair
			unexpected := func(context.Context) error {
				t.Error("used the fresh writer for the retained conversation")
				return sessionlaunch.ErrHeld
			}
			installed.PairedWriter = &SnajpagentPairedWriter{
				PackageRoot: t.TempDir(), Check: unexpected, CheckFileContinuity: unexpected,
				CheckDirectUpload: unexpected, CheckFileRecovery: unexpected, CheckFileDownload: unexpected,
			}
		}
	}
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
	grant.turns = true
	downloadCheck := &grant.checkFileDownload
	if paired {
		pair.CheckDirectUpload = check(&allowUpload)
		pair.CheckFileRecovery = check(&allowRecovery)
		downloadCheck = &pair.CheckFileDownload
		// These must never authorize the paired writer after denial.
		unexpected := func(context.Context) error {
			t.Error("used the shared permission for the paired writer")
			return nil
		}
		grant.checkUpload, grant.checkFileDownload, grant.checkFileRecovery = unexpected, unexpected, unexpected
	} else {
		grant.checkUpload = check(&allowUpload)
		grant.checkFileRecovery = check(&allowRecovery)
	}
	*downloadCheck = check(&allowDownload)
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
	stage := func(clientID, payload string) conversation.Upload {
		t.Helper()
		w := request(http.MethodPost, "", fmt.Sprintf(`{"clientId":%q,"name":"readme.txt","size":%d}`, clientID, len(payload)), scoped)
		var file conversation.Upload
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &file) != nil || file.ID == "" {
			t.Fatalf("create upload: %d %s", w.Code, w.Body)
		}
		headers := map[string]string{snajpagentConversationScopeHeader: scope, "Upload-Offset": "0", "Upload-Checksum": planDigest(payload)}
		if w := request(http.MethodPatch, "/"+file.ID, payload, headers); w.Code != http.StatusOK {
			t.Fatalf("append: %d %s", w.Code, w.Body)
		}
		return file
	}
	payload := "original attachment"
	file := stage("00000000-0000-4000-8000-000000000057", payload)
	allowDownload = false
	w := request(http.MethodPost, "/"+file.ID, "", scoped)
	var completed conversation.Upload
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &completed) != nil ||
		completed.State != "ready" || completed.DownloadURL != "" || completed.DeleteURL == "" {
		t.Fatalf("completion controls should respect separate permissions: %d", w.Code)
	}
	contentURL := "/" + file.ID + "/content?conversationScope=" + scope
	checkListing := func(wantDownload bool) {
		t.Helper()
		w := request(http.MethodGet, "", "", scoped)
		var listed struct {
			Files []conversation.Upload `json:"files"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &listed) != nil || len(listed.Files) != 1 ||
			listed.Files[0].ID != file.ID || (listed.Files[0].DownloadURL != "") != wantDownload ||
			listed.Files[0].DeleteURL != "" {
			t.Fatalf("listing controls should respect separate permissions: %d", w.Code)
		}
		w = request(http.MethodGet, "/"+file.ID, "", scoped)
		var status conversation.Upload
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &status) != nil ||
			status.ID != file.ID || (status.DownloadURL != "") != wantDownload || status.DeleteURL != "" {
			t.Fatalf("status controls should respect separate permissions: %d", w.Code)
		}
	}
	checkListing(false)
	if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusNotFound || bytes.Contains(w.Body.Bytes(), []byte(payload)) {
		t.Fatalf("upload authority granted download: %d %s", w.Code, w.Body)
	}
	allowDownload = true
	checkListing(true)
	if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusOK || w.Body.String() != payload ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d %s", w.Code, w.Body)
	}

	t.Run("completed attachment", func(t *testing.T) {
		tracking := filepath.Join(f.config.Workspace, "work", f.audience.receipt.Slug)
		writeWebTrackingFiles(t, tracking, "complete")
		defer writeWebTrackingFiles(t, tracking, "active")
		if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusOK || w.Body.String() != payload {
			t.Fatalf("completed download status %d", w.Code)
		}
	})

	var unclaimed conversation.Upload
	if pairOriginal {
		staged := stage("00000000-0000-4000-8000-000000000060", "unclaimed attachment")
		w := request(http.MethodPost, "/"+staged.ID, "", scoped)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &unclaimed) != nil ||
			unclaimed.ID != staged.ID || unclaimed.State != "ready" {
			t.Fatalf("file-ID refusal fixture did not stage a ready unclaimed file: %d", w.Code)
		}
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
	if paired {
		continuity.Store(false)
		if w := post("", file.ID, false); w.Code == http.StatusAccepted || f.pins.Load() != 0 || f.connects.Load() != 0 {
			t.Fatalf("withdrawn writer proof reached native Send: %d", w.Code)
		}
		if w := request(http.MethodPost, "", `{"clientId":"00000000-0000-4000-8000-000000000059","name":"readme.txt","size":1}`, scoped); w.Code != http.StatusNotFound {
			t.Fatalf("withdrawn writer proof admitted a new upload: %d", w.Code)
		}
		if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusOK || w.Body.String() != payload {
			t.Fatalf("writer proof withdrawal broke authorized download: %d", w.Code)
		}
		continuity.Store(true)
		checks := 0
		pair.CheckDirectUpload = func(ctx context.Context) error {
			checks++
			// The three preparation checks cover admission, selection and
			// the claim. Withdraw when the delivery owner next checks issue.
			if checks > 3 {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		if w := post("", file.ID, false); w.Code == http.StatusAccepted || checks != 4 || f.pins.Load() != 0 || f.connects.Load() != 0 {
			t.Fatalf("upload withdrawal reached native issue: %d (%d grant checks)", w.Code, checks)
		}
		pair.CheckDirectUpload = check(&allowUpload)
	}
	var proved snajpagentDirectFixture
	reservedWire := make(chan string, 1)
	var sendContacts int32 = 1
	if paired {
		sendContacts = 2
	}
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
		if paired {
			if data, err := os.ReadFile(path); err != nil || string(data) != payload {
				return fmt.Errorf("pending attachment did not contain the original bytes: %v", err)
			}
			if f.connects.Load() == 1 {
				reservedWire <- wire
				if err := w.exchange(initialInputFrame{"type": "reserve"},
					initialInputFrame{"type": "error", "message": "session already has a controller or reservation"}); err != nil {
					return err
				}
				return w.closed()
			}
			select {
			case original := <-reservedWire:
				if wire != original {
					return errors.New("reservation recheck changed the original file wire")
				}
			default:
				return errors.New("reservation recheck did not observe the original file wire")
			}
		}
		expected := directAttachmentFixture(f, wire, path)
		proved, err = expected.acceptWebSubmit(w)
		return err // Close after the frame, leaving native delivery uncertain.
	}
	sent := post("", file.ID, false)
	awaitInitialInputPeer(t, f.done)
	if sent.Code != http.StatusConflict || proved.claim.RequestID == "" || f.pins.Load() != sendContacts ||
		f.connects.Load() != sendContacts || sent.Header().Get(snajpagentSendRenewalHeader) != "" {
		t.Fatalf("file-only Send: %d %s", sent.Code, sent.Body)
	}
	if pairOriginal {
		// These files were staged before pairing. The first has an issued
		// receipt, while the other can test denial of a genuinely fresh claim.
		pairOriginalAttachmentFixture(t, f)
		frontier = f.newestFrontier(t, scope)
		const denied = "00000000-0000-4000-8000-000000000061"
		body := fmt.Sprintf(`{"clientUserMessageId":%q,"message":"Do not send this caption alone","attachmentIds":[%q]}`, denied, unclaimed.ID)
		w := f.post(t, scope, frontier, body, nil, nil)
		if w.Code < 400 || f.pins.Load() != 1 || f.connects.Load() != 1 {
			t.Fatalf("fresh original-writer file Send reached issue: status=%d", w.Code)
		}
		if _, err := f.readAttachmentWire(denied); !errors.Is(err, inputdelivery.ErrNotFound) {
			t.Fatalf("refused file Send left an upload claim: %v", err)
		}
		ref := f.audience.handle.Conversation
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			key := inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
				Member: ref.Member, Conversation: ref.Incarnation, ExternalID: denied}
			if _, err := store.Load(t.Context(), key); !errors.Is(err, inputdelivery.ErrNotFound) {
				return fmt.Errorf("refused file Send left a delivery row: %v", err)
			}
			return nil
		})

		allowUpload = false
		allowDownload = false
		if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusNotFound {
			t.Fatalf("withdrawn original download grant allowed content: %d", w.Code)
		}
		allowDownload = true
		if w := request(http.MethodGet, contentURL, "", nil); w.Code != http.StatusOK || w.Body.String() != payload {
			t.Fatalf("separate original download grant held the accepted file: %d", w.Code)
		}
	}
	// Only the protected producer's caption is shown. A proved submitted
	// input can resolve the saved file claim before a lost reply is recovered.
	f.send.Store(false)
	open := grant.open
	digest := proved.intent.Files.PrivateInputSHA256
	seq := proved.intent.Frontier.Sequence + 1
	grant.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pin, err := open(ctx, pool, req)
		if err != nil {
			return pin, err
		}
		pin.bound = history.Watermark{Sequence: seq + 5, End: 5000, SHA256: strings.Repeat("a", 64)}
		pin.source = protectedHistorySourceFunc(func(_ context.Context, read history.PageRequest) (history.NativePage, error) {
			return history.NativePage{Target: read.Target, Watermark: pin.bound, Rows: []history.Row{{
				ID: fmt.Sprintf("event/%d/input_received", seq), Role: "user", Text: "", TurnID: strings.Repeat("c", 32),
				TurnStatus: "interrupted", Input: history.ProtectedTurnInput{
					Sequence: seq, Request: proved.claim.RequestID, PrivateInputSHA256: digest,
				},
			}}}, nil
		})
		return pin, nil
	}
	checkPage := func(wantFiles bool) {
		t.Helper()
		w := f.mountedRequest(t, f.path, scope, nil)
		var transcript backend.TranscriptPage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &transcript) != nil || len(transcript.Entries) != 1 {
			t.Fatalf("protected attachment page: %d %s", w.Code, w.Body)
		}
		entry := transcript.Entries[0]
		if entry.Text != "" || strings.Contains(w.Body.String(), "Attached local files") ||
			strings.Contains(w.Body.String(), f.server.uploadStore.Directory) ||
			strings.Contains(w.Body.String(), proved.claim.RequestID) || strings.Contains(w.Body.String(), digest) ||
			(len(entry.Attachments) != 0) != wantFiles {
			t.Fatalf("protected metadata or caption: %+v", entry)
		}
		if wantFiles && (len(entry.Attachments) != 1 || entry.Attachments[0].ID != file.ID ||
			entry.Attachments[0].DownloadURL != base+contentURL || entry.Attachments[0].DeleteURL != "") {
			t.Fatalf("protected attachment points outside its scope: %+v", entry.Attachments)
		}
	}
	checkPage(true)
	allowDownload = false
	checkPage(false)
	allowDownload = true
	originalDigest := digest
	digest = strings.Repeat("d", 64)
	checkPage(false)
	digest = originalDigest
	var fileReads int
	*downloadCheck = func(ctx context.Context) error {
		fileReads++
		if fileReads > 1 {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	checkPage(false)
	*downloadCheck = check(&allowDownload)
	// A terminal native proof can coexist with a pending catalog claim
	// when the acknowledgement was lost. Lifecycle reads cannot settle it.
	ctx := t.Context()
	store, err := openSnajpagentArchiveDelivery(ctx, f.audience.receipt, grant.storeVersion, func(ctx context.Context) error { return ctx.Err() })
	if err != nil {
		t.Fatal(err)
	}
	row, err := store.Claimed(ctx, inputdelivery.ManagedClaim{SessionID: peer.owner.SessionID,
		InstanceID: peer.owner.InstanceID, RequestID: proved.claim.RequestID})
	closeErr := store.Close(context.WithoutCancel(ctx))
	if err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}
	var detail snajpagentDirectIntentDetail
	if json.Unmarshal(row.Intent.Detail, &detail) != nil || detail.Files == nil {
		t.Fatal("missing file receipt binding")
	}
	ref := f.audience.handle.Conversation
	admission := SnajpagentReceiptAdmission{DeletionHistorySHA256: f.audience.deletionEpoch,
		ExpectedReceiptID: detail.ReceiptID, ExpectedReceiptSHA256: detail.ReceiptSHA256}
	issuer := sessionlaunch.LeadCustody{Owner: peer.owner}
	delivery := snajpagentDirectDelivery{intent: proved.intent}
	var guard []string
	if detail.ProtectedDirectRevision != "" {
		guard = append(guard, detail.ProtectedDirectRevision)
	}
	directRequest, err := delivery.directRequest(row, sessionview.Identity{SessionID: peer.owner.SessionID, InstanceID: peer.owner.InstanceID}, guard...)
	if err != nil {
		t.Fatal(err)
	}
	directRequest.PrivateInputSHA256 = detail.Files.PrivateInputSHA256
	row.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{Request: directRequest, Scoped: true,
		Status: sessionview.Committed, Sequence: seq, Event: "input_received"}, directRequest)
	if err != nil {
		t.Fatal(err)
	}
	sequence, selection, ok := snajpagentArchiveDirectSequence(ref, issuer, admission, stop.Settled{}, row)
	if !ok || sequence != seq || selection == nil {
		t.Fatal("archive did not retain the exact direct evidence")
	}
	files := snajpagentArchiveFiles{epoch: admission.DeletionHistorySHA256}
	if err := files.admit(ctx, f.audience.receipt, ref, row, selection, sequence); err != nil {
		t.Fatal("archive did not retain the exact file evidence", err)
	}
	if err := files.verifyMount(ctx, peer.owner, func(ctx context.Context) error { return ctx.Err() }); err != nil {
		t.Fatal("restored file evidence did not match the mounted object", err)
	}
	t.Run("reopened cold file proof", func(t *testing.T) {
		cut := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner: peer.owner, Sequence: seq, End: row.Intent.Frontier.End + 1, SHA256: planDigest("sealed file cut"),
		}}
		writers := sessionlaunch.WriterContinuity{Owner: peer.owner, Intervals: []sessionlaunch.WriterInterval{{Owner: peer.owner, Outgoing: &cut}}}
		successor := peer.owner
		successor.InstanceID = strings.Repeat("d", 32)
		later := row
		laterClaim := *row.Claim
		laterClaim.InstanceID = successor.InstanceID
		later.Claim = &laterClaim
		later.Intent.Frontier = inputdelivery.ManagedFrontier{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}
		later.InputProof.Sequence = cut.Sequence + 1
		readFiles := func(later inputdelivery.ManagedAttempt, available ownerlaunch.Owner) (snajpagentArchiveFiles, error) {
			reopened := snajpagentArchiveFiles{epoch: admission.DeletionHistorySHA256}
			read := func(_ context.Context, target agentbackend.SessionRef, use func(inputdelivery.ManagedAttempt) bool) error {
				if target != ref.Session || !use(row) || !use(later) {
					return inputdelivery.ErrInvalid
				}
				return nil
			}
			err := readSnajpagentColdDirectFiles(t.Context(), read, f.audience.receipt, ref, admission, issuer, cut, writers, available, &reopened, nil)
			return reopened, err
		}
		reopened, err := readFiles(later, successor)
		if err != nil || len(reopened.proofs) != 1 {
			t.Fatalf("reopen only the predecessor claim: %v", err)
		}
		checkMount := func(ctx context.Context) error { return ctx.Err() }
		if err := reopened.verifyMount(t.Context(), peer.owner, checkMount); err != nil {
			t.Fatalf("restored file evidence did not match the mounted object: %v", err)
		}
		// The catalog still proves the claim. Model a different inode in
		// the successor's mount by changing only the expected mount identity.
		proof := reopened.proofs[0]
		proof.Files[0].Inode++
		if err := reopened.verifyMount(t.Context(), peer.owner, checkMount); err == nil {
			t.Fatal("reopened file proof was satisfied by the wrong mount")
		}
		if _, err := readFiles(later, ownerlaunch.Owner{}); err == nil {
			t.Fatal("unknown newer writer was skipped")
		}
		later.InputProof.Sequence = cut.Sequence
		if _, err := readFiles(later, successor); err == nil {
			t.Fatal("successor input at the predecessor cut was skipped")
		}
	})
	wrong := *selection
	wrong.PrivateInputSHA256 = strings.Repeat("d", 64)
	if err := files.admit(ctx, f.audience.receipt, ref, row, &wrong, sequence); err == nil {
		t.Fatal("archive accepted a different attachment commitment")
	}
	if err := os.Remove(filepath.Join(f.server.uploadStore.Directory, "files", file.ID, "file.txt")); err != nil {
		t.Fatal(err)
	}
	if err := files.recheck(ctx); err == nil {
		t.Fatal("lifecycle accepted a missing file")
	}
	// A passive history read never opens the file bytes.
	checkPage(true)
	allowUpload = false
	if paired {
		continuity.Store(false)
	}
	allowRecovery = false
	if w := post("", file.ID, true); w.Code == http.StatusAccepted || f.connects.Load() != sendContacts {
		t.Fatalf("withdrawn recovery: %d %s", w.Code, w.Body)
	}
	allowRecovery = true
	if w := post("different caption", file.ID, true); w.Code == http.StatusAccepted || f.connects.Load() != sendContacts {
		t.Fatalf("changed caption recovered: %d %s", w.Code, w.Body)
	}
	receiptPeer := func(w *initialInputWirePeer) error {
		if err := w.expect(initialInputFrame{"type": "receipt", "id": proved.claim.RequestID}); err != nil {
			return err
		}
		if err := w.reply(proved.reply(sessionview.Committed, proved.intent.Frontier.Sequence+1, "input_received")); err != nil {
			return err
		}
		return w.closed()
	}
	settle := func(t *testing.T) {
		t.Helper()
		f.peer = receiptPeer
		sent := post("", file.ID, true)
		awaitInitialInputPeer(t, f.done)
		if sent.Code != http.StatusAccepted || !strings.Contains(sent.Body.String(), attempt) ||
			f.pins.Load() != sendContacts || f.connects.Load() != sendContacts+1 {
			t.Fatalf("passive attachment lookup: %d %s", sent.Code, sent.Body)
		}
	}
	if !paired {
		settle(t)
		return
	}
	if !t.Run("public History survives receipt settlement", func(t *testing.T) {
		checkProtectedAttachmentHistorySettlement(t, f, scope, seq, file.ID, settle)
	}) {
		return
	}

	loadReceipt := func(t *testing.T) inputdelivery.ManagedAttempt {
		t.Helper()
		var rows []inputdelivery.ManagedAttempt
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			return store.ReadDirect(t.Context(), proved.claim.Recipient.Session, func(row inputdelivery.ManagedAttempt) bool {
				rows = append(rows, row)
				return true
			})
		})
		if len(rows) != 1 || rows[0].Key.ExternalID != attempt || rows[0].InputProof.State != inputdelivery.ManagedProofAccepted {
			t.Fatal("expected only the original settled file receipt")
		}
		return rows[0]
	}
	saved := loadReceipt(t)
	t.Run("public display binds the settled file-only input", func(t *testing.T) {
		ctx := t.Context()
		installed := f.server.config.SnajpagentNew
		prior := installed.CheckOperator
		installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
		defer func() { installed.CheckOperator = prior }()
		lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
		if err != nil {
			t.Fatal(err)
		}
		defer lead.release()
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			bound := history.Watermark{Sequence: seq + 5, End: 5000, SHA256: planDigest("public file cut")}
			attached := make(map[uint64]inputdelivery.ManagedAttempt)
			inputs, digest, err := readSnajpagentPublicInputsWithFiles(ctx, lead, bound, store, nil, attached, false)
			want := planDigest(fmt.Sprintf("%d:%s\nfile:%d:%d:%s:%s:%s\n",
				lead.custody.Input.Sequence, lead.receipt.Request.InitialInput.WireSHA256, seq,
				saved.Intent.Frontier.End, saved.Intent.Frontier.SHA256, saved.Intent.TextSHA256, selection.PrivateInputSHA256))
			if err != nil || digest != want || len(attached) != 1 || !reflect.DeepEqual(attached[seq], saved) {
				t.Fatalf("attached public input joined incorrectly: %v", err)
			}
			// Room and the other public input consumers retain the narrower contract.
			if _, _, err := readSnajpagentPublicInputs(ctx, lead, bound, store, nil); !errors.Is(err, errSnajpagentPublicHistoryDelivery) {
				t.Fatal("attached input changed non-Message admission", err)
			}
			proof, err := f.server.openSnajpagentPublicAttachments(ctx, f.grant, lead, store, inputs, attached)
			if err != nil || len(proof.setup) != 1 || proof.setup[0].Sequence != seq || proof.setup[0].PrivateInput.VisibleBytes != 0 {
				t.Fatalf("public file proof did not reproduce the original empty caption: %v", err)
			}
			id := fmt.Sprintf("event/%d/input_received", seq)
			var page backend.TranscriptPage
			page.Entries = []backend.TranscriptEntry{
				{ItemID: id, Kind: "userMessage"}, {ItemID: "different", Kind: "userMessage"},
			}
			if err := proof.attach(&page); err != nil || len(page.Entries[0].Attachments) != 1 ||
				page.Entries[0].Attachments[0].ID != file.ID ||
				page.Entries[0].Attachments[0].DownloadURL != base+contentURL || len(page.Entries[1].Attachments) != 0 {
				t.Fatalf("matched file event did not receive only its authorized link: %v", err)
			}
			if err := proof.check(ctx); err != nil {
				t.Fatal(err)
			}
			allowDownload = false
			if err := proof.check(ctx); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("file download withdrawal did not hold public publication", err)
			}
			allowDownload = true
			changed := inputs[seq]
			changed.privateSHA256 = planDigest("wrong private commitment")
			inputs[seq] = changed
			if _, err := f.server.openSnajpagentPublicAttachments(ctx, f.grant, lead, store, inputs, attached); !errors.Is(err, errSnajpagentPublicHistoryDelivery) {
				t.Fatal("wrong file commitment reached public setup", err)
			}
			return nil
		})
	})
	catalogPath := filepath.Join(f.server.uploadStore.Directory, "catalog.json")
	catalog, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	checkRetainedReceipt := func(t *testing.T) {
		t.Helper()
		current, err := os.ReadFile(catalogPath)
		if err != nil || !bytes.Equal(current, catalog) || !reflect.DeepEqual(loadReceipt(t), saved) || f.pins.Load() != sendContacts {
			t.Fatalf("receipt lookup changed the settled Direct or file claim: %v, pins=%d", err, f.pins.Load())
		}
	}
	grant.admitStop = func(ctx context.Context, _ SnajpagentReceiptScope, _ sessionlaunch.LeadCustody, _ snajpagentFrontierSelection) error {
		return ctx.Err()
	}
	for _, mode := range []struct {
		name    string
		allowed bool
		want    int
	}{
		{"allowed", true, http.StatusAccepted},
		{"withdrawn", false, http.StatusConflict},
	} {
		t.Run("settled receipt during Activity/"+mode.name, func(t *testing.T) {
			allowRecovery = mode.allowed
			entered, resume := make(chan struct{}), make(chan struct{})
			f.peer = func(w *initialInputWirePeer) error {
				close(entered)
				<-resume
				if err := w.reply(initialInputFrame{"type": "state", "state": initialInputFrame{
					"seq": 70, "end": 7000, "schema": 4, "sha256": planDigest("70"), "active": false,
					"provider": "codex-lb", "model": "gpt-6", "effort": "high", "service_tier": "",
					"managed_new_off_v1": 1,
				}}); err != nil {
					return err
				}
				return w.closed()
			}
			activity := make(chan *protectedHistoryResponse, 1)
			before := f.connects.Load()
			go func() {
				activity <- f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", scope, nil)
			}()
			select {
			case <-entered:
			case <-time.After(snajpagentSnapshotTimeout):
				close(resume)
				<-activity
				t.Fatal("idle Activity did not reach its native observation")
			}
			activityDone := f.done
			f.peer = receiptPeer
			time.AfterFunc(350*time.Millisecond, func() { close(resume) })
			w := post("", file.ID, true)
			active := <-activity
			awaitInitialInputPeer(t, activityDone)
			if active.Code != http.StatusOK || !strings.Contains(active.Body.String(), `"currentState":"idle"`) {
				t.Fatalf("idle Activity = %d %s", active.Code, active.Body)
			}
			if w.Code != mode.want {
				t.Fatalf("receipt lookup under Activity = %d (%d bytes), want %d", w.Code, w.Body.Len(), mode.want)
			}
			wantContacts, body := int32(1), `"code":"message_delivery_unknown"`
			if mode.allowed {
				wantContacts++
				body = `"clientUserMessageId":"` + attempt + `"`
				awaitInitialInputPeer(t, f.done)
			}
			if !strings.Contains(w.Body.String(), body) || f.connects.Load()-before != wantContacts {
				t.Fatalf("unexpected receipt response or native contacts: status=%d, contacts=%d", w.Code, f.connects.Load()-before)
			}
			checkRetainedReceipt(t)
		})
	}

	allowRecovery = true
	fileLookup := fmt.Sprintf(`{"clientUserMessageId":%q,"message":"","attachmentIds":[%q],"retry":true}`, attempt, file.ID)
	for _, control := range []struct {
		name, body string
		timeout    time.Duration
		expired    bool
	}{
		{"malformed hint", strings.Replace(fileLookup, file.ID, "bad-id", 1), time.Second, false},
		{"text retry caller deadline", directHTTPBody(true), 350 * time.Millisecond, true},
		{"fresh text caller deadline", directHTTPBody(false), 350 * time.Millisecond, true},
		{"fresh file caller deadline", strings.Replace(fileLookup, "true", "false", 1), 350 * time.Millisecond, true},
		{"caller deadline", fileLookup, 350 * time.Millisecond, true},
		{"sustained destination contention", fileLookup, snajpagentSnapshotTimeout + time.Second, false},
	} {
		t.Run(control.name, func(t *testing.T) {
			unlock, err := f.server.lockSnajpagentDeliveryDestination(t.Context(), ref)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ctx, cancel := context.WithTimeout(t.Context(), control.timeout)
			defer cancel()
			before := f.connects.Load()
			w := f.post(t, scope, frontier, control.body, func(r *http.Request) {
				*r = *r.WithContext(ctx)
			}, nil)
			refused := w.Code == http.StatusNotFound && ctx.Err() == nil
			if control.expired {
				// The expired protected transport withholds the response.
				refused = errors.Is(ctx.Err(), context.DeadlineExceeded) && w.Body.Len() == 0 &&
					!w.deadline.IsZero() && !w.deadline.After(time.Now())
			}
			if !refused || f.connects.Load() != before {
				t.Fatalf("held lookup = %d, context %v, native contacts %d", w.Code, ctx.Err(), f.connects.Load()-before)
			}
			checkRetainedReceipt(t)
		})
	}

	t.Run("grant retired during wait", func(t *testing.T) {
		unlock, err := f.server.lockSnajpagentDeliveryDestination(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		before := f.connects.Load()
		result := make(chan *protectedHistoryResponse, 1)
		go func() {
			result <- f.post(t, scope, frontier, fileLookup, func(r *http.Request) {
				*r = *r.WithContext(ctx)
			}, nil)
		}()
		select {
		case <-result:
			t.Fatal("receipt lookup returned before the contended destination or grant was released")
		case <-time.After(350 * time.Millisecond):
		}
		f.server.snajpagentHistory.retireHistoryGrant(f.grant)
		w := <-result
		if w.Code != http.StatusNotFound || ctx.Err() != nil || f.connects.Load() != before {
			t.Fatalf("retired grant lookup = %d, context %v, native contacts %d", w.Code, ctx.Err(), f.connects.Load()-before)
		}
		checkRetainedReceipt(t)
	})
}

func checkProtectedAttachmentHistorySettlement(t *testing.T, f *protectedDirectHTTPFixture, scope string, seq uint64, fileID string, settle func(*testing.T)) {
	t.Helper()
	grant := f.grant
	selected := &snajpagentPublicHistoryReader{executable: "/fixture/public-reader"}
	defer grant.publicReader.Store(nil)
	installed := f.server.config.SnajpagentNew
	prior := installed.CheckOperator
	installed.CheckOperator = func(ctx context.Context) error { return ctx.Err() }
	defer func() { installed.CheckOperator = prior }()
	id := fmt.Sprintf("event/%d/input_received", seq)
	read := func(wantFile bool) {
		t.Helper()
		ctx := t.Context()
		lead, err := f.server.openProtectedHistoryLead(ctx, f.audience.receipt)
		if err != nil {
			t.Fatal(err)
		}
		defer lead.release()
		ref := grant.audience.handle.Conversation
		view := history.View{Identity: backend.Identity{BackendID: string(ref.Backend), ScopeKey: scope,
			ConversationID: ref.NativeID, Directory: f.audience.receipt.Workspace}, Conversation: ref, Status: "active",
			Watermark: history.Watermark{Sequence: seq + 5, End: 5000, SHA256: planDigest("active file cut")}}
		strictReads := 0
		strict, err := history.NewReader(view, protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
			strictReads++
			// The attached input is still open, so the strict reader has only a sealed answer.
			return history.NativePage{Target: ref, Watermark: req.Watermark, Rows: []history.Row{
				{ID: strings.Repeat("d", 32) + "/0", Role: "assistant", Text: "Earlier answer"},
			}}, nil
		}), [32]byte{1})
		if err != nil {
			t.Fatal(err)
		}
		f.withStore(t, func(store *inputdelivery.ManagedStore) error {
			currentReader := grant.publicReader.Load()
			page := &snajpagentProtectedHistoryPage{Reader: strict, ctx: ctx, paging: true, turns: true,
				preferPublic: currentReader == selected, tryPublicNewest: true,
				publish: func(bool, *backend.TranscriptPage) error { return nil }}
			page.readPublic = func(_ context.Context, cursor backend.HistoryCursor, _ *history.ReadStep) (backend.TranscriptPage, error) {
				attached := make(map[uint64]inputdelivery.ManagedAttempt)
				inputs, _, err := readSnajpagentPublicInputsWithFiles(ctx, lead, view.Watermark, store, nil, attached, false)
				if err != nil {
					return backend.TranscriptPage{}, err
				}
				proof, err := f.server.openSnajpagentPublicAttachments(ctx, grant, lead, store, inputs, attached)
				if err != nil {
					return backend.TranscriptPage{}, err
				}
				source := snajpagentPublicHistorySource{store: store, inputs: inputs, initialSequence: lead.custody.Input.Sequence,
					Source: protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
						return history.NativePage{Target: ref, Watermark: req.Watermark, Rows: []history.Row{
							{ID: id, Role: "user", Input: history.ProtectedTurnInput{Sequence: seq}},
						}}, nil
					})}
				public, err := history.NewReader(view, source, snajpagentPublicHistoryCursorKey([32]byte{1}, *selected))
				if err != nil {
					return backend.TranscriptPage{}, err
				}
				result, err := public.ReadPage(ctx, view.Identity, cursor)
				if err == nil {
					err = proof.attach(&result)
				}
				return result, err
			}
			before := f.connects.Load()
			result, err := page.ReadPage(ctx, view.Identity, "")
			if page.strictFallback || strictReads != 0 || grant.publicReader.Load() != currentReader || f.connects.Load() != before {
				t.Fatalf("file receipt read changed the selected reader or contacted the owner: strict reads=%d, err=%v", strictReads, err)
			}
			if !wantFile {
				if !errors.Is(err, errSnajpagentPublicHistoryFilePending) || len(result.Entries) != 0 {
					t.Fatalf("unsettled file receipt did not hold the public page: %v", err)
				}
				if _, _, err := readSnajpagentPublicInputs(ctx, lead, view.Watermark, store, nil); !errors.Is(err, errSnajpagentPublicHistoryDelivery) {
					t.Fatalf("unsettled file receipt changed non-Message admission: %v", err)
				}
				return nil
			}
			if err != nil || len(result.Entries) != 1 || result.Entries[0].ItemID != id ||
				len(result.Entries[0].Attachments) != 1 || result.Entries[0].Attachments[0].ID != fileID {
				t.Fatalf("settled attached input did not appear on the existing grant: %v", err)
			}
			return nil
		})
	}
	grant.publicReader.Store(nil)
	read(false)
	grant.publicReader.Store(selected)
	read(false)
	settle(t)
	read(true)
	if f.directLanding(t) != scope || f.grant != grant {
		t.Fatal("reload replaced the protected History grant")
	}
	read(true)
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
	pairedAttachmentFixture(t, f)
	permissions := f.server.snajpagentHistory.services.protected
	pair := f.server.config.SnajpagentNew.PairedWriter
	pair.CheckDirectUpload = func(ctx context.Context) error { return ctx.Err() }
	pair.CheckFileRecovery = func(ctx context.Context) error { return ctx.Err() }
	pair.CheckFileDownload = func(ctx context.Context) error { return ctx.Err() }
	permissions.turns = true
	var protectedRow atomic.Pointer[history.Row]
	open := permissions.open
	permissions.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pin, err := open(ctx, pool, req)
		if err != nil {
			return pin, err
		}
		initial := pin.source
		originalBound := pin.bound
		row := protectedRow.Load()
		if row != nil {
			pin.bound = history.Watermark{Sequence: row.Input.Sequence + 5, End: 5000, SHA256: strings.Repeat("a", 64)}
		}
		pin.source = protectedHistorySourceFunc(func(ctx context.Context, req history.PageRequest) (history.NativePage, error) {
			req.Watermark, req.Before = originalBound, originalBound.Sequence+1
			page, err := initial.ReadHistoryPage(ctx, req)
			page.Watermark = pin.bound
			if err == nil && row != nil {
				page.Rows = append(page.Rows, *row)
			}
			for i := range page.Rows {
				if page.Rows[i].TurnID == "" {
					page.Rows[i].TurnID, page.Rows[i].TurnStatus = strings.Repeat("a", 32), "completed"
				}
			}
			return page, err
		})
		return pin, nil
	}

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
			var files []struct{ Path string }
			index := strings.LastIndex(wire, "[")
			if index < 0 || json.Unmarshal([]byte(wire[index:]), &files) != nil || len(files) != 1 {
				return fmt.Errorf("incorrect persisted upload wire")
			}
			proved, err := directAttachmentFixture(f, wire, files[0].Path).acceptWebSubmit(peer)
			if err == nil {
				submissions <- proved
				f.send.Store(false)
			}
			return err
		case 2:
			select {
			case proved := <-submissions:
				seq := proved.intent.Frontier.Sequence + 1
				protectedRow.Store(&history.Row{
					ID: fmt.Sprintf("event/%d/input_received", seq), Role: "user", TurnID: strings.Repeat("c", 32), TurnStatus: "interrupted",
					Input: history.ProtectedTurnInput{
						Sequence: seq, Request: proved.claim.RequestID, PrivateInputSHA256: proved.intent.Files.PrivateInputSHA256,
					},
				})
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

func directAttachmentFixture(f *protectedDirectHTTPFixture, wire, path string) snajpagentDirectFixture {
	expected := f.directFixture(wire)
	expected.intent.PrivateInput = &sessionview.PrivateInput{VisibleBytes: 0, Literals: []string{path}}
	expected.intent.Files = &snajpagentDirectFiles{PrivateInputSHA256: planDigest("0\x00" + path + "\x00")}
	return expected
}
