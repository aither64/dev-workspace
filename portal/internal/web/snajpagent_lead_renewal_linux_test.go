//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentLeadRenewalUsesOriginalHSlot(t *testing.T) {
	h := &SnajpagentPairedWriter{PackageRoot: "/h", EarlierHistory: true, AllowsDirectReadmission: true, Check: context.Context.Err}
	d := &SnajpagentPairedWriter{PackageRoot: "/d", EarlierHistory: true, Check: context.Context.Err}
	n := &SnajpagentPairedWriter{PackageRoot: "/n", AllowsDirectReadmission: true, Check: context.Context.Err}
	s := &Server{}
	installed := &SnajpagentNewServices{CheckOperator: context.Context.Err, PairedWriter: h, PreviousPrimaryWriter: d}
	s.config.SnajpagentNew = installed
	for _, paired := range []*SnajpagentPairedWriter{h, n} {
		installed.PairedWriter = paired
		if paired == n {
			installed.SavedPrimaryWriter = h
		}
		if !s.isSnajpagentLeadRenewalWriter("/h") || s.isSnajpagentLeadRenewalWriter("/d") || s.isSnajpagentLeadRenewalWriter("/n") {
			t.Fatal("renewal escaped the proved H slot")
		}
	}
	installed.CheckOperator = nil
	if s.isSnajpagentLeadRenewalWriter("/h") {
		t.Fatal("renewal accepted a viewer without an operator check")
	}
}

func TestSnajpagentLeadRenewalPreservesEarlierAndStrictCoverage(t *testing.T) {
	ctx := t.Context()
	ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace",
		Incarnation: strings.Repeat("d", 64)}, Backend: snajpagentNewBackend,
		Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: strings.Repeat("a", 32)}
	bound := history.Watermark{Sequence: 20, End: 6400, SHA256: strings.Repeat("b", 64)}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: "scope", ConversationID: ref.NativeID, Directory: "/fixture"}
	for _, tc := range []struct {
		name          string
		cursor        backend.HistoryCursor
		earlier       error
		strict        error
		handled       bool
		wantsRenewal  bool
		wantsOrdinary bool
	}{
		{name: "verified Earlier", handled: true},
		{name: "Earlier failure", handled: true, earlier: sessionlaunch.ErrHeld},
		{name: "Earlier Older", cursor: snajpagentEarlierCursorPrefix + "older", handled: true, earlier: errSnajpagentEarlierDiscoveryUnsupported},
		{name: "typed Earlier fallthrough", handled: true, earlier: errSnajpagentEarlierDiscoveryUnsupported, wantsRenewal: true},
		{name: "no Earlier", wantsRenewal: true},
		{name: "strict gap", strict: history.ErrProtectedCoverage, wantsRenewal: true},
		{name: "unchanged ordinary display", wantsRenewal: true, wantsOrdinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts, strict, display, publishes int
			reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Status: "idle", Watermark: bound},
				protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
					strict++
					if req.Watermark != bound || req.Before != bound.Sequence+1 {
						t.Fatal("strict did not read at W")
					}
					if tc.strict != nil {
						return history.NativePage{}, tc.strict
					}
					return history.NativePage{Target: ref, Watermark: bound, Rows: []history.Row{
						{ID: strings.Repeat("c", 32) + "/0", Role: "assistant", Text: "Masked current row"},
					}}, nil
				}), [32]byte{1})
			if err != nil {
				t.Fatal(err)
			}
			page := &snajpagentProtectedHistoryPage{Reader: reader, ctx: ctx, paging: true, turns: true, tryPublicNewest: true,
				readPublic: func(context.Context, backend.HistoryCursor, *history.ReadStep) (backend.TranscriptPage, error) {
					display++
					return backend.TranscriptPage{}, history.ErrHelperUnavailable
				}, readEarlier: func(backend.HistoryCursor) (backend.TranscriptPage, bool, error) {
					return backend.TranscriptPage{}, tc.handled, tc.earlier
				}, publish: func(newest bool, _ *backend.TranscriptPage) error {
					if !newest {
						t.Fatal("selected renewal for Older")
					}
					publishes++
					return nil
				}}
			page.beginRenewal = func() error {
				attempts++
				page.strictRenewal = !tc.wantsOrdinary
				return nil
			}
			got, err := page.ReadPage(ctx, id, tc.cursor)
			switch {
			case tc.wantsOrdinary:
				// The pre-existing one-shot fallback still applies when the
				// renewal discriminator has no positive mismatch.
				if err != nil || display != 1 || strict != 1 || publishes != 1 {
					t.Fatal("ordinary fallback changed", err)
				}
			case !tc.wantsRenewal:
				if attempts != 0 || strict != 0 || display != 0 || publishes != 0 || !errors.Is(err, tc.earlier) {
					t.Fatal("Earlier did not retain precedence", err)
				}
			default:
				if attempts != 1 || strict != 1 || display != 0 || !errors.Is(err, tc.strict) {
					t.Fatal("renewal crossed reader lanes", err)
				}
				if tc.strict == nil && (publishes != 1 || len(got.Entries) != 1) || tc.strict != nil && (publishes != 0 || len(got.Entries) != 0) {
					t.Fatal("strict coverage did not control publication")
				}
			}
		})
	}
}

func TestSnajpagentLeadRenewalPublicationRechecksBeforeBody(t *testing.T) {
	for _, tc := range []struct {
		name          string
		withdrawAfter int
		publicAtCheck bool
		denyInitial   bool
		publicAtBody  bool
		wantFlush     bool
	}{
		{name: "authorized", wantFlush: true},
		{name: "loss before write", denyInitial: true},
		{name: "loss after opening brace", withdrawAfter: 1},
		{name: "loss after body admission", withdrawAfter: 2, wantFlush: true},
		{name: "concurrent display wins at commit", publicAtCheck: true},
		{name: "concurrent display loses after commit", publicAtBody: true, wantFlush: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := &snajpagentHistoryGrant{}
			display := &snajpagentPublicHistoryReader{executable: "/fixture-reader"}
			tryDisplay := func() bool {
				selected := make(chan bool)
				go func() { selected <- grant.publicReader.CompareAndSwap(nil, display) }()
				return <-selected
			}
			var writes, checks int
			operator := !tc.denyInitial
			response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: func() {
				writes++
				if tc.withdrawAfter == writes {
					operator = false
				}
				if writes == 2 {
					if grant.publicReader.Load() != snajpagentStrictHistorySelection {
						t.Error("body became writable before the strict choice")
					}
					if tc.publicAtBody && tryDisplay() {
						t.Error("concurrent display replaced admitted strict")
					}
				}
			}}
			handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				transport := newSnajpagentHistoryTransport(w)
				defer transport.abortUnfinished()
				if err := transport.boundJSON(req.Context()); err != nil {
					t.Fatal(err)
				}
				bindSnajpagentLeadRenewalPublication(transport, grant, func(ctx context.Context) error {
					checks++
					if !operator || grant.publicReader.Load() != nil {
						return sessionlaunch.ErrHeld
					}
					// Synchronize a competing choice after the authority check,
					// so the final CAS itself has to refuse the second lane.
					if tc.publicAtCheck && writes == 1 && !tryDisplay() {
						t.Error("competing display did not get its selection")
					}
					return ctx.Err()
				})
				transport.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(transport).Encode(map[string]string{"text": "masked fixture row"})
				transport.finish()
			})
			aborted := recordProtectedHistoryAbort(handler, response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
			if !tc.wantFlush {
				var want *snajpagentPublicHistoryReader
				if tc.publicAtCheck {
					want = display
				}
				if !aborted || grant.publicReader.Load() != want || response.flushes != 0 || response.Body.Len() > 1 {
					t.Fatal("lost proof exposed a masked page or changed selection")
				}
				return
			}
			if aborted || grant.publicReader.Load() != snajpagentStrictHistorySelection || response.Code != http.StatusOK ||
				response.flushes != 1 || checks != 2 || !json.Valid(response.Body.Bytes()) ||
				response.Header().Get(snajpagentPublicHistoryHeader) != snajpagentStrictHistoryVersion {
				t.Fatal("complete authorized page did not keep its projection through flush")
			}
		})
	}
}
