//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"golang.org/x/sys/unix"
)

func TestSnajpagentMemberRenewalKeepsExactCutThroughPublication(t *testing.T) {
	ctx := t.Context()
	ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "2026-12-20-member",
		Incarnation: planDigest("team")}, Backend: snajpagentNewBackend,
		Member: "implementer0", Incarnation: planDigest("member"), NativeID: strings.Repeat("a", 32)}
	store, err := inputdelivery.CreateManaged(ctx, t.TempDir(), ref.Session.Workspace,
		func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	const revision = 4
	id := backend.Identity{ScopeKey: "scoped-member"}
	bound := history.Watermark{Sequence: 27, End: 4096, SHA256: planDigest("cut")}
	pin := snajpagentPinnedHistory{bound: bound, snapshot: ownerlaunch.JournalSnapshot{
		Owner:    ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: strings.Repeat("b", 32)},
		Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
	}}
	state := sessionview.State{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
	allowed, crossed := true, false
	startupChecks := 0
	boundDisplay := snajpagentBoundMemberPublicHistory{store: store, checkStartup: func(ctx context.Context, check func(context.Context) error) (sessionview.State, error) {
		startupChecks++
		if crossed {
			return sessionview.State{}, history.ErrSourceLost
		}
		return state, check(ctx)
	}}
	request := snajpagentProtectedSourceRequest{ref: ref, reader: "/paired-reader"}
	operator := func(ctx context.Context) error {
		if !allowed {
			return history.ErrSourceLost
		}
		return ctx.Err()
	}
	index := unix.Stat_t{Dev: 1, Ino: 2}
	scopeKey, check, err := boundDisplay.bindStrictRecovery(ctx, request, pin, index, context.Context.Err, operator)
	if err != nil || scopeKey == "" || check(ctx) != nil {
		t.Fatal("admitted recovery did not retain the exact Member cut", err)
	}
	changed := boundDisplay
	changed.files.login.inode++
	if changedKey, _, err := changed.bindStrictRecovery(ctx, request, pin, index, context.Context.Err, operator); err != nil || changedKey == scopeKey {
		t.Fatal("replacement login reused the continuation scope", err)
	}
	changedPin := pin
	changedPin.snapshot.Journal.Inode++
	if changedKey, _, err := boundDisplay.bindStrictRecovery(ctx, request, changedPin, index, context.Context.Err, operator); err != nil || changedKey == scopeKey {
		t.Fatal("replacement journal reused the continuation scope", err)
	}
	index.Ino++
	if changedKey, _, err := boundDisplay.bindStrictRecovery(ctx, request, pin, index, context.Context.Err, operator); err != nil || changedKey == scopeKey {
		t.Fatal("replacement index reused the continuation scope", err)
	}
	state.Sequence++
	if err := check(ctx); !errors.Is(err, history.ErrSourceLost) {
		t.Fatal("changed Member cut was admitted", err)
	}
	state.Sequence--
	state.Active = true
	if err := check(ctx); !errors.Is(err, history.ErrSourceLost) {
		t.Fatal("active Member was admitted", err)
	}
	state.Active = false
	crossed = true
	if err := check(ctx); !errors.Is(err, history.ErrSourceLost) {
		t.Fatal("crossed ready or Startup proof was admitted", err)
	}
	crossed = false

	scope := SnajpagentReceiptScope{Slug: ref.Session.Slug}
	grant := &snajpagentHistoryGrant{ctx: ctx, audience: snajpagentHistoryAudience{receipt: scope}}
	s := &Server{markdown: goldmark.New(), sanitizer: bluemonday.UGCPolicy(),
		snajpagentHistory: &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}}}
	progress := &history.ReadProgress{Continuation: strings.Repeat("a", 64)}
	w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	if err := s.publishSnajpagentTeamReadProgress(ctx, w, grant, progress, check); err != nil ||
		w.Code != http.StatusAccepted || w.flushes != 1 || grant.memberTiming.load(revision, id.ScopeKey).strict {
		t.Fatal("strict progress revealed or selected a terminal result", err)
	}
	page := backend.TranscriptPage{Transcript: backend.Transcript{ThreadID: id.ScopeKey, Status: "unknown",
		Entries: []backend.TranscriptEntry{{Kind: "agentMessage", ItemID: "peer/0", Text: "Peer [masked]"}}}}
	projection := &snajpagentMemberProjection{revision: revision, strict: true, unselected: true}
	allowed = false
	w = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	s.publishSnajpagentMemberPage(ctx, w, grant, ref.Member, page, check, nil, nil, projection)
	if w.Code != http.StatusNotFound || w.Body.Len() != 0 || grant.memberTiming.load(revision, id.ScopeKey).strict {
		t.Fatal("revoked operator published or selected strict")
	}
	allowed = true
	w = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: func() { allowed = false }}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.publishSnajpagentMemberPage(ctx, w, grant, ref.Member, page, check, nil, nil, projection)
	})
	if aborted := recordProtectedHistoryAbort(handler, w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)); !aborted || w.Body.String() != "{" || w.flushes != 0 || grant.memberTiming.load(revision, id.ScopeKey).strict {
		t.Fatal("late revocation exposed recovery rows or retained a strict selection")
	}
	allowed = true
	w = &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
	s.publishSnajpagentMemberPage(ctx, w, grant, ref.Member, page, check, nil, nil, projection)
	if w.Code != http.StatusOK || w.flushes != 1 || w.Header().Get(snajpagentPublicHistoryHeader) != snajpagentStrictHistoryVersion ||
		!grant.memberTiming.load(revision, id.ScopeKey).strict || !strings.Contains(w.Body.String(), "Peer [masked]") ||
		w.Header().Get(snajpagentSendFrontierHeader) != "" || startupChecks < 6 {
		t.Fatal("validated Member terminal did not commit strict through publication")
	}
}
