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
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestDiscoverSnajpagentColdWriterProvesStoppedHistory(t *testing.T) {
	for _, tc := range []struct {
		name, member      string
		fork, interrupted bool
	}{
		{name: "New", member: "lead"},
		{name: "ordinary Startup peer", member: "implementer0"},
		{name: "Fork lead", member: "lead", fork: true},
		{name: "Fork empty peer", member: "implementer0", fork: true},
		{name: "Fork last page missing", member: "lead", fork: true, interrupted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := tc.member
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
			cutSequence := 11
			if tc.fork {
				cutSequence = 3
			}
			eof := frame(map[string]any{"type": "settled_eof", "session_id": owner.SessionID, "instance_id": owner.InstanceID,
				"directory": fileID(dir), "lock": fileID(lock), "journal": fileID(journal), "through": bound(cutSequence, end)})
			var sequence uint64
			var operation string
			var startup sessionview.StartupAnchor
			writers := sessionlaunch.WriterContinuity{Owner: owner, FirstOwner: owner,
				Intervals: []sessionlaunch.WriterInterval{{Owner: owner}}}
			proofs, rows := []any{}, []any{}
			if member == "lead" && !tc.fork {
				sequence, operation = 7, strings.Repeat("d", 32)
				writers.FirstInput = sessionview.Receipt{RequestID: operation, Sequence: sequence, Status: sessionview.Committed, Event: "input_received"}
				response := strings.Repeat("e", 32)
				proofs = append(proofs, map[string]any{"input": map[string]any{"seq": sequence, "source": "submit", "request": operation},
					"instance": owner.InstanceID, "policy": 1, "turn": strings.Repeat("f", 32), "response": response,
					"terminal": bound(9, 1230), "receipt": bound(10, 1235)})
				rows = append(rows, map[string]string{"id": "event/7/input_received", "role": "user", "text": "Question"},
					map[string]string{"id": response + "/0", "role": "assistant", "text": "Answer"})
			} else if member != "lead" {
				startup = sessionview.StartupAnchor{Sequence: 1, End: 184, SHA256: strings.Repeat("6", 64), ContextSHA256: strings.Repeat("7", 64)}
				writers.Startup = &startup
			}
			page := map[string]any{"page_watermark": bound(cutSequence, end), "proofs": proofs,
				"rows": rows, "next_before": 0, "more": false}
			var origin *history.ForkPageOrigin
			var older string
			expectedReads := "."
			if tc.fork {
				seed := ownerlaunch.ForkRoleSeed{Address: member, Child: owner.SessionID, Source: strings.Repeat("3", 32),
					Watermark: ownerlaunch.ForkWatermark{Sequence: 4, End: 800, SHA256: strings.Repeat("4", 64)},
					Operation: strings.Repeat("5", 32), Rows: []ownerlaunch.ForkRoleRow{}}
				if member == "lead" {
					sequence, operation = 2, seed.Operation
					seed.Rows = []ownerlaunch.ForkRoleRow{
						{Role: "user", Text: "inherited question"}, {Role: "assistant", Text: "inherited answer"},
					}
				}
				role, err := seed.Ref()
				if err != nil {
					t.Fatal(err)
				}
				forkOrigin, err := history.NewForkRolePageOrigin(role, seed)
				if err != nil {
					t.Fatal(err)
				}
				origin = &forkOrigin
				writers.ForkOrigin = sessionlaunch.ForkWriterOrigin{Child: role.Child, Operation: role.Operation, SeedSHA256: role.SHA256, Role: role}
				if member == "lead" {
					row := func(i int) map[string]string {
						return map[string]string{"id": fmt.Sprintf("fork/%s/%d", role.Child, i),
							"role": seed.Rows[i-1].Role, "text": seed.Rows[i-1].Text}
					}
					last := frame(map[string]any{"page_watermark": bound(cutSequence, end), "rows": []any{row(1)},
						"proofs": []any{map[string]int{"fork": 3, "seq": 2, "first": 1, "total": 2}}, "next_before": 0, "more": false})
					older = last[1:]
					page["proofs"] = []any{map[string]int{"fork": 3, "seq": 2, "first": 2, "total": 2}}
					page["rows"], page["next_before"], page["more"], page["next_seed_before"] = []any{row(2)}, 2, true, 2
					expectedReads = ".."
					if tc.interrupted {
						older = ""
					}
				} else {
					page["proofs"] = []any{map[string]int{"fork": 3, "seq": 2, "first": 0, "total": 0}}
				}
			}
			newest := frame(page)
			executable, marker := filepath.Join(root, "native"), filepath.Join(root, "history-read")
			script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$1" in
--internal-stop-evidence-v1) printf '%%s\n' '%s' ;;
--internal-history-v1)
  test "$4" = protected
  printf '{"type":"protected_ready","session":"%%s"}\n' "$3"
  while IFS= read -r request; do
    printf . >> '%s'
    case "$request" in
      *'"seed_before"'*) page='%s' ;;
      *) page='%s' ;;
    esac
    test -n "$page" || exit 1
    printf '{"type":"protected_turns_page","session":"%%s","request":%%s,%%s\n' "$3" "$request" "$page"
  done ;;
*) exit 1 ;;
esac
`, eof, marker, older, newest[1:])
			if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			launch := supervisor.WorkerLaunchProjection{Owner: owner,
				Native: ownerlaunch.Request{Dotdir: dotdir, Executable: executable}}
			if origin != nil {
				launch.Request.ForkRole = origin.RoleRef()
				launch.Request.IRCStartupPeer = startup.Valid()
				launch.Request.HostContextSHA256 = startup.ContextSHA256
				if member == "lead" {
					launch.Request.ManagedNewV1 = origin.SeedSHA256
				}
			}
			ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: root, Slug: "2026-12-18-cold-proof",
				Incarnation: strings.Repeat("8", 64)}, Backend: snajpagentNewBackend, Member: member,
				Incarnation: strings.Repeat("9", 64), NativeID: owner.SessionID}
			check := func(ctx context.Context) error { return ctx.Err() }
			got, _, err := discoverSnajpagentColdWriter(ctx, launch, ref, writers, strings.Repeat("1", 64), sequence, operation, startup, origin, check)
			if tc.interrupted {
				if !errors.Is(err, sessionlaunch.ErrHeld) || got.pin != nil {
					t.Fatalf("missing terminal seed proof escaped discovery: %v", err)
				}
				if reads, err := os.ReadFile(marker); err != nil || string(reads) != expectedReads {
					t.Fatalf("History did not attempt the terminal slice: %q, %v", reads, err)
				}
				return
			}
			if err != nil {
				_, readErr := os.Stat(marker)
				t.Fatalf("discover stopped writer: %v, History request reached helper: %t", err, readErr == nil)
			}
			defer got.pin.Close()
			if got.seal.Journal.End != end || got.seal.Journal.Sequence != uint64(cutSequence) || got.pin.Recheck(ctx) != nil {
				t.Fatal("discovery did not retain the exact stopped cut")
			}
			interval := got.continuity.Intervals[0]
			if interval.Outgoing == nil || *interval.Outgoing != got.seal.Journal ||
				writers.Intervals[0].Outgoing != nil || interval.Contains(uint64(cutSequence+1), uint64(cutSequence+1)) {
				t.Fatal("delivery proof did not keep the same exact stopped cut")
			}
			if reads, err := os.ReadFile(marker); err != nil || string(reads) != expectedReads {
				t.Fatalf("unexpected stopped History reads: %q, %v", reads, err)
			}
			if origin != nil {
				next := coldWorkerRequest(launch.Request, got, "next")
				if !next.ForkRole.IsZero() || !next.Fork.IsZero() || next.Action != supervisor.WorkerResume ||
					next.SessionID != owner.SessionID || next.ManagedNewV1 != launch.Request.ManagedNewV1 ||
					next.IRCStartupPeer != launch.Request.IRCStartupPeer || next.HostContextSHA256 != startup.ContextSHA256 {
					t.Fatal("cold successor changed native inputs or carried a seed")
				}
			}
		})
	}
}
