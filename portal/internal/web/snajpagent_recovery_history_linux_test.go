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
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

func TestSnajpagentRecoveryHistoryNegotiation(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name       string
		values     []string
		projection *SnajpagentRecoveryHistoryProjection
		proofErr   error
		wantErr    bool
	}{
		{name: "ordinary"},
		{name: "request alone", values: []string{"interval-v1"}, wantErr: true},
		{name: "released and negotiated", values: []string{"interval-v1"}, projection: &SnajpagentRecoveryHistoryProjection{}},
		{name: "released but unsupported", values: []string{"earlier-v1"}, projection: &SnajpagentRecoveryHistoryProjection{}, wantErr: true},
		{name: "ambiguous header", values: []string{"interval-v1", "earlier-v1"}, projection: &SnajpagentRecoveryHistoryProjection{}, wantErr: true},
		{name: "held without negotiation", proofErr: sessionlaunch.ErrHeld, wantErr: true},
		{name: "held with negotiation", values: []string{"interval-v1"}, proofErr: sessionlaunch.ErrHeld, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{config: Config{SnajpagentNew: &SnajpagentNewServices{
				OpenRecoveryHistory: func(context.Context, SnajpagentRecoveryHistorySeat) (*SnajpagentRecoveryHistoryProjection, error) {
					return tc.projection, tc.proofErr
				},
			}}}
			header := http.Header{snajpagentEarlierAcceptHeader: tc.values}
			got, err := server.openSnajpagentRecoveryHistory(ctx, SnajpagentRecoveryHistorySeat{}, acceptsSnajpagentRecoveryHistory(header))
			if tc.wantErr {
				if !errors.Is(err, sessionlaunch.ErrHeld) || got != nil {
					t.Fatalf("unadmitted route: %v", err)
				}
			} else if err != nil || got != tc.projection {
				t.Fatalf("expected the selected route: %v", err)
			}
		})
	}
}

func TestSnajpagentRecoveryHistoryCensusScope(t *testing.T) {
	ref := agentbackend.ConversationRef{Incarnation: strings.Repeat("a", 64), NativeID: strings.Repeat("b", 32)}
	admission := history.ProtectedIntervalAdmission{
		Cut: history.Watermark{Sequence: 11}, Boundary: history.Watermark{Sequence: 12},
	}
	admission.Owner.InstanceID = strings.Repeat("c", 32)
	bound := history.Watermark{Sequence: 18}
	steering := inputdelivery.ManagedAttempt{
		Key:         inputdelivery.ManagedKey{Kind: inputdelivery.ManagedCommunication, Conversation: ref.NativeID},
		Intent:      inputdelivery.ManagedIntent{Incarnation: ref.Incarnation, TurnID: strings.Repeat("d", 32)},
		Claim:       &inputdelivery.ManagedClaim{SessionID: ref.NativeID, InstanceID: admission.Owner.InstanceID},
		InputIssued: true,
		InputProof:  inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted, Sequence: 14},
	}
	for _, tc := range []struct {
		name string
		edit func(*inputdelivery.ManagedAttempt)
		want bool
	}{
		{"current steering", func(*inputdelivery.ManagedAttempt) {}, true},
		{"crossed key", func(row *inputdelivery.ManagedAttempt) { row.Key.Conversation = ref.Incarnation }, false},
		{"crossed incarnation", func(row *inputdelivery.ManagedAttempt) { row.Intent.Incarnation = "" }, false},
		{"crossed session", func(row *inputdelivery.ManagedAttempt) { row.Claim.SessionID = "" }, false},
		{"successor effect at boundary", func(row *inputdelivery.ManagedAttempt) { row.InputProof.Sequence = 12 }, false},
		{"effect after W", func(row *inputdelivery.ManagedAttempt) { row.InputProof.Sequence = 19 }, false},
		{"old claim with fresh effect", func(row *inputdelivery.ManagedAttempt) { row.Claim.InstanceID = strings.Repeat("e", 32) }, false},
		{"old settled effect", func(row *inputdelivery.ManagedAttempt) {
			row.Claim.InstanceID = strings.Repeat("e", 32)
			row.InputProof.Sequence = 11
		}, true},
		{"missing successor frontier", func(row *inputdelivery.ManagedAttempt) { row.Intent.TurnID = "" }, false},
		{"settled successor Direct", func(row *inputdelivery.ManagedAttempt) {
			row.Key.Kind, row.Key.Conversation, row.Intent.TurnID = inputdelivery.ManagedDirect, ref.Incarnation, ""
			row.Intent.Frontier.Sequence = 13
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, claim := steering, *steering.Claim
			row.Claim = &claim
			tc.edit(&row)
			issuers := snajpagentRecoveryCensusIssuers(admission, bound)
			if _, got := snajpagentRecoveryCensusRow(row, ref, admission, issuers); got != tc.want {
				t.Fatalf("admission = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestSnajpagentRecoveryHistoryCensusEarlierIssuer(t *testing.T) {
	ref := agentbackend.ConversationRef{Incarnation: strings.Repeat("a", 64), NativeID: strings.Repeat("b", 32)}
	origin := ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: strings.Repeat("c", 32)}
	idle := ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: strings.Repeat("d", 32)}
	current := ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: strings.Repeat("e", 32)}
	old := strings.Repeat("f", 32)
	first, end, latest := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	admission := history.ProtectedIntervalAdmission{
		Owner: current, Cut: history.Watermark{Sequence: 11},
		Boundary: history.Watermark{Sequence: 12, End: 1200, SHA256: first},
		Chain: &history.ReleasedIntervalChain{BoundaryOwner: origin, Seals: []ownerlaunch.StoppedJournalSnapshot{
			{JournalSnapshot: ownerlaunch.JournalSnapshot{Owner: origin, Sequence: 20, End: 2000, SHA256: end}},
			{JournalSnapshot: ownerlaunch.JournalSnapshot{Owner: idle, Sequence: 20, End: 2000, SHA256: end}},
		}},
	}
	issuers := snajpagentRecoveryCensusIssuers(admission, history.Watermark{Sequence: 29, End: 2900, SHA256: latest})
	for _, tc := range []struct {
		name, instance string
		frontier       inputdelivery.ManagedFrontier
		effect         uint64
		state          inputdelivery.ManagedProofState
		issuer         ownerlaunch.Owner
		ok             bool
	}{
		{"original B owner", origin.InstanceID, inputdelivery.ManagedFrontier{Sequence: 12, End: 1200, SHA256: first}, 20, inputdelivery.ManagedProofAccepted, origin, true},
		{"current owner", current.InstanceID, inputdelivery.ManagedFrontier{Sequence: 20, End: 2000, SHA256: end}, 21, inputdelivery.ManagedProofAccepted, current, true},
		{"old prefix", old, inputdelivery.ManagedFrontier{Sequence: 10}, 11, inputdelivery.ManagedProofAccepted, ownerlaunch.Owner{}, true},
		{"unknown fresh", old, inputdelivery.ManagedFrontier{Sequence: 12}, 13, inputdelivery.ManagedProofAccepted, ownerlaunch.Owner{}, false},
		{"effect crosses cut", origin.InstanceID, inputdelivery.ManagedFrontier{Sequence: 12, End: 1200, SHA256: first}, 21, inputdelivery.ManagedProofAccepted, origin, false},
		{"idle owner cannot produce", idle.InstanceID, inputdelivery.ManagedFrontier{Sequence: 20, End: 2000, SHA256: end}, 21, inputdelivery.ManagedProofAccepted, idle, false},
		{"current cannot reach before own cut", current.InstanceID, inputdelivery.ManagedFrontier{Sequence: 12, End: 1200, SHA256: first}, 13, inputdelivery.ManagedProofAccepted, current, false},
		{"frontier digest crossed", current.InstanceID, inputdelivery.ManagedFrontier{Sequence: 20, End: 2000, SHA256: latest}, 21, inputdelivery.ManagedProofAccepted, current, false},
		{"frontier offset crossed", current.InstanceID, inputdelivery.ManagedFrontier{Sequence: 20, End: 2100, SHA256: end}, 21, inputdelivery.ManagedProofAccepted, current, false},
		{"frontier after current cut", current.InstanceID, inputdelivery.ManagedFrontier{Sequence: 30, End: 3000, SHA256: latest}, 31, inputdelivery.ManagedProofAccepted, current, false},
		{"prior unresolved input", origin.InstanceID, inputdelivery.ManagedFrontier{Sequence: 12, End: 1200, SHA256: first}, 0, inputdelivery.ManagedProofPending, origin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := inputdelivery.ManagedAttempt{
				Key:         inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Conversation: ref.Incarnation},
				Intent:      inputdelivery.ManagedIntent{Incarnation: ref.Incarnation, Frontier: tc.frontier},
				Claim:       &inputdelivery.ManagedClaim{SessionID: ref.NativeID, InstanceID: tc.instance},
				InputIssued: true, InputProof: inputdelivery.ManagedInputProof{State: tc.state, Sequence: tc.effect},
			}
			issuer, ok := snajpagentRecoveryCensusRow(row, ref, admission, issuers)
			if ok != tc.ok || issuer != tc.issuer {
				t.Fatalf("matched issuer or scope incorrectly: %t", ok)
			}
		})
	}
	t.Run("first owner still binds B", func(t *testing.T) {
		admission.Owner = origin
		admission.Chain = &history.ReleasedIntervalChain{BoundaryOwner: origin}
		issuers := snajpagentRecoveryCensusIssuers(admission, history.Watermark{Sequence: 20, End: 2000, SHA256: end})
		row := inputdelivery.ManagedAttempt{
			Key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Conversation: ref.Incarnation},
			Intent: inputdelivery.ManagedIntent{Incarnation: ref.Incarnation,
				Frontier: inputdelivery.ManagedFrontier{Sequence: 12, End: 1200, SHA256: first}},
			Claim:       &inputdelivery.ManagedClaim{SessionID: ref.NativeID, InstanceID: origin.InstanceID},
			InputIssued: true, InputProof: inputdelivery.ManagedInputProof{State: inputdelivery.ManagedProofAccepted, Sequence: 13},
		}
		if issuer, ok := snajpagentRecoveryCensusRow(row, ref, admission, issuers); !ok || issuer != origin {
			t.Fatal("first owner did not retain the exact B frontier")
		}
		row.Intent.Frontier.SHA256 = end
		if _, ok := snajpagentRecoveryCensusRow(row, ref, admission, issuers); ok {
			t.Fatal("first owner accepted a crossed B frontier")
		}
	})
}

func TestSnajpagentRecoveryHistoryLeadCallerRefusesFallback(t *testing.T) {
	f := newProtectedHistoryFixture(t, true, false)
	var proofErr error
	calls := 0
	f.server.config.SnajpagentNew = &SnajpagentNewServices{
		OpenRecoveryHistory: func(ctx context.Context, seat SnajpagentRecoveryHistorySeat) (*SnajpagentRecoveryHistoryProjection, error) {
			calls++
			if seat.Scope != f.audience.receipt || seat.Conversation != f.audience.handle.Conversation || seat.Ready != nil ||
				seat.Lead.Input.RequestID != f.initialID || seat.Lead.Input.Sequence != f.initialSeq || ctx.Err() != nil {
				t.Fatal("lead route did not pass the admitted seat")
			}
			return nil, proofErr
		},
	}
	proofErr = sessionlaunch.ErrHeld
	for _, accept := range []string{"", snajpagentEarlierVersion, snajpagentRecoveryHistoryVersion} {
		req := f.request(t.Context(), f.path, f.grant, f.grant.scope)
		if accept != "" {
			req.Header.Set(snajpagentEarlierAcceptHeader, accept)
		}
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
		f.server.Handler().ServeHTTP(response, req)
		assertProtectedHistoryHeld(t, response.ResponseRecorder)
		if response.Header().Get(snajpagentPublicHistoryHeader) != "" {
			t.Fatal("held recovery advertised a History projection")
		}
	}
	if calls != 3 || f.opens.Load() != 0 || f.reads.Load() != 0 {
		t.Fatal("held recovery reached ordinary source selection")
	}
	proofErr = nil
	assertProtectedHistoryPage(t, f.read(t.Context()), f)
	if calls != 4 || f.opens.Load() != 1 || f.reads.Load() != 1 {
		t.Fatal("proved ordinary read did not retain its source")
	}
}

func TestSnajpagentRecoveryHistoryPublication(t *testing.T) {
	for _, scenario := range []string{"empty lead", "fresh member", "leader grant lost at decode", "member grant lost after prepare",
		"lead scope revoked before body", "progress current", "progress grant lost at decode", "progress scope revoked before write"} {
		t.Run(scenario, func(t *testing.T) {
			member := "lead"
			if strings.Contains(scenario, "member") {
				member = "member"
			}
			ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: "/fixture", Slug: "workspace",
				Incarnation: strings.Repeat("a", 64)}, Backend: snajpagentNewBackend,
				Member: member, Incarnation: strings.Repeat("b", 64), NativeID: strings.Repeat("c", 32)}
			id := backend.Identity{BackendID: string(ref.Backend), ScopeKey: "scope", ConversationID: ref.NativeID, Directory: "/fixture"}
			bound := history.Watermark{Sequence: 10, End: 6400, SHA256: strings.Repeat("d", 64)}
			var scope SnajpagentReceiptScope
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			grant := &snajpagentHistoryGrant{ctx: ctx}
			runtime := &snajpagentHistoryRuntime{grants: map[SnajpagentReceiptScope]*snajpagentHistoryGrant{scope: grant}}
			readProgress := strings.HasPrefix(scenario, "progress")
			sourceCalls := 0
			reader, err := history.NewReader(history.View{Identity: id, Conversation: ref, Watermark: bound, Status: "idle"},
				protectedHistorySourceFunc(func(_ context.Context, req history.PageRequest) (history.NativePage, error) {
					sourceCalls++
					if strings.HasSuffix(scenario, "at decode") {
						delete(runtime.grants, scope)
					}
					if readProgress {
						return history.NativePage{}, &history.ReadProgress{Continuation: strings.Repeat("e", 64)}
					}
					result := history.NativePage{Target: req.Target, Watermark: req.Watermark}
					if scenario == "fresh member" {
						result.Rows = []history.Row{{ID: "fresh", Role: "assistant", Text: "fresh masked answer"}}
					}
					return result, nil
				}), [32]byte{1})
			if err != nil {
				t.Fatal(err)
			}
			response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder()}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			checks := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				transport := newSnajpagentHistoryTransport(w)
				defer transport.abortUnfinished()
				page := &snajpagentRecoveryHistoryPage{Reader: reader, ctx: t.Context(), runtime: runtime, grant: grant, transport: transport,
					check: func(ctx context.Context) error {
						checks++
						if scenario == "lead scope revoked before body" && checks == 3 ||
							scenario == "progress scope revoked before write" && checks == 2 {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					}}
				defer page.close()
				result, err := page.ReadPage(t.Context(), id, "")
				var stepped *backend.ReadProgress
				if errors.As(err, &stepped) {
					_ = transport.writeReadProgress()
					return
				}
				if err != nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if scenario == "member grant lost after prepare" {
					cancel()
				}
				var value any = result
				if member != "lead" {
					value = map[string]any{"member": member, "transcript": result}
				}
				transport.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(transport).Encode(value)
			})
			aborted := recordProtectedHistoryAbort(handler, response, req)
			if sourceCalls != 1 {
				t.Fatalf("one native read expected, got %d", sourceCalls)
			}
			switch scenario {
			case "empty lead", "fresh member":
				if aborted || response.Code != http.StatusOK || response.flushes != 1 ||
					response.Result().Header.Get(snajpagentPublicHistoryHeader) != "interval-v1" || !json.Valid(response.Body.Bytes()) {
					t.Fatalf("admitted result failed: status %d, flushes %d", response.Code, response.flushes)
				}
			case "progress current":
				if aborted || response.Code != http.StatusAccepted || response.flushes != 1 ||
					response.Result().Header.Get(snajpagentPublicHistoryHeader) != "" || !json.Valid(response.Body.Bytes()) {
					t.Fatal("progress was not guarded and rowless")
				}
			default:
				if response.flushes != 0 || json.Valid(response.Body.Bytes()) ||
					(response.Body.String() != "" && response.Body.String() != "{") {
					t.Fatal("withdrawn publication exposed data or a continuation")
				}
			}
		})
	}
}
