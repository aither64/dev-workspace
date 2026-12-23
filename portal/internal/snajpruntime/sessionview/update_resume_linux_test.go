package sessionview

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func updateFixtureTarget() UpdateResumeTarget {
	return UpdateResumeTarget{Owner: testIdentity, OperationID: testRequest,
		Cut: DirectWatermark{Sequence: 11, End: 2200, SHA256: strings.Repeat("a", 64)}}
}

func updateFixtureState(target UpdateResumeTarget, status UpdateResumeStatus, current DirectWatermark) wireObject {
	frame := nativeState(int(current.Sequence), int(current.End), current.SHA256, status != UpdateResumeJoining)
	frame["state"].(wireObject)[UpdateResumeCapability] = wireObject{
		"operation_id": target.OperationID, "cut": target.Cut, "status": status,
	}
	return frame
}

func updateFixtureExpected(target UpdateResumeTarget) wireObject {
	return wireObject{"session": target.Owner.SessionID, "instance": target.Owner.InstanceID,
		"operation_id": target.OperationID, "cut": target.Cut}
}

func (o ownerFixture) expectUpdateRelease(target UpdateResumeTarget) string {
	o.Helper()
	request, err := readMessage(o.conn)
	if err != nil {
		o.abort("read update release request: %v", err)
	}
	var id string
	if !request.read("id", &id) || !lowerHex(id, 32) || id == target.OperationID {
		o.abort("release must use its own receipt ID")
	}
	want := updateFixtureExpected(target)
	want["type"], want["id"], want["generation"] = "release_update", id, 7
	actual, err := json.Marshal(request)
	if err != nil {
		o.abort("encode received release: %v", err)
	}
	expected, err := json.Marshal(want)
	if err != nil || string(actual) != string(expected) {
		o.abort("release request did not preserve its target: %v", err)
	}
	return id
}

func TestUpdateReleaseUsesExactHeldConnectionAndReconcilesGrowth(t *testing.T) {
	target := updateFixtureTarget()
	newHead := DirectWatermark{Sequence: 12, End: 2400, SHA256: strings.Repeat("b", 64)}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", UpdateResumeCapability)
		o.reply(updateFixtureState(target, UpdateResumeHeld, target.Cut))
		o.bind()
		id := o.expectUpdateRelease(target)
		expected := updateFixtureExpected(target)
		o.reply(wireObject{"type": "result", "id": id, "status": Pending, "operation": "release_update", "expected": expected})
		reply := terminalResult(id, Committed, 0, "")
		reply["operation"], reply["expected"] = "release_update", expected
		o.reply(reply)
		o.reply(updateFixtureState(target, UpdateResumeReleased, newHead))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	state, err := client.NextState(t.Context())
	if err != nil || state.UpdateResume.Status != UpdateResumeHeld || !state.UpdateResume.Matches(target) || !state.Active {
		t.Fatalf("held observation: %+v, %v", state.UpdateResume, err)
	}
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wrong := target
	wrong.OperationID = testQueue
	if committed, err := client.ReleaseUpdate(t.Context(), controller, wrong); committed || !errors.Is(err, ErrRefused) {
		t.Fatalf("wrong operation reached the wire: %v", err)
	}
	if committed, err := client.ReleaseUpdate(t.Context(), controller, target); !committed || err != nil {
		t.Fatalf("own release commit = %t, %v", committed, err)
	}
	if committed, err := client.ReleaseUpdate(t.Context(), controller, target); committed || !errors.Is(err, ErrInProgress) {
		t.Fatalf("release repeated before independent observation: %v", err)
	}
	state, err = client.NextState(t.Context())
	if err != nil || state.UpdateResume.Status != UpdateResumeReleased || !state.UpdateResume.Matches(target) || state.Sequence != newHead.Sequence {
		t.Fatalf("released observation: %+v, %v", state.UpdateResume, err)
	}
	if committed, err := client.ReleaseUpdate(t.Context(), controller, target); committed || err != nil {
		t.Fatalf("already released update: %v", err)
	}
}

func TestUpdateReleaseLostReplyNeedsSameOwnerState(t *testing.T) {
	target := updateFixtureTarget()
	socket := startOwner(t, func(o ownerFixture) {
		o.hello("control", UpdateResumeCapability)
		o.reply(updateFixtureState(target, UpdateResumeHeld, target.Cut))
		o.bind()
		o.expectUpdateRelease(target)
		// The native latch may have been consumed. Drop the reply.
	})
	client := dialTestOwner(t, socket)
	if _, err := client.NextState(t.Context()); err != nil {
		t.Fatal(err)
	}
	controller, err := client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := client.ReleaseUpdate(t.Context(), controller, target); committed || !errors.Is(err, io.EOF) {
		t.Fatalf("lost response counted as released: %v", err)
	}
	reopened := startOwner(t, func(o ownerFixture) {
		o.hello("control", UpdateResumeCapability)
		newHead := DirectWatermark{Sequence: 13, End: 2600, SHA256: strings.Repeat("c", 64)}
		o.reply(updateFixtureState(target, UpdateResumeReleased, newHead))
		o.bind()
		o.wantClose()
	})
	client = dialTestOwner(t, reopened)
	observed, err := client.NextState(t.Context())
	if err != nil || observed.UpdateResume.Status != UpdateResumeReleased || !observed.UpdateResume.Matches(target) {
		t.Fatalf("passive reconciliation: %+v, %v", observed.UpdateResume, err)
	}
	controller, err = client.AcquireController(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := client.ReleaseUpdate(t.Context(), controller, target); committed || err != nil {
		t.Fatalf("same-owner release observation should need no request: %v", err)
	}
}

func TestUpdateStateTracksJoiningOnTheSameCut(t *testing.T) {
	target := updateFixtureTarget()
	first := DirectWatermark{Sequence: 12, End: 2400, SHA256: strings.Repeat("c", 64)}
	head := DirectWatermark{Sequence: 13, End: 2600, SHA256: strings.Repeat("b", 64)}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(UpdateResumeCapability)
		o.reply(updateFixtureState(target, UpdateResumeHeld, target.Cut))
		o.reply(updateFixtureState(target, UpdateResumeJoining, first))
		o.reply(updateFixtureState(target, UpdateResumeJoining, head))
		o.reply(updateFixtureState(target, UpdateResumeReleased, head))
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	for _, step := range []struct {
		status UpdateResumeStatus
		head   DirectWatermark
	}{
		{UpdateResumeHeld, target.Cut},
		{UpdateResumeJoining, first},
		{UpdateResumeJoining, head},
		{UpdateResumeReleased, head},
	} {
		state, err := client.NextState(t.Context())
		if err != nil || state.UpdateResume.Status != step.status || !state.UpdateResume.Matches(target) ||
			state.Sequence != step.head.Sequence || state.End != step.head.End || state.SHA256 != step.head.SHA256 {
			t.Fatalf("unexpected %s wire observation: %v", step.status, err)
		}
	}
}

func TestUpdateStateRefusesCapabilityAndSealedCutDrift(t *testing.T) {
	target := updateFixtureTarget()
	head := DirectWatermark{Sequence: 12, End: 2400, SHA256: strings.Repeat("b", 64)}
	wrongUpdate := target
	wrongUpdate.OperationID = testQueue
	wrongCut := target
	wrongCut.Cut.SHA256 = strings.Repeat("c", 64)
	activeJoin := updateFixtureState(target, UpdateResumeJoining, head)
	activeJoin["state"].(wireObject)["active"] = true
	for _, tc := range []struct {
		name      string
		feature   bool
		first     wireObject
		following wireObject
	}{
		{"ordinary owner with unannounced state", false, updateFixtureState(target, UpdateResumeHeld, target.Cut), nil},
		{"owner without update state", true, nativeState(11, 2200, target.Cut.SHA256, false), nil},
		{"growth while held", true, updateFixtureState(target, UpdateResumeHeld, head), nil},
		{"joining without a suffix", true, updateFixtureState(target, UpdateResumeJoining, target.Cut), nil},
		{"active join", true, activeJoin, nil},
		{"moved operation while joining", true, updateFixtureState(target, UpdateResumeJoining, head),
			updateFixtureState(wrongUpdate, UpdateResumeJoining, head)},
		{"moved cut while joining", true, updateFixtureState(target, UpdateResumeJoining, head),
			updateFixtureState(wrongCut, UpdateResumeJoining, head)},
		{"joining head cannot shrink", true, updateFixtureState(target, UpdateResumeJoining, head),
			updateFixtureState(target, UpdateResumeJoining, target.Cut)},
		{"joining cannot return to held", true, updateFixtureState(target, UpdateResumeJoining, head),
			updateFixtureState(target, UpdateResumeHeld, target.Cut)},
		{"released cannot return to joining", true, updateFixtureState(target, UpdateResumeReleased, head),
			updateFixtureState(target, UpdateResumeJoining, head)},
		{"released cannot return to held", true, updateFixtureState(target, UpdateResumeReleased, target.Cut),
			updateFixtureState(target, UpdateResumeHeld, target.Cut)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				if tc.feature {
					o.hello(UpdateResumeCapability)
				} else {
					o.hello()
				}
				o.reply(tc.first)
				if tc.following != nil {
					o.reply(tc.following)
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if tc.following != nil {
				if _, err := client.NextState(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
				t.Fatalf("unbound update observation: %v", err)
			}
		})
	}
}

func TestUpdateReleaseRejectsCrossedReceipt(t *testing.T) {
	target := updateFixtureTarget()
	for _, field := range []string{"receipt ID", "owner"} {
		t.Run(field, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("control", UpdateResumeCapability)
				o.reply(updateFixtureState(target, UpdateResumeHeld, target.Cut))
				o.bind()
				id := o.expectUpdateRelease(target)
				expected := updateFixtureExpected(target)
				if field == "receipt ID" {
					id = target.OperationID
				} else {
					expected["instance"] = testQueue
				}
				reply := terminalResult(id, Committed, 0, "")
				reply["operation"], reply["expected"] = "release_update", expected
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if _, err := client.NextState(t.Context()); err != nil {
				t.Fatal(err)
			}
			controller, err := client.AcquireController(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if committed, err := client.ReleaseUpdate(t.Context(), controller, target); committed || !errors.Is(err, ErrProtocol) {
				t.Fatalf("crossed release accepted: %v", err)
			}
		})
	}
}

func TestUpdateReleaseRetryAfterPendingUsesFreshReceipt(t *testing.T) {
	target := updateFixtureTarget()
	firstReceipt := make(chan string, 1)
	first := startOwner(t, func(o ownerFixture) {
		o.hello("control", UpdateResumeCapability)
		o.reply(updateFixtureState(target, UpdateResumeHeld, target.Cut))
		o.bind()
		id := o.expectUpdateRelease(target)
		firstReceipt <- id
		o.reply(wireObject{"type": "result", "id": id, "status": Pending,
			"operation": "release_update", "expected": updateFixtureExpected(target)})
		// Disconnect after Pending. The old ID is no longer usable on this owner.
	})
	reopened := startOwner(t, func(o ownerFixture) {
		o.hello("control", UpdateResumeCapability)
		o.reply(updateFixtureState(target, UpdateResumeHeld, target.Cut))
		o.bind()
		id := o.expectUpdateRelease(target)
		if id == <-firstReceipt {
			o.abort("reconnected owner received the abandoned receipt ID")
		}
		reply := terminalResult(id, Committed, 0, "")
		reply["operation"], reply["expected"] = "release_update", updateFixtureExpected(target)
		o.reply(reply)
		o.reply(updateFixtureState(target, UpdateResumeReleased, target.Cut))
		o.wantClose()
	})
	for _, attempt := range []struct {
		socket string
		want   error
	}{{first, io.EOF}, {reopened, nil}} {
		client := dialTestOwner(t, attempt.socket)
		state, err := client.NextState(t.Context())
		if err != nil || !state.UpdateResume.Matches(target) || state.UpdateResume.Status != UpdateResumeHeld {
			t.Fatalf("cannot reconcile the exact held owner: %v", err)
		}
		controller, err := client.AcquireController(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if committed, err := client.ReleaseUpdate(t.Context(), controller, target); committed != (attempt.want == nil) || !errors.Is(err, attempt.want) {
			t.Fatalf("release = %v, want %v", err, attempt.want)
		}
		if attempt.want == nil {
			state, err := client.NextState(t.Context())
			if err != nil || !state.UpdateResume.Matches(target) || state.UpdateResume.Status != UpdateResumeReleased {
				t.Fatalf("release reply did not settle the same owner: %v", err)
			}
		}
		_ = client.Close()
	}
}
