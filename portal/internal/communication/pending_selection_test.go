package communication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"golang.org/x/sys/unix"
)

func TestPendingSelectionRefreshAndReconciliation(t *testing.T) {
	ctx := context.Background()
	s, ids, transport := fixture(t)
	allow(t, s, ids["a"], "b")
	id := send(t, s, ids["a"], "b", 1)
	check := func(reads uint64, count int) {
		t.Helper()
		ms, err := s.Pending(ctx)
		if err != nil || len(ms) != count || s.Store.pendingReads != reads {
			t.Fatalf("pending %d reads%d: %v", len(ms), s.Store.pendingReads, err)
		}
		selected, err := s.PendingEndpointIDs(ctx)
		if err != nil || len(selected) != count || s.Store.pendingReads != reads {
			t.Fatalf("pending IDs %d reads%d: %v", len(selected), s.Store.pendingReads, err)
		}
		for i := range ms {
			if selected[i] != ms[i].ID {
				t.Fatal("ID order differs from full selection")
			}
		}
	}
	check(1, 1)
	check(1, 1)
	// External readiness changes without a file change; unchanged pending is retried.
	transport.held = "fixture hold"
	if err := s.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	check(2, 1)
	transport.held = ""
	transport.lost = true
	if err := s.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	check(3, 1)
	// An uncertain submission remains actionable and reconciles, never resends.
	transport.lost = false
	if err := s.Dispatch(ctx, id); err != nil {
		t.Fatal(err)
	}
	check(4, 0)
	check(4, 0)
	if transport.sends != 1 {
		t.Fatal("uncertain delivery resent")
	}
	path := filepath.Join(s.Store.directory, "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	check(5, 0)
	tmp := filepath.Join(s.Store.directory, ".replacement")
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	check(6, 0)
	restarted := s
	restarted.Store = &Store{directory: s.Store.directory, workspace: s.Store.workspace}
	if _, err = restarted.Pending(ctx); err != nil || restarted.Store.pendingReads != 1 {
		t.Fatal("restart did not discover", err)
	}
	if err = os.WriteFile(path, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Pending(ctx); err == nil {
		t.Fatal("malformed changed ledger served cached pending")
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	check(8, 0)
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(9, 0)
}

func pendingProjectionFixture(t testing.TB, text string) Service {
	t.Helper()
	store, err := NewStore(t.TempDir(), "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	a, b := Identity{"a", "thread-a", "incarnation-a"}, Identity{"b", "thread-b", "incarnation-b"}
	pi := PiEndpoint{Backend: "pi", Session: monitoroperation.PiSessionRecord{Workspace: "/workspace", Slug: "pi", Incarnation: strings.Repeat("a", 64)}, LeadIncarnation: strings.Repeat("b", 64), NativeID: "pi-lead"}
	from, legacy, target := EndpointRecord{Codex: &a}, EndpointRecord{Codex: &b}, EndpointRecord{Pi: &pi}
	at := time.Unix(1700000000, 0).UTC()
	grant, piGrant := strings.Repeat("a", 32), strings.Repeat("b", 32)
	p := PiCommunicationState{Schema: 2, Workspace: "/workspace", Grants: []PiGrantRecord{
		{ID: grant, A: from, B: legacy, ApprovedBy: "a", Approval: "fixture approval", CreatedAt: at},
		{ID: piGrant, A: from, B: target, ApprovedBy: "a", Approval: "fixture approval", CreatedAt: at},
	}}
	for i, status := range []string{"pending", "pending", "held", "submitting", "delivered", "canceled", "held", "held"} {
		m := PiMessageRecord{ID: fmt.Sprintf("%032x", i+1), GrantID: grant, From: from, To: legacy, Text: text, CreatedAt: at, Status: status}
		if i == 1 || i >= 6 {
			m.GrantID, m.To = piGrant, target
			if i >= 6 {
				outcome := "accepted"
				if i == 7 {
					outcome = "not_submitted"
				}
				m.PiDelivery = &monitoroperation.PiDeliveryRecord{Outcome: outcome,
					Settings: monitoroperation.PiSettingsRecord{Provider: "fixture", AccountRef: "account", Model: "model", Thinking: "low", PolicyRevision: strings.Repeat("c", 64), Revision: 1},
					Input:    monitoroperation.PiInputRecord{Conversation: monitoroperation.PiConversationRecord{Session: pi.Session, Backend: "pi", Member: "lead", Incarnation: pi.LeadIncarnation, NativeID: pi.NativeID}, OperationID: m.ID, Action: "send", Digest: strings.Repeat("d", 64)}}
			}
		} else if i >= 2 && i <= 4 {
			m.Envelope = "fixed fixture envelope"
			m.Options = &codex.TurnOptions{Model: "retained", AdditionalContext: map[string]codex.AdditionalContextEntry{"fixture": {Kind: "application", Value: "retained"}}}
		}
		p.Messages = append(p.Messages, m)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store.directory, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"state.lock": nil, "state.json": data} {
		if err := os.WriteFile(filepath.Join(store.directory, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return Service{Store: store}
}

func TestPendingEndpointIDsMixedAndDetached(t *testing.T) {
	s := pendingProjectionFixture(t, "fixture payload")
	ctx := context.Background()
	full, err := s.PendingEndpoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{fmt.Sprintf("%032x", 2), fmt.Sprintf("%032x", 1), fmt.Sprintf("%032x", 3), fmt.Sprintf("%032x", 4)}
	ids, err := s.PendingEndpointIDs(ctx)
	if err != nil || !reflect.DeepEqual(ids, want) || len(full) != len(want) || s.Store.pendingReads != 1 {
		t.Fatal("mixed selection/order or warm read changed", err)
	}
	for i := range full {
		if full[i].ID != ids[i] {
			t.Fatal("full and ID projection disagree")
		}
	}
	ids[0] = "mutated"
	full[0].To.Pi.NativeID = "mutated"
	full[1].From.Codex.Thread = "mutated"
	full[1].Text = "mutated"
	full[2].Options.AdditionalContext["fixture"] = codex.AdditionalContextEntry{Kind: "application", Value: "mutated"}
	again, err := s.PendingEndpoints(ctx)
	if err != nil || again[0].To.Pi.NativeID != "pi-lead" || again[1].From.Codex.Thread != "thread-a" || again[1].Text != "fixture payload" || again[2].Options.AdditionalContext["fixture"].Value != "retained" {
		t.Fatal("full projection leaked mutable cache aliases", err)
	}
	if ids, err := s.PendingEndpointIDs(ctx); err != nil || !reflect.DeepEqual(ids, want) || s.Store.pendingReads != 1 {
		t.Fatal("ID projection leaked cache aliases or reread unchanged state", err)
	}
	empty, err := NewStore(t.TempDir(), "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := (Service{Store: empty}).PendingEndpointIDs(ctx); err != nil || ids != nil {
		t.Fatal("absent state did not retain nil selection", err)
	}
}

func TestPendingEndpointIDsRejectChangedStateAndCanceledLock(t *testing.T) {
	for _, kind := range []string{"malformed", "trailing", "oversized", "mixed-backend", "replaced", "canceled-lock"} {
		t.Run(kind, func(t *testing.T) {
			s := pendingProjectionFixture(t, "fixture")
			ctx := context.Background()
			if _, err := s.PendingEndpointIDs(ctx); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(s.Store.directory, "state.json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "canceled-lock" {
				f, err := os.OpenFile(filepath.Join(s.Store.directory, "state.lock"), os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(ctx)
				cancel()
				if ids, err := s.PendingEndpointIDs(ctx); !errors.Is(err, context.Canceled) || ids != nil {
					t.Fatal("canceled selection returned stale IDs", err)
				}
				return
			}
			switch kind {
			case "malformed":
				data = []byte("{broken")
			case "trailing":
				data = append(data, []byte(" {}")...)
			case "oversized":
				data = make([]byte, maxStateBytes+1)
			case "mixed-backend":
				data = []byte(strings.ReplaceAll(string(data), `"backend":"pi"`, `"backend":"unsupported"`))
			case "replaced":
				data = []byte(strings.ReplaceAll(string(data), `"status":"pending"`, `"status":"canceled"`))
			}
			tmp := filepath.Join(s.Store.directory, ".replacement")
			if err := os.WriteFile(tmp, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
			ids, err := s.PendingEndpointIDs(ctx)
			if kind == "replaced" {
				want := []string{fmt.Sprintf("%032x", 3), fmt.Sprintf("%032x", 4)}
				if err != nil || !reflect.DeepEqual(ids, want) || s.Store.pendingReads != 2 {
					t.Fatal("replacement did not refresh eligibility", err)
				}
			} else if err == nil || ids != nil {
				t.Fatal("changed invalid state returned stale IDs", err)
			}
		})
	}
}

func TestPendingEndpointIDsDoNotAuthorizeDispatch(t *testing.T) {
	for _, change := range []string{"grant", "binding", "cancel", "valid"} {
		t.Run(change, func(t *testing.T) {
			s, identities, transport := fixture(t)
			ctx := context.Background()
			allow(t, s, identities["a"], "b")
			id := send(t, s, identities["a"], "b", 1)
			ids, err := s.PendingEndpointIDs(ctx)
			if err != nil || !reflect.DeepEqual(ids, []string{id}) {
				t.Fatal("candidate missing", err)
			}
			switch change {
			case "grant":
				if _, err := s.Run(ctx, identities["a"], Request{Action: "revoke", Peer: "b"}); err != nil {
					t.Fatal(err)
				}
			case "binding":
				current := identities["b"]
				current.Thread = "replacement-current-thread"
				identities["b"] = current
			case "cancel":
				if err := s.Store.locked(ctx, true, func(st *state) error {
					st.Messages[0].Status = "canceled"
					return s.Store.save(st)
				}); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 2; i++ {
				if err := s.Dispatch(ctx, ids[0]); err != nil {
					t.Fatal(err)
				}
			}
			want := 0
			if change == "valid" {
				want = 1
			}
			if transport.sends != want {
				t.Fatalf("native submissions=%d, want%d", transport.sends, want)
			}
		})
	}
}

func BenchmarkPendingProjection(b *testing.B) {
	for _, projection := range []string{"full", "ids"} {
		b.Run(projection, func(b *testing.B) {
			s := pendingProjectionFixture(b, strings.Repeat("p", 8*1024))
			ctx := context.Background()
			if _, err := s.PendingEndpointIDs(ctx); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var err error
				if projection == "full" {
					_, err = s.PendingEndpoints(ctx)
				} else {
					_, err = s.PendingEndpointIDs(ctx)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if s.Store.pendingReads != 1 {
				b.Fatal("benchmark did not use unchanged warm selection")
			}
		})
	}
}
