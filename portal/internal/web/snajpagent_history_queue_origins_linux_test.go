package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func seedProtectedQueueEdit(t *testing.T, f *protectedDirectHTTPFixture, ordinal, creation, priorText, edit uint64,
	change func(*inputdelivery.ManagedAttempt, *snajpagentComposerDetail),
) {
	t.Helper()
	ctx, scope := t.Context(), f.audience.receipt
	lead, err := f.server.openProtectedHistoryLead(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	ref, owner := lead.audience.handle.Conversation, lead.custody.Owner
	receipt, revision, receiptSHA := lead.receipt, lead.originalBinding.Revision, lead.audience.receiptSHA256
	lead.release()

	browser := fmt.Sprintf("00000000-0000-4000-8000-%012x", ordinal)
	claimID := fmt.Sprintf("%032x", ordinal)
	message := "Same text as another queued message."
	detail := snajpagentComposerDetail{
		Boot: owner.BootID, PID: owner.PID, Start: owner.StartTicks, Schema: 1,
		ReceiptID: receipt.ReceiptID, ReceiptSHA256: receiptSHA,
		Queue: &sessionview.QueueTarget{QueueID: strings.Repeat("a", 32), QueueSeq: creation, TextSeq: priorText},
		Settings: snajpagentSavedSelection{ConfigDigest: receipt.Snajpagent.ConfigDigest, Provider: string(receipt.Request.Profile),
			HostProvider: receipt.Request.HostProvider, Model: receipt.Request.Model, Effort: receipt.Request.Effort},
	}
	row := inputdelivery.ManagedAttempt{Schema: 1,
		Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedComposer, Session: ref.Session,
			Member: ref.Member, Conversation: ref.Incarnation, ExternalID: browser},
		Claim: &inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: claimID},
		Intent: inputdelivery.ManagedIntent{Mode: inputdelivery.ManagedComposer, ComposerAction: inputdelivery.ComposerEdit,
			Caller: ref.Member, Target: ref.Incarnation, Incarnation: ref.Incarnation, BindingRevision: revision,
			Selection: strings.Repeat("b", 64), Operation: browser, Wire: message, ControllerGeneration: 7,
			Frontier:   inputdelivery.ManagedFrontier{Sequence: edit - 1, End: 2000, SHA256: strings.Repeat("c", 64)},
			TextSHA256: inputdelivery.ManagedTextSHA256(message)},
	}
	if change != nil {
		change(&row, &detail)
	}
	row.Intent.Detail, err = json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	f.withStore(t, func(store *inputdelivery.ManagedStore) error {
		write := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) error {
			won, err := store.CAS(ctx, prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() })
			if !won && err == nil {
				return inputdelivery.ErrConflict
			}
			return err
		}
		if err := write(nil, row); err != nil {
			return err
		}
		issued := row
		issued.InputIssued = true
		if err := write(&row, issued); err != nil {
			return err
		}
		accepted := issued
		accepted.InputProof, err = snajpagentComposerProof(issued, snajpagentComposerReceipt{Receipt: sessionview.Receipt{
			RequestID: claimID, Status: sessionview.Committed, Sequence: edit, Event: "future_turn_edited",
		}})
		if err != nil {
			return err
		}
		return write(&issued, accepted)
	})
}

func TestSnajpagentProtectedHistoryQueueOrigins(t *testing.T) {
	f := newProtectedDirectHTTPFixture(t, true)
	f.reopenPaired(t, GatewayTurnsWrite)
	f.send.Store(false)
	operator := true
	f.server.config.SnajpagentNew.CheckOperator = func(ctx context.Context) error {
		if !operator {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	newEdit := f.initialSeq + 12
	oldEdit, otherEdit := f.initialSeq+6, f.initialSeq+13
	makeRow := func(seq uint64, status string) history.Row {
		return history.Row{ID: fmt.Sprintf("event/%d/future_turn_edited", seq), Role: "user", Text: "Same text as another queued message.",
			TurnID: strings.Repeat("e", 32), TurnStatus: status}
	}
	services := f.server.snajpagentHistory.services.protected
	open := services.open
	var provisional bool
	services.open = func(ctx context.Context, pool *history.HelperPool, req snajpagentProtectedSourceRequest) (snajpagentPinnedHistory, error) {
		pinned, err := open(ctx, pool, req)
		if err != nil {
			return pinned, err
		}
		source := pinned.source
		pinned.source = protectedHistorySourceFunc(func(ctx context.Context, read history.PageRequest) (history.NativePage, error) {
			page, err := source.ReadHistoryPage(ctx, read)
			if err != nil {
				return page, err
			}
			if page.More {
				seal := "completed"
				if provisional {
					seal = ""
				}
				page.Rows[0] = makeRow(newEdit, seal)
				page.Rows = append(page.Rows, makeRow(otherEdit, "completed"))
			} else {
				page.Rows = append(page.Rows, makeRow(oldEdit, "interrupted"))
			}
			return page, nil
		})
		return pinned, nil
	}

	// Model two edits by a second portal client, before the first client
	// ever reads Queue. Only the last accepted edit enters the later turn.
	seedProtectedQueueEdit(t, f, 1, f.initialSeq+10, f.initialSeq+10, newEdit-1, nil)
	seedProtectedQueueEdit(t, f, 2, f.initialSeq+10, newEdit-1, newEdit, nil)
	seedProtectedQueueEdit(t, f, 3, f.initialSeq+4, f.initialSeq+4, oldEdit, nil)
	seedProtectedQueueEdit(t, f, 4, f.initialSeq+11, f.initialSeq+11, otherEdit,
		func(row *inputdelivery.ManagedAttempt, _ *snajpagentComposerDetail) {
			// A row from a different conversation cannot qualify a local
			// edited row even though its event sequence happens to match.
			row.Key.Conversation = strings.Repeat("d", 64)
			row.Intent.Target, row.Intent.Incarnation = row.Key.Conversation, row.Key.Conversation
		})
	landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
	f.grant, _ = f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
	if landing.Code != http.StatusOK || f.grant == nil || !strings.Contains(landing.Body.String(), "data-protected-composer") {
		t.Fatalf("protected composer landing = %d", landing.Code)
	}
	scope := f.grant.scope
	newest := f.mountedRequest(t, f.path, scope, nil)
	if newest.Code != http.StatusOK || newest.flushes != 1 || newest.Header().Get(snajpagentHistoryQueueOriginsHeader) != fmt.Sprintf("%d:%d", newEdit, f.initialSeq+10) {
		t.Fatalf("Newest edited origin = %d %v %s", newest.Code, newest.Header(), newest.Body)
	}
	var page backend.TranscriptPage
	if json.Unmarshal(newest.Body.Bytes(), &page) != nil || len(page.Entries) != 3 || page.Entries[0].ItemID != makeRow(newEdit, "completed").ID || page.OlderCursor == nil {
		t.Fatal("origin metadata changed the original row, other edit or cursor")
	}
	older := f.mountedRequest(t, f.path+"?cursor="+url.QueryEscape(string(*page.OlderCursor)), scope, nil)
	if older.Code != http.StatusOK || older.flushes != 1 || older.Header().Get(snajpagentHistoryQueueOriginsHeader) != fmt.Sprintf("%d:%d", oldEdit, f.initialSeq+4) {
		t.Fatalf("Older edited origin = %d %v %s", older.Code, older.Header(), older.Body)
	}
	withoutOrigin := func(label string, response *protectedHistoryResponse) {
		t.Helper()
		if response.Code != http.StatusOK || response.flushes != 1 || response.Header().Get(snajpagentHistoryQueueOriginsHeader) != "" {
			t.Fatalf("%s changed base History or published an alias: %d %v", label, response.Code, response.Header())
		}
	}
	provisional = true
	withoutOrigin("provisional", f.mountedRequest(t, f.path, scope, nil))
	provisional = false
	operator = false
	withoutOrigin("operator denied", f.mountedRequest(t, f.path, scope, nil))
	operator = true
	seedProtectedQueueEdit(t, f, 5, f.initialSeq+10, newEdit-1, newEdit,
		func(_ *inputdelivery.ManagedAttempt, detail *snajpagentComposerDetail) {
			detail.ReceiptSHA256 = strings.Repeat("f", 64)
		})
	withoutOrigin("contradictory scoped claim", f.mountedRequest(t, f.path, scope, nil))
	if f.pins.Load() != 0 || f.connects.Load() != 0 {
		t.Fatal("History attempted native delivery or queue lookup")
	}
}

func TestSnajpagentHistoryQueueOriginsPublication(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		allow     bool
		wantAlias bool
	}{
		{"accepted strict", http.StatusOK, true, true},
		{"operator lost before publication", http.StatusOK, false, false},
		{"non-200", http.StatusConflict, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			transport := newSnajpagentHistoryTransport(w)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := transport.boundJSON(ctx); err != nil {
				t.Fatal(err)
			}
			before := 0
			transport.checkPublication = func(ctx context.Context) error {
				before++
				return ctx.Err()
			}
			bindSnajpagentHistoryQueueOrigins(transport, "14:9", func(ctx context.Context) error {
				if !tc.allow {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
			transport.WriteHeader(tc.status)
			if _, err := transport.Write([]byte("{}\n")); err != nil {
				t.Fatal(err)
			}
			transport.finish()
			if w.Code != tc.status || w.flushes != 1 || before != 2 ||
				(w.Result().Header.Get(snajpagentHistoryQueueOriginsHeader) == "14:9") != tc.wantAlias {
				t.Fatalf("publication changed response authority: %d %v previous checks %d", w.Code, w.Result().Header, before)
			}
		})
	}
}
