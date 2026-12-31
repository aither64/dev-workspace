package history

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestProtectedTurnsScopedPage(t *testing.T) {
	requestID := strings.Repeat("a", 32)
	instance := strings.Repeat("b", 32)
	final := strings.Repeat("c", 32)
	digest := strings.Repeat("d", 64)
	watermark := func(seq uint64) map[string]any {
		return map[string]any{"seq": seq, "end": 1000 + seq*10, "sha256": digest}
	}
	item := func(seq uint64, id, role string) map[string]any {
		return map[string]any{"seq": seq, "id": id, "role": role}
	}
	row := func(id, role, text string) map[string]string {
		return map[string]string{"id": id, "role": role, "text": text}
	}
	const (
		direct = "event/7/input_received"
		queued = "event/12/future_turn_edited"
		steer  = "event/14/steering_added"
		tool   = "event/17/tool_started"
	)
	for _, name := range []string{
		"mixed", "initial v4", "annotated initial", "annotation on terminal", "empty advancing", "irc", "peer oldest IRC", "peer oldest goal", "peer oldest direct", "peer wrong direct issuer", "peer unproved direct", "no negotiation", "wrong envelope", "wrong initial", "duplicate group",
		"overlap", "wrong role", "wrong queue source", "wrong steer source", "tool payload", "assistant starts at one",
		"normal without final", "before includes receipt", "wrong end", "missing groups",
		"final answer", "final answer absent", "final answer missing", "final answer older group",
		"final answer wrong response", "final answer not negotiated", "final answer on Older", "final answer lossy",
		"repeated final answer", "repeated empty", "repeated wrong issuer", "repeated crossing",
	} {
		t.Run(name, func(t *testing.T) {
			bound := Watermark{Sequence: 24, End: 1240, SHA256: digest}
			req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: instance,
				Initial: protectedInitial{Sequence: 7, ID: requestID}, Through: 24, Turns: 1}
			first := map[string]any{"input": map[string]any{"seq": 7, "source": "submit", "request": requestID},
				"instance": instance, "policy": 1, "turn": strings.Repeat("e", 32), "response": strings.Repeat("f", 32),
				"terminal": watermark(9), "receipt": watermark(10)}
			last := map[string]any{"v": 4, "instance": instance, "policy": 1, "turn": strings.Repeat("1", 32),
				"start": 15, "kind": "queued", "outcome": "turn_completed", "close": watermark(23), "receipt": watermark(24),
				"items": []map[string]any{item(15, queued, "user"), item(16, steer, "user"), item(17, tool, "tool"), item(22, final+"/0", "assistant")}}
			rows := []map[string]string{row(direct, "user", "original"), row(strings.Repeat("f", 32)+"/0", "assistant", "clean"),
				row(queued, "user", "queued text"), row(steer, "user", "follow this"), row(tool, "tool", "Tool started"),
				row(final+"/0", "assistant", "final answer")}
			f := testView().Conversation
			reply := map[string]any{"type": "protected_turns_page", "session": f.NativeID, "request": req,
				"page_watermark": watermark(24), "proofs": []map[string]any{first, last}, "rows": rows, "next_before": 0, "more": false}
			items := last["items"].([]map[string]any)
			if strings.HasPrefix(name, "final answer") || name == "repeated final answer" {
				req.Final = 1
				reply["request"] = req
				reply["final"] = map[string]any{"turn": last["turn"], "response": final,
					"item": strings.Repeat("3", 32), "id": final + "/0"}
			}
			if strings.HasPrefix(name, "repeated") {
				sealedSequence := uint64(11)
				if name == "repeated crossing" {
					sealedSequence = 20
					last["instance"] = secondProtectedFixtureInstance
				}
				journal := ownerlaunch.JournalSnapshot{
					Owner:    ownerlaunch.Owner{SessionID: f.NativeID, InstanceID: firstProtectedFixtureInstance},
					Sequence: 11, End: 1110, SHA256: digest,
				}
				firstSeal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: journal, Lock: ownerlaunch.JournalFileID{Inode: 5}}
				secondSeal := firstSeal
				secondSeal.Owner.InstanceID = secondProtectedFixtureInstance
				secondSeal.Sequence, secondSeal.End = sealedSequence, 1000+sealedSequence*10
				var err error
				req.continuity, err = NewProtectedContinuity([]ownerlaunch.StoppedJournalSnapshot{firstSeal, secondSeal})
				if err != nil {
					t.Fatal(err)
				}
				req.Sealed = helperWatermark(snapshotWatermark(secondSeal.JournalSnapshot))
				reply["request"], first["instance"] = req, firstProtectedFixtureInstance
			}
			switch name {
			case "mixed":
				rows[0]["timestamp"] = "2026-12-18T10:12:34.125Z"
				rows[5]["timestamp"] = "2026-12-18T10:12:43.722Z"
			case "repeated empty":
				last["outcome"], last["kind"], last["items"] = "turn_interrupted", "goal", []map[string]any{}
				reply["rows"] = rows[:2]
			case "repeated wrong issuer":
				last["instance"] = secondProtectedFixtureInstance
			case "final answer absent":
				reply["final"] = nil
			case "final answer missing":
				delete(reply, "final")
			case "final answer older group":
				reply["final"] = map[string]any{"turn": first["turn"], "response": first["response"],
					"item": strings.Repeat("3", 32), "id": strings.Repeat("f", 32) + "/0"}
			case "final answer wrong response":
				reply["final"].(map[string]any)["response"] = strings.Repeat("f", 32)
			case "final answer not negotiated":
				req.Final = 0
				reply["request"] = req
			case "final answer on Older":
				req.Before = 24
				reply["request"] = req
			case "initial v4", "annotated initial", "annotation on terminal":
				last["start"], last["kind"] = 7, "direct"
				last["input"] = map[string]any{"seq": 7, "source": "submit", "request": requestID}
				if name != "initial v4" {
					last["input"].(map[string]any)["private_input_sha256"] = digest
				}
				if name == "annotation on terminal" {
					last["input"] = map[string]any{"seq": 7, "source": "terminal", "private_input_sha256": digest}
				}
				last["items"] = []map[string]any{item(7, direct, "user"), item(22, final+"/0", "assistant")}
				reply["proofs"], reply["rows"] = []map[string]any{last}, []map[string]string{rows[0], rows[5]}
			case "empty advancing", "irc":
				reply["proofs"], reply["rows"], reply["next_before"], reply["more"] = []map[string]any{last}, []map[string]string{}, 15, true
				last["outcome"], last["kind"], last["items"] = "turn_interrupted", "goal", []map[string]any{}
				if name == "irc" {
					last["kind"] = "direct"
					last["input"] = map[string]any{"seq": 15, "source": "irc"}
				}
			case "peer oldest IRC", "peer oldest goal":
				req.Initial = protectedInitial{}
				req.Startup = sessionview.StartupAnchor{Sequence: 1, End: 1010, SHA256: digest, ContextSHA256: strings.Repeat("a", 64)}
				reply["request"], reply["proofs"], reply["rows"] = req, []map[string]any{last}, []map[string]string{}
				last["outcome"], last["kind"], last["items"] = "turn_interrupted", "goal", []map[string]any{}
				if name == "peer oldest IRC" {
					last["kind"] = "direct"
					last["input"] = map[string]any{"seq": 15, "source": "irc"}
				}
			case "peer oldest direct", "peer wrong direct issuer", "peer unproved direct":
				req.Initial = protectedInitial{}
				req.Startup = sessionview.StartupAnchor{Sequence: 1, End: 1010, SHA256: digest, ContextSHA256: strings.Repeat("a", 64)}
				receipt := MemberDirectInput{Request: requestID, Instance: instance}
				if name == "peer wrong direct issuer" {
					receipt.Instance = strings.Repeat("c", 32)
				}
				if name != "peer unproved direct" {
					req.memberDirect = &MemberDirectInputs{7: receipt}
				}
				last["start"], last["kind"] = 7, "direct"
				last["input"] = first["input"]
				last["items"] = []map[string]any{item(7, direct, "user"), item(22, final+"/0", "assistant")}
				reply["request"], reply["proofs"], reply["rows"] = req, []map[string]any{last}, []map[string]string{rows[0], rows[5]}
			case "no negotiation":
				req.Turns = 0
				reply["request"] = req
				req.Turns = 1
			case "wrong envelope":
				reply["type"] = "protected_pairs_page"
			case "wrong initial":
				first["input"] = map[string]any{"seq": 7, "source": "terminal"}
			case "duplicate group":
				last["turn"] = first["turn"]
			case "overlap":
				first["terminal"], first["receipt"] = watermark(13), watermark(14)
			case "wrong role":
				items[1]["role"] = "assistant"
			case "wrong queue source":
				items[0]["id"], rows[2]["id"] = "event/15/future_turn_queued", "event/15/future_turn_queued"
			case "wrong steer source":
				items[1]["id"], rows[3]["id"] = "event/16/steering_added", "event/16/steering_added"
			case "tool payload":
				rows[4]["text"] = "private stderr"
			case "assistant starts at one":
				items[3]["id"], rows[5]["id"] = final+"/1", final+"/1"
			case "normal without final":
				last["items"], reply["rows"] = items[:3], rows[:5]
			case "before includes receipt":
				req.Before = 24
				reply["request"] = req
			case "wrong end":
				last["receipt"] = map[string]any{"seq": 24, "end": 1250, "sha256": digest}
			case "missing groups":
				reply["proofs"], reply["rows"] = []map[string]any{}, []map[string]string{}
			}
			wire, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			if name == "final answer lossy" {
				wire = []byte(strings.Replace(string(wire), `"final answer"`, `"final \ud800"`, 1))
			}
			result, err := new(protectedPagingState).accept(readProtectedObject(wire, 11), f, req, bound)
			switch name {
			case "final answer", "repeated final answer":
				if err != nil || result.page.final == nil || result.page.final.Text != "final answer" ||
					result.page.final.TurnID != last["turn"] || result.page.final.ResponseID != final ||
					result.page.final.ItemID != strings.Repeat("3", 32) || result.page.final.RowID != final+"/0" {
					t.Fatalf("final-answer offer = %+v, %v", result.page.final, err)
				}
			case "repeated empty":
				if err != nil || len(result.page.Rows) != 2 || result.page.More {
					t.Fatalf("empty successor group changed the earlier rows: %+v, %v", result.page, err)
				}
			case "final answer absent":
				if err != nil || result.page.final != nil {
					t.Fatalf("null plan offer = %+v, %v", result.page.final, err)
				}

			case "mixed":
				if err != nil || len(result.page.Rows) != len(rows) ||
					result.page.Rows[0].Input != (ProtectedTurnInput{Sequence: 7, Request: requestID}) ||
					result.page.Rows[1].TurnStatus != "" || result.page.Rows[5].TurnStatus != "completed" {
					t.Fatalf("mixed page = %+v, %v", result.page, err)
				}
				entries, err := projectRows(result.page.Rows)
				if err != nil || entries[5].TurnStatus != "completed" || entries[0].ClientUserMessageID != "" {
					t.Fatalf("private receipt leaked into projection: %+v, %v", entries, err)
				}
				if entries[0].Timestamp != rows[0]["timestamp"] || entries[5].Timestamp != rows[5]["timestamp"] || entries[1].Timestamp != "" {
					t.Fatalf("strict timestamp projection = %+v", entries)
				}
			case "initial v4", "annotated initial", "peer oldest direct":
				want := ProtectedTurnInput{Sequence: 7, Request: requestID}
				if name == "annotated initial" {
					want.PrivateInputSHA256 = digest
				}
				if err != nil || len(result.page.Rows) != 2 || result.page.More ||
					result.page.Rows[0].Input != want ||
					result.page.Rows[1].TurnStatus != "completed" {
					t.Fatalf("v4 initial page = %+v, %v", result.page, err)
				}
			case "empty advancing", "irc":
				if err != nil || len(result.page.Rows) != 0 || !result.page.More || result.page.NextBefore != 15 {
					t.Fatalf("silent proof = %+v, %v", result.page, err)
				}
			case "peer oldest IRC":
				if err != nil || len(result.page.Rows) != 0 || result.page.More {
					t.Fatalf("first proved peer work after passive records = %+v, %v", result.page, err)
				}
			default:
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("unsafe page admitted: %+v, %v", result.page, err)
				}
			}
		})
	}
}

func TestProtectedTurnsFailedDirect(t *testing.T) {
	type object = map[string]any
	row := func(seq uint64, id, role, text string) (object, object) {
		return object{"seq": seq, "id": id, "role": role}, object{"id": id, "role": role, "text": text}
	}
	instance := strings.Repeat("a", 32)
	initial := strings.Repeat("b", 32)
	request := strings.Repeat("c", 32)
	turn := strings.Repeat("d", 32)
	response := strings.Repeat("e", 32)
	for _, name := range []string{
		"lead submit", "lead IRC has older", "first Startup IRC", "Startup IRC with passive tail", "retained producer", "later success", "older page",
		"missing receipt", "shifted receipt", "wrong producer", "private submit", "initial submit",
		"peer submit", "IRC request", "queued", "goal", "partial answer", "steering", "prior final",
	} {
		t.Run(name, func(t *testing.T) {
			bound := pagingTestBound(24)
			req := protectedPagingRequest{Instance: instance, Initial: protectedInitial{Sequence: 7, ID: initial},
				Turns: 1, Final: 1, Through: bound.Sequence, Watermark: helperWatermark(bound)}
			first := object{"input": object{"seq": 7, "source": "submit", "request": initial},
				"instance": instance, "policy": 1, "turn": strings.Repeat("1", 32), "response": response,
				"terminal": helperWatermark(pagingTestBound(9)), "receipt": helperWatermark(pagingTestBound(10))}
			initialRows := []object{
				{"id": "event/7/input_received", "role": "user", "text": "first input"},
				{"id": response + "/0", "role": "assistant", "text": "earlier answer"},
			}
			input, inputRow := row(15, "event/15/input_received", "user", "[masked] request")
			toolStart, toolStartRow := row(17, "event/17/tool_started", "tool", "Tool started")
			toolFinish, toolFinishRow := row(18, "event/18/tool_finished", "tool", "Tool finished")
			failed := object{"v": 4, "instance": instance, "policy": 1, "turn": turn, "start": 15,
				"kind": "direct", "outcome": "turn_failed", "close": helperWatermark(pagingTestBound(23)),
				"receipt": helperWatermark(bound), "input": object{"seq": 15, "source": "submit", "request": request},
				"items": []object{input, toolStart, toolFinish}}
			proofs, rows := []object{first, failed}, append(initialRows, inputRow, toolStartRow, toolFinishRow)
			var marker object
			var next uint64
			var wantFailed int
			forbidden := false
			switch name {
			case "lead submit":
				wantFailed = 3
			case "lead IRC has older", "first Startup IRC", "Startup IRC with passive tail":
				failed["input"], failed["items"] = object{"seq": 15, "source": "irc"}, []object{}
				proofs, rows = []object{failed}, []object{}
				if name == "lead IRC has older" {
					req.Final, next = 0, 15
				} else {
					anchor := pagingTestBound(1)
					req.Startup = sessionview.StartupAnchor{Sequence: anchor.Sequence, End: anchor.End,
						SHA256: anchor.SHA256, ContextSHA256: strings.Repeat("2", 64)}
					req.Initial = protectedInitial{}
				}
				if name == "Startup IRC with passive tail" {
					bound = pagingTestBound(26)
					req.Through, req.Watermark = bound.Sequence, helperWatermark(bound)
				}
			case "retained producer":
				wantFailed = 3
				original := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
					Owner:    ownerlaunch.Owner{SessionID: testView().Conversation.NativeID, InstanceID: instance},
					Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
				}, Lock: ownerlaunch.JournalFileID{Inode: 5}}
				var err error
				req.continuity, err = NewProtectedContinuity([]ownerlaunch.StoppedJournalSnapshot{original})
				if err != nil {
					t.Fatal(err)
				}
				req.Instance, req.Sealed = strings.Repeat("2", 32), helperWatermark(bound)
				bound = pagingTestBound(26)
				req.Through, req.Watermark = bound.Sequence, helperWatermark(bound)
			case "later success":
				wantFailed = 3
				newTurn := strings.Repeat("2", 32)
				newResponse := strings.Repeat("3", 32)
				answer, answerRow := row(29, newResponse+"/0", "assistant", "later answer")
				bound = pagingTestBound(31)
				req.Through, req.Watermark = bound.Sequence, helperWatermark(bound)
				proofs = append(proofs, object{"v": 4, "instance": instance, "policy": 1, "turn": newTurn, "start": 26,
					"kind": "direct", "outcome": "turn_completed", "close": helperWatermark(pagingTestBound(30)),
					"receipt": helperWatermark(bound), "input": object{"seq": 26, "source": "irc"}, "items": []object{answer}})
				rows = append(rows, answerRow)
				marker = object{"turn": newTurn, "response": newResponse, "item": strings.Repeat("4", 32), "id": newResponse + "/0"}
			case "older page":
				wantFailed = 3
				bound = pagingTestBound(26)
				req.Final, req.Before, req.Through, req.Watermark = 0, 25, bound.Sequence, helperWatermark(bound)
			default:
				forbidden = true
				switch name {
				case "missing receipt":
					delete(failed, "receipt")
				case "shifted receipt":
					failed["close"] = helperWatermark(pagingTestBound(22))
				case "wrong producer":
					failed["instance"] = strings.Repeat("2", 32)
				case "private submit":
					failed["input"].(object)["private_input_sha256"] = strings.Repeat("2", 64)
				case "initial submit":
					failed["start"], failed["input"], failed["items"] = 7, first["input"], []object{{"seq": 7, "id": "event/7/input_received", "role": "user"}}
					proofs, rows = []object{failed}, initialRows[:1]
				case "peer submit":
					anchor := pagingTestBound(1)
					req.Startup = sessionview.StartupAnchor{Sequence: anchor.Sequence, End: anchor.End,
						SHA256: anchor.SHA256, ContextSHA256: strings.Repeat("2", 64)}
					req.Initial = protectedInitial{}
					req.memberDirect = &MemberDirectInputs{15: {Request: request, Instance: instance}}
					proofs, rows = []object{failed}, rows[2:]
				case "IRC request":
					failed["input"].(object)["source"] = "irc"
				case "queued", "goal":
					failed["kind"], failed["items"] = name, []object{}
					delete(failed, "input")
					rows = initialRows
					if name == "queued" {
						queued, queuedRow := row(15, "event/13/future_turn_queued", "user", "queued input")
						failed["items"] = []object{queued}
						rows = append(rows, queuedRow)
					}
				case "partial answer", "steering":
					extra, extraRow := row(21, strings.Repeat("2", 32)+"/0", "assistant", "partial answer")
					if name == "steering" {
						extra, extraRow = row(21, "event/20/steering_added", "user", "mixed input")
					}
					failed["items"] = append(failed["items"].([]object), extra)
					rows = append(rows, extraRow)
				case "prior final":
					marker = object{"turn": first["turn"], "response": response, "item": strings.Repeat("f", 32), "id": response + "/0"}
				}
			}
			ref := testView().Conversation
			wire := object{"type": "protected_turns_page", "session": ref.NativeID, "request": req,
				"page_watermark": helperWatermark(bound), "proofs": proofs, "rows": rows, "next_before": next, "more": next != 0}
			if req.Final == 1 {
				wire["final"] = marker
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			result, err := new(protectedPagingState).accept(readProtectedObject(raw, 11), ref, req, bound)
			if forbidden {
				if !errors.Is(err, ErrSourceLost) {
					t.Fatalf("unsafe page admitted: %+v, %v", result.page, err)
				}
				return
			}
			if err != nil || len(result.page.Rows) != len(rows) || result.page.More != (next != 0) || result.page.NextBefore != next {
				t.Fatalf("failed turn history page = %+v, %v", result.page, err)
			}
			if wantLastTurnFailed := name != "later success" && name != "older page"; result.page.LastTurnFailed != wantLastTurnFailed {
				t.Fatalf("last turn failed = %t, want %t", result.page.LastTurnFailed, wantLastTurnFailed)
			}
			entries, err := projectRows(result.page.Rows)
			if err != nil {
				t.Fatal(err)
			}
			var statusCount int
			for _, entry := range entries {
				if entry.TurnStatus == "failed" {
					statusCount++
					if entry.TurnID != turn || entry.Kind == "agentMessage" || entry.ClientUserMessageID != "" {
						t.Fatalf("wrong failed row projection: %+v", entry)
					}
				}
			}
			if statusCount != wantFailed {
				t.Fatalf("failed row count = %d, want %d", statusCount, wantFailed)
			}
			if marker == nil && result.page.final != nil ||
				marker != nil && (result.page.final == nil || result.page.final.Text != "later answer") {
				t.Fatalf("incorrect final from failed prefix: %+v", result.page.final)
			}
		})
	}
}

func TestProtectedTurnsForkSealedWriterProof(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(40)
	journal := ownerlaunch.JournalSnapshot{Owner: ownerlaunch.Owner{SessionID: ref.NativeID, InstanceID: protectedInstance}}
	seals := pagingFixtureSeals(ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: journal,
		Lock: ownerlaunch.JournalFileID{Inode: 9}}, 21)
	continuity, err := NewProtectedContinuity(seals)
	if err != nil {
		t.Fatal(err)
	}
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Fork: pagingFixtureForkOrigin().protectedFork(), Sealed: helperWatermark(pagingTestBound(21)),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"}, Through: 40, Turns: 1, continuity: continuity}
	for _, name := range []string{"exact", "wrong inherited issuer", "wrong current issuer", "crossed seal", "missing seal echo", "Fork operation as Submit"} {
		t.Run(name, func(t *testing.T) {
			seed, seedRows := pagingFixtureForkPair()
			reply, middle, middleRows := pagingTestPage(ref.NativeID, req, 12)
			middle[0]["instance"] = secondProtectedFixtureInstance
			response := strings.Repeat("9", 32) + "/0"
			inputID := "event/24/input_received"
			operation := strings.Repeat("a", 32)
			input := map[string]any{"seq": 24, "source": "submit", "request": operation}
			last := map[string]any{"v": 4, "instance": protectedInstance, "policy": 1, "turn": strings.Repeat("b", 32),
				"start": 24, "input": input, "kind": "direct", "outcome": "turn_completed",
				"close": helperWatermark(pagingTestBound(26)), "receipt": helperWatermark(pagingTestBound(27)),
				"items": []map[string]any{{"seq": 24, "id": inputID, "role": "user"}, {"seq": 25, "id": response, "role": "assistant"}}}
			rows := append(seedRows, middleRows...)
			rows = append(rows, map[string]string{"id": inputID, "role": "user", "text": "child input"},
				map[string]string{"id": response, "role": "assistant", "text": "child result"})
			reply["type"], reply["more"], reply["next_before"] = "protected_turns_page", false, 0
			reply["proofs"], reply["rows"] = []any{seed, middle[0], last}, rows
			switch name {
			case "wrong inherited issuer":
				middle[0]["instance"] = firstProtectedFixtureInstance
			case "wrong current issuer":
				last["instance"] = secondProtectedFixtureInstance
			case "crossed seal":
				middle[0]["terminal"], middle[0]["receipt"] = helperWatermark(pagingTestBound(20)), helperWatermark(pagingTestBound(21))
			case "missing seal echo":
				echo := req
				echo.Sealed = helperWatermark{}
				reply["request"] = echo
			case "Fork operation as Submit":
				input["request"] = req.Fork.Operation
			}
			got, err := new(protectedPagingState).accept(protectedTestFields(t, reply), ref, req, bound)
			if name == "exact" {
				if err != nil || len(got.page.Rows) != 6 || got.page.Rows[0].Input != (ProtectedTurnInput{}) ||
					got.page.Rows[4].Input != (ProtectedTurnInput{Sequence: 24, Request: operation}) ||
					got.page.Rows[5].TurnStatus != "completed" {
					t.Fatalf("seed and proved writer groups = %+v, %v", got.page, err)
				}
			} else if !errors.Is(err, ErrSourceLost) || len(got.page.Rows) != 0 {
				t.Fatalf("invalid proof exposed rows: %+v, %v", got.page, err)
			}
		})
	}
}

func TestProtectedTurnsProgressKeepsExactOptIn(t *testing.T) {
	ref := testView().Conversation
	bound := pagingTestBound(24)
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Initial: protectedInitial{Sequence: 2, ID: protectedInitialID}, Directory: protectedFileID{"1", "2"},
		Journal: protectedFileID{"1", "3"}, Through: 24, Turns: 1, Timing: 1}
	request, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(request)+1 > req.requestLimit() || !strings.Contains(string(request), `"turns":1`) ||
		!strings.Contains(string(request), `"timing":1`) {
		t.Fatalf("negotiated request length or field: %s", request)
	}
	decode := func(raw json.RawMessage) helperFields {
		wire, err := json.Marshal(map[string]any{
			"type": "protected_progress", "session": ref.NativeID, "request": raw,
			"staged": 12, "checked": 8, "rows": []any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return readProtectedObject(wire, 11)
	}
	progress, err := new(protectedPagingState).accept(decode(request), ref, req, bound)
	if err != nil || progress.progress != (pagingProgress{staged: 12, checked: 8}) || progress.hold != nil || len(progress.page.Rows) != 0 {
		t.Fatalf("negotiated progress: %+v, %v", progress, err)
	}
	if page, err := progress.oneShot(); !errors.Is(err, ErrHelperUnavailable) || len(page.Rows) != 0 {
		t.Fatalf("one-shot progress escaped as a page: %+v, %v", page, err)
	}
	for name, modify := range map[string]func(string) string{
		"timing omitted": func(s string) string { return strings.Replace(s, `,"timing":1`, "", 1) },
		"timing changed": func(s string) string { return strings.Replace(s, `"timing":1`, `"timing":2`, 1) },
		"omission":       func(s string) string { return strings.Replace(s, `,"turns":1`, "", 1) },
		"boolean":        func(s string) string { return strings.Replace(s, `"turns":1`, `"turns":true`, 1) },
		"nil":            func(s string) string { return strings.Replace(s, `"turns":1`, `"turns":null`, 1) },
		"duplicate": func(s string) string {
			return strings.Replace(s, `"turns":1`, `"turns":1,"turns":1`, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := new(protectedPagingState).accept(decode(json.RawMessage(modify(string(request)))), ref, req, bound); !errors.Is(err, ErrSourceLost) {
				t.Fatalf("progress crossed negotiated scope: %v", err)
			}
		})
	}
}

func TestProtectedTurnsIdlePeerStartup(t *testing.T) {
	startup := sessionview.StartupAnchor{Sequence: 1, End: 184,
		SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	bound := Watermark{Sequence: 4, End: 446, SHA256: strings.Repeat("c", 64)}
	ref := testView().Conversation
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: strings.Repeat("d", 32), Startup: startup,
		Turns: 1, Through: bound.Sequence, Directory: protectedFileID{Device: "1", Inode: "2"},
		Journal: protectedFileID{Device: "1", Inode: "3"}}
	page := map[string]any{"type": "protected_turns_page", "session": ref.NativeID, "request": req,
		"page_watermark": helperWatermark(bound), "proofs": []any{}, "rows": []any{}, "next_before": 0, "more": false}
	read := func() (protectedPagingResult, error) {
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return new(protectedPagingState).accept(readProtectedObject(raw, 11), ref, req, bound)
	}
	got, err := read()
	if err != nil || got.page.More || len(got.page.Rows) != 0 {
		t.Fatalf("idle peer page = %+v, %v", got, err)
	}
	altered := req
	altered.Startup.ContextSHA256 = strings.Repeat("e", 64)
	page["request"] = altered
	if _, err := read(); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("different startup context accepted: %v", err)
	}
	page["request"] = req
	page["more"], page["next_before"] = true, 1
	if _, err := read(); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("passive prefix became pageable: %v", err)
	}
}

func TestProtectedTurnsLiveEmptyPageRequiresExactNegotiation(t *testing.T) {
	bound := pagingTestBound(2)
	ref := testView().Conversation
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: protectedInstance,
		Initial: protectedInitial{Sequence: 2, ID: protectedInitialID}, Directory: protectedFileID{"1", "2"},
		Journal: protectedFileID{"1", "3"}, Through: bound.Sequence, Turns: 1, Live: 1}
	accept := func(t *testing.T, want protectedPagingRequest, echo any, more bool) (protectedPagingResult, error) {
		t.Helper()
		wire, err := json.Marshal(map[string]any{
			"type": "protected_turns_page", "session": ref.NativeID, "request": echo, "page_watermark": helperWatermark(bound),
			"proofs": []any{}, "rows": []any{}, "next_before": 0, "more": more,
		})
		if err != nil {
			t.Fatal(err)
		}
		return new(protectedPagingState).accept(readProtectedObject(wire, 11), ref, want, bound)
	}
	got, err := accept(t, req, req, false)
	if err != nil || len(got.page.Rows) != 0 || got.page.More || got.page.Watermark != bound {
		t.Fatalf("first live page = %+v, %v", got, err)
	}
	strict := req
	strict.Live = 0
	if _, err := accept(t, strict, strict, false); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("ordinary closed read accepted an unproved empty page: %v", err)
	}
	if _, err := accept(t, req, strict, false); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("omitted live echo admitted: %v", err)
	}
	if _, err := accept(t, req, req, true); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("empty page offered an older cursor: %v", err)
	}
	for _, invalid := range []protectedPagingRequest{
		{Turns: 1, Live: 2}, {Live: 1}, {Turns: 1, Live: 1, Final: 1},
	} {
		if _, err := json.Marshal(invalid); !errors.Is(err, ErrSourceLost) {
			t.Fatalf("invalid negotiated request encoded: %+v, %v", invalid, err)
		}
	}
}

func TestProtectedTurnsSessionTimingRequiresExactOption(t *testing.T) {
	ref := testView().Conversation
	startup := sessionview.StartupAnchor{Sequence: 1, End: 184,
		SHA256: strings.Repeat("a", 64), ContextSHA256: strings.Repeat("b", 64)}
	bound := Watermark{Sequence: 4, End: 446, SHA256: strings.Repeat("c", 64)}
	req := protectedPagingRequest{Watermark: helperWatermark(bound), Instance: strings.Repeat("d", 32),
		Startup: startup, Turns: 1, Through: bound.Sequence, Timing: 2,
		Directory: protectedFileID{Device: "1", Inode: "2"}, Journal: protectedFileID{Device: "1", Inode: "3"}}
	page := map[string]any{"type": "protected_turns_page", "session": ref.NativeID, "request": req,
		"page_watermark": helperWatermark(bound), "proofs": []any{}, "rows": []any{},
		"next_before": 0, "more": false, "timing": nil}
	valid := json.RawMessage(`{"coverage_start_ms":100,"complete":true,"working_ms":0,"idle_ms":0,"unclassified_ms":0,"tail":"idle","tail_at_ms":100}`)
	read := func(want protectedPagingRequest) (protectedPagingResult, error) {
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return new(protectedPagingState).accept(readProtectedObject(raw, 12), ref, want, bound)
	}
	page["totals"] = valid
	got, err := read(req)
	if err != nil || got.page.Totals == nil || got.page.Totals.TailAtMS != 100 {
		t.Fatalf("idle startup totals = %+v, %v", got, err)
	}
	if got.page.Totals.Counts != nil {
		t.Fatal("older reader invented message counts")
	}
	withCounts := func(counts string) json.RawMessage {
		return json.RawMessage(strings.Replace(string(valid), "{", "{"+counts+",", 1))
	}
	page["totals"] = withCounts(`"sent":3,"received":2,"tools":0`)
	got, err = read(req)
	if err != nil || got.page.Totals == nil || got.page.Totals.Counts == nil ||
		*got.page.Totals.Counts != (SessionCounts{Sent: 3, Received: 2}) {
		t.Fatalf("session counts: %+v, %v", got, err)
	}
	for _, bad := range []string{`"sent":1`, `"sent":0,"received":-1,"tools":0`,
		`"sent":0,"received":1,"tools":9007199254740992`, `"sent":0,"received":1,"other":0`} {
		page["totals"] = withCounts(bad)
		if _, err := read(req); err == nil {
			t.Fatalf("invalid counts accepted: %s", bad)
		}
	}
	page["totals"] = valid
	legacy := req
	legacy.Timing = 1
	page["request"] = legacy
	if _, err := read(legacy); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("legacy reader sent unsolicited totals: %v", err)
	}
	if _, err := read(req); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("timing version mismatch accepted: %v", err)
	}
	page["request"] = req
	for _, bad := range []string{
		`"working_ms":1`, `"working_ms":9007199254740992`, `"working_ms":null`,
		`"working_ms":0,"working_ms":0`, `"working_ms":0,"extra":1`,
	} {
		page["totals"] = json.RawMessage(strings.Replace(string(valid), `"working_ms":0`, bad, 1))
		if _, err := read(req); !errors.Is(err, ErrSourceLost) {
			t.Fatalf("unsafe totals %s accepted: %v", bad, err)
		}
	}
	partial := `{"coverage_start_ms":100,"complete":false,"working_ms":5,"idle_ms":0,"unclassified_ms":0,"tail":"none","tail_at_ms":120}`
	page["totals"] = json.RawMessage(partial)
	if got, err := read(req); err != nil || got.page.Totals == nil || got.page.Totals.TailAtMS != 120 {
		t.Fatalf("closed partial spans = %+v, %v", got, err)
	}
	page["totals"] = json.RawMessage(strings.Replace(partial, `"tail_at_ms":120`, `"tail_at_ms":0`, 1))
	if _, err := read(req); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("unbounded closed spans accepted: %v", err)
	}
	delete(page, "totals")
	if got, err := read(req); err != nil || got.page.Totals != nil {
		t.Fatalf("timing option with omitted totals = %+v, %v", got, err)
	}
}

func TestSnajpagentTeamTotalsDecoder(t *testing.T) {
	cut := Watermark{Sequence: 1, End: 500, SHA256: strings.Repeat("a", 64)}
	reply := map[string]any{"fork": false, "timing": nil, "cut": helperWatermark(cut), "offset": 96,
		"totals": map[string]any{"sent": 0, "received": 0, "tools": 0, "working_ms": 0, "idle_ms": 0, "unclassified_ms": 0, "coverage_start_ms": 100, "complete": true, "tail": "idle", "tail_at_ms": 100}}
	data, _ := json.Marshal(reply)
	page, fork, err := decodeTeamTotals(data, cut)
	if err != nil || fork || page.Totals.Counts.checkpoint != string(data) {
		t.Fatal("empty worker did not retain a verified checkpoint", err)
	}
	moved := cut
	moved.Sequence++
	if _, _, err := decodeTeamTotals(data, moved); err == nil {
		t.Fatal("different cut reused a checkpoint")
	}
	delete(reply, "offset")
	data, _ = json.Marshal(reply)
	if _, _, err := decodeTeamTotals(data, cut); err == nil {
		t.Fatal("incomplete checkpoint accepted")
	}
}
