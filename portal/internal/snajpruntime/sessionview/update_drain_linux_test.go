package sessionview

import (
	"errors"
	"strings"
	"testing"
)

func TestUpdateDrainInterruptUsesExactReservationOnce(t *testing.T) {
	for _, tc := range []struct {
		name, turn string
		revision   uint64
		change     func(wireObject)
		want       error
	}{
		{name: "busy turn echoes the empty goal set revision", turn: strings.Repeat("a", 32), revision: 14},
		{name: "idle with active goals", revision: 14},
		{name: "crossed turn", turn: strings.Repeat("a", 32), change: func(reply wireObject) { reply["turn_id"] = "" }, want: ErrProtocol},
		{name: "crossed revision", revision: 14, change: func(reply wireObject) { reply["goal_set_revision"] = 15 }, want: ErrProtocol},
		{name: "refused before acknowledgement", revision: 14, want: ErrRefused},
		{name: "lost reply", turn: strings.Repeat("a", 32)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("control", UpdateDrainCapability, UpdateInterruptCapability)
				o.want(wireObject{"type": "reserve"})
				o.reply(wireObject{"type": "reserved", "generation": 7})
				scope := wireObject{"type": "drain_update", "generation": 7, "session": testSession,
					"instance": testInstance, "operation_id": testRequest}
				o.want(scope)
				scope["type"] = "update_draining"
				o.reply(scope)
				scope["type"], scope["turn_id"], scope["goal_set_revision"] = "interrupt_update", tc.turn, tc.revision
				o.want(scope)
				if tc.name == "lost reply" {
					return
				}
				if tc.want == ErrRefused {
					o.reply(wireObject{"type": "error", "message": "update interruption is not eligible"})
				} else {
					scope["type"] = "update_interrupt_accepted"
					if tc.change != nil {
						tc.change(scope)
					}
					o.reply(scope)
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			reservation, err := client.ReserveUpdateDrain(t.Context(), testRequest)
			if err != nil || !reservation.SupportsInterrupt() {
				t.Fatalf("reserve = %v, %v", reservation, err)
			}
			defer reservation.Close()
			err = reservation.Interrupt(t.Context(), tc.turn, tc.revision)
			if tc.name == "lost reply" {
				if err == nil {
					t.Fatal("lost reply acknowledged")
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatalf("interrupt = %v, want %v", err, tc.want)
			}
			if err := reservation.Interrupt(t.Context(), tc.turn, tc.revision); err == nil {
				t.Fatal("second interruption accepted")
			}
		})
	}
}

func TestUpdateDrainGoalPauseProof(t *testing.T) {
	goalID, digest := strings.Repeat("a", 32), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name   string
		change func(wireObject, wireObject)
		want   error
		proof  bool
	}{
		{name: "committed with checkpoint", proof: true},
		{name: "null", change: func(reply, _ wireObject) { reply["goal_pause_proof"] = nil }},
		{name: "old seven fields", change: func(reply, _ wireObject) { delete(reply, "goal_pause_proof") }, want: ErrProtocol},
		{name: "crossed operation", change: func(reply, _ wireObject) { reply["operation_id"] = testInstance }, want: ErrProtocol},
		{name: "crossed generation", change: func(reply, _ wireObject) { reply["generation"] = 8 }, want: ErrProtocol},
		{name: "wrong owner", change: func(reply, _ wireObject) { reply["instance"] = testSession }, want: ErrProtocol},
		{name: "wrong prior revision", change: func(reply, _ wireObject) { reply["goal_set_revision"] = 15 }, want: ErrProtocol},
		{name: "extra proof fields", change: func(_, proof wireObject) { proof["turn_id"] = "" }, want: ErrProtocol},
		{name: "zero policy", change: func(_, proof wireObject) { proof["policy_generation"] = 0 }, want: ErrProtocol},
		{name: "no new pause", change: func(_, proof wireObject) { proof["seq"] = 14 }, want: ErrProtocol},
		{name: "unsealed pause", change: func(_, proof wireObject) { proof["seq"] = 17 }, want: ErrProtocol},
		{name: "malformed watermark", change: func(_, proof wireObject) { proof["watermark"] = wireObject{"seq": 16, "end": 0, "sha256": digest} }, want: ErrProtocol},
		{name: "lost reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("control", UpdateDrainCapability, UpdateInterruptCapability, UpdateGoalPauseCapability)
				o.want(wireObject{"type": "reserve"})
				o.reply(wireObject{"type": "reserved", "generation": 7})
				scope := wireObject{"type": "drain_update", "generation": 7, "session": testSession,
					"instance": testInstance, "operation_id": testRequest}
				o.want(scope)
				scope["type"] = "update_draining"
				o.reply(scope)
				scope["type"], scope["turn_id"], scope["goal_set_revision"] = "interrupt_update", "", 14
				scope["goal_pause_proof"] = true
				o.want(scope)
				if tc.name == "lost reply" {
					return
				}
				scope["type"] = "update_interrupt_accepted"
				proof := wireObject{"goal_id": goalID, "revision": 3, "policy_generation": 2, "seq": 15,
					"watermark": wireObject{"seq": 16, "end": 42, "sha256": digest}}
				scope["goal_pause_proof"] = proof
				if tc.change != nil {
					tc.change(scope, proof)
				}
				o.reply(scope)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			drain, err := client.ReserveUpdateDrain(t.Context(), testRequest)
			if err != nil || !drain.SupportsGoalPause() {
				t.Fatalf("reserve = %v, %v", drain, err)
			}
			defer drain.Close()
			proof, err := drain.InterruptGoal(t.Context(), 14)
			if tc.name == "lost reply" {
				if err == nil {
					t.Fatal("lost proof acknowledged")
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatalf("interruption = %v, want %v", err, tc.want)
			}
			want := UpdateGoalPauseProof{GoalID: goalID, Revision: 3, PolicyGeneration: 2, Sequence: 15,
				Watermark: DirectWatermark{Sequence: 16, End: 42, SHA256: digest}}
			if (proof != nil) != tc.proof || proof != nil && *proof != want {
				t.Fatalf("proof = %+v, want present %v (%+v)", proof, tc.proof, want)
			}
			if err := drain.Interrupt(t.Context(), "", 14); err == nil {
				t.Fatal("ordinary interruption could reissue the scoped request")
			}
		})
	}
}
