package web

import (
	"context"
	"crypto/sha256"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func snajpagentGoalFixture() snajpagentGoalDirectory {
	owner := sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	return snajpagentGoalDirectory{
		owner: owner, audience: "fixture-audience", grant: "fixture-grant",
		key: sha256.Sum256([]byte("disposable test key")),
		identity: backend.Identity{BackendID: snajpagentNewBackend, ConversationID: owner.SessionID,
			ScopeKey: "fixture-scope", Directory: "/work/fixture", Generation: owner.InstanceID},
		ref: agentbackend.ConversationRef{
			Session: agentbackend.SessionRef{Workspace: "/work", Slug: "fixture", Incarnation: strings.Repeat("c", 64)},
			Backend: snajpagentNewBackend, Member: "lead", Incarnation: strings.Repeat("d", 64), NativeID: owner.SessionID,
		},
		read:    func(ctx context.Context, _ backend.Identity) error { return ctx.Err() },
		publish: func(ctx context.Context, _ backend.Identity) error { return ctx.Err() },
		field: func(ctx context.Context, _ backend.Identity, _ backend.GoalDirectoryScope, _ string, _ backend.GoalDirectoryField) error {
			return ctx.Err()
		},
	}
}

func snajpagentGoalState(revision uint64, active bool) initialInputFrame {
	var turn any
	if active {
		turn = strings.Repeat("e", 32)
	}
	return initialInputFrame{"type": "state", "state": initialInputFrame{
		"schema": 4, "seq": revision + 2, "end": (revision + 2) * 100, "sha256": strings.Repeat("f", 64),
		"active": active, "active_turn_id": turn, "goal_set_revision": revision, "active_goal_count": 0,
		"provider": "fixture", "model": "fixture", "effort": "low", "service_tier": "",
	}}
}

func installSnajpagentGoalPeer(t *testing.T, d *snajpagentGoalDirectory, feature string, revision uint64,
	run func(*initialInputWirePeer) error) <-chan error {
	t.Helper()
	owner := d.owner
	socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
		features := []string{"observe"}
		if feature != "" {
			features = append(features, feature)
		}
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
		}); err != nil {
			return err
		}
		if feature == sessionview.GoalReadCapability {
			if err := w.reply(snajpagentGoalState(revision, true)); err != nil {
				return err
			}
		}
		if run != nil {
			if err := run(w); err != nil {
				return err
			}
		}
		return w.closed()
	})
	d.connect = func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
		client, _, err := sessionview.DialWithPeer(ctx, socket, owner)
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	return done
}

func snajpagentGoalWire(owner sessionview.Identity, kind string, revision uint64) initialInputFrame {
	return initialInputFrame{"type": kind, "session": owner.SessionID, "instance": owner.InstanceID, "goal_set_revision": revision}
}

func TestSnajpagentGoalDirectoryProjectsOnlyMetadata(t *testing.T) {
	for _, empty := range []bool{false, true} {
		name := "signed maximum"
		if empty {
			name = "proved empty at revision zero"
		}
		t.Run(name, func(t *testing.T) {
			d := snajpagentGoalFixture()
			d.field = nil
			var revision uint64
			rows := []initialInputFrame{}
			id, parent := strings.Repeat("1", 32), strings.Repeat("2", 32)
			if !empty {
				revision = 15
				rows = append(rows, initialInputFrame{"id": id, "status": "blocked", "revision": int64(math.MaxInt64),
					"locked": true, "turns": int64(math.MaxInt64), "parent": parent, "replaced_by": nil})
			}
			done := installSnajpagentGoalPeer(t, &d, sessionview.GoalReadCapability, revision, func(w *initialInputWirePeer) error {
				req := snajpagentGoalWire(d.owner, "goal_read", revision)
				req["after"] = nil
				reply := snajpagentGoalWire(d.owner, "goal_page", revision)
				reply["status"], reply["goals"], reply["next"] = "ok", rows, nil
				return w.exchange(req, reply)
			})
			page, err := d.ReadGoalPage(t.Context(), d.identity, "")
			awaitInitialInputPeer(t, done)
			if err != nil || !page.Valid() || page.Scope != d.observation(revision) || page.Next != nil || len(page.Goals) != len(rows) {
				t.Fatalf("private page: %+v, %v", page, err)
			}
			if !empty {
				row := page.Goals[0]
				if row.ID != id || row.Status != backend.GoalDirectoryBlocked || row.Revision != math.MaxInt64 ||
					row.Turns != math.MaxInt64 || !row.Locked || row.Parent == nil || *row.Parent != parent || row.ReplacedBy != nil {
					t.Fatalf("changed metadata: %+v", row)
				}
			}
		})
	}
}

func TestSnajpagentGoalDirectoryTokensBindExactScope(t *testing.T) {
	d := snajpagentGoalFixture()
	scope, id := d.observation(9), strings.Repeat("1", 32)
	token := d.continuation(scope, id)
	raw, err := snajpagentGoalToken.DecodeString(string(token))
	if err != nil || len(scope) != 43 || len(token) != 86 || len(raw) != 64 || string(raw[:32]) != id {
		t.Fatalf("unexpected token shape: %v", err)
	}
	if cut, err := d.cut(scope, token); err != nil || cut != id {
		t.Fatalf("valid cursor: %s, %v", cut, err)
	}
	for i, mutate := range []func(*snajpagentGoalDirectory){
		func(r *snajpagentGoalDirectory) { r.key[0] ^= 1 },
		func(r *snajpagentGoalDirectory) { r.identity.ScopeKey += "other" },
		func(r *snajpagentGoalDirectory) { r.identity.Directory += "other" },
		func(r *snajpagentGoalDirectory) { r.identity.Generation += "other" },
		func(r *snajpagentGoalDirectory) { r.ref.Session.Workspace += "other" },
		func(r *snajpagentGoalDirectory) { r.ref.Session.Slug += "other" },
		func(r *snajpagentGoalDirectory) { r.ref.Session.Incarnation = strings.Repeat("f", 64) },
		func(r *snajpagentGoalDirectory) { r.ref.Member = "member" },
		func(r *snajpagentGoalDirectory) { r.ref.Incarnation = strings.Repeat("0", 64) },
		func(r *snajpagentGoalDirectory) { r.owner.SessionID = strings.Repeat("0", 32) },
		func(r *snajpagentGoalDirectory) { r.owner.InstanceID = strings.Repeat("0", 32) },
		func(r *snajpagentGoalDirectory) { r.audience += "other" },
		func(r *snajpagentGoalDirectory) { r.grant += "other" },
	} {
		changed := d
		mutate(&changed)
		other := changed.observation(9)
		if other == scope {
			t.Fatalf("change %d crossed the same scope", i)
		}
		if _, err := changed.cut(other, token); err != backend.ErrGoalStale {
			t.Fatalf("change %d accepted the original cursor: %v", i, err)
		}
	}

	raw[0] = '2'
	for _, unreadable := range []backend.GoalDirectoryContinuation{
		token + "=", token[:20] + "\n" + token[21:], token[:85] + "B",
		backend.GoalDirectoryContinuation(snajpagentGoalToken.EncodeToString(raw)),
	} {
		if _, err := d.cut(scope, unreadable); err != backend.ErrGoalStale {
			t.Fatalf("noncanonical or altered cursor accepted: %v", err)
		}
	}
	done := installSnajpagentGoalPeer(t, &d, sessionview.GoalReadCapability, 10, nil)
	if page, err := d.ReadGoalPage(t.Context(), d.identity, token); err != backend.ErrGoalStale || page.Goals != nil {
		t.Fatalf("stale revision admitted a continuation: %+v, %v", page, err)
	}
	awaitInitialInputPeer(t, done)
}

func TestSnajpagentGoalDirectoryHoldsCrossedAuthorityAndObservation(t *testing.T) {
	for _, mode := range []string{"foreign identity", "denied", "old pause only", "foreign peer", "lost peer",
		"withdrawn read", "publication withdrawn", "native conflict", "crossed reply", "newer pushed revision"} {
		t.Run(mode, func(t *testing.T) {
			d := snajpagentGoalFixture()
			ctx, id := t.Context(), d.identity
			want := backend.ErrGoalUnavailable
			switch mode {
			case "foreign identity", "denied":
				d.connect = func(context.Context) (*sessionview.Client, func(context.Context) error, error) {
					t.Fatal("foreign or denied directory opened a client")
					return nil, nil, nil
				}
				if mode == "foreign identity" {
					id.Generation = strings.Repeat("f", 32)
				} else {
					d.read = func(context.Context, backend.Identity) error { return errors.New("private denial") }
				}
				if page, err := d.ReadGoalPage(ctx, id, ""); err != want || page.Goals != nil {
					t.Fatalf("directory authority = %+v, %v", page, err)
				}
				return
			}

			feature := sessionview.GoalReadCapability
			if mode == "old pause only" {
				feature, want = sessionview.GoalPauseCapability, backend.ErrGoalUnsupported
			}
			if mode == "foreign peer" || mode == "lost peer" {
				feature = ""
			}
			var script func(*initialInputWirePeer) error
			if mode == "native conflict" || mode == "newer pushed revision" {
				want = backend.ErrGoalStale
			}
			if mode != "old pause only" && mode != "foreign peer" && mode != "lost peer" {
				owner := d.owner
				script = func(w *initialInputWirePeer) error {
					req := snajpagentGoalWire(owner, "goal_read", 7)
					req["after"] = nil
					if err := w.expect(req); err != nil {
						return err
					}
					reply := snajpagentGoalWire(owner, "goal_page", 7)
					reply["status"], reply["goals"], reply["next"] = "ok", []initialInputFrame{}, nil
					switch mode {
					case "native conflict":
						reply = snajpagentGoalWire(owner, "goal_page", 8)
						reply["status"] = "conflict"
					case "crossed reply":
						reply["instance"] = strings.Repeat("0", 32)
					case "newer pushed revision":
						if err := w.reply(snajpagentGoalState(8, true)); err != nil {
							return err
						}
					}
					return w.reply(reply)
				}
			}
			if mode == "foreign peer" {
				d.owner.InstanceID = strings.Repeat("0", 32)
			}
			done := installSnajpagentGoalPeer(t, &d, feature, 7, script)
			if mode == "foreign peer" {
				d.owner.InstanceID = id.Generation
			}
			if mode == "lost peer" {
				connect := d.connect
				d.connect = func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
					client, _, err := connect(ctx)
					return client, func(context.Context) error { return sessionview.ErrIdentity }, err
				}
			}
			reads := 0
			if mode == "withdrawn read" {
				d.read = func(ctx context.Context, id backend.Identity) error {
					reads++
					if reads == 4 {
						return errors.New("private withdrawal")
					}
					return ctx.Err()
				}
			}
			if mode == "publication withdrawn" {
				d.publish = func(context.Context, backend.Identity) error { return errors.New("publication denied") }
			}
			page, err := d.ReadGoalPage(ctx, id, "")
			awaitInitialInputPeer(t, done)
			if err != want || page.Goals != nil || page.Scope != "" || page.Next != nil {
				t.Fatalf("crossed page = %+v, %v; want %v", page, err, want)
			}
		})
	}
}

func TestSnajpagentGoalDirectoryFieldsStayIndependentlyAdmitted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field backend.GoalDirectoryField
		wire  any
		want  error
	}{
		{name: "literal", field: backend.GoalDirectoryObjective, wire: "  objective\n"},
		{name: "nullable", field: backend.GoalDirectoryWaitFor},
		{name: "null objective invalid", field: backend.GoalDirectoryObjective, want: backend.ErrGoalUnavailable},
		{name: "exact missing", field: backend.GoalDirectoryObjective, want: backend.ErrGoalMissing},
		{name: "crossed missing", field: backend.GoalDirectoryObjective, want: backend.ErrGoalUnavailable},
		{name: "field withdrawn", field: backend.GoalDirectoryObjective, wire: "fixture-only text", want: backend.ErrGoalUnavailable},
		{name: "field denied", field: backend.GoalDirectoryObjective, want: backend.ErrGoalUnavailable},
		{name: "scope stale", field: backend.GoalDirectoryObjective, want: backend.ErrGoalStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := snajpagentGoalFixture()
			scope, goal := d.observation(7), strings.Repeat("1", 32)
			if tc.name == "scope stale" {
				scope = d.observation(6)
			}
			permits := 0
			d.field = func(ctx context.Context, id backend.Identity, got backend.GoalDirectoryScope, target string, field backend.GoalDirectoryField) error {
				permits++
				if id != d.identity || got != scope || target != goal || field != tc.field {
					t.Error("field grant was checked against a different selection")
					return backend.ErrGoalUnavailable
				}
				if tc.name == "field denied" || tc.name == "field withdrawn" && permits == 2 || tc.name == "crossed missing" && permits == 2 {
					return backend.ErrGoalUnavailable
				}
				return ctx.Err()
			}
			var script func(*initialInputWirePeer) error
			if tc.name != "field denied" && tc.name != "scope stale" {
				script = func(w *initialInputWirePeer) error {
					req := snajpagentGoalWire(d.owner, "goal_field", 7)
					req["goal_id"], req["field"] = goal, string(tc.field)
					reply := snajpagentGoalWire(d.owner, "goal_field", 7)
					switch tc.name {
					case "exact missing", "crossed missing":
						reply["status"] = "missing"
					default:
						reply["status"], reply["goal_id"], reply["field"], reply["value"] = "ok", goal, string(tc.field), tc.wire
					}
					return w.exchange(req, reply)
				}
			}
			done := installSnajpagentGoalPeer(t, &d, sessionview.GoalReadCapability, 7, script)
			value, err := d.ReadGoalField(t.Context(), d.identity, scope, goal, tc.field)
			awaitInitialInputPeer(t, done)
			if err != tc.want {
				t.Fatalf("field error %v, want %v", err, tc.want)
			}
			if tc.want == nil && tc.wire != nil {
				if value == nil || *value != tc.wire {
					t.Fatal("permitted literal field changed")
				}
			} else if value != nil {
				t.Fatal("null or held field supplied text")
			}
			wantPermits := 2
			switch tc.name {
			case "scope stale":
				wantPermits = 0
			case "field denied":
				wantPermits = 1
			}
			if permits != wantPermits {
				t.Fatalf("field grant checked %d times, want %d", permits, wantPermits)
			}
		})
	}
}
