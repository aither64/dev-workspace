package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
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
		if d.managed && feature == sessionview.GoalReadCapability {
			features = append(features, sessionview.GoalPolicyCapability, sessionview.GoalMutateCapability)
		}
		if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
			"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID, "features": features,
		}); err != nil {
			return err
		}
		if feature == sessionview.GoalReadCapability {
			state := snajpagentGoalState(revision, true)
			if d.managed {
				state["state"].(initialInputFrame)["managed_goal_policy_v1"] = initialInputFrame{
					"phase": "active", "policy_generation": 1, "enabled": true, "selectable": false,
				}
			}
			if err := w.reply(state); err != nil {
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

func TestSnajpagentGoalDirectoryCompactedFields(t *testing.T) {
	const revision = 8
	policy := sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Generation: 1, Enabled: true}
	selection, parent := strings.Repeat("1", 32), strings.Repeat("2", 32)
	for _, tc := range []struct {
		name      string
		want      error
		directory bool
		fallback  bool
		field     backend.GoalDirectoryField
		reader    string
		status    sessionview.GoalStatus
		absent    bool
		native    bool
		broken    bool
	}{
		{name: "exact refusal", directory: true, fallback: true},
		{name: "native blocker", field: backend.GoalDirectoryBlocker, reader: "/qualified", native: true},
		{name: "native absent wait", field: backend.GoalDirectoryWaitFor, reader: "/qualified", native: true, absent: true},
		{name: "native wait missing", field: backend.GoalDirectoryWaitFor, reader: "/qualified", want: backend.ErrGoalMissing},
		{name: "native wait stale", field: backend.GoalDirectoryWaitFor, reader: "/qualified", want: backend.ErrGoalStale},
		{name: "malformed native blocker", field: backend.GoalDirectoryBlocker, reader: "/qualified", want: backend.ErrGoalUnavailable},
		{name: "different revision", want: backend.ErrGoalStale},
		{name: "missing goal", want: backend.ErrGoalMissing},
		{name: "missing directory row", directory: true, want: backend.ErrGoalMissing},
		{name: "directory revision changed", directory: true, want: backend.ErrGoalStale},
		{name: "wrong owner", want: backend.ErrGoalUnavailable},
		{name: "extra refusal field", want: backend.ErrGoalUnavailable},
		{name: "old reader", field: backend.GoalDirectoryBlocker, want: backend.ErrGoalUnavailable},
		{name: "blocked blocker", field: backend.GoalDirectoryBlocker, reader: "/qualified", directory: true, fallback: true, status: sessionview.GoalBlocked},
		{name: "blocked wait", field: backend.GoalDirectoryWaitFor, reader: "/qualified", directory: true, fallback: true, status: sessionview.GoalBlocked},
		{name: "absent wait", field: backend.GoalDirectoryWaitFor, reader: "/qualified", directory: true, fallback: true, status: sessionview.GoalBlocked, absent: true},
		{name: "broken helper", field: backend.GoalDirectoryWaitFor, reader: "/qualified", directory: true, fallback: true,
			status: sessionview.GoalBlocked, broken: true, want: backend.ErrGoalUnavailable},
		{name: "unblocked row", field: backend.GoalDirectoryBlocker, reader: "/qualified", directory: true, status: sessionview.GoalPaused, want: backend.ErrGoalUnavailable},
		{name: "right denied", want: backend.ErrGoalUnavailable},
		{name: "right withdrawn after read", field: backend.GoalDirectoryBlocker, reader: "/qualified", directory: true, fallback: true,
			status: sessionview.GoalBlocked, want: backend.ErrGoalUnavailable},
		{name: "interrupted read", directory: true, fallback: true, want: backend.ErrGoalUnavailable},
		{name: "stale scope", want: backend.ErrGoalStale},
		{name: "legacy peer", want: backend.ErrGoalUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := snajpagentGoalFixture()
			d.managed = true
			scope, field := d.observationAt(revision, policy), tc.field
			if field == "" {
				field = backend.GoalDirectoryObjective
			}
			status := tc.status
			if status == "" {
				status = sessionview.GoalPaused
			}
			if tc.name == "stale scope" {
				scope = d.observationAt(revision-1, policy)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls, opens, publications := 0, 0, 0
			d.openOptionalReader = func(ctx context.Context) (string, error) {
				opens++
				return tc.reader, ctx.Err()
			}
			d.field = func(ctx context.Context, got backend.Identity, gotScope backend.GoalDirectoryScope,
				gotID string, gotField backend.GoalDirectoryField,
			) error {
				if got != d.identity || gotScope != scope || gotID != selection || gotField != field {
					t.Error("field right used a different admitted selection")
					return backend.ErrGoalUnavailable
				}
				if tc.name == "right denied" || tc.name == "right withdrawn after read" && calls > 0 {
					return backend.ErrGoalUnavailable
				}
				return ctx.Err()
			}
			d.publish = func(ctx context.Context, _ backend.Identity) error {
				publications++
				return ctx.Err()
			}
			literal := "  retained field\n"
			d.fallback = func(_ context.Context, read snajpagentGoalRead, row sessionview.GoalRow,
				gotField backend.GoalDirectoryField, reader string,
			) (snajpagentGoalFieldProof, error) {
				calls++
				if read.scope != scope || read.native.GoalSetRevision != revision || read.native.Policy != policy ||
					read.native.Owner != d.owner || row.ID != selection || row.Revision != 2 || row.Status != status ||
					row.Parent == nil || *row.Parent != parent || row.ReplacedBy != nil || gotField != field || reader != tc.reader {
					t.Errorf("fallback used a different admitted selection: %+v", row)
				}
				if tc.name == "interrupted read" {
					cancel()
				}
				if tc.broken {
					return snajpagentGoalFieldProof{}, backend.ErrGoalUnavailable
				}
				if tc.absent {
					return snajpagentGoalFieldProof{}, nil
				}
				return snajpagentGoalFieldProof{value: &literal}, nil
			}
			feature := sessionview.GoalReadCapability
			var script func(*initialInputWirePeer) error
			switch tc.name {
			case "legacy peer":
				feature = ""
			case "stale scope", "right denied":
			default:
				script = func(w *initialInputWirePeer) error {
					request := snajpagentGoalWire(d.owner, "goal_field", revision)
					request["goal_id"], request["field"] = selection, string(field)
					reply := maps.Clone(request)
					delete(reply, "goal_id")
					delete(reply, "field")
					reply["status"] = "unavailable"
					if tc.native {
						reply["status"], reply["goal_id"], reply["field"] = "ok", selection, string(field)
						if tc.absent {
							reply["value"] = nil
						} else {
							reply["value"] = literal
						}
					}
					switch tc.name {
					case "different revision", "native wait stale":
						reply["goal_set_revision"] = revision + 1
					case "missing goal", "native wait missing":
						reply["status"] = "missing"
					case "wrong owner":
						reply["instance"] = strings.Repeat("f", 32)
					case "extra refusal field", "malformed native blocker":
						reply["value"] = "unexpected"
					}
					if err := w.exchange(request, reply); err != nil || !tc.directory {
						return err
					}
					pageRequest := snajpagentGoalWire(d.owner, "goal_read", revision)
					pageRequest["after"], pageRequest["accounting"] = nil, true
					pageReply := snajpagentGoalWire(d.owner, "goal_page", revision)
					if tc.name == "directory revision changed" {
						pageReply["status"], pageReply["goal_set_revision"] = "conflict", revision+1
						return w.exchange(pageRequest, pageReply)
					}
					rows := []initialInputFrame{}
					if tc.fallback || tc.status != "" {
						rows = append(rows, initialInputFrame{"id": strings.Repeat("3", 32), "status": "blocked",
							"revision": 7, "locked": false, "turns": 0, "parent": nil, "replaced_by": nil})
						rows = append(rows, initialInputFrame{"id": selection, "status": status,
							"revision": 2, "locked": false, "turns": 1, "parent": parent, "replaced_by": nil})
					}
					pageReply["status"], pageReply["goals"], pageReply["next"] = "ok", rows, nil
					return w.exchange(pageRequest, pageReply)
				}
			}
			done := installSnajpagentGoalPeer(t, &d, feature, revision, script)
			value, err := d.ReadGoalField(ctx, d.identity, scope, selection, field)
			awaitInitialInputPeer(t, done)
			if err != tc.want || (calls == 1) != tc.fallback || calls > 1 {
				t.Fatalf("got error %v and %d fallback calls, want %v and fallback %v", err, calls, tc.want, tc.fallback)
			}
			wantOpen := field != backend.GoalDirectoryObjective && tc.directory || tc.name == "old reader"
			if (opens == 1) != wantOpen || opens > 1 {
				t.Fatalf("unexpected optional reader qualifications: %d", opens)
			}
			if tc.want == nil {
				if (value == nil) != tc.absent || value != nil && *value != literal || publications != 1 {
					t.Fatal("proved field did not publish once")
				}
			} else if value != nil || publications != 0 {
				t.Fatal("held field was published")
			}
		})
	}
}

func TestSnajpagentGoalPageWithObjectiveKeepsOneNativeObservation(t *testing.T) {
	const revision = 8
	for _, name := range []string{"direct", "compacted", "ambiguous", "denied", "crossed"} {
		t.Run(name, func(t *testing.T) {
			d := snajpagentGoalFixture()
			d.managed = true
			goal, literal := strings.Repeat("1", 32), "fixture objective"
			var checkPublication func(context.Context) error
			d.guardObjective = func(check func(context.Context) error) { checkPublication = check }
			if name == "denied" {
				d.field = func(context.Context, backend.Identity, backend.GoalDirectoryScope, string, backend.GoalDirectoryField) error {
					return sessionlaunch.ErrHeld
				}
			}
			publications, connections, fallbacks := 0, 0, 0
			d.publish = func(ctx context.Context, _ backend.Identity) error {
				publications++
				return ctx.Err()
			}
			d.fallback = func(_ context.Context, read snajpagentGoalRead, row sessionview.GoalRow, field backend.GoalDirectoryField, reader string,
			) (snajpagentGoalFieldProof, error) {
				fallbacks++
				if row.ID != goal || row.Revision != 2 || row.Status != sessionview.GoalBlocked ||
					read.native.GoalSetRevision != revision || field != backend.GoalDirectoryObjective || reader != "" {
					t.Errorf("unexpected pinned fallback row: %+v", row)
				}
				return snajpagentGoalFieldProof{value: &literal}, nil
			}
			done := installSnajpagentGoalPeer(t, &d, sessionview.GoalReadCapability, revision, func(w *initialInputWirePeer) error {
				request := snajpagentGoalWire(d.owner, "goal_read", revision)
				request["after"], request["accounting"] = nil, true
				page := snajpagentGoalWire(d.owner, "goal_page", revision)
				row := initialInputFrame{"id": goal, "status": "blocked", "revision": 2, "locked": false,
					"turns": 0, "parent": nil, "replaced_by": nil}
				rows := []initialInputFrame{row}
				if name == "ambiguous" {
					sibling := maps.Clone(row)
					sibling["id"] = strings.Repeat("2", 32)
					rows = append(rows, sibling)
				}
				page["status"], page["goals"], page["next"] = "ok", rows, nil
				if err := w.exchange(request, page); err != nil || name == "ambiguous" || name == "denied" {
					return err
				}
				request = snajpagentGoalWire(d.owner, "goal_field", revision)
				request["goal_id"], request["field"] = goal, "objective"
				field := snajpagentGoalWire(d.owner, "goal_field", revision)
				switch name {
				case "compacted":
					field["status"] = "unavailable"
				case "crossed":
					field["status"], field["goal_set_revision"] = "conflict", revision+1
				default:
					field["status"], field["goal_id"], field["field"], field["value"] = "ok", goal, "objective", literal
				}
				return w.exchange(request, field)
			})
			connect := d.connect
			d.connect = func(ctx context.Context) (*sessionview.Client, func(context.Context) error, error) {
				connections++
				return connect(ctx)
			}
			page, objective, err := d.ReadGoalPageWithObjective(t.Context(), d.identity)
			awaitInitialInputPeer(t, done)
			wantError := map[string]error{"denied": backend.ErrGoalFieldDenied, "crossed": backend.ErrGoalStale}[name]
			if connections != 1 || err != wantError || (fallbacks == 1) != (name == "compacted") {
				t.Fatalf("read: %d connections, %d fallbacks, error %v", connections, fallbacks, err)
			}
			if wantError != nil {
				if page.Scope != "" || objective != nil || publications != 0 || checkPublication != nil {
					t.Fatal("held objective published")
				}
				return
			}
			if !page.Valid() || publications != 1 {
				t.Fatal("page did not publish exactly once")
			}
			if name == "ambiguous" {
				if objective != nil || checkPublication != nil {
					t.Fatal("ambiguous page read a field")
				}
				return
			}
			if objective == nil || objective.Scope != page.Scope || objective.ID != goal ||
				objective.Value == nil || *objective.Value != literal || checkPublication == nil || checkPublication(t.Context()) != nil {
				t.Fatal("selected field lost scope or publication guard")
			}
		})
	}
}

func TestSnajpagentGoalObjectiveFrozenScope(t *testing.T) {
	scope := sessionview.GoalReadScope{
		Owner:           sessionview.Identity{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)},
		GoalSetRevision: 8,
		Policy:          sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive, Generation: 2, Enabled: true},
	}
	before := sessionview.State{
		Sequence: 10, End: 1000, SHA256: strings.Repeat("a", 64), Schema: 7,
		Active: true, ActiveTurnID: strings.Repeat("c", 32),
		ActiveGoals: sessionview.ActiveGoals{Owner: scope.Owner, GoalSetRevision: scope.GoalSetRevision},
		GoalPolicy:  scope.Policy, AuthDirectory: sessionview.ManagedAuthDirectory{Device: 1, Inode: 2},
		Provider: "gateway", Model: "primary", Effort: "high",
	}
	frozen := before
	frozen.Sequence++
	frozen.End += 20
	frozen.SHA256 = strings.Repeat("b", 64)
	if !sameSnajpagentGoalObjectiveScope(before, frozen, scope) {
		t.Fatal("an unrelated append before the pin held the selected read")
	}
	later := frozen
	later.Sequence++
	later.End += 20
	later.SHA256 = strings.Repeat("c", 64)
	if !sameSnajpagentGoalObjectiveScope(frozen, frozen, scope) ||
		!sameSnajpagentGoalObjectiveScope(frozen, later, scope) {
		t.Fatal("the frozen cut or a later append held publication")
	}
	for name, change := range map[string]func(*sessionview.State){
		"owner":          func(s *sessionview.State) { s.ActiveGoals.Owner.InstanceID = "" },
		"revision":       func(s *sessionview.State) { s.ActiveGoals.GoalSetRevision++ },
		"policy":         func(s *sessionview.State) { s.GoalPolicy.Generation++ },
		"auth directory": func(s *sessionview.State) { s.AuthDirectory.Inode++ },
		"provider":       func(s *sessionview.State) { s.Provider = "other" },
		"turn":           func(s *sessionview.State) { s.ActiveTurnID = strings.Repeat("d", 32) },
		"no turn":        func(s *sessionview.State) { s.ActiveTurnID = "" },
		"finished":       func(s *sessionview.State) { s.Active, s.ActiveTurnID = false, "" },
		"sequence only":  func(s *sessionview.State) { s.End = frozen.End },
		"end only":       func(s *sessionview.State) { s.Sequence = frozen.Sequence },
	} {
		t.Run(name, func(t *testing.T) {
			fresh := later
			change(&fresh)
			if sameSnajpagentGoalObjectiveScope(frozen, fresh, scope) {
				t.Fatal("changed scope or inconsistent cut admitted")
			}
		})
	}
	changedHash := frozen
	changedHash.SHA256 = later.SHA256
	if sameSnajpagentGoalObjectiveScope(frozen, changedHash, scope) ||
		sameSnajpagentGoalObjectiveScope(frozen, before, scope) {
		t.Fatal("replaced or reversed cut admitted")
	}
	frozen.Active, frozen.ActiveTurnID = false, ""
	later.Active, later.ActiveTurnID = false, ""
	if !sameSnajpagentGoalObjectiveScope(frozen, frozen, scope) ||
		sameSnajpagentGoalObjectiveScope(frozen, later, scope) {
		t.Fatal("idle selection did not require the exact cut")
	}
}

func TestSnajpagentGoalDirectoryMountedMutations(t *testing.T) {
	t.Run("original", func(t *testing.T) { testSnajpagentMountedGoals(t, "", false) })
	t.Run("paired", func(t *testing.T) {
		testSnajpagentMountedGoals(t, "/nix/store/"+strings.Repeat("a", 32)+"-paired-fixture", false)
	})
	t.Run("retained fixed Full", func(t *testing.T) {
		testSnajpagentMountedGoals(t, "/nix/store/"+strings.Repeat("b", 32)+"-retained-fixture", true)
	})
}

func testSnajpagentMountedGoals(t *testing.T, pairedApp string, retainedFull bool) {
	t.Helper()
	peer := newSnajpagentCompositionPeer()
	peer.launchAppStorePath = pairedApp
	peer.configureRetained = func(receipt *snajpagentCreationReceipt, spec *sessionlaunch.Spec) {
		receipt.Snajpagent.GoalPolicyV1 = true
		spec.Worker.GoalPolicyV1 = true
		if retainedFull {
			team, err := freezeSnajpagentNewTeam(managedFullTeamFixture(1), nil)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Schema, receipt.Request.Team = snajpagentTeamNewReceiptSchema, team
			receipt.Snajpagent.IRCControlVersion = 2
			receipt.Snajpagent.NativeTeamFallback = true
			receipt.Snajpagent.FixedPrimarySelection = true
			spec.Worker = newSnajpagentLaunchSpec(*receipt, snajpagentNewRuntime{installedWeb: true}).Worker
		}
	}
	var gateway []string
	if retainedFull {
		gateway = []string{"fixture-gateway"}
	}
	f := newProtectedHistoryFixtureWithPeer(t, false, false, true, peer, gateway...)
	allow := func(ctx context.Context) error { return ctx.Err() }
	operator := true
	var write atomic.Bool
	write.Store(true)
	installed := &SnajpagentNewServices{
		GatewayTurns: GatewayTurnsWrite, ManagedSessionV1: true,
		CheckGoalPolicy: allow, CheckGoalField: allow,
		CheckOperator: func(ctx context.Context) error {
			if !operator {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
		CheckGoalWrite: func(ctx context.Context) error {
			if !write.Load() {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		},
	}
	writerApp := f.config.PackageRoot
	if pairedApp != "" {
		writerApp = pairedApp
		pair := &SnajpagentPairedWriter{PackageRoot: pairedApp, Check: allow}
		if retainedFull {
			installed.RetainedPairedWriter = pair
			installed.CheckTeam, installed.CheckNativeTeam, installed.CheckNativeTeamGoals = allow, allow, allow
		} else {
			installed.PairedWriter = pair
		}
	}
	if retainedFull {
		f.server.Close()
		config := f.config
		fixture := config.SnajpagentHistory
		config.SnajpagentHistory, config.SnajpagentNew = nil, installed
		installed.HostStateRoot = fixture.HostStateRoot
		installed.HostHelper = "/nix/store/" + strings.Repeat("a", 32) + "-fixture/bin/workspace-snajpagent-host"
		installed.GatewayProvider, installed.CheckHistoryPair = gateway[0], allow
		installed.CheckAuthority = allow
		config.CheckSnajpagentColdAdmission = func(ctx context.Context, _ *os.File) error { return ctx.Err() }
		server, err := New(config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(server.Close)
		if !server.snajpagentProtectedPaging() {
			t.Fatal("installed protected paging is unavailable")
		}
		server.snajpagentHistory.services.protected.host = f.host
		server.installedTeams = &agentteams.Installed{Managed: true, Catalog: &agentteams.Catalog{SchemaVersion: 6, ExecutionAccess: "full_access"}}
		f.server = server
	} else {
		f.openMounted(t, allow, allow)
		f.server.config.SnajpagentNew = installed
	}
	var browserScope string
	if retainedFull {
		landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
		grant, _ := f.server.snajpagentHistory.observedHistoryGrant(f.audience.receipt)
		if landing.Code != http.StatusOK || grant == nil || !strings.Contains(landing.Body.String(), "data-protected-lead") {
			t.Fatalf("protected Full landing = %d", landing.Code)
		}
		browserScope = grant.scope
	} else {
		browserScope = f.mountedLanding(t)
	}
	path := "/codex/conversations/" + f.audience.receipt.Slug + "/goal?view=directory"
	owner := sessionview.Identity{SessionID: peer.owner.SessionID, InstanceID: peer.owner.InstanceID}
	policy := initialInputFrame{"selectable": false, "policy_generation": 0, "enabled": false, "phase": "active"}
	revision := uint64(0)
	sequenceOffset := uint64(0)
	goalID, status := strings.Repeat("1", 32), "blocked"
	var done <-chan error
	var exchange func(*initialInputWirePeer) error
	connects := 0
	services := f.server.snajpagentHistory.services.protected
	services.direct = &snajpagentDirectNative{connect: func(ctx context.Context, dotdir, executable string, got ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		connects++
		if got != peer.owner || filepath.Base(dotdir) != "dotdir" || executable != filepath.Join(writerApp, "bin", "snajpagent") ||
			!strings.HasPrefix(group, "/system.slice/workspace-snajpagent-session@") {
			return nil, nil, errors.New("goal directory used a different owner connection")
		}
		state := snajpagentGoalState(revision, false)
		stateFields := state["state"].(initialInputFrame)
		stateFields[sessionview.GoalPolicyMarker] = policy
		stateFields["seq"], stateFields["end"] = revision+2+sequenceOffset, (revision+2+sequenceOffset)*100
		socket, terminal := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", "control", "receipts", sessionview.GoalReadCapability, sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability, sessionview.SnapshotReadyCapability},
			}); err != nil {
				return err
			}
			if err := w.reply(state); err != nil {
				return err
			}
			if err := exchange(w); err != nil {
				return err
			}
			return w.closed()
		})
		done = terminal
		client, err := sessionview.Dial(ctx, socket, owner)
		return client, allow, err
	}}
	accounting := func(w *initialInputWirePeer) error {
		request := snajpagentGoalWire(owner, "goal_read", revision)
		request["after"], request["accounting"] = nil, true
		reply := snajpagentGoalWire(owner, "goal_page", revision)
		rows := []initialInputFrame{}
		if revision != 0 {
			rows = append(rows, initialInputFrame{"id": goalID, "status": status, "revision": revision,
				"locked": false, "turns": 0, "parent": nil, "replaced_by": nil})
		}
		reply["status"], reply["next"], reply["goals"] = "ok", nil, rows
		return w.exchange(request, reply)
	}
	readPage := func(t *testing.T) backend.GoalDirectoryScope {
		t.Helper()
		exchange = accounting
		response := f.mountedRequest(t, path, browserScope, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("mounted Goal GET: status %d", response.Code)
		}
		awaitInitialInputPeer(t, done)
		var page struct {
			Scope backend.GoalDirectoryScope
			Goals []struct{ ID, Status string }
		}
		if json.Unmarshal(response.Body.Bytes(), &page) != nil || page.Scope == "" {
			t.Fatalf("goal directory = %d %s", response.Code, response.Body.String())
		}
		if revision == 0 && len(page.Goals) != 0 || revision != 0 &&
			(len(page.Goals) != 1 || page.Goals[0].ID != goalID || page.Goals[0].Status != status) {
			t.Fatal("goal accounting did not match the admitted revision")
		}
		return page.Scope
	}
	ready := func(w *initialInputWirePeer, status string, beforeReply func()) error {
		if err := accounting(w); err != nil {
			return err
		}
		seq := revision + 2 + sequenceOffset
		request := initialInputFrame{"type": "snapshot_ready", "session": owner.SessionID, "instance": owner.InstanceID,
			"watermark": initialInputFrame{"seq": seq, "end": seq * 100, "sha256": strings.Repeat("f", 64)}}
		if revision != 0 {
			request["goal_set_revision"] = revision
		}
		reply := initialInputFrame{"type": "snapshot_ready", "status": status}
		if status == "ok" {
			reply = maps.Clone(request)
			reply["status"] = status
		}
		if err := w.expect(request); err != nil {
			return err
		}
		if beforeReply != nil {
			beforeReply()
		}
		return w.reply(reply)
	}
	post := func(goalScope backend.GoalDirectoryScope, action, id, objective string, before func()) *protectedHistoryResponse {
		t.Helper()
		body := initialInputFrame{"scope": goalScope, "action": action}
		if id != "" {
			body["id"] = id
		}
		if objective != "" {
			body["objective"] = objective
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, f.config.BaseURL+path, bytes.NewReader(data))
		request.Header.Set("Origin", f.config.BaseURL)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(snajpagentConversationScopeHeader, browserScope)
		response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(), before: before}
		f.server.Handler().ServeHTTP(response, request)
		return response
	}

	var goalScope backend.GoalDirectoryScope
	if pairedApp == "" {
		goalScope = readPage(t)
	} else {
		t.Run("runtime contention", func(t *testing.T) {
			lock, err := session.LockRuntimeExclusive(f.server.config.AuthorityDir, f.audience.receipt.Slug)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			before := connects
			response := f.mountedRequest(t, path, browserScope, nil)
			if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" || connects != before {
				t.Fatalf("contended Goal GET: status %d, native connections %d", response.Code, connects-before)
			}
		})
		t.Run("canceled during authority", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			services.checkPair = func(ctx context.Context) error {
				cancel()
				return ctx.Err()
			}
			defer func() { services.checkPair = allow }()
			before := connects
			defer func() {
				if caught := recover(); caught != http.ErrAbortHandler {
					t.Fatalf("canceled Goal GET did not abort: %v", caught)
				}
				if connects != before {
					t.Fatal("canceled Goal GET reached the native owner")
				}
			}()
			f.mountedRequest(t, path, browserScope, func(req *http.Request) {
				*req = *req.WithContext(ctx)
			})
		})
		if !t.Run("uncontended after slow authority", func(t *testing.T) {
			checks := 0
			services.checkPair = func(ctx context.Context) error {
				checks++
				if checks == 1 {
					timer := time.NewTimer(250 * time.Millisecond)
					defer timer.Stop()
					select {
					case <-timer.C:
					case <-ctx.Done():
					}
				}
				return ctx.Err()
			}
			defer func() { services.checkPair = allow }()
			goalScope = readPage(t)
		}) {
			return
		}
	}
	before := connects
	operator = false
	if response := post(goalScope, "clear", goalID, "", nil); response.Code != http.StatusNotFound || connects != before {
		t.Fatalf("unqualified operator reached the native goal: %d %s", response.Code, response.Body.String())
	}
	operator = true

	if retainedFull {
		t.Run("stepped details preserve the protected publication boundary", func(t *testing.T) {
			const reader = "/nix/store/fixture/bin/snajpagent-history-reader"
			installed := f.server.config.SnajpagentNew
			runtime := f.server.snajpagentHistory
			oldReader, oldSteps := services.openReader, services.readStepReader
			oldPaging, oldTurns, oldObserve := services.paging, services.turns, runtime.services.observeOwner
			resetLanding := func() {
				t.Helper()
				landing := f.mountedRequest(t, "/"+f.audience.receipt.Slug+"/", "", nil)
				grant, _ := runtime.observedHistoryGrant(f.audience.receipt)
				if landing.Code != http.StatusOK || grant == nil {
					t.Fatalf("fresh Goals fixture landing: code=%d", landing.Code)
				}
				browserScope = grant.scope
			}
			defer func() {
				services.openReader, services.readStepReader = oldReader, oldSteps
				services.paging, services.turns, runtime.services.observeOwner = oldPaging, oldTurns, oldObserve
				installed.SupportsHistoryGoalField, installed.CheckGoalField = nil, allow
				revision = 0
				resetLanding()
				goalScope = readPage(t)
			}()
			services.openReader = func(context.Context, string) (string, error) { return reader, nil }
			services.readStepReader = func(path string) bool { return path == reader }
			installed.SupportsHistoryGoalField = services.readStepReader
			services.paging, services.turns = true, true
			revision = 8
			observe := func(ctx context.Context, _, _ string, got ownerlaunch.Owner) (sessionview.State, error) {
				if got != peer.owner {
					return sessionview.State{}, sessionlaunch.ErrHeld
				}
				state := sessionview.State{Sequence: 10, End: 1000, SHA256: strings.Repeat("f", 64),
					Schema: 4, Provider: "fixture", Model: "fixture", Effort: "low",
					GoalPolicy: sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyActive}}
				state.ActiveGoals.Owner, state.ActiveGoals.GoalSetRevision = owner, revision
				return state, ctx.Err()
			}
			resetLanding()
			ids := []string{goalID, strings.Repeat("2", 32)}
			fields := []string{"objective", "blocker", "wait_for"}
			literal := strings.Repeat("fixture private field ", 1024)
			for _, phase := range []string{"owner refused", "direct", "direct alongside Activity",
				"canceled before write", "field denied", "presentation denied", "withdrawn",
				"owner changed during presentation", "owner changed after brace", "owner changed before flush",
				"reader changed before output", "crossed token"} {
				t.Run(phase, func(t *testing.T) {
					if phase != "owner refused" {
						runtime.services.observeOwner = observe
					}
					withdrawn := phase == "field denied"
					fieldChecks := 0
					installed.CheckGoalField = func(ctx context.Context) error {
						fieldChecks++
						if withdrawn || phase == "presentation denied" && fieldChecks > 3*len(ids)*len(fields) {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					}
					exchange = func(w *initialInputWirePeer) error {
						request := snajpagentGoalWire(owner, "goal_read", revision)
						request["after"], request["accounting"] = nil, true
						page := snajpagentGoalWire(owner, "goal_page", revision)
						rows := make([]initialInputFrame, 0, len(ids))
						for _, id := range ids {
							rows = append(rows, initialInputFrame{"id": id, "status": "blocked", "revision": 8,
								"locked": false, "turns": 0, "parent": nil, "replaced_by": nil})
						}
						page["status"], page["goals"], page["next"] = "ok", rows, nil
						if err := w.exchange(request, page); err != nil || phase == "field denied" {
							return err
						}
						for range 2 {
							for _, field := range fields {
								for i, id := range ids {
									request := snajpagentGoalWire(owner, "goal_field", revision)
									request["goal_id"], request["field"] = id, field
									reply := maps.Clone(request)
									reply["status"], reply["value"] = "ok", literal
									if field == "wait_for" && i == 1 {
										reply["value"] = nil
									}
									if err := w.exchange(request, reply); err != nil {
										return err
									}
								}
							}
						}
						return nil
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					req := httptest.NewRequestWithContext(ctx, http.MethodGet,
						f.config.BaseURL+path+"&accounting=true&details=auto", nil)
					req.Header.Set(snajpagentConversationScopeHeader, browserScope)
					req.Header.Set(conversation.ReadStepHeader, "1")
					if phase == "crossed token" {
						req.Header.Set(conversation.ReadStepHeader, strings.Repeat("c", 64))
					}
					w := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(),
						before: func() { withdrawn = phase == "withdrawn" || withdrawn }}
					var inspectDeadlines []time.Time
					var proofCeiling time.Time
					if phase == "direct" || phase == "direct alongside Activity" ||
						phase == "canceled before write" || strings.HasPrefix(phase, "owner changed") {
						defer func() { f.host.inspect = nil }()
						f.host.inspect = func(ctx context.Context, _ int32, fresh hostcontroller.HostObservation) (hostcontroller.HostObservation, error) {
							if phase == "direct alongside Activity" && goalActivityRequest(ctx) {
								return fresh, ctx.Err()
							}
							inspectDeadlines = append(inspectDeadlines, w.deadline)
							round := len(inspectDeadlines)
							if round == 3 {
								proofCeiling, _ = ctx.Deadline()
							}
							if phase == "canceled before write" && round == 2 {
								cancel()
							}
							// The presentation pass follows two literal passes and
							// the initial set of field proofs. Hold the subsequent
							// full owner check if the owner changed in that window.
							if phase == "owner changed during presentation" && fieldChecks >= 4*len(ids)*len(fields) ||
								phase == "owner changed after brace" && round == 3 ||
								phase == "owner changed before flush" && round == 4 {
								fresh.MainPID++
							}
							return fresh, ctx.Err()
						}
					}
					if phase == "reader changed before output" {
						original := services.openReader
						defer func() { services.openReader = original }()
						reads := 0
						services.openReader = func(ctx context.Context, executable string) (string, error) {
							reads++
							if reads == 3 {
								return reader + "-other", ctx.Err()
							}
							return original(ctx, executable)
						}
					}
					before := connects
					read := func() bool { return recordProtectedHistoryAbort(f.server.Handler(), w, req) }
					var aborted bool
					if phase == "direct alongside Activity" {
						state := snajpagentGoalState(revision, false)
						state["state"].(initialInputFrame)[sessionview.GoalPolicyMarker] = policy
						aborted = readGoalsDuringActivity(t, f, browserScope, state, read)
					} else {
						aborted = read()
					}
					if phase == "crossed token" {
						if connects != before || aborted || w.Code != http.StatusNotFound {
							t.Fatalf("crossed token reached owner: connections=%d, code=%d, aborted=%t", connects-before, w.Code, aborted)
						}
						return
					}
					if connects-before != 1 {
						t.Fatalf("expected one directory observation, got %d (code=%d, aborted=%t)", connects-before, w.Code, aborted)
					}
					awaitInitialInputPeer(t, done)
					switch phase {
					case "owner refused":
						// The installed observer must reject the fixture's synthetic boot identity.
						if aborted || w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "goal_unavailable") ||
							strings.Contains(w.Body.String(), literal) {
							t.Fatalf("typed owner refusal: code=%d, aborted=%t, bytes=%d", w.Code, aborted, w.Body.Len())
						}
					case "field denied", "presentation denied":
						if aborted || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "goal_field_denied") ||
							strings.Contains(w.Body.String(), literal) {
							t.Fatalf("typed field denial: code=%d, aborted=%t, bytes=%d", w.Code, aborted, w.Body.Len())
						}
					case "canceled before write":
						if !aborted || w.flushes != 0 || w.Body.Len() != 0 || len(inspectDeadlines) != 2 ||
							!inspectDeadlines[1].IsZero() {
							t.Fatalf("canceled first publication: aborted=%t, flushes=%d, bytes=%d, deadlines=%v",
								aborted, w.flushes, w.Body.Len(), inspectDeadlines)
						}
					case "withdrawn":
						if !aborted || w.flushes != 0 || w.Body.String() != "{" {
							t.Fatalf("field exposed after withdrawal: aborted=%t, flushes=%d, bytes=%d", aborted, w.flushes, w.Body.Len())
						}
					case "owner changed during presentation", "reader changed before output":
						if !aborted || w.flushes != 0 || w.Body.Len() != 0 {
							t.Fatalf("changed proof reached output: aborted=%t, flushes=%d, bytes=%d",
								aborted, w.flushes, w.Body.Len())
						}
					case "owner changed after brace":
						if !aborted || w.flushes != 0 || w.Body.String() != "{" {
							t.Fatalf("changed owner exposed field data: aborted=%t, flushes=%d, bytes=%d",
								aborted, w.flushes, w.Body.Len())
						}
					case "owner changed before flush":
						if !aborted || w.flushes != 0 || w.Body.Len() <= 1 {
							t.Fatalf("changed owner before flush: aborted=%t, flushes=%d, bytes=%d",
								aborted, w.flushes, w.Body.Len())
						}
					default:
						if len(inspectDeadlines) != 4 || !inspectDeadlines[0].IsZero() ||
							!inspectDeadlines[1].IsZero() || proofCeiling.IsZero() ||
							inspectDeadlines[2] != proofCeiling || inspectDeadlines[3] != proofCeiling ||
							!w.deadline.IsZero() {
							t.Fatalf("the socket must use its parent ceiling during proof and reset after flush: %v, parent %v",
								inspectDeadlines, proofCeiling)
						}
						var result struct {
							Scope  string
							Fields []struct {
								Scope, ID, Field string
								Value            *string
							}
						}
						if aborted || w.Code != http.StatusOK || w.flushes != 1 ||
							json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Scope == "" || len(result.Fields) != 6 {
							t.Fatalf("direct bundle: code=%d, flushes=%d, fields=%d", w.Code, w.flushes, len(result.Fields))
						}
						for i, item := range result.Fields {
							null := i == 5
							if item.Scope != result.Scope || item.ID != ids[i%2] || item.Field != fields[i/2] ||
								(item.Value == nil) != null || !null && *item.Value != literal {
								t.Fatalf("incorrect direct bundle value at %d", i)
							}
						}
					}
				})
			}
		})

		t.Run("combined open saves a native observation", func(t *testing.T) {
			revision = 8
			defer func() { revision = 0 }()
			literal := "fixture objective"
			field := func(w *initialInputWirePeer) error {
				request := snajpagentGoalWire(owner, "goal_field", revision)
				request["goal_id"], request["field"] = goalID, "objective"
				reply := maps.Clone(request)
				reply["status"], reply["value"] = "ok", literal
				return w.exchange(request, reply)
			}
			for i := 0; i < 3; i++ {
				for _, combined := range []bool{i%2 == 0, i%2 != 0} {
					before, start := connects, time.Now()
					var response *protectedHistoryResponse
					var scope backend.GoalDirectoryScope
					if combined {
						exchange = func(w *initialInputWirePeer) error {
							if err := accounting(w); err != nil {
								return err
							}
							return field(w)
						}
						response = f.mountedRequest(t, path+"&accounting=true&objective=auto", browserScope, nil)
					} else {
						scope = readPage(t)
						exchange = field
						response = f.mountedRequest(t, path+"&scope="+string(scope)+"&id="+goalID+"&field=objective", browserScope, nil)
					}
					elapsed := time.Since(start)
					awaitInitialInputPeer(t, done)
					var got struct {
						ID        string
						Scope     backend.GoalDirectoryScope
						Field     string
						Value     string
						Objective *struct {
							ID    string
							Scope backend.GoalDirectoryScope
							Field string
							Value string
						}
					}
					if response.Code != http.StatusOK || response.flushes == 0 || json.Unmarshal(response.Body.Bytes(), &got) != nil {
						t.Fatalf("Goal open result = HTTP %d, flushes %d, %s", response.Code, response.flushes, response.Body.String())
					}
					wantConnects := 2
					if combined {
						if got.Objective == nil {
							t.Fatal("accounting page omitted the selected objective")
						}
						wantConnects = 1
						scope = got.Scope
						got.ID, got.Field, got.Value, got.Scope = got.Objective.ID, got.Objective.Field, got.Objective.Value, got.Objective.Scope
					}
					if got.ID != goalID || got.Field != "objective" || got.Value != literal ||
						got.Scope == "" || got.Scope != scope || connects-before != wantConnects {
						t.Fatalf("Goal open lost the original field or native observation count: %+v, %d", got, connects-before)
					}
					t.Logf("Goals through flush: combined=%t round=%d connects=%d elapsed=%s", combined, i+1, connects-before, elapsed)
				}
			}

			t.Run("field withdrawal before flush", func(t *testing.T) {
				// Exceed the HTTP/1 write buffer so an unchecked Write could
				// expose the field even without an explicit flush.
				literal = strings.Repeat("private objective ", 1024)
				exchange = func(w *initialInputWirePeer) error {
					if err := accounting(w); err != nil {
						return err
					}
					return field(w)
				}
				installed := f.server.config.SnajpagentNew
				var withdrawn bool
				installed.CheckGoalField = func(ctx context.Context) error {
					if withdrawn {
						return sessionlaunch.ErrHeld
					}
					return ctx.Err()
				}
				defer func() { installed.CheckGoalField = allow }()
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
					f.config.BaseURL+path+"&accounting=true&objective=auto", nil)
				req.Header.Set(snajpagentConversationScopeHeader, browserScope)
				response := &protectedHistoryResponse{ResponseRecorder: httptest.NewRecorder(),
					before: func() { withdrawn = true }}
				defer func() {
					awaitInitialInputPeer(t, done)
					if caught := recover(); caught != http.ErrAbortHandler || !withdrawn ||
						response.flushes != 0 || response.Body.String() != "{" {
						t.Fatalf("withdrawn goal response: panic=%v, flushes=%d, body bytes=%d",
							caught, response.flushes, response.Body.Len())
					}
				}()
				f.server.Handler().ServeHTTP(response, req)
			})

			for _, phase := range []string{"before field read", "at presentation"} {
				t.Run("field denial preserves metadata permission "+phase, func(t *testing.T) {
					installed := f.server.config.SnajpagentNew
					checks := 0
					installed.CheckGoalField = func(ctx context.Context) error {
						checks++
						if phase == "before field read" || checks > 2 {
							return sessionlaunch.ErrHeld
						}
						return ctx.Err()
					}
					defer func() { installed.CheckGoalField = allow }()
					exchange = func(w *initialInputWirePeer) error {
						if err := accounting(w); err != nil || phase == "before field read" {
							return err
						}
						return field(w)
					}
					response := f.mountedRequest(t, path+"&accounting=true&objective=auto", browserScope, nil)
					awaitInitialInputPeer(t, done)
					if response.Code != http.StatusForbidden ||
						!strings.Contains(response.Body.String(), `"code":"goal_field_denied"`) ||
						strings.Contains(response.Body.String(), literal) {
						t.Fatalf("combined field denial = HTTP %d: %s", response.Code, response.Body.String())
					}
					readPage(t)
				})
			}
		})

		t.Run("native field and old reader work counts", func(t *testing.T) {
			revision = 8
			defer func() { revision = 0 }()
			fieldScope := readPage(t)
			for _, tc := range []struct {
				name, field, nativeStatus string
				value                     any
				httpStatus, pairChecks    int
			}{
				{name: "native blocker", field: "blocker", nativeStatus: "ok", value: "  admitted reason\n",
					httpStatus: http.StatusOK, pairChecks: 15},
				{name: "native absent wait", field: "wait_for", nativeStatus: "ok",
					httpStatus: http.StatusOK, pairChecks: 15},
				{name: "native unavailable", field: "blocker", nativeStatus: "unavailable",
					httpStatus: http.StatusServiceUnavailable, pairChecks: 11},
				{name: "native conflict", field: "wait_for", nativeStatus: "conflict",
					httpStatus: http.StatusConflict, pairChecks: 11},
			} {
				t.Run(tc.name, func(t *testing.T) {
					checks, before := 0, connects
					services.checkPair = func(ctx context.Context) error {
						checks++
						return ctx.Err()
					}
					defer func() { services.checkPair = allow }()
					services.openReader = func(context.Context, string) (string, error) {
						t.Error("unconfigured optional fallback opened a reader")
						return "", sessionlaunch.ErrHeld
					}
					defer func() { services.openReader = nil }()
					exchange = func(w *initialInputWirePeer) error {
						request := snajpagentGoalWire(owner, "goal_field", revision)
						request["goal_id"], request["field"] = goalID, tc.field
						reply := snajpagentGoalWire(owner, "goal_field", revision)
						reply["status"] = tc.nativeStatus
						if tc.nativeStatus == "ok" {
							reply["goal_id"], reply["field"], reply["value"] = goalID, tc.field, tc.value
						}
						return w.exchange(request, reply)
					}
					response := f.mountedRequest(t, path+"&scope="+string(fieldScope)+"&id="+goalID+"&field="+tc.field, browserScope, nil)
					awaitInitialInputPeer(t, done)
					if response.Code != tc.httpStatus || checks != tc.pairChecks || connects-before != 1 {
						t.Fatalf("field read = HTTP %d, %d pair checks, %d native connections; want %d/%d/1",
							response.Code, checks, connects-before, tc.httpStatus, tc.pairChecks)
					}
					if tc.httpStatus == http.StatusOK {
						var got map[string]any
						if json.Unmarshal(response.Body.Bytes(), &got) != nil ||
							!maps.Equal(got, map[string]any{"scope": string(fieldScope), "id": goalID, "field": tc.field, "value": tc.value}) {
							t.Fatal("mounted field response lost the literal or exact selection")
						}
					}
				})
			}
		})

		t.Run("failed idle holds before reserve", func(t *testing.T) {
			exchange = func(w *initialInputWirePeer) error { return ready(w, "busy", nil) }
			response := post(goalScope, "create", "", "No goal on the failed cut", nil)
			awaitInitialInputPeer(t, done)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"goal_busy"`) {
				t.Fatalf("failed idle goal = %d %s", response.Code, response.Body.String())
			}
		})
		t.Run("write grant withdrawn after exact readiness", func(t *testing.T) {
			exchange = func(w *initialInputWirePeer) error { return ready(w, "ok", func() { write.Store(false) }) }
			defer write.Store(true)
			response := post(goalScope, "create", "", "No goal on a withdrawn grant", nil)
			awaitInitialInputPeer(t, done)
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"goal_unavailable"`) {
				t.Fatalf("withdrawn Goal create = %d %s", response.Code, response.Body.String())
			}
		})

		// The next synthetic STATE represents a separately settled user turn.
		// The successful Create still has to observe the new exact cut.
		sequenceOffset = 10
	}
	for _, action := range []struct{ verb, event, nextStatus, objective string }{
		{"create", "goal_started", "active", "Do the fixture work"},
		{"edit", "goal_reworded", "active", "Do the scoped fixture work"},
		{"pause", "goal_paused", "paused", ""},
		{"resume", "goal_resumed", "active", ""},
		{"clear", "goal_cancelled", "cancelled", ""},
	} {
		id, resultID := goalID, goalID
		if action.verb == "create" {
			id, resultID = "", strings.Repeat("2", 32)
		}
		exchange = func(w *initialInputWirePeer) error {
			if action.verb == "edit" {
				request := snajpagentGoalWire(owner, "goal_field", revision)
				request["goal_id"], request["field"] = id, "objective"
				reply := maps.Clone(request)
				reply["status"], reply["value"] = "ok", "Do the fixture work"
				if err := w.exchange(request, reply); err != nil {
					return err
				}
			}
			if retainedFull && action.verb != "pause" {
				if err := ready(w, "ok", nil); err != nil {
					return err
				}
			}
			if err := w.exchange(initialInputFrame{"type": "reserve"}, initialInputFrame{"type": "reserved", "generation": 3}); err != nil {
				return err
			}
			if err := w.exchange(initialInputFrame{"type": "commit", "generation": 3}, initialInputFrame{"type": "bound", "generation": 3, "unrouted_drafts": false}); err != nil {
				return err
			}
			wire, err := w.read()
			if err != nil {
				return err
			}
			requestID, _ := wire["id"].(string)
			expected := snajpagentGoalWire(owner, "goal_mutate", revision)
			expected["id"], expected["generation"], expected["action"], expected["policy_generation"] = requestID, 3, action.verb, 0
			if id != "" {
				expected["goal_id"] = id
			}
			if action.objective != "" {
				expected["objective"] = action.objective
			}
			actualJSON, _ := json.Marshal(wire)
			expectedJSON, _ := json.Marshal(expected)
			if !snajpagentNativeID.MatchString(requestID) || !bytes.Equal(actualJSON, expectedJSON) {
				return fmt.Errorf("goal mutation = %s, want %s", actualJSON, expectedJSON)
			}
			delete(expected, "type")
			delete(expected, "generation")
			delete(expected, "id")
			if action.objective != "" {
				delete(expected, "objective")
				expected["objective_sha256"] = planDigest(action.objective)
			}
			next := revision + sequenceOffset + 3
			return w.reply(initialInputFrame{"type": "result", "id": requestID, "operation": "goal_mutate", "status": "committed",
				"expected": expected, "draft_cleared": 0, "event": action.event, "goal_id": resultID, "goal_set_revision": next, "seq": next,
				"watermark": initialInputFrame{"seq": next, "end": next * 100, "sha256": strings.Repeat("f", 64)}})
		}
		conversation := f.audience.handle.Conversation
		response := post(goalScope, action.verb, id, action.objective, func() {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
			defer cancel()
			if unlock, err := f.server.lockSnajpagentDeliveryConversation(ctx, conversation, false); err == nil {
				unlock()
				t.Error("goal mutation released the conversation lease before the response")
			}
		})
		var result backend.GoalDirectoryMutationResult
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.ID != resultID ||
			result.Scope == "" || result.Scope == goalScope {
			t.Fatalf("mounted goal %s = %d %s", action.verb, response.Code, response.Body.String())
		}
		awaitInitialInputPeer(t, done)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		unlock, err := f.server.lockSnajpagentDeliveryConversation(ctx, conversation, false)
		cancel()
		if err != nil {
			t.Fatalf("goal %s retained a conversation lease: %v", action.verb, err)
		}
		unlock()
		revision, goalID, status = revision+sequenceOffset+3, resultID, action.nextStatus
		sequenceOffset = 0
		goalScope = readPage(t)
		if goalScope != result.Scope {
			t.Fatalf("goal %s returned a scope different from its fresh directory", action.verb)
		}
	}
	write.Store(false)
	exchange = func(*initialInputWirePeer) error { return nil } // denial must precede reserve
	if response := post(goalScope, "clear", goalID, "", nil); response.Code != http.StatusServiceUnavailable ||
		!strings.Contains(response.Body.String(), `"code":"goal_unavailable"`) {
		t.Fatalf("withdrawn write grant = %d %s", response.Code, response.Body.String())
	}
	awaitInitialInputPeer(t, done)
}

type goalActivityRequestKey struct{}

func goalActivityRequest(ctx context.Context) bool {
	marked, _ := ctx.Value(goalActivityRequestKey{}).(bool)
	return marked
}

func readGoalsDuringActivity(t *testing.T, f *protectedHistoryFixture, scope string, state initialInputFrame, read func() bool) bool {
	t.Helper()
	services := f.server.snajpagentHistory.services.protected
	original := services.direct
	native := *original
	entered, resume := make(chan (<-chan error), 1), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	native.connect = func(ctx context.Context, dotdir, executable string, owner ownerlaunch.Owner, group string) (*sessionview.Client, func(context.Context) error, error) {
		if !goalActivityRequest(ctx) {
			release()
			return original.connect(ctx, dotdir, executable, owner, group)
		}
		socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
			if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
				"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
				"features": []string{"observe", sessionview.GoalReadCapability,
					sessionview.GoalMutateCapability, sessionview.GoalPolicyCapability},
			}); err != nil {
				return err
			}
			<-resume
			if err := w.reply(state); err != nil {
				return err
			}
			return w.closed()
		})
		client, err := sessionview.Dial(ctx, socket, sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
		entered <- done
		return client, func(ctx context.Context) error { return ctx.Err() }, err
	}
	services.direct = &native
	defer func() { services.direct = original }()
	result := make(chan *protectedHistoryResponse, 1)
	go func() {
		result <- f.mountedRequest(t, "/codex/conversations/"+f.audience.receipt.Slug+"/activity", scope, func(r *http.Request) {
			*r = *r.WithContext(context.WithValue(r.Context(), goalActivityRequestKey{}, true))
		})
	}()
	var done <-chan error
	select {
	case done = <-entered:
	case w := <-result:
		release()
		t.Fatalf("Activity did not reach its native read: HTTP %d", w.Code)
	case <-time.After(snajpagentSnapshotTimeout):
		release()
		<-result
		t.Fatal("Activity did not reach its native read")
	}
	defer release()
	aborted := read()
	release()
	activity := <-result
	awaitInitialInputPeer(t, done)
	if activity.Code != http.StatusOK || !strings.Contains(activity.Body.String(), `"currentState":"idle"`) {
		t.Fatalf("overlapping Activity = %d %s", activity.Code, activity.Body)
	}
	return aborted
}
