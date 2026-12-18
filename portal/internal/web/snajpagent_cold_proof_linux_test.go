package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestDiscoverSnajpagentColdWriterProvesStoppedHistory(t *testing.T) {
	for _, member := range []string{"lead", "implementer0"} {
		t.Run(member, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			dotdir := filepath.Join(root, "dotdir")
			owner := ownerlaunch.Owner{SessionID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32),
				PID: 10, StartTicks: 1, BootID: "11111111-2222-4333-8444-555555555555"}
			dir := filepath.Join(dotdir, "sessions", owner.SessionID)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			lock, journal := filepath.Join(dir, "lock"), filepath.Join(dir, "journal.bin")
			const end = 1240
			for path, data := range map[string][]byte{lock: nil, journal: make([]byte, end)} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			bound := func(seq, end int) map[string]any {
				return map[string]any{"seq": seq, "end": end, "sha256": strings.Repeat("c", 64)}
			}
			fileID := func(path string) map[string]uint64 {
				t.Helper()
				var stat unix.Stat_t
				if err := unix.Stat(path, &stat); err != nil {
					t.Fatal(err)
				}
				return map[string]uint64{"device": uint64(stat.Dev), "inode": stat.Ino}
			}
			frame := func(value any) string {
				t.Helper()
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return string(body)
			}
			eof := frame(map[string]any{"type": "settled_eof", "session_id": owner.SessionID, "instance_id": owner.InstanceID,
				"directory": fileID(dir), "lock": fileID(lock), "journal": fileID(journal), "through": bound(11, end)})
			var sequence uint64
			var operation string
			var startup sessionview.StartupAnchor
			writers := sessionlaunch.WriterContinuity{Owner: owner, FirstOwner: owner,
				Intervals: []sessionlaunch.WriterInterval{{Owner: owner}}}
			proofs, rows := []any{}, []any{}
			if member == "lead" {
				sequence, operation = 7, strings.Repeat("d", 32)
				writers.FirstInput = sessionview.Receipt{RequestID: operation, Sequence: sequence, Status: sessionview.Committed, Event: "input_received"}
				response := strings.Repeat("e", 32)
				proofs = append(proofs, map[string]any{"input": map[string]any{"seq": sequence, "source": "submit", "request": operation},
					"instance": owner.InstanceID, "policy": 1, "turn": strings.Repeat("f", 32), "response": response,
					"terminal": bound(9, 1230), "receipt": bound(10, 1235)})
				rows = append(rows, map[string]string{"id": "event/7/input_received", "role": "user", "text": "Question"},
					map[string]string{"id": response + "/0", "role": "assistant", "text": "Answer"})
			} else {
				startup = sessionview.StartupAnchor{Sequence: 1, End: 184, SHA256: strings.Repeat("6", 64), ContextSHA256: strings.Repeat("7", 64)}
				writers.Startup = &startup
			}
			page := frame(map[string]any{"page_watermark": bound(11, end), "proofs": proofs,
				"rows": rows, "next_before": 0, "more": false})
			executable, marker := filepath.Join(root, "native"), filepath.Join(root, "history-read")
			script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$1" in
--internal-stop-evidence-v1) printf '%%s\n' '%s' ;;
--internal-history-v1)
  test "$4" = protected
  printf '{"type":"protected_ready","session":"%%s"}\n' "$3"
  while IFS= read -r request; do
    : > '%s'
    printf '{"type":"protected_turns_page","session":"%%s","request":%%s,%%s\n' "$3" "$request" '%s'
  done ;;
*) exit 1 ;;
esac
`, eof, marker, page[1:])
			if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			launch := supervisor.WorkerLaunchProjection{Owner: owner,
				Native: ownerlaunch.Request{Dotdir: dotdir, Executable: executable}}
			ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: root, Slug: "2026-12-18-cold-proof",
				Incarnation: strings.Repeat("8", 64)}, Backend: snajpagentNewBackend, Member: member,
				Incarnation: strings.Repeat("9", 64), NativeID: owner.SessionID}
			check := func(ctx context.Context) error { return ctx.Err() }
			got, _, err := discoverSnajpagentColdWriter(ctx, launch, ref, writers, strings.Repeat("1", 64), sequence, operation, startup, check)
			if err != nil {
				_, readErr := os.Stat(marker)
				t.Fatalf("discover stopped writer: %v, History request reached helper: %t", err, readErr == nil)
			}
			defer got.pin.Close()
			if got.seal.Journal.End != end || got.seal.Journal.Sequence != 11 || got.pin.Recheck(ctx) != nil {
				t.Fatal("discovery did not retain the exact stopped cut")
			}
			interval := got.continuity.Intervals[0]
			if interval.Outgoing == nil || *interval.Outgoing != got.seal.Journal ||
				writers.Intervals[0].Outgoing != nil || interval.Contains(12, 12) {
				t.Fatal("delivery proof did not keep the same exact stopped cut")
			}
			if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
				t.Fatal("discovery skipped the stopped History reader")
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
