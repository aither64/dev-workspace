package sessionview

import (
	"errors"
	"io"
	"maps"
	"strings"
	"testing"
)

func TestContextRecoveryStateStaysOnExactHeldBoundary(t *testing.T) {
	operation, predecessor := strings.Repeat("a", 32), strings.Repeat("b", 32)
	config, cutSHA, boundarySHA := strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("e", 64)
	cut := DirectWatermark{Sequence: 4, End: 150, SHA256: cutSHA}
	for _, mode := range []string{"exact", "unnegotiated", "same instance", "wrong boundary", "crossed cut", "missing status", "unknown field", "withdrawn proof"} {
		t.Run(mode, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				if mode == "unnegotiated" {
					o.hello()
				} else {
					o.hello(ContextRecoveryCapability)
				}
				p := wireObject{"seq": cut.Sequence, "end": cut.End, "sha256": cut.SHA256}
				b := wireObject{"seq": 5, "end": 200, "sha256": boundarySHA}
				recovery := wireObject{"operation": operation, "predecessor": predecessor, "config_sha256": config,
					"role": "lead", "cut": p, "boundary": b, "status": "held"}
				switch mode {
				case "same instance":
					recovery["predecessor"] = testIdentity.InstanceID
				case "wrong boundary":
					b["sha256"] = cutSHA
				case "crossed cut":
					p["seq"] = 3
				case "missing status":
					delete(recovery, "status")
				case "unknown field":
					recovery["successor"] = testIdentity.InstanceID
				}
				state := nativeState(5, 200, boundarySHA, false)
				state["state"].(wireObject)[ContextRecoveryCapability] = recovery
				o.reply(state)
				if mode == "withdrawn proof" {
					o.reply(nativeState(5, 200, boundarySHA, false))
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			state, err := client.NextState(t.Context())
			if mode == "exact" || mode == "withdrawn proof" {
				if err != nil || state.VerifyInitialRecovery(operation, predecessor, config, "lead", cut) != nil {
					t.Fatalf("held state refused: %v", err)
				}
				if mode == "withdrawn proof" {
					if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
						t.Fatalf("accepted disappearance of recovery proof: %v", err)
					}
				}
			} else if !errors.Is(err, ErrProtocol) {
				t.Fatalf("accepted crossed recovery state: %v", err)
			}
		})
	}
}

func TestContextRecoveryPassiveStateBeforeRoomJoin(t *testing.T) {
	for _, mode := range []string{"observed from boundary", "passive reconnect", "crossed operation", "active", "held after joining"} {
		t.Run(mode, func(t *testing.T) {
			operation, predecessor := strings.Repeat("a", 32), strings.Repeat("b", 32)
			config := strings.Repeat("c", 64)
			cut := DirectWatermark{Sequence: 4, End: 150, SHA256: strings.Repeat("d", 64)}
			boundary := DirectWatermark{Sequence: 5, End: 200, SHA256: strings.Repeat("e", 64)}
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(ContextRecoveryCapability)
				publish := func(seq, end int, digest, op, status string, active bool) {
					state := nativeState(seq, end, digest, active)
					state["state"].(wireObject)[ContextRecoveryCapability] = wireObject{
						"operation": op, "predecessor": predecessor, "config_sha256": config,
						"role": "startup", "cut": cut, "boundary": boundary, "status": status,
					}
					o.reply(state)
				}
				if mode != "passive reconnect" {
					publish(int(boundary.Sequence), int(boundary.End), boundary.SHA256, operation, "held", false)
				}
				// The matched native path publishes its checked connection record
				// after registration and before a joined #team route exists.
				op := operation
				if mode == "crossed operation" {
					op = strings.Repeat("9", 32)
				}
				publish(6, 250, strings.Repeat("f", 64), op, "held", mode == "active")
				if mode != "crossed operation" && mode != "active" {
					publish(7, 300, strings.Repeat("1", 64), operation, "joining", false)
				}
				if mode == "held after joining" {
					publish(8, 320, strings.Repeat("2", 64), operation, "held", false)
				}
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if mode != "passive reconnect" {
				state, err := client.NextState(t.Context())
				if err != nil || state.VerifyInitialRecovery(operation, predecessor, config, "startup", cut) != nil {
					t.Fatalf("initial exact B was not held: %+v, %v", state, err)
				}
			}
			state, err := client.NextState(t.Context())
			if mode == "crossed operation" || mode == "active" {
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("accepted non-passive or crossed progress: %v", err)
				}
				return
			}
			if err != nil || state.Sequence != 6 || state.ContextRecovery.Boundary != boundary || state.ContextRecovery.Status != "held" {
				t.Fatalf("matched passive publication W>B lost its held state: %+v, %v", state, err)
			}
			if err := state.VerifyInitialRecovery(operation, predecessor, config, "startup", cut); !errors.Is(err, ErrProtocol) {
				t.Fatalf("passive progress was allowed as the first worker proof: %v", err)
			}
			state, err = client.NextState(t.Context())
			if err != nil || state.Sequence != 7 || state.ContextRecovery.Status != "joining" {
				t.Fatalf("separate joining publication was not retained: %+v, %v", state, err)
			}
			if mode == "held after joining" {
				if _, err := client.NextState(t.Context()); !errors.Is(err, ErrProtocol) {
					t.Fatalf("allowed a joined owner to regress to pre-JOIN: %v", err)
				}
			}
		})
	}
}

func TestContextRecoveryReleaseUsesRecordedIDAndExactExpectation(t *testing.T) {
	for _, mode := range []string{"commit", "wrong predecessor", "wrong generation", "unexpected event", "draft cleared", "lost reply"} {
		t.Run(mode, func(t *testing.T) {
			target := ContextRecovery{
				Operation: strings.Repeat("a", 32), Predecessor: strings.Repeat("b", 32),
				ConfigSHA256: strings.Repeat("c", 64), Role: "startup",
				Cut:      DirectWatermark{Sequence: 4, End: 150, SHA256: strings.Repeat("d", 64)},
				Boundary: DirectWatermark{Sequence: 5, End: 200, SHA256: strings.Repeat("e", 64)}, Status: "joining",
			}
			fields := wireObject{"operation": target.Operation, "predecessor": target.Predecessor,
				"config_sha256": target.ConfigSHA256, "role": target.Role, "cut": target.Cut, "boundary": target.Boundary}
			expected := maps.Clone(fields)
			expected["session"], expected["instance"] = testSession, testInstance
			expected["generation"] = 7
			request := maps.Clone(expected)
			request["type"], request["id"] = "release_context_recovery", testRequest
			socket := startOwner(t, func(o ownerFixture) {
				o.hello("control", ContextRecoveryCapability)
				o.bind()
				state := nativeState(6, 250, strings.Repeat("f", 64), false)
				fields["status"] = target.Status
				state["state"].(wireObject)[ContextRecoveryCapability] = fields
				o.reply(state)
				o.want(request)
				if mode == "lost reply" {
					return
				}
				pending := result(testRequest, Pending)
				pending["expected"], pending["operation"] = expected, "release_context_recovery"
				o.reply(pending)
				reply := terminalResult(testRequest, Committed, 0, "")
				reply["expected"], reply["operation"] = expected, "release_context_recovery"
				switch mode {
				case "wrong predecessor":
					expected["predecessor"] = testInstance
				case "wrong generation":
					expected["generation"] = 8
				case "unexpected event":
					reply["seq"] = 6
				case "draft cleared":
					reply["draft_cleared"] = 1
				}
				o.reply(reply)
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			controller, err := client.AcquireController(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.NextState(t.Context()); err != nil {
				t.Fatal(err)
			}
			err = client.ReleaseContextRecovery(t.Context(), controller, testIdentity, target, testRequest)
			switch mode {
			case "commit":
				if err != nil {
					t.Fatal(err)
				}
				if err := client.ReleaseContextRecovery(t.Context(), controller, testIdentity, target, testRequest); !errors.Is(err, ErrInProgress) {
					t.Fatalf("allowed repeat issue: %v", err)
				}
			case "lost reply":
				if !errors.Is(err, io.EOF) {
					t.Fatalf("lost reply returned %v", err)
				}
			default:
				if !errors.Is(err, ErrProtocol) {
					t.Fatalf("crossed release accepted: %v", err)
				}
			}
		})
	}
}

func TestLookupContextRecoveryReleaseUsesOnlyTheRecordedReceipt(t *testing.T) {
	ref := ContextRecoveryReleaseRef{RequestID: testRequest, Generation: 7, Owner: testIdentity,
		Recovery: ContextRecovery{
			Operation: strings.Repeat("a", 32), Predecessor: strings.Repeat("b", 32),
			ConfigSHA256: strings.Repeat("c", 64), Role: "startup", Status: "joining",
			Cut:      DirectWatermark{Sequence: 4, End: 150, SHA256: strings.Repeat("d", 64)},
			Boundary: DirectWatermark{Sequence: 5, End: 200, SHA256: strings.Repeat("e", 64)},
		}}
	for _, mode := range []struct {
		name string
		want error
	}{
		{"committed", nil}, {"unknown", ErrRefused}, {"pending", ErrPendingReceipt},
		{"wrong generation", ErrProtocol}, {"wrong owner", ErrProtocol}, {"wrong boundary", ErrProtocol}, {"event", ErrProtocol},
	} {
		t.Run(mode.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(ContextRecoveryCapability, "receipts")
				o.want(wireObject{"type": "receipt", "id": ref.RequestID})
				target := ref.Recovery
				expected := wireObject{
					"generation": ref.Generation, "session": ref.Owner.SessionID, "instance": ref.Owner.InstanceID,
					"operation": target.Operation, "predecessor": target.Predecessor, "config_sha256": target.ConfigSHA256,
					"role": target.Role, "cut": target.Cut, "boundary": target.Boundary,
				}
				reply := terminalResult(ref.RequestID, Committed, 0, "")
				switch mode.name {
				case "unknown":
					o.reply(result(ref.RequestID, Unknown))
					return
				case "pending":
					reply = result(ref.RequestID, Pending)
				case "wrong generation":
					expected["generation"] = ref.Generation + 1
				case "wrong owner":
					expected["instance"] = ref.Recovery.Predecessor
				case "wrong boundary":
					expected["boundary"] = target.Cut
				case "event":
					reply["seq"] = 6
				}
				reply["expected"], reply["operation"] = expected, contextRecoveryReleaseCommand
				o.reply(reply)
				if !errors.Is(mode.want, ErrProtocol) {
					o.wantClose()
				}
			})
			client := dialTestOwner(t, socket)
			if err := client.LookupContextRecoveryRelease(t.Context(), ref); !errors.Is(err, mode.want) {
				t.Fatalf("receipt readback: got %v, want %v", err, mode.want)
			}
		})
	}
}
