//go:build linux

package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

func TestForkTransferSnapshotBindsExactCutAndUserProvenance(t *testing.T) {
	ref := testView().Conversation
	firstID, steerID, turn := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	req := forkTransferRequest{
		Version: forkTransferVersion, Instance: strings.Repeat("4", 32), Watermark: helperWatermark(pagingTestBound(21)),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
		Initial: &protectedInitial{Sequence: 4, ID: firstID},
	}
	row := func(role, text string) map[string]any { return map[string]any{"role": role, "text": text} }
	user := func(seq uint64, event, id string) map[string]any {
		proof := map[string]any{"seq": seq, "event": event, "turn_id": turn}
		if id != "" {
			proof["id"] = id
		}
		return map[string]any{"role": "user", "text": "Literal **input**\n", "input": proof}
	}
	decode := func(t *testing.T, data map[string]any) helperFields {
		t.Helper()
		frame, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return readProtectedObject(frame, 4)
	}
	for _, name := range []string{
		"exact strict", "exact retained without Direct ID", "peer assistant only", "empty peer", "empty lead", "null rows",
		"retained peer assistant only", "retained peer rejects user", "retained peer wrong echo",
		"wrong role origin", "wrong owner", "wrong instance", "wrong bound", "wrong startup", "wrong file", "wrong digest",
		"missing strict ID", "missing retained Steer ID", "first ID mismatch", "missing original row", "duplicate input sequence",
		"duplicate request ID", "late input", "IRC input", "assistant input proof", "tool row", "overlong text", "NUL text",
		"public envelope", "coverage hold",
	} {
		t.Run(name, func(t *testing.T) {
			selected, want := ref, req
			rows := []map[string]any{
				user(4, "input_received", firstID), row("assistant", "Earlier literal text"),
				user(15, "steering_added", steerID), row("assistant", "Settled answer"),
			}
			if name == "exact retained without Direct ID" || name == "wrong digest" || name == "missing retained Steer ID" {
				want.InputSHA256 = strings.Repeat("5", 64)
				rows[2] = user(15, "input_received", "")
			}
			if name == "peer assistant only" || name == "empty peer" || name == "wrong startup" || strings.HasPrefix(name, "retained peer ") {
				selected.Member, want.Initial = "implementer0", nil
				want.Startup = &sessionview.StartupAnchor{Sequence: 1, End: 144, SHA256: strings.Repeat("6", 64), ContextSHA256: strings.Repeat("7", 64)}
				rows = rows[3:]
			}
			if strings.HasPrefix(name, "retained peer ") {
				want.InputSHA256 = emptyPublicDisplayInputSHA256
			}
			echo := want
			reply := map[string]any{"type": "protected_role_snapshot", "session": selected.NativeID}
			switch name {
			case "empty peer", "empty lead":
				rows = rows[:0]
			case "null rows":
				rows = nil
			case "wrong role origin":
				selected.Member = "implementer0"
			case "wrong owner":
				reply["session"] = strings.Repeat("8", 32)
			case "wrong instance":
				echo.Instance = strings.Repeat("8", 32)
			case "wrong bound":
				echo.Watermark.End++
			case "wrong startup":
				anchor := *echo.Startup
				anchor.ContextSHA256 = strings.Repeat("8", 64)
				echo.Startup = &anchor
			case "wrong file":
				echo.Journal.Inode = "4"
			case "retained peer rejects user":
				rows = append(rows, user(15, "input_received", firstID))
			case "retained peer wrong echo":
				echo.Startup = nil
			case "wrong digest":
				echo.InputSHA256 = strings.Repeat("8", 64)
			case "missing strict ID":
				rows[2] = user(15, "input_received", "")
			case "missing retained Steer ID":
				rows[2] = user(15, "steering_added", "")
			case "first ID mismatch":
				rows[0] = user(4, "input_received", steerID)
			case "missing original row":
				rows = rows[1:]
			case "duplicate input sequence":
				rows[2] = user(4, "input_received", firstID)
			case "duplicate request ID":
				rows[2] = user(15, "steering_added", firstID)
			case "late input":
				rows[2] = user(21, "steering_added", steerID)
			case "IRC input":
				rows[2] = user(15, "irc_admitted", steerID)
			case "assistant input proof":
				rows[3]["input"] = nil
			case "tool row":
				rows[3]["role"] = "tool"
			case "overlong text":
				rows[3]["text"] = strings.Repeat("x", helperTextBytes+1)
			case "NUL text":
				rows[3]["text"] = "hidden\x00tail"
			case "public envelope":
				reply["type"] = "protected_public_page"
			case "coverage hold":
				reply = map[string]any{"type": "coverage_hold", "reason": "unsupported", "rows": []any{}}
			}
			if name != "coverage hold" {
				reply["request"], reply["rows"] = echo, rows
			}
			got, err := decodeForkTransferSnapshot(decode(t, reply), selected, want)
			switch name {
			case "exact strict", "exact retained without Direct ID", "peer assistant only", "empty peer", "retained peer assistant only":
				if err != nil || got.Conversation != selected || got.Watermark != Watermark(want.Watermark) ||
					got.Rows == nil || len(got.Rows) != len(rows) {
					t.Fatalf("exact role snapshot refused: %v", err)
				}
				if name == "exact strict" || name == "exact retained without Direct ID" {
					if got.Rows[0].Text != "Literal **input**\n" || got.Rows[1].Input != nil || got.Rows[2].Input == nil ||
						got.Rows[2].Input.Sequence != 15 || got.Rows[2].Input.TurnID != turn || got.Rows[3].Text != "Settled answer" {
						t.Fatal("source order or literal input proof changed")
					}
					if (got.Rows[2].Input.RequestID == "") != (want.InputSHA256 != "") {
						t.Fatal("decoder lost or fabricated a native request ID")
					}
				}
			case "coverage hold":
				if !errors.Is(err, ErrProtectedCoverage) || got.Rows != nil {
					t.Fatalf("coverage hold supplied rows or changed error: %v", err)
				}
			default:
				if !errors.Is(err, ErrSourceLost) || got.Rows != nil {
					t.Fatalf("inexact source supplied rows: %v", err)
				}
			}
		})
	}
}

func TestForkTransferWireBoundsAndSingleRequest(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	ref := testView().Conversation
	req := forkTransferRequest{
		Version: 3, Instance: strings.Repeat("b", 32), Watermark: helperWatermark(pagingTestBound(21)),
		Directory: protectedFileID{"1", "2"}, Journal: protectedFileID{"1", "3"},
		Startup: &sessionview.StartupAnchor{Sequence: 1, End: 144, SHA256: strings.Repeat("c", 64), ContextSHA256: strings.Repeat("d", 64)},
	}
	ref.Member = "implementer0"
	frame, err := json.Marshal(map[string]any{"type": "protected_role_snapshot", "session": ref.NativeID, "request": req, "rows": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	child := &historyChild{input: writer, output: bufio.NewReaderSize(strings.NewReader(string(frame)+"\n"), MaxPageBytes)}
	oversized := req
	oversized.Instance = strings.Repeat("x", forkTransferRequestBytes)
	if _, err := child.exchangeProtectedLimit(oversized, forkTransferRequestBytes); !errors.Is(err, ErrInvalidPage) {
		t.Fatalf("oversized transfer request: %v", err)
	}
	fields, err := child.exchangeProtectedLimit(req, forkTransferRequestBytes)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot, err := decodeForkTransferSnapshot(fields, ref, req); err != nil || snapshot.Rows == nil || len(snapshot.Rows) != 0 {
		t.Fatalf("empty peer did not round-trip: %v", err)
	}
	child.output.Reset(strings.NewReader(strings.Repeat("x", MaxPageBytes) + "\n"))
	if _, err := child.protectedReply(MaxPageBytes); !errors.Is(err, ErrSourceLost) {
		t.Fatalf("oversized transfer reply: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	sent, err := io.ReadAll(reader)
	if err != nil || len(sent) > 768 || strings.Count(string(sent), "\n") != 1 ||
		!req.echoedBy(sent) || !strings.HasSuffix(string(sent), "\n") {
		t.Fatalf("expected one exact bounded request: %v", err)
	}
}
