//go:build linux

package web

import (
	"bufio"
	"context"
	"crypto/sha256"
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

const stoppedLifecycleFixtureAuth = "88888888888888888888888888888888.1.2.3.4"

func TestSnajpagentReleasedStoppedLifecycleRequiresFinalPageOnSamePin(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pages      int
		shouldHold bool
	}{
		{"complete", 3, false},
		{"startup", 3, false},
		{"stalled", 2, true},
		{"crossed-W", 2, true},
		{"lost-pin", 1, true},
		{"canceled", 1, true},
		{"withdrawn", 1, true},
		{"wrong-auth", 0, true},
		{"crossed-prepare", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dotdir := t.TempDir()
			sessionID, instance := strings.Repeat("a", 32), strings.Repeat("b", 32)
			dir := filepath.Join(dotdir, "sessions", sessionID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dotdir, 0o700); err != nil {
				t.Fatal(err)
			}
			lock, journal := filepath.Join(dir, "lock"), filepath.Join(dir, "journal.bin")
			write := func(path string, body []byte, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, body, mode); err != nil {
					t.Fatal(err)
				}
			}
			write(lock, nil, 0o600)
			journalBytes := make([]byte, 3200)
			write(journal, journalBytes, 0o600)
			alias := filepath.Join(dir, "lock.recovery")
			if err := os.Link(lock, alias); err != nil {
				t.Fatal(err)
			}
			app := filepath.Join(dotdir, "writer-app")
			writer, reader := filepath.Join(app, "bin", "snajpagent"), filepath.Join(dotdir, "reader")
			if err := os.MkdirAll(filepath.Dir(writer), 0o700); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			// Only the two native leaf exchanges are synthetic. The lifecycle
			// caller, OFD lock, response decoding and local progress are real.
			for _, target := range []string{writer, reader} {
				argv := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run=^TestSnajpagentStoppedLifecycleHelperProcess$ -- %s %s \"$@\"\n",
					exe, filepath.Base(target), tc.name)
				write(target, []byte(argv), 0o700)
			}
			fileID := func(path string) ownerlaunch.JournalFileID {
				t.Helper()
				var stat unix.Stat_t
				if err := unix.Lstat(path, &stat); err != nil {
					t.Fatal(err)
				}
				return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
			}
			w := ownerlaunch.StoppedJournalSnapshot{Lock: fileID(lock), JournalSnapshot: ownerlaunch.JournalSnapshot{
				Owner:  ownerlaunch.Owner{SessionID: sessionID, InstanceID: instance, PID: 1, StartTicks: 1, BootID: "fixture"},
				Dotdir: dotdir, Executable: writer, Directory: fileID(dir), Journal: fileID(journal),
				Sequence: 32, End: uint64(len(journalBytes)), SHA256: fmt.Sprintf("%x", sha256.Sum256(journalBytes)),
			}}
			pin, err := ownerlaunch.OpenStoppedJournal(ctx, w, func(ctx context.Context, selected ownerlaunch.StoppedJournalSnapshot) error {
				if selected != w {
					return sessionlaunch.ErrHeld
				}
				return ctx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			defer pin.Close()
			traffic := filepath.Join(dotdir, "traffic")
			counts := func() (int, int, int) {
				t.Helper()
				raw, err := os.ReadFile(traffic)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return strings.Count(string(raw), "eof\n"), strings.Count(string(raw), "start\n"), strings.Count(string(raw), "read\n")
			}
			afterFirst := 0
			ref := agentbackend.ConversationRef{Session: agentbackend.SessionRef{
				Workspace: dotdir, Slug: "2026-12-23-stopped-lifecycle", Incarnation: strings.Repeat("4", 64),
			}, Backend: "snajpagent", Member: "lead", Incarnation: strings.Repeat("5", 64), NativeID: sessionID}
			check := func(ctx context.Context) error {
				_, _, reads := counts()
				if reads == 1 {
					afterFirst++
				}
				if afterFirst == 2 {
					switch tc.name {
					case "lost-pin":
						if err := os.Remove(alias); err != nil {
							t.Fatal(err)
						}
					case "canceled":
						cancel()
					case "withdrawn":
						return sessionlaunch.ErrHeld
					}
				}
				return ctx.Err()
			}
			prior := w
			prior.Owner.InstanceID = strings.Repeat("3", 32)
			prior.Sequence, prior.End, prior.SHA256 = 21, 2100, strings.Repeat("f", 64)
			boundary := sessionview.DirectWatermark{Sequence: 22, End: 2200, SHA256: strings.Repeat("7", 64)}
			var startup sessionview.StartupAnchor
			writers := sessionlaunch.WriterContinuity{Owner: w.Owner, Incoming: &prior,
				FirstInput: sessionview.Receipt{Sequence: 4, RequestID: strings.Repeat("1", 32)}}
			if tc.name == "startup" {
				ref.Member = "worker"
				startup = sessionview.StartupAnchor{
					Sequence: 1, End: 400, SHA256: strings.Repeat("1", 64), ContextSHA256: strings.Repeat("2", 64),
				}
				writers.Startup, writers.FirstInput = &startup, sessionview.Receipt{}
			}
			writers.Intervals = []sessionlaunch.WriterInterval{{Owner: prior.Owner}, {
				Owner: w.Owner, Worker: supervisor.WorkerRequestRef{Member: ref.Member}, Incoming: &prior,
				RecoveryBoundary: &boundary, Outgoing: &w,
			}}
			selected := sessionlaunch.ReleasedRecovery{
				Source: sessionlaunch.ManagedRecoveryResumeSource{TargetApp: app, Operation: strings.Repeat("2", 32)},
				Arm: sessionlaunch.ManagedResumeRecord{Request: sessionlaunch.ManagedResumeSpec{
					Recovery: &sessionlaunch.ManagedRecoveryResumeLink{},
				}},
				Writers: writers,
			}

			request := sessionview.PrepareShutdownRequest{
				Owner:     sessionview.Identity{SessionID: sessionID, InstanceID: instance},
				RequestID: strings.Repeat("6", 32), Generation: 1, Watermark: archiveShutdownWatermark(w),
			}
			receipt := sessionview.PrepareShutdownReceipt{Request: request, Status: sessionview.Prepared, Scoped: true,
				Proof: sessionview.PrepareShutdownProof{Watermark: request.Watermark, DirectCovered: true,
					InitialSequence: writers.FirstInput.Sequence, InitialRequestID: writers.FirstInput.RequestID,
					Startup: startup, AuthRevision: stoppedLifecycleFixtureAuth}}
			if tc.name == "wrong-auth" {
				receipt.Proof.AuthRevision = strings.Repeat("9", 32) + ".1.2.3.4"
			}
			if tc.name == "crossed-prepare" {
				request.Generation++
			}
			seat := snajpagentStoppedLifecycleSeat{selected: selected, conversation: ref, configuration: strings.Repeat("e", 64),
				journal: w, request: request, prepared: receipt}
			openReader := func(ctx context.Context, selectedApp, selectedWriter string) (string, error) {
				if selectedApp != app || selectedWriter != writer {
					return "", sessionlaunch.ErrHeld
				}
				return reader, ctx.Err()
			}
			err = proveSnajpagentArchiveReleasedStoppedPage(ctx, seat, strings.Repeat("d", 64), pin, openReader, check)
			if (err != nil) != tc.shouldHold || tc.name == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lifecycle page result = %v, want hold %t", err, tc.shouldHold)
			}
			eof, starts, reads := counts()
			expectedEOF := 1
			if tc.name == "crossed-prepare" {
				expectedEOF = 0
			}
			if eof != expectedEOF || reads != tc.pages || reads > 0 && starts != 1 || reads == 0 && starts != 0 {
				t.Fatalf("stopped evidence calls: EOF=%d, starts=%d, reads=%d", eof, starts, reads)
			}
		})
	}
}

func TestSnajpagentStoppedLifecycleHelperProcess(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "--" && len(os.Args[i+1:]) >= 5 {
			os.Exit(runSnajpagentStoppedLifecycleHelper(os.Args[i+1:]))
		}
	}
}

func runSnajpagentStoppedLifecycleHelper(args []string) int {
	kind, scenario, dotdir, sessionID := args[0], args[1], args[3], args[4]
	traffic, err := os.OpenFile(filepath.Join(dotdir, "traffic"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 2
	}
	defer traffic.Close()
	out := json.NewEncoder(os.Stdout)
	if kind == "snajpagent" {
		var request map[string]any
		if json.NewDecoder(os.Stdin).Decode(&request) != nil || request["operation"] != "settled_eof" {
			return 2
		}
		fmt.Fprintln(traffic, "eof")
		delete(request, "operation")
		request["type"], request["session_id"] = "settled_eof", sessionID
		journal, err := os.ReadFile(filepath.Join(dotdir, "sessions", sessionID, "journal.bin"))
		if err != nil {
			return 2
		}
		request["auth_revision"] = stoppedLifecycleFixtureAuth
		request["through"] = map[string]any{"seq": 32, "end": len(journal), "sha256": fmt.Sprintf("%x", sha256.Sum256(journal))}
		if out.Encode(request) != nil {
			return 2
		}
		return 0
	}
	fmt.Fprintln(traffic, "start")
	if out.Encode(map[string]any{"type": "protected_ready", "session": sessionID}) != nil {
		return 2
	}
	scanner := bufio.NewScanner(os.Stdin)
	var first string
	for reads := 1; scanner.Scan(); reads++ {
		if reads == 1 {
			first = scanner.Text()
		} else if scanner.Text() != first {
			return 2
		}
		fmt.Fprintln(traffic, "read")
		var request map[string]json.RawMessage
		if json.Unmarshal(scanner.Bytes(), &request) != nil {
			return 2
		}
		reply := map[string]any{"session": sessionID, "request": request, "rows": []any{}}
		if reads < 3 {
			advance := reads
			if scenario == "stalled" {
				advance = 1
			}
			if reads == 2 && scenario == "crossed-W" {
				request["watermark"] = json.RawMessage(`{"seq":32,"end":3180,"sha256":"` + strings.Repeat("c", 64) + `"}`)
			}
			reply["type"], reply["staged"], reply["checked"] = "protected_progress", 10*advance, 8*advance
		} else {
			reply["type"], reply["gap"], reply["page_watermark"] = "protected_interval_page", true, request["watermark"]
			reply["proofs"], reply["more"], reply["next_before"] = []any{}, false, 0
		}
		if out.Encode(reply) != nil {
			return 2
		}
	}
	return 0
}
