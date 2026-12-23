package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

const (
	protectedInitialID = "dddddddddddddddddddddddddddddddd"
	protectedInstance  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	protectedTurn      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	protectedResponse  = "cccccccccccccccccccccccccccccccc"
	protectedNextTurn  = "12121212121212121212121212121212"
	protectedNextReply = "34343434343434343434343434343434"
)

func fakeProtectedScope(admission HelperAdmission) protectedScope {
	bound := testView().Watermark
	return protectedScope{
		source: ownerlaunch.JournalSnapshot{
			Executable: admission.Executable, Dotdir: admission.Dotdir,
			Owner: ownerlaunch.Owner{SessionID: admission.Conversation.NativeID, InstanceID: protectedInstance,
				PID: 31, StartTicks: 10, BootID: "fixture-boot"},
			Directory: ownerlaunch.JournalFileID{Device: 1, Inode: 2},
			Journal:   ownerlaunch.JournalFileID{Device: 1, Inode: ^uint64(0)},
			Sequence:  bound.Sequence, End: bound.End, SHA256: bound.SHA256,
		},
		initial: protectedInitial{Sequence: 2, ID: protectedInitialID},
	}
}

func TestProtectedHelperReusesOnlyExactScope(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "protected-normal")
	scope := fakeProtectedScope(admission)
	ref := admission.Conversation
	first, err := pool.protectedSource(ref, "policy-1", scope)
	if err != nil {
		t.Fatal(err)
	}
	second, err := pool.protectedSource(ref, "policy-1", scope)
	if err != nil {
		t.Fatal(err)
	}
	req := newestRequest(testView())
	old := req
	old.Before--
	if !first.protectedRequest(req) || first.protectedRequest(old) {
		t.Fatal("only the exact newest request is admissible")
	}
	if page, err := (&ProtectedSource{source: first}).ReadHistoryPage(t.Context(), old); !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
		t.Fatalf("older read: %+v, %v", page, err)
	}
	if _, err := pool.ProtectedSource(ProtectedAdmission{Conversation: ref}); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("missing live pin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(admission.Dotdir, "traffic")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight started a process: %v", err)
	}
	for _, source := range []*helperSource{first, second} {
		page, err := source.readProtected(t.Context())
		if err != nil || page.Target != ref || page.Watermark != req.Watermark || page.More ||
			page.NextBefore != 0 || len(page.Rows) != 2 ||
			page.Rows[0] != (Row{ID: "event/2/input_received", Role: "user", Text: "[masked user]", TurnID: protectedTurn}) ||
			page.Rows[1] != (Row{ID: protectedResponse + "/0", Role: "assistant", Text: "[masked assistant]", TurnID: protectedTurn}) {
			t.Fatalf("protected first page: %+v, %v", page, err)
		}
	}
	log := traffic(t, admission)
	if strings.Count(log, "protected-start\n") != 1 || strings.Count(log, "protected-read\n") != 2 {
		t.Fatalf("warm scope traffic: %q", log)
	}

	stale, err := pool.protectedSource(ref, "policy-1", scope)
	if err != nil {
		t.Fatal(err)
	}
	revised, err := pool.protectedSource(ref, "policy-2", scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revised.readProtected(t.Context()); err != nil {
		t.Fatal(err)
	}
	(&ProtectedSource{source: first}).Close()
	for _, source := range []*helperSource{second, stale} {
		if page, err := source.readProtected(t.Context()); !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
			t.Fatalf("obsolete source survived: %+v, %v", page, err)
		}
	}
	if _, err := revised.readProtected(t.Context()); err != nil {
		t.Fatalf("old close affected successor: %v", err)
	}

	// With the policy and bound unchanged, a different inode still needs
	// a fresh child and invalidates the previously retained lane.
	scope.source.Journal.Inode--
	replacement, err := pool.protectedSource(ref, "policy-2", scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replacement.readProtected(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := revised.readProtected(t.Context()); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("old journal lane survived: %v", err)
	}
	log = traffic(t, admission)
	if strings.Count(log, "protected-start\n") != 3 || strings.Count(log, "protected-read\n") != 5 ||
		strings.Contains(log, "fixture-token") {
		t.Fatalf("replacement or unexpected setup traffic: %q", log)
	}
}

func TestProtectedDirectHelperScope(t *testing.T) {
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "direct-mixed")
	scope := fakeProtectedScope(admission)
	open := func(scope protectedScope) *helperSource {
		t.Helper()
		source, err := pool.protectedSource(admission.Conversation, "policy-1", scope)
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	first := open(scope)
	original, err := first.readProtected(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	scope.direct = protectedDirectTurns
	direct := open(scope)
	for _, source := range []*helperSource{direct, open(scope)} {
		page, err := source.readProtected(t.Context())
		if err != nil || page.More || page.NextBefore != 0 || page.Watermark != original.Watermark ||
			page.Target != original.Target || !slices.Equal(page.Rows, original.Rows) {
			t.Fatalf("direct first pair differs: %+v, %v", page, err)
		}
	}
	if page, err := first.readProtected(t.Context()); !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
		t.Fatal("the initial operation reused the direct lane")
	}
	older := newestRequest(testView())
	older.Before--
	if page, err := (&ProtectedSource{source: direct}).ReadHistoryPage(t.Context(), older); !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
		t.Fatal("an older request escaped the direct scope")
	}
	(&ProtectedSource{source: first}).Close()
	if _, err := direct.readProtected(t.Context()); err != nil {
		t.Fatalf("close of the initial lane affected its successor: %v", err)
	}
	const want = "protected-start\nprotected-read\nprotected-start\nprotected-direct-read\nprotected-direct-read\nprotected-direct-read\n"
	if got := traffic(t, admission); got != want {
		t.Fatalf("protected operation changed exchange counts: %q", got)
	}
}

func TestProtectedDirectPageDecoding(t *testing.T) {
	session := testView().Conversation.NativeID
	req := protectedRequest{
		Watermark: helperWatermark{Sequence: 20, End: 2400, SHA256: strings.Repeat("d", 64)},
		Instance:  protectedInstance, First: 1, Last: 20,
		Initial:   protectedInitial{Sequence: 2, ID: protectedInitialID},
		Directory: protectedFileID{Device: "1", Inode: "2"},
		Journal:   protectedFileID{Device: "1", Inode: "3"},
		Direct:    protectedDirectTurns,
	}
	for _, submit := range []bool{false, true} {
		reply, proofs, rows := directTestPage(session, req, submit)
		decoded, err := decodeProtectedPage(protectedTestFields(t, reply), session, req)
		if err != nil || len(decoded) != 4 {
			t.Fatalf("four-row page: %+v, %v", decoded, err)
		}
		reply["proofs"], reply["rows"] = proofs[:1], rows[:2]
		earlier, err := decodeProtectedPage(protectedTestFields(t, reply), session, req)
		if err != nil || !slices.Equal(earlier, decoded[:2]) ||
			decoded[0].TurnID != protectedTurn || decoded[1].TurnID != protectedTurn ||
			decoded[2].TurnID != protectedNextTurn || decoded[3].TurnID != protectedNextTurn ||
			decoded[3].ID != protectedNextReply+"/0" {
			t.Fatalf("two-row page or turn identities differ: %+v vs %+v, %v", earlier, decoded, err)
		}
	}

	type object = map[string]any
	for _, test := range []struct {
		name   string
		change func(reply object, proofs []object, rows []object)
	}{
		{"wrong-kind", func(reply object, _ []object, _ []object) { reply["type"] = "protected_initial_page" }},
		{"wrong-session", func(reply object, _ []object, _ []object) { reply["session"] = protectedInstance }},
		{"wrong-direct", func(reply object, _ []object, _ []object) { reply["direct"] = "2" }},
		{"missing-direct", func(reply object, _ []object, _ []object) { delete(reply, "direct") }},
		{"wrong-watermark", func(reply object, _ []object, _ []object) { reply["watermark"] = testView().Watermark }},
		{"wrong-range", func(reply object, _ []object, _ []object) { reply["last"] = req.Last - 1 }},
		{"wrong-file", func(reply object, _ []object, _ []object) { reply["journal"] = req.Directory }},
		{"more", func(reply object, _ []object, _ []object) { reply["more"] = true }},
		{"missing-proof", func(reply object, proofs []object, _ []object) { reply["proofs"] = proofs[:1] }},
		{"extra-proof", func(reply object, proofs []object, _ []object) { reply["proofs"] = append(proofs, proofs[0]) }},
		{"reversed-proofs", func(_ object, proofs []object, _ []object) { proofs[0], proofs[1] = proofs[1], proofs[0] }},
		{"wrong-policy", func(_ object, proofs []object, _ []object) { proofs[1]["policy"] = 2 }},
		{"wrong-instance", func(_ object, proofs []object, _ []object) { proofs[1]["instance"] = protectedInitialID }},
		{"duplicate-turn", func(_ object, proofs []object, _ []object) { proofs[1]["turn"] = protectedTurn }},
		{"duplicate-response", func(_ object, proofs []object, _ []object) { proofs[1]["response"] = protectedResponse }},
		{"wrong-initial-id", func(_ object, proofs []object, _ []object) { proofs[0]["input"].(object)["request"] = protectedTurn }},
		{"terminal-initial", func(_ object, proofs []object, _ []object) {
			proofs[0]["input"] = object{"seq": req.Initial.Sequence, "source": "terminal"}
		}},
		{"terminal-with-id", func(_ object, proofs []object, _ []object) { proofs[1]["input"].(object)["request"] = protectedTurn }},
		{"submit-without-id", func(_ object, proofs []object, _ []object) { proofs[1]["input"].(object)["source"] = "submit" }},
		{"repeat-request-id", func(_ object, proofs []object, _ []object) {
			proofs[1]["input"] = object{"seq": 10, "source": "submit", "request": req.Initial.ID}
		}},
		{"no-close-before-second-input", func(_ object, proofs []object, rows []object) {
			proofs[1]["input"].(object)["seq"] = 9
			rows[2]["id"] = "event/9/input_received"
		}},
		{"overlapping-byte-ranges", func(_ object, proofs []object, _ []object) {
			terminal := proofs[1]["terminal"].(helperWatermark)
			terminal.End = 800
			proofs[1]["terminal"] = terminal
		}},
		{"receipt-gap", func(_ object, proofs []object, _ []object) {
			receipt := proofs[1]["receipt"].(helperWatermark)
			receipt.Sequence++
			proofs[1]["receipt"] = receipt
		}},
		{"no-close-at-bound", func(_ object, proofs []object, _ []object) { proofs[1]["receipt"] = req.Watermark }},
		{"duplicate-input-field", func(_ object, proofs []object, _ []object) {
			proofs[1]["input"] = json.RawMessage(`{"seq":10,"source":"terminal","seq":10}`)
		}},
		{"missing-row", func(reply object, _ []object, rows []object) { reply["rows"] = rows[:3] }},
		{"extra-row", func(reply object, _ []object, rows []object) {
			reply["rows"] = append(rows, object{"id": "extra", "role": "assistant", "text": "unsupported"})
		}},
		{"wrong-row-id", func(_ object, _ []object, rows []object) { rows[2]["id"] = "event/11/input_received" }},
		{"wrong-role", func(_ object, _ []object, rows []object) { rows[3]["role"] = "tool" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			reply, proofs, rows := directTestPage(session, req, false)
			test.change(reply, proofs, rows)
			if decoded, err := decodeProtectedPage(protectedTestFields(t, reply), session, req); !errors.Is(err, ErrSourceLost) || len(decoded) != 0 {
				t.Fatalf("invalid direct page disclosed rows: %+v, %v", decoded, err)
			}
		})
	}
}

func TestProtectedSnapshotKeepsExactPairAndDigest(t *testing.T) {
	session := testView().Conversation.NativeID
	req := protectedRequest{
		Watermark: helperWatermark{Sequence: 20, End: 2400, SHA256: strings.Repeat("d", 64)},
		Instance:  protectedInstance, First: 1, Last: 20,
		Initial:   protectedInitial{Sequence: 2, ID: protectedInitialID},
		Directory: protectedFileID{Device: "1", Inode: "2"},
		Journal:   protectedFileID{Device: "1", Inode: "3"}, Snapshot: 1,
	}
	requestBody, err := json.Marshal(req)
	requestFields := readProtectedObject(requestBody, 8)
	var snapshot uint8
	if err != nil || len(requestBody)+1 > helperRequestBytes || len(requestFields) != 8 ||
		!requestFields.read("snapshot", &snapshot) || snapshot != 1 || requestFields["direct"] != nil {
		t.Fatalf("snapshot request = %s, %v", requestBody, err)
	}
	proof := map[string]any{"policy": 1, "instance": req.Instance, "turn": protectedTurn, "response": protectedResponse,
		"terminal": helperWatermark{Sequence: 7, End: 700, SHA256: strings.Repeat("a", 64)},
		"receipt":  helperWatermark{Sequence: 8, End: 800, SHA256: strings.Repeat("b", 64)}}
	rows := []map[string]string{
		{"id": "event/2/input_received", "role": "user", "text": "exact user"},
		{"id": protectedResponse + "/0", "role": "assistant", "text": "exact assistant"},
	}
	reply := map[string]any{"type": "protected_snapshot", "session": session, "watermark": req.Watermark,
		"first": req.First, "last": req.Last, "initial": req.Initial, "directory": req.Directory,
		"journal": req.Journal, "proof": proof, "rows": rows}
	decoded, err := decodeProtectedPage(protectedTestFields(t, reply), session, req)
	if err != nil || len(decoded) != 2 || decoded[0].Text != "exact user" || decoded[1].Text != "exact assistant" {
		t.Fatalf("snapshot rows = %+v, %v", decoded, err)
	}
	if got := ForkSnapshotSHA256(decoded[0].Text, decoded[1].Text); got != "66df70b8d73c880da0383847a9087af728516b86ec9cbc28742ad72f0e34b56c" {
		t.Fatalf("snapshot digest = %s", got)
	}
	for name, change := range map[string]func(map[string]any){
		"wrong kind":    func(v map[string]any) { v["type"] = "protected_initial_page" },
		"snapshot echo": func(v map[string]any) { v["snapshot"] = 1 },
		"wrong proof": func(v map[string]any) {
			v["proof"].(map[string]any)["instance"] = protectedInitialID
		},
		"empty user": func(v map[string]any) { v["rows"].([]map[string]string)[0]["text"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			clone, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			var changed map[string]any
			if err := json.Unmarshal(clone, &changed); err != nil {
				t.Fatal(err)
			}
			// Restore typed nested fixtures for the compact mutators above.
			var typedRows []map[string]string
			rowsRaw, _ := json.Marshal(changed["rows"])
			_ = json.Unmarshal(rowsRaw, &typedRows)
			changed["rows"] = typedRows
			var typedProof map[string]any
			proofRaw, _ := json.Marshal(changed["proof"])
			_ = json.Unmarshal(proofRaw, &typedProof)
			changed["proof"] = typedProof
			change(changed)
			got, err := decodeProtectedPage(protectedTestFields(t, changed), session, req)
			if !errors.Is(err, ErrSourceLost) || len(got) != 0 {
				t.Fatalf("invalid snapshot disclosed rows: %+v, %v", got, err)
			}
		})
	}
	t.Run("goal-bearing snapshot", func(t *testing.T) {
		req.Snapshot = 2
		if got, err := decodeProtectedPage(protectedTestFields(t, reply), session, req); !errors.Is(err, ErrSourceLost) || len(got) != 0 {
			t.Fatalf("predecessor snapshot passed as v2: %+v, %v", got, err)
		}
		reply["snapshot"] = 2
		got, err := decodeProtectedPage(protectedTestFields(t, reply), session, req)
		if err != nil || len(got) != 2 || ForkSnapshotSHA256(got[0].Text, got[1].Text) != ForkSnapshotSHA256(decoded[0].Text, decoded[1].Text) {
			t.Fatalf("v2 snapshot changed the verified pair: %+v, %v", got, err)
		}
		req.Snapshot = 1
		if got, err := decodeProtectedPage(protectedTestFields(t, reply), session, req); !errors.Is(err, ErrSourceLost) || len(got) != 0 {
			t.Fatalf("v2 snapshot passed as predecessor: %+v, %v", got, err)
		}
	})
}

func protectedTestFields(t *testing.T, reply map[string]any) helperFields {
	t.Helper()
	data, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	return readProtectedObject(data, 11)
}

func directTestPage(session string, req protectedRequest, submit bool) (map[string]any, []map[string]any, []map[string]any) {
	nextInput := map[string]any{"seq": 10, "source": "terminal"}
	if submit {
		nextInput["source"], nextInput["request"] = "submit", protectedNextTurn
	}
	proofs := []map[string]any{
		{"policy": 1, "instance": req.Instance, "turn": protectedTurn, "response": protectedResponse,
			"terminal": helperWatermark{Sequence: 7, End: 700, SHA256: strings.Repeat("a", 64)},
			"receipt":  helperWatermark{Sequence: 8, End: 800, SHA256: strings.Repeat("b", 64)},
			"input":    map[string]any{"seq": req.Initial.Sequence, "source": "submit", "request": req.Initial.ID}},
		{"policy": 1, "instance": req.Instance, "turn": protectedNextTurn, "response": protectedNextReply,
			"terminal": helperWatermark{Sequence: 17, End: 1700, SHA256: strings.Repeat("c", 64)},
			"receipt":  helperWatermark{Sequence: 18, End: 1800, SHA256: strings.Repeat("e", 64)},
			"input":    nextInput},
	}
	rows := []map[string]any{
		{"id": "event/2/input_received", "role": "user", "text": "[masked user]"},
		{"id": protectedResponse + "/0", "role": "assistant", "text": "[masked assistant]"},
		{"id": "event/10/input_received", "role": "user", "text": "[masked following user]"},
		{"id": protectedNextReply + "/0", "role": "assistant", "text": "[masked following assistant]"},
	}
	return map[string]any{"type": "protected_direct_page", "session": session, "watermark": req.Watermark,
		"first": req.First, "last": req.Last, "initial": req.Initial, "directory": req.Directory,
		"journal": req.Journal, "direct": req.Direct, "proofs": proofs, "rows": rows}, proofs, rows
}

func TestProtectedHelperRejectsFramesWithoutFallback(t *testing.T) {
	for _, test := range []struct {
		mode string
		want error
	}{
		{"old-ready", ErrSourceLost}, {"old-protected-page", ErrSourceLost},
		{"bad-descriptor", ErrSourceLost}, {"bad-initial", ErrSourceLost}, {"bad-instance", ErrSourceLost},
		{"bad-bound", ErrSourceLost}, {"receipt-gap", ErrSourceLost}, {"receipt-at-bound", ErrSourceLost},
		{"row-extra", ErrSourceLost}, {"row-missing", ErrSourceLost}, {"row-swapped", ErrSourceLost},
		{"row-unbound", ErrSourceLost}, {"row-control", ErrSourceLost}, {"oversized-text", ErrSourceLost},
		{"duplicate", ErrSourceLost}, {"nested-duplicate", ErrSourceLost}, {"extra-frame", ErrSourceLost},
		{"framing", ErrSourceLost}, {"expired", ErrBoundExpired}, {"invalid", ErrSourceLost},
		{"hold", ErrProtectedCoverage}, {"hold-with-rows", ErrSourceLost}, {"limit", ErrHelperLimit},
		{"direct-old", ErrSourceLost}, {"direct-hold", ErrProtectedCoverage},
	} {
		t.Run(test.mode, func(t *testing.T) {
			pool := NewHelperPool()
			t.Cleanup(pool.Close)
			admission := fakeAdmission(t, test.mode)
			scope := fakeProtectedScope(admission)
			if strings.HasPrefix(test.mode, "direct-") {
				scope.direct = protectedDirectTurns
			}
			source, err := pool.protectedSource(admission.Conversation, "policy-1", scope)
			if err != nil {
				t.Fatal(err)
			}
			if page, err := source.readProtected(t.Context()); !errors.Is(err, test.want) ||
				len(page.Rows) != 0 || page.More || page.NextBefore != 0 {
				t.Fatalf("invalid result was not held: %+v, %v", page, err)
			}
			if _, err := source.readProtected(t.Context()); !errors.Is(err, ErrSourceLost) {
				t.Fatalf("failed lane restarted: %v", err)
			}
			want := "protected-start\nprotected-read\n"
			if test.mode == "old-ready" {
				want = "protected-start\n"
			}
			if scope.direct != 0 {
				want = "protected-start\nprotected-direct-read\n"
			}
			if log := traffic(t, admission); log != want {
				t.Fatalf("unexpected setup, fallback or retry: %q", log)
			}
		})
	}
}

func TestProtectedHelperPublishedPredecessor(t *testing.T) {
	executable := os.Getenv("SNAJP_TEST_PREDECESSOR_HISTORY_HELPER")
	if executable == "" {
		t.Skip("published predecessor artifact not supplied")
	}
	pool := NewHelperPool()
	t.Cleanup(pool.Close)
	admission := fakeAdmission(t, "native-predecessor")
	admission.Executable = executable
	if err := os.Mkdir(filepath.Join(admission.Dotdir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	scope := fakeProtectedScope(admission)
	source, err := pool.protectedSource(admission.Conversation, "policy-1", scope)
	if err != nil {
		t.Fatal(err)
	}
	entered := false
	page, err := runHelper(t.Context(), source, false, func(slot *helperSlot) (NativePage, error) {
		entered = true // The exact native protected_ready frame already passed.
		return slot.child.protectedPage(admission.Conversation, scope)
	})
	if !entered || !errors.Is(err, ErrSourceLost) || len(page.Rows) != 0 {
		t.Fatalf("predecessor did not refuse the composite request after ready: %v, %+v, %v", entered, page, err)
	}
}

func fakeProtectedHelper(dotdir, session string) int {
	log, err := os.OpenFile(filepath.Join(dotdir, "traffic"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 2
	}
	defer log.Close()
	fmt.Fprintln(log, "protected-start")
	scenario := filepath.Base(dotdir)
	ready := "protected_ready"
	if scenario == "old-ready" {
		ready = "ready"
	}
	out := json.NewEncoder(os.Stdout)
	if out.Encode(map[string]string{"type": ready, "session": session}) != nil {
		return 2
	}
	scanner := bufio.NewScanner(os.Stdin)
	limit := helperRequestBytes
	switch scenario {
	case "paging-stopped-fork-seed":
		limit = forkRequestBytes
	case "paging-stopped-fork-rotated":
		limit = sealedForkRequestBytes
	}
	if strings.HasPrefix(scenario, "paging-stopped-interval-") {
		scanner.Buffer(make([]byte, protectedIntervalChainWireBytes), protectedIntervalChainWireBytes)
		return fakeStoppedIntervalPager(scanner, out, log, scenario, session)
	}
	scanner.Buffer(make([]byte, limit), limit)
	if strings.HasPrefix(scenario, "paging-") {
		return fakeProtectedPager(scanner, out, log, scenario, session)
	}
	for scanner.Scan() {
		dec := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		dec.DisallowUnknownFields()
		var req protectedRequest
		if dec.Decode(&req) != nil || req.First != 1 || req.Last != req.Watermark.Sequence ||
			req.Initial != (protectedInitial{Sequence: 2, ID: protectedInitialID}) ||
			req.Instance != protectedInstance || req.Directory != (protectedFileID{Device: "1", Inode: "2"}) ||
			req.Journal.Device != "1" || (req.Journal.Inode != "18446744073709551615" && req.Journal.Inode != "18446744073709551614") ||
			req.Watermark != helperWatermark(testView().Watermark) {
			fmt.Fprintln(log, "invalid-request")
			return 2
		}
		hasDirect := readProtectedObject(scanner.Bytes(), 8)["direct"] != nil
		if hasDirect != (req.Direct == protectedDirectTurns) {
			fmt.Fprintln(log, "invalid-request")
			return 2
		}
		if hasDirect {
			fmt.Fprintln(log, "protected-direct-read")
		} else {
			fmt.Fprintln(log, "protected-read")
		}
		if err := writeProtectedFixture(out, scenario, session, req); err != nil {
			return 2
		}
	}
	return 0
}

func writeProtectedFixture(out *json.Encoder, scenario, session string, req protectedRequest) error {
	terminal := helperWatermark{Sequence: 7, End: 700, SHA256: strings.Repeat("a", 64)}
	receipt := helperWatermark{Sequence: 8, End: 800, SHA256: strings.Repeat("b", 64)}
	proof := map[string]any{"policy": 1, "instance": req.Instance, "turn": protectedTurn, "response": protectedResponse,
		"terminal": terminal, "receipt": receipt}
	rows := []map[string]string{
		{"id": "event/" + strconv.FormatUint(req.Initial.Sequence, 10) + "/input_received", "role": "user", "text": "[masked user]"},
		{"id": protectedResponse + "/0", "role": "assistant", "text": "[masked assistant]"},
	}
	reply := map[string]any{"type": "protected_initial_page", "session": session, "watermark": req.Watermark,
		"first": req.First, "last": req.Last, "initial": req.Initial, "directory": req.Directory,
		"journal": req.Journal, "proof": proof, "rows": rows}
	if req.Direct == protectedDirectTurns && scenario == "direct-mixed" {
		reply["type"], reply["direct"] = "protected_direct_page", req.Direct
		delete(reply, "proof")
		proof["input"] = map[string]any{"seq": req.Initial.Sequence, "source": "submit", "request": req.Initial.ID}
		reply["proofs"] = []any{proof}
	}
	switch scenario {
	case "old-protected-page":
		reply["type"] = "protected_page"
	case "bad-descriptor":
		reply["journal"] = protectedFileID{Device: "01", Inode: req.Journal.Inode}
	case "bad-initial":
		reply["initial"] = protectedInitial{Sequence: req.Initial.Sequence + 1, ID: req.Initial.ID}
	case "bad-instance":
		proof["instance"] = protectedInitialID
	case "bad-bound":
		req.Watermark.End++
		reply["watermark"] = req.Watermark
	case "receipt-gap":
		receipt.Sequence++
		proof["receipt"] = receipt
	case "receipt-at-bound":
		proof["receipt"] = req.Watermark
	case "row-extra":
		reply["rows"] = append(rows, map[string]string{"id": "extra", "role": "tool", "text": "unsupported"})
	case "row-missing":
		reply["rows"] = rows[:1]
	case "row-swapped":
		rows[0], rows[1] = rows[1], rows[0]
	case "row-unbound":
		rows[1]["id"] = protectedResponse + "/1"
	case "row-control":
		rows[1]["text"] = "unsafe\x1b"
	case "oversized-text":
		rows[1]["text"] = strings.Repeat("x", helperTextBytes+1)
	case "duplicate":
		_, err := fmt.Fprintln(os.Stdout, `{"type":"coverage_hold","type":"coverage_hold","reason":"unsupported","rows":[]}`)
		return err
	case "nested-duplicate":
		reply["journal"] = json.RawMessage(`{"dev":"1","dev":"2","ino":"18446744073709551615"}`)
	case "extra-frame":
		encoded, err := json.Marshal(reply)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(os.Stdout, "%s\n{}\n", encoded)
		return err
	case "framing":
		_, err := fmt.Fprintln(os.Stdout, strings.Repeat("x", MaxPageBytes))
		return err
	case "expired", "invalid":
		reply = map[string]any{"type": "error", "code": scenario}
	case "hold", "direct-hold":
		reply = map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []any{}}
	case "hold-with-rows":
		reply = map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": rows}
	case "limit":
		reply = map[string]any{"type": "coverage_hold", "reason": "limit", "rows": []any{}}
	}
	return out.Encode(reply)
}
