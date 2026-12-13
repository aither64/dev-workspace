package sessionview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

var goalScope = GoalReadScope{Owner: testIdentity, GoalSetRevision: 25}

func goalReadRequest(scope GoalReadScope, after any) wireObject {
	return wireObject{"type": "goal_read", "session": scope.Owner.SessionID, "instance": scope.Owner.InstanceID,
		"goal_set_revision": scope.GoalSetRevision, "after": after}
}

func goalFieldRequest(scope GoalReadScope, id string, field GoalField) wireObject {
	return wireObject{"type": "goal_field", "session": scope.Owner.SessionID, "instance": scope.Owner.InstanceID,
		"goal_set_revision": scope.GoalSetRevision, "goal_id": id, "field": field}
}

func goalReadReply(kind, status string, revision uint64) wireObject {
	return wireObject{"type": kind, "status": status, "session": testSession, "instance": testInstance,
		"goal_set_revision": revision}
}

func goalPageReply(scope GoalReadScope, rows []wireObject, next any) wireObject {
	reply := goalReadReply("goal_page", "ok", scope.GoalSetRevision)
	reply["goals"], reply["next"] = rows, next
	return reply
}

func goalFieldReply(scope GoalReadScope, id string, field GoalField, value any) wireObject {
	reply := goalReadReply("goal_field", "ok", scope.GoalSetRevision)
	reply["goal_id"], reply["field"], reply["value"] = id, field, value
	return reply
}

func goalWireRow(id string, status GoalStatus) wireObject {
	return wireObject{"id": id, "status": status, "revision": 1, "locked": false, "turns": 0,
		"parent": nil, "replaced_by": nil}
}

func TestGoalReadOneExchangePerCall(t *testing.T) {
	rows := make([]wireObject, goalPageRows)
	for i := range rows {
		rows[i] = goalWireRow(fmt.Sprintf("%032x", i+1), GoalCancelled)
	}
	cut := rows[len(rows)-1]["id"].(string)
	row := goalWireRow(testRequest, GoalBlocked)
	row["revision"], row["turns"], row["locked"], row["parent"] = uint64(math.MaxInt64), uint64(math.MaxInt64), true, testQueue
	literal := strings.Repeat("\"\\", maxPromptBytes/2)
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalReadCapability)
		o.reply(goalState(25, 25, 0, nil))
		o.want(goalReadRequest(goalScope, nil))
		o.reply(goalState(26, 25, 0, nil))
		o.reply(goalPageReply(goalScope, rows, cut))
		o.want(goalReadRequest(goalScope, cut))
		o.reply(goalPageReply(goalScope, []wireObject{row}, nil))
		o.want(goalFieldRequest(goalScope, testRequest, GoalObjective))
		o.reply(goalFieldReply(goalScope, testRequest, GoalObjective, literal))
		o.want(goalFieldRequest(goalScope, testRequest, GoalBlocker))
		o.reply(goalFieldReply(goalScope, testRequest, GoalBlocker, nil))
		o.want(goalFieldRequest(goalScope, testQueue, GoalObjective))
		o.reply(goalReadReply("goal_field", "missing", goalScope.GoalSetRevision))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	state, err := client.NextState(t.Context())
	scope := GoalReadScope{Owner: state.ActiveGoals.Owner, GoalSetRevision: state.ActiveGoals.GoalSetRevision}
	if err != nil || scope != goalScope || state.ActiveGoals.ActiveGoalCount != 0 {
		t.Fatalf("read-only goal observation = %+v, %v", state, err)
	}
	if _, err := client.LookupGoalPauseReceipt(t.Context(), pauseTarget); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("read-only capability granted pause lookup: %v", err)
	}
	first, err := client.ReadGoalPage(t.Context(), scope, nil)
	if err != nil || first.Next == nil || *first.Next != cut || len(first.Goals) != goalPageRows || first.Goals[0].ID != rows[0]["id"] {
		t.Fatalf("first goal page limit or cut: %v", err)
	}
	state, err = client.NextState(t.Context())
	if err != nil || state.Sequence != 26 || state.ActiveGoals.GoalSetRevision != scope.GoalSetRevision {
		t.Fatalf("interleaved state not retained: %+v, %v", state, err)
	}
	second, err := client.ReadGoalPage(t.Context(), scope, first.Next)
	if err != nil || second.Next != nil || len(second.Goals) != 1 {
		t.Fatalf("final page = %+v, %v", second, err)
	}
	got := second.Goals[0]
	if got.ID != testRequest || got.Status != GoalBlocked || !got.Locked || got.Revision != math.MaxInt64 ||
		got.Turns != math.MaxInt64 || got.Parent == nil || *got.Parent != testQueue || got.ReplacedBy != nil {
		t.Fatalf("bad exact goal row: %+v", got)
	}
	value, err := client.ReadGoalField(t.Context(), scope, testRequest, GoalObjective)
	if err != nil || value == nil || *value != literal {
		t.Fatalf("maximal escaped objective did not round trip: %v", err)
	}
	if value, err := client.ReadGoalField(t.Context(), scope, testRequest, GoalBlocker); err != nil || value != nil {
		t.Fatalf("null blocker = %v, %v", value != nil, err)
	}
	if value, err := client.ReadGoalField(t.Context(), scope, testQueue, GoalObjective); !errors.Is(err, ErrGoalMissing) || value != nil {
		t.Fatalf("missing goal = %v, %v", value != nil, err)
	}
}

func TestGoalReadCapabilityAndEmpty(t *testing.T) {
	for _, feature := range []string{"", GoalPauseCapability, GoalReadCapability} {
		t.Run("feature="+feature, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				if feature == "" {
					o.hello()
				} else {
					o.hello(feature)
				}
				state := goalState(0, 0, 0, nil)
				state["state"].(wireObject)["sha256"] = strings.Repeat("0", 64)
				o.reply(state)
				if feature == GoalReadCapability {
					o.want(goalReadRequest(GoalReadScope{Owner: testIdentity}, nil))
					o.reply(goalPageReply(GoalReadScope{Owner: testIdentity}, []wireObject{}, nil))
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			state, err := client.NextState(t.Context())
			wantOwner := testIdentity
			if feature == "" {
				wantOwner = Identity{}
			}
			if err != nil || state.ActiveGoals.Owner != wantOwner {
				t.Fatalf("observed owner = %+v, %v", state.ActiveGoals, err)
			}
			page, err := client.ReadGoalPage(t.Context(), GoalReadScope{Owner: testIdentity}, nil)
			if feature == GoalReadCapability {
				if err != nil || page.Goals == nil || len(page.Goals) != 0 || page.Next != nil {
					t.Fatalf("exact empty page = %+v, %v", page, err)
				}
			} else if !errors.Is(err, ErrUnsupported) || page.Goals != nil {
				t.Fatalf("unsupported became absence: %+v, %v", page, err)
			}
		})
	}
}

func TestGoalReadScopeAndConflict(t *testing.T) {
	scope := goalScope
	newScope := scope
	newScope.GoalSetRevision++
	cut := testQueue
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalReadCapability)
		o.reply(goalState(25, 25, 0, nil))
		o.want(goalReadRequest(scope, cut))
		o.reply(goalState(26, 26, 0, nil))
		o.reply(goalReadReply("goal_page", "conflict", newScope.GoalSetRevision))
		o.want(goalFieldRequest(scope, testRequest, GoalWaitFor))
		o.reply(goalFieldReply(scope, testRequest, GoalWaitFor, "operator"))
		o.want(goalFieldRequest(scope, testRequest, GoalObjective))
		o.reply(goalReadReply("goal_field", "missing", scope.GoalSetRevision))
		o.want(goalReadRequest(newScope, nil))
		o.reply(goalReadReply("goal_page", "unavailable", newScope.GoalSetRevision))
		o.want(goalFieldRequest(newScope, testRequest, GoalBlocker))
		o.reply(goalReadReply("goal_field", "invalid", newScope.GoalSetRevision))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	wrong := scope
	wrong.Owner.SessionID = testRequest
	if _, err := client.ReadGoalPage(t.Context(), wrong, nil); !errors.Is(err, ErrIdentity) {
		t.Fatalf("wrong scope = %v", err)
	}
	wrong = scope
	wrong.GoalSetRevision = math.MaxInt64 + 1
	if _, err := client.ReadGoalPage(t.Context(), wrong, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("revision range = %v", err)
	}
	empty := ""
	if _, err := client.ReadGoalPage(t.Context(), scope, &empty); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid cut = %v", err)
	}
	if _, err := client.ReadGoalField(t.Context(), scope, testRequest, "name"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid field = %v", err)
	}
	if _, err := client.ReadGoalField(t.Context(), scope, "unknown", GoalObjective); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid id = %v", err)
	}
	if page, err := client.ReadGoalPage(t.Context(), scope, &cut); !errors.Is(err, ErrGoalConflict) || page.Goals != nil {
		t.Fatalf("stale continuation = %+v, %v", page, err)
	}
	if value, err := client.ReadGoalField(t.Context(), scope, testRequest, GoalWaitFor); !errors.Is(err, ErrGoalConflict) || value != nil {
		t.Fatalf("success from an older observation = %v, %v", value != nil, err)
	}
	if value, err := client.ReadGoalField(t.Context(), scope, testRequest, GoalObjective); !errors.Is(err, ErrGoalConflict) || value != nil {
		t.Fatalf("miss from an older observation = %v, %v", value != nil, err)
	}
	if state, err := client.NextState(t.Context()); err != nil || state.ActiveGoals.GoalSetRevision != newScope.GoalSetRevision {
		t.Fatalf("fresh scope unavailable: %+v, %v", state, err)
	}
	if page, err := client.ReadGoalPage(t.Context(), newScope, nil); !errors.Is(err, ErrGoalUnavailable) || page.Goals != nil {
		t.Fatalf("unavailable became absence: %+v, %v", page, err)
	}
	if value, err := client.ReadGoalField(t.Context(), newScope, testRequest, GoalBlocker); !errors.Is(err, ErrInvalidInput) || value != nil {
		t.Fatalf("typed invalid reply = %v, %v", value != nil, err)
	}
}

func TestGoalReadRejectsMalformedPages(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(wireObject, wireObject)
		want   error
	}{
		{"foreign", func(p, _ wireObject) { p["instance"] = testRequest }, ErrIdentity},
		{"wrong revision", func(p, _ wireObject) { p["goal_set_revision"] = 26 }, ErrProtocol},
		{"overflow revision", func(p, _ wireObject) { p["goal_set_revision"] = uint64(math.MaxInt64) + 1 }, ErrProtocol},
		{"missing on page", func(p, _ wireObject) { p["status"] = "missing"; delete(p, "goals"); delete(p, "next") }, ErrProtocol},
		{"payload on conflict", func(p, _ wireObject) { p["status"] = "conflict" }, ErrProtocol},
		{"null page", func(p, _ wireObject) { p["goals"] = nil }, ErrProtocol},
		{"too many rows", func(p, r wireObject) {
			rows := make([]wireObject, goalPageRows+1)
			for i := range rows {
				rows[i] = goalWireRow(fmt.Sprintf("%032x", i+1), GoalActive)
			}
			p["goals"] = rows
		}, ErrProtocol},
		{"repeated cut", func(_, r wireObject) { r["id"] = testQueue }, ErrProtocol},
		{"repeated ID", func(p, r wireObject) { p["goals"] = []wireObject{r, r} }, ErrProtocol},
		{"short nonfinal page", func(p, _ wireObject) { p["next"] = testRequest }, ErrProtocol},
		{"wrong last ID", func(p, _ wireObject) {
			rows := make([]wireObject, goalPageRows)
			for i := range rows {
				rows[i] = goalWireRow(fmt.Sprintf("%032x", i+1), GoalPaused)
			}
			p["goals"], p["next"] = rows, rows[0]["id"]
		}, ErrProtocol},
		{"missing next", func(p, _ wireObject) { delete(p, "next") }, ErrProtocol},
		{"unknown status", func(_, r wireObject) { r["status"] = "gone" }, ErrProtocol},
		{"zero row revision", func(_, r wireObject) { r["revision"] = 0 }, ErrProtocol},
		{"negative turns", func(_, r wireObject) { r["turns"] = -1 }, ErrProtocol},
		{"invalid lock", func(_, r wireObject) { r["locked"] = nil }, ErrProtocol},
		{"missing parent", func(_, r wireObject) { delete(r, "parent") }, ErrProtocol},
		{"bad replacement", func(_, r wireObject) { r["replaced_by"] = "old" }, ErrProtocol},
		{"duplicate row key", func(p, r wireObject) {
			data, _ := json.Marshal(r)
			p["goals"] = []json.RawMessage{append(data[:len(data)-1], []byte(`,"turns":9}`)...)}
		}, ErrProtocol},
	} {
		t.Run(tt.name, func(t *testing.T) {
			row := goalWireRow(testRequest, GoalActive)
			reply := goalPageReply(goalScope, []wireObject{row}, nil)
			tt.change(reply, row)
			cut := testQueue
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(GoalReadCapability)
				o.want(goalReadRequest(goalScope, cut))
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if page, err := client.ReadGoalPage(t.Context(), goalScope, &cut); !errors.Is(err, tt.want) || page.Goals != nil {
				t.Fatalf("malformed page = %+v, %v", page, err)
			}
		})
	}
}

func goalTestText(value string) *string { return &value }

func TestGoalReadFieldBoundsAndExactText(t *testing.T) {
	for _, tt := range []struct {
		name   string
		field  GoalField
		value  any
		change func(wireObject)
		want   *string
	}{
		{"wrong ID", GoalObjective, "literal", func(r wireObject) { r["goal_id"] = testQueue }, nil},
		{"wrong field", GoalObjective, "literal", func(r wireObject) { r["field"] = GoalBlocker }, nil},
		{"missing value", GoalBlocker, nil, func(r wireObject) { delete(r, "value") }, nil},
		{"null objective", GoalObjective, nil, nil, nil},
		{"empty objective", GoalObjective, "", nil, nil},
		{"invalid UTF-16", GoalObjective, json.RawMessage(`"\ud800x"`), nil, nil},
		{"embedded NUL", GoalObjective, "a\x00b", nil, nil},
		{"large objective", GoalObjective, strings.Repeat("x", maxPromptBytes+1), nil, nil},
		{"large wait", GoalWaitFor, strings.Repeat("x", maxGoalDetailBytes+1), nil, nil},
		{"literal Unicode", GoalObjective, json.RawMessage(`"\ufffd \ud83d\udcc4 \\ud800 \/ é\n"`), nil, goalTestText("� 📄 \\ud800 / é\n")},
		{"maximum blocker", GoalBlocker, strings.Repeat("\"\\", maxGoalDetailBytes/2), nil, goalTestText(strings.Repeat("\"\\", maxGoalDetailBytes/2))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reply := goalFieldReply(goalScope, testRequest, tt.field, tt.value)
			if tt.change != nil {
				tt.change(reply)
			}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(GoalReadCapability)
				o.want(goalFieldRequest(goalScope, testRequest, tt.field))
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			value, err := client.ReadGoalField(t.Context(), goalScope, testRequest, tt.field)
			if tt.want == nil {
				if value != nil || !errors.Is(err, ErrProtocol) {
					t.Fatalf("malformed field = %v, %v", value != nil, err)
				}
			} else if value == nil || *value != *tt.want || err != nil {
				t.Fatalf("literal field did not round trip: %v", err)
			}
		})
	}
}

func TestGoalReadRejectsInvalidFragment(t *testing.T) {
	for _, fragment := range [][]byte{
		nativeFrame(1, 7, []byte("{}")), nativeFrame(0, maxMessageBytes+1, []byte("{")),
	} {
		socket := startOwner(t, func(o ownerFixture) {
			o.hello(GoalReadCapability)
			o.want(goalReadRequest(goalScope, nil))
			if _, err := o.conn.Write(fragment); err != nil {
				o.abort("write invalid frame: %v", err)
			}
			o.wantClose()
		})
		client := dialTestOwner(t, socket)
		if page, err := client.ReadGoalPage(t.Context(), goalScope, nil); !errors.Is(err, ErrProtocol) || page.Goals != nil {
			t.Fatalf("invalid fragment = %+v, %v", page, err)
		}
	}
}

func TestGoalReadCancelStopsExchange(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(GoalReadCapability)
		o.want(goalReadRequest(goalScope, nil))
		cancel()
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if page, err := client.ReadGoalPage(ctx, goalScope, nil); !errors.Is(err, context.Canceled) || page.Goals != nil {
		t.Fatalf("cancelled exchange = %+v, %v", page, err)
	}
}
