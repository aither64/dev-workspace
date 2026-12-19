//go:build linux

package web

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestSnajpagentWholeForkGoalSnapshotWire(t *testing.T) {
	for _, test := range []struct {
		name        string
		revision    uint64
		nonempty    bool
		gateRefused bool
	}{
		{name: "empty source"},
		{name: "nonempty source", revision: 15, nonempty: true},
		{name: "publication gate refused", gateRefused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			owner := snajpagentGoalFixture().owner
			bound := sessionview.DirectWatermark{Sequence: test.revision + 2, End: (test.revision + 2) * 100,
				SHA256: strings.Repeat("f", 64)}
			socket, done := startSnajpagentInitialInputPeer(t, func(w *initialInputWirePeer) error {
				if err := w.exchange(initialInputFrame{"type": "hello", "version": 1}, initialInputFrame{
					"type": "capabilities", "version": 1, "session": owner.SessionID, "instance": owner.InstanceID,
					"features": []string{"observe", "goal_read", "goal_policy", "goal_mutate", "goal_field", "snapshot_ready"},
				}); err != nil {
					return err
				}
				state := snajpagentGoalState(test.revision, false)
				state["state"].(initialInputFrame)["managed_goal_policy_v1"] = initialInputFrame{
					"phase": "active", "policy_generation": 0, "enabled": false, "selectable": false,
				}
				if err := w.reply(state); err != nil {
					return err
				}
				rows := []initialInputFrame{}
				id := strings.Repeat("1", 32)
				if test.nonempty {
					rows = append(rows, initialInputFrame{"id": id, "status": "paused", "revision": 1, "locked": false,
						"turns": 0, "parent": nil, "replaced_by": nil, "token_budget": nil, "tokens_used": nil, "active_ms": nil})
				}
				read := snajpagentGoalWire(owner, "goal_read", test.revision)
				read["after"], read["accounting"] = nil, true
				page := snajpagentGoalWire(owner, "goal_page", test.revision)
				page["status"], page["goals"], page["next"] = "ok", rows, nil
				if err := w.exchange(read, page); err != nil {
					return err
				}
				if test.nonempty {
					field := snajpagentGoalWire(owner, "goal_field", test.revision)
					field["goal_id"], field["field"] = id, "objective"
					if err := w.expect(field); err != nil {
						return err
					}
					field["status"], field["value"] = "ok", "Synthetic paused objective"
					if err := w.reply(field); err != nil {
						return err
					}
				}
				ready := initialInputFrame{"type": "snapshot_ready", "session": owner.SessionID, "instance": owner.InstanceID,
					"watermark": initialInputFrame{"seq": bound.Sequence, "end": bound.End, "sha256": bound.SHA256}}
				if test.nonempty {
					ready["goal_set_revision"] = test.revision
				}
				if err := w.expect(ready); err != nil {
					return err
				}
				ready["status"] = "ok"
				if err := w.reply(ready); err != nil {
					return err
				}
				return w.closed()
			})
			client, err := sessionview.Dial(t.Context(), socket, owner)
			if err != nil {
				t.Fatal(err)
			}
			var capture snajpagentForkCapture
			gates := 0
			err = capture.checkLeadGoalSnapshot(t.Context(), client, bound, test.revision, func(context.Context) error {
				gates++
				if test.gateRefused {
					return sessionlaunch.ErrHeld
				}
				return nil
			})
			client.Close()
			awaitInitialInputPeer(t, done)
			if test.gateRefused {
				if !errors.Is(err, sessionlaunch.ErrHeld) || gates != 1 {
					t.Fatalf("withdrew the publication gate: calls=%d, error=%v", gates, err)
				}
				return
			}
			wantGates := 1
			if test.nonempty {
				wantGates = 3
			}
			if err != nil || (capture.goals != "") != test.nonempty || capture.goalRev != test.revision || gates != wantGates {
				t.Fatalf("goal snapshot: payload present=%t, revision=%d, checks=%d, error=%v",
					capture.goals != "", capture.goalRev, gates, err)
			}
		})
	}
}

func TestSnajpagentWholeForkQualifiesExactWriterForBothReaderChecks(t *testing.T) {
	for _, writer := range []string{"retained", "fresh"} {
		t.Run(writer, func(t *testing.T) {
			root := t.TempDir()
			app := filepath.Join(root, writer)
			executable := filepath.Join(root, "native")
			if err := os.MkdirAll(filepath.Join(app, "bin"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(executable, nil, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(executable, filepath.Join(app, "bin", "snajpagent")); err != nil {
				t.Fatal(err)
			}
			calls := 0
			reader := filepath.Join(root, "reader")
			open := func(ctx context.Context, writer string) (string, error) {
				calls++
				if err := ctx.Err(); err != nil {
					return "", err
				}
				exact, err := filepath.EvalSymlinks(writer)
				if err != nil || exact != executable {
					return "", sessionlaunch.ErrHeld
				}
				return reader, nil
			}
			if _, err := open(t.Context(), app); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("package directory qualified as a native executable", err)
			}
			got, recheck, err := qualifySnajpagentForkSourceReader(t.Context(), app, open)
			if err != nil || got != reader || recheck == nil {
				t.Fatal("exact source writer did not select its reader", err)
			}
			if err := recheck(t.Context()); err != nil || calls != 3 {
				t.Fatalf("reader recheck returned %v after %d lookups", err, calls)
			}
			reader = filepath.Join(root, "another-reader")
			if err := recheck(t.Context()); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("changed reader survived publication check", err)
			}
			if _, _, err := qualifySnajpagentForkSourceReader(t.Context(), root, open); !errors.Is(err, sessionlaunch.ErrHeld) {
				t.Fatal("foreign writer qualified", err)
			}
		})
	}
}

func TestSnajpagentWholeForkRetainedSourcePrefersStrict(t *testing.T) {
	ref := agentbackend.ConversationRef{Member: "lead", NativeID: strings.Repeat("a", 32)}
	bound := history.Watermark{Sequence: 16, End: 4096, SHA256: strings.Repeat("b", 64)}
	initialID, directID, turn := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	admission := history.ForkTransferAdmission{Reader: "/paired/bin/snajpagent", ProtectedAdmission: history.ProtectedAdmission{
		Conversation: ref, InitialSequence: 2, InitialID: initialID,
	}}
	proof := snajpagentForkInputs{initialSequence: 2, initialID: initialID, initialSHA256: inputdelivery.ManagedTextSHA256("First"),
		inputs: map[uint64]snajpagentPublicInput{8: {
			claim: inputdelivery.ManagedClaim{RequestID: directID}, textSHA256: inputdelivery.ManagedTextSHA256("Followup"),
		}},
	}
	wantRows := []ownerlaunch.ForkRoleRow{{Role: "user", Text: "First"}, {Role: "user", Text: "Followup"}, {Role: "assistant", Text: "Settled reply"}}
	for _, test := range []struct {
		name                                string
		strictErr, bindErr, wantErr         error
		ineligible, crossed, mismatchedText bool
		wantRead, wantBind                  int
	}{
		{name: "covered without compaction", wantRead: 1},
		{name: "compacted transfer", strictErr: history.ErrProtectedUnsupported, wantRead: 2, wantBind: 1},
		{name: "compacted proof denied", strictErr: history.ErrProtectedUnsupported, bindErr: sessionlaunch.ErrHeld, wantErr: sessionlaunch.ErrHeld, wantRead: 1, wantBind: 1},
		{name: "outside retained scope", strictErr: history.ErrProtectedUnsupported, ineligible: true, wantErr: history.ErrProtectedUnsupported, wantRead: 1},
		{name: "native contradiction", strictErr: history.ErrProtectedCoverage, wantErr: history.ErrProtectedCoverage, wantRead: 1},
		{name: "malformed reply", strictErr: history.ErrSourceLost, wantErr: history.ErrSourceLost, wantRead: 1},
		{name: "denied", strictErr: sessionlaunch.ErrHeld, wantErr: sessionlaunch.ErrHeld, wantRead: 1},
		{name: "crossed cut", crossed: true, wantErr: sessionlaunch.ErrHeld, wantRead: 1},
		{name: "strict receipt mismatch", mismatchedText: true, wantErr: sessionlaunch.ErrHeld, wantRead: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads, binds := 0, 0
			read := func(_ context.Context, got history.ForkTransferAdmission) (history.ForkTransferSnapshot, error) {
				reads++
				if got.ProtectedAdmission.Conversation != ref || got.InitialID != initialID || got.Reader != admission.Reader {
					t.Fatal("transfer source changed")
				}
				request := directID
				if reads == 1 {
					if got.InputSHA256 != "" || got.Config != "" {
						t.Fatal("first read used compacted transfer setup")
					}
					if test.strictErr != nil {
						return history.ForkTransferSnapshot{}, test.strictErr
					}
				} else {
					if got.InputSHA256 != snajpagentPublicInputDigest(proof.initialSequence, proof.initialSHA256, proof.inputs) || got.Config != "/launch/config" {
						t.Fatal("compacted request lost the exact retained setup")
					}
					request = "" // Bare Direct identity is allowed only after the retained proof.
				}
				snapshot := history.ForkTransferSnapshot{Conversation: ref, Watermark: bound, Rows: []history.ForkTransferRow{
					{Role: "user", Text: "First", Input: &history.ForkTransferInput{Sequence: 2, Event: "input_received", TurnID: turn, RequestID: initialID}},
					{Role: "user", Text: "Followup", Input: &history.ForkTransferInput{Sequence: 8, Event: "input_received", TurnID: turn, RequestID: request}},
					{Role: "assistant", Text: "Settled reply"},
				}}
				if test.crossed {
					snapshot.Watermark.End++
				}
				if test.mismatchedText {
					snapshot.Rows[1].Text = "Changed input"
				}
				return snapshot, nil
			}
			bind := func(_ context.Context, got *history.ForkTransferAdmission) (func(context.Context) error, error) {
				binds++
				got.Config = "/launch/config"
				return func(context.Context) error { return nil }, test.bindErr
			}
			if test.ineligible {
				bind = nil
			}
			exact := proof
			exact.inputs = maps.Clone(proof.inputs)
			rows, recheck, err := readSnajpagentForkSourceRows(t.Context(), admission, bound, exact, read, bind)
			if !errors.Is(err, test.wantErr) || reads != test.wantRead || binds != test.wantBind {
				t.Fatalf("read returned %v after %d requests and %d retained bindings", err, reads, binds)
			}
			if test.wantErr != nil {
				if rows != nil || recheck != nil {
					t.Fatal("refused transfer supplied rows or publication proof")
				}
			} else if !slices.Equal(rows, wantRows) || (recheck != nil) != (binds == 1) {
				t.Fatal("transfer rows or retained publication proof changed")
			}
		})
	}
}

func TestSnajpagentWholeForkRetainedStartupPeerRequiresNoIssuedDirect(t *testing.T) {
	ref := agentbackend.ConversationRef{Member: "implementer0", NativeID: strings.Repeat("a", 32)}
	bound := history.Watermark{Sequence: 16, End: 4096, SHA256: strings.Repeat("b", 64)}
	admission := history.ForkTransferAdmission{Reader: "/paired/bin/snajpagent", ProtectedAdmission: history.ProtectedAdmission{
		Conversation: ref, Startup: sessionview.StartupAnchor{
			Sequence: 1, End: 128, SHA256: strings.Repeat("c", 64), ContextSHA256: strings.Repeat("d", 64),
		},
	}}
	for _, tc := range []struct {
		name                       string
		strictErr, wantErr         error
		issued, accepted, wrongCut bool
		wantReads, wantBinds       int
	}{
		{name: "strict empty stays strict", wantReads: 1},
		{name: "compacted original peer", strictErr: history.ErrProtectedUnsupported, wantReads: 2, wantBinds: 1},
		{name: "accepted Direct", issued: true, accepted: true, strictErr: history.ErrProtectedUnsupported, wantErr: sessionlaunch.ErrHeld, wantReads: 1},
		{name: "refused issued Direct", issued: true, strictErr: history.ErrProtectedUnsupported, wantErr: sessionlaunch.ErrHeld, wantReads: 1},
		{name: "invalid strict evidence", strictErr: history.ErrProtectedCoverage, wantErr: history.ErrProtectedCoverage, wantReads: 1},
		{name: "wrong retained cut", strictErr: history.ErrProtectedUnsupported, wrongCut: true, wantErr: sessionlaunch.ErrHeld, wantReads: 2, wantBinds: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, binds := 0, 0
			proof := snajpagentForkInputs{issuedDirect: tc.issued}
			if tc.accepted {
				proof.inputs = map[uint64]snajpagentPublicInput{8: {}}
			}
			read := func(_ context.Context, selected history.ForkTransferAdmission) (history.ForkTransferSnapshot, error) {
				reads++
				if selected.Conversation != ref || selected.Startup != admission.Startup || selected.Reader != admission.Reader {
					t.Fatal("fallback changed the selected seat")
				}
				result := history.ForkTransferSnapshot{Conversation: ref, Watermark: bound, Rows: []history.ForkTransferRow{}}
				if reads == 1 {
					if selected.InputSHA256 != "" {
						t.Fatal("strict read used retained proof")
					}
					return result, tc.strictErr
				}
				result.Rows = []history.ForkTransferRow{{Role: "assistant", Text: "Complete answer"}}
				if tc.wrongCut {
					result.Watermark.End++
				}
				return result, nil
			}
			bind := func(_ context.Context, selected *history.ForkTransferAdmission) (func(context.Context) error, error) {
				binds++
				if selected.InputSHA256 != planDigest("") {
					t.Fatal("retained Startup did not use the empty input digest")
				}
				return context.Context.Err, nil
			}
			rows, check, err := readSnajpagentForkSourceRows(t.Context(), admission, bound, proof, read, bind)
			if !errors.Is(err, tc.wantErr) || reads != tc.wantReads || binds != tc.wantBinds {
				t.Fatalf("source proof returned %v after %d reads and %d binds", err, reads, binds)
			}
			if tc.wantErr != nil {
				if rows != nil || check != nil {
					t.Fatal("refusal exposed rows or recheck")
				}
			} else if rows == nil || len(rows) != binds || (check != nil) != (binds == 1) {
				t.Fatal("eligible peer lost the exact seed or recheck")
			}
		})
	}
}

func TestSnajpagentWholeForkJoinsOriginalUserEventsBeforeSeeding(t *testing.T) {
	hash := inputdelivery.ManagedTextSHA256
	initialID, directID, steerID, turn := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32), strings.Repeat("4", 32)
	input := func(seq uint64, event, id, text string) history.ForkTransferRow {
		return history.ForkTransferRow{Role: "user", Text: text,
			Input: &history.ForkTransferInput{Sequence: seq, Event: event, TurnID: turn, RequestID: id}}
	}
	rows := []history.ForkTransferRow{
		input(2, "input_received", initialID, "First"), {Role: "assistant", Text: "First reply"},
		input(8, "input_received", directID, "Second"), input(10, "steering_added", steerID, "Refine second"),
		{Role: "assistant", Text: "Second reply"},
	}
	proof := snajpagentForkInputs{initialSequence: 2, initialID: initialID, initialSHA256: hash("First"),
		inputs: map[uint64]snajpagentPublicInput{
			8:  {claim: inputdelivery.ManagedClaim{RequestID: directID}, textSHA256: hash("Second")},
			10: {claim: inputdelivery.ManagedClaim{RequestID: steerID}, textSHA256: hash("Refine second"), steerTurn: turn},
		}}
	for _, test := range []struct {
		name     string
		retained bool
		change   func([]history.ForkTransferRow) []history.ForkTransferRow
		accepted bool
	}{
		{name: "strict", accepted: true},
		{name: "retained bare Direct", retained: true, accepted: true, change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[2].Input.RequestID = ""
			return rows
		}},
		{name: "strict cannot omit Direct ID", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[2].Input.RequestID = ""
			return rows
		}},
		{name: "crossed text", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[2].Text = "Another seat"
			return rows
		}},
		{name: "crossed steering turn", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			rows[3].Input.TurnID = strings.Repeat("5", 32)
			return rows
		}},
		{name: "missing accepted row", change: func(rows []history.ForkTransferRow) []history.ForkTransferRow {
			return slices.Delete(rows, 2, 3)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			local := slices.Clone(rows)
			for i := range local {
				if local[i].Input != nil {
					copy := *local[i].Input
					local[i].Input = &copy
				}
			}
			if test.change != nil {
				local = test.change(local)
			}
			expected := proof
			expected.inputs = maps.Clone(proof.inputs)
			seed, err := joinSnajpagentForkSourceRows(local, expected, test.retained)
			if (err == nil) != test.accepted {
				t.Fatalf("source join returned %v", err)
			}
			if !test.accepted {
				return
			}
			want := []ownerlaunch.ForkRoleRow{{Role: "user", Text: "First"}, {Role: "assistant", Text: "First reply"},
				{Role: "user", Text: "Second"}, {Role: "user", Text: "Refine second"}, {Role: "assistant", Text: "Second reply"}}
			if !reflect.DeepEqual(seed, want) {
				t.Fatal("seed order or role changed")
			}
		})
	}
	empty, err := joinSnajpagentForkSourceRows([]history.ForkTransferRow{}, snajpagentForkInputs{}, false)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("proved empty peer was not retained", err)
	}
}
