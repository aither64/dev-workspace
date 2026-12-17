//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentPublicInputWitnessBindsAcceptedOrdinarySend(t *testing.T) {
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 1, StartTicks: 1, BootID: "12345678-2222-4222-8222-123456789012"}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: owner.SessionID,
	}
	lead := &snajpagentHistoryLead{
		audience: snajpagentHistoryAudience{handle: agentbackend.ExecutionHandle{Conversation: ref},
			receiptSHA256: strings.Repeat("c", 64)},
		custody: sessionlaunch.LeadCustody{Owner: owner},
		receipt: snajpagentCreationReceipt{ReceiptID: strings.Repeat("d", 64)},
	}
	delivery := snajpagentDirectDelivery{
		key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation, ExternalID: "12345678-2222-4222-8222-123456789012"},
		access: snajpagentDirectAccess{Owner: owner},
		admission: SnajpagentReceiptAdmission{ExpectedReceiptID: lead.receipt.ReceiptID,
			ExpectedReceiptSHA256: lead.audience.receiptSHA256},
		intent: snajpagentDirectIntent{
			Recipient: ref, BrowserID: "12345678-2222-4222-8222-123456789012", Text: "Later synthetic input",
			Selection: strings.Repeat("a", 64),
			Frontier:  sessionview.DirectWatermark{Sequence: 125, End: 6400, SHA256: strings.Repeat("e", 64)},
		},
	}
	row := delivery.reservation(strings.Repeat("1", 32), 7)
	row.InputIssued = true
	request, err := delivery.directRequest(row, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	row.InputProof, err = snajpagentDirectProof(sessionview.DirectReceipt{
		Request: request, Status: sessionview.Committed, Scoped: true, Sequence: 126, Event: "input_received",
	}, request)
	if err != nil {
		t.Fatal(err)
	}
	input, seq, err := snajpagentPublicDirectInput(lead, row)
	if err != nil || seq != 126 || input.claim != *row.Claim || input.predecessor != row.Intent.Frontier {
		t.Fatalf("committed later input evidence: seq=%d, error=%v", seq, err)
	}
	first := inputdelivery.ManagedTextSHA256("Initial synthetic input")
	want := planDigest(fmt.Sprintf("3:%s\n126:6400:%s:%s\n127:6800:%s:%s\n", first,
		row.Intent.Frontier.SHA256, row.Intent.TextSHA256, strings.Repeat("f", 64), strings.Repeat("b", 64)))
	later := snajpagentPublicInput{predecessor: inputdelivery.ManagedFrontier{End: 6800, SHA256: strings.Repeat("f", 64)},
		textSHA256: strings.Repeat("b", 64)}
	if got := snajpagentPublicInputDigest(3, first, map[uint64]snajpagentPublicInput{127: later, seq: input}); got != want {
		t.Fatal("input witness does not bind the exact canonical ordered prefix")
	}
	row.InputProof.Sequence++
	if _, _, err := snajpagentPublicDirectInput(lead, row); err == nil {
		t.Fatal("commit at a different frontier was accepted")
	}
}

func TestSnajpagentPublicHistoryReaderSelection(t *testing.T) {
	ctx := t.Context()
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace", Incarnation: strings.Repeat("f", 64)},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("e", 64), NativeID: strings.Repeat("a", 32),
	}
	id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: "scope", ConversationID: ref.NativeID, Directory: "/fixture"}
	view := history.View{Identity: id, Conversation: ref, Status: "idle",
		Watermark: history.Watermark{Sequence: 10, End: 6400, SHA256: strings.Repeat("b", 64)}}
	strictKey := [32]byte{1}
	strictReads, publicReads := 0, 0
	strictErr := history.ErrProtectedCoverage
	stub := func(reads *int, readError *error) protectedHistorySourceFunc {
		return func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
			(*reads)++
			if readError != nil && *readError != nil {
				return history.NativePage{}, *readError
			}
			page := history.NativePage{Target: ref, Watermark: req.Watermark, Rows: []history.Row{
				{ID: strings.Repeat("c", 32) + "/0", Role: "assistant", Text: "Synthetic answer [masked]"},
			}}
			if req.Before == view.Watermark.Sequence+1 {
				page.More, page.NextBefore = true, 6
			}
			return page, nil
		}
	}
	strict, err := history.NewReader(view, stub(&strictReads, &strictErr), strictKey)
	if err != nil {
		t.Fatal(err)
	}
	public, err := history.NewReader(view, stub(&publicReads, nil), snajpagentPublicHistoryCursorKey(strictKey, snajpagentPublicHistoryReader{executable: "/fixture/reader"}))
	if err != nil {
		t.Fatal(err)
	}
	readPublic := func(cursor backend.HistoryCursor) (backend.TranscriptPage, error) {
		return public.ReadPage(ctx, id, cursor)
	}
	page := &snajpagentProtectedHistoryPage{Reader: strict, ctx: ctx, paging: true, turns: true,
		readPublic: readPublic, publish: func(bool, *backend.TranscriptPage) error { return nil }}

	// A first closed turn can lose its v4 projection before any strict page
	// was primed. Only the typed coverage result permits public Newest.
	newest, err := page.ReadPage(ctx, id, "")
	if err != nil || newest.OlderCursor == nil || strictReads != 1 || publicReads != 1 {
		t.Fatalf("first coverage hold did not select public Newest: strict=%d, public=%d, err=%v", strictReads, publicReads, err)
	}
	if _, err := page.ReadPage(ctx, id, *newest.OlderCursor); err == nil || publicReads != 1 {
		t.Fatalf("unselected public Older reached its reader: %v", err)
	}
	page.preferPublic = true
	wrong := id
	wrong.ScopeKey = "another-scope"
	if _, err := page.ReadPage(ctx, wrong, ""); err == nil || publicReads != 1 {
		t.Fatalf("wrong scope reached the selected public reader: %v", err)
	}
	if older, err := page.ReadPage(ctx, id, *newest.OlderCursor); err != nil || older.HasOlder || publicReads != 2 || strictReads != 1 {
		t.Fatalf("selected public Older lost its cursor: strict=%d, public=%d, err=%v", strictReads, publicReads, err)
	}
	strictErr = nil
	strictPage, err := strict.ReadPage(ctx, id, "")
	if err != nil || strictPage.OlderCursor == nil {
		t.Fatalf("strict cursor fixture: %v", err)
	}
	if _, err := page.ReadPage(ctx, id, *strictPage.OlderCursor); err == nil || publicReads != 2 || strictReads != 2 {
		t.Fatalf("strict cursor reached the selected public reader: %v", err)
	}

	page.preferPublic = false
	strictErr = history.ErrSourceLost
	if _, err := page.ReadPage(ctx, id, ""); err == nil || publicReads != 2 || strictReads != 3 {
		t.Fatalf("malformed strict result retried as public: %v", err)
	}
	strictErr = nil
	page.tryWorkingPublic = true
	page.readPublic = func(backend.HistoryCursor) (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, history.ErrSourceLost
	}
	if _, err := page.ReadPage(ctx, id, ""); !errors.Is(err, history.ErrSourceLost) || strictReads != 3 {
		t.Fatalf("malformed public result retried as strict: %v", err)
	}
	page.readPublic = func(backend.HistoryCursor) (backend.TranscriptPage, error) {
		return backend.TranscriptPage{}, history.ErrProtectedCoverage
	}
	if _, err := page.ReadPage(ctx, id, ""); err != nil || strictReads != 4 {
		t.Fatalf("working prefix without public proof lost its strict projection: %v", err)
	}
}

func TestSnajpagentPublicHistoryHeaderOnlyOnSuccess(t *testing.T) {
	for _, single := range []bool{false, true} {
		for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("single=%t/status=%d", single, status), func(t *testing.T) {
				w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
				transport := newSnajpagentHistoryTransport(w)
				if err := transport.boundWrite(t.Context()); err != nil {
					t.Fatal(err)
				}
				transport.single = single
				transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
				transport.WriteHeader(status)
				if single {
					// Check the final write fence if the header reappears after status.
					transport.Header().Set(snajpagentPublicHistoryHeader, snajpagentPublicHistoryVersion)
				}
				if _, err := transport.Write([]byte("{}\n")); err != nil {
					t.Fatal(err)
				}
				transport.finish()
				want := ""
				if status == http.StatusOK {
					want = snajpagentPublicHistoryVersion
				}
				if got := w.Result().Header.Get(snajpagentPublicHistoryHeader); got != want {
					t.Fatalf("projection header = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestSnajpagentPublicHistoryWitnessExactOwner(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, snajpagentPublicHistoryWitnessName)
	ref := agentbackend.ConversationRef{
		Session:     agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace", Incarnation: strings.Repeat("f", 64)},
		Incarnation: strings.Repeat("e", 64),
	}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
		PID: 123, StartTicks: 456, BootID: "12345678-2222-4222-8222-123456789012"}
	login := sessionview.ManagedAuthDirectory{Device: 1, Inode: 23}
	key := func(owner ownerlaunch.Owner) string {
		return snajpagentPublicHistoryOwnerKey(ref, strings.Repeat("c", 64), owner, strings.Repeat("d", 64), "/fixture/login", login)
	}
	const ownerSHA256 = "f8368958ca92cf006da980f420723b7f69bfebea6acd5f354565b630c6861394"
	if got := key(owner); got != ownerSHA256 {
		t.Fatalf("canonical owner digest = %s, want %s", got, ownerSHA256)
	}
	want := snajpagentPublicHistoryWitness{Schema: 1, OwnerSHA256: ownerSHA256, AuthRevisionSHA256: strings.Repeat("9", 64)}
	body := fmt.Sprintf("{\"schema\":1,\"owner_sha256\":%q,\"auth_revision_sha256\":%q}\n", ownerSHA256, want.AuthRevisionSHA256)
	if _, err := readSnajpagentPublicHistoryWitness(directory, ownerSHA256); !errors.Is(err, errSnajpagentPublicHistoryOutsideScope) {
		t.Fatalf("absent witness result: %v", err)
	}
	for _, tc := range []struct {
		name, body, ownerSHA string
		mode                 os.FileMode
		valid                bool
	}{
		{"exact", body, ownerSHA256, 0600, true},
		{"wrong original owner", body, key(ownerlaunch.Owner{SessionID: owner.SessionID, InstanceID: owner.InstanceID, PID: owner.PID + 1,
			StartTicks: owner.StartTicks, BootID: owner.BootID}), 0600, false},
		{"too broad mode", body, ownerSHA256, 0644, false},
		{"missing newline", strings.TrimSuffix(body, "\n"), ownerSHA256, 0600, false},
		{"duplicate field", strings.Replace(body, `"schema":1`, `"schema":1,"schema":1`, 1), ownerSHA256, 0600, false},
		{"missing original revision", strings.Replace(body, want.AuthRevisionSHA256, "", 1), ownerSHA256, 0600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, tc.mode); err != nil {
				t.Fatal(err)
			}
			got, err := readSnajpagentPublicHistoryWitness(directory, tc.ownerSHA)
			if tc.valid && (err != nil || got != want) || !tc.valid && !errors.Is(err, errSnajpagentPublicHistoryOutsideScope) {
				t.Fatalf("witness validity=%t, result error=%v", tc.valid, err)
			}
		})
	}
}
