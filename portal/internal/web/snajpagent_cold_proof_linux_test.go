package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"golang.org/x/sys/unix"
)

func TestReopenSnajpagentColdMemberDirect(t *testing.T) {
	root := agentbackend.SessionRef{Workspace: t.TempDir(), Slug: "2026-12-19-cold-member",
		Incarnation: strings.Repeat("a", 64)}
	lead := agentbackend.ConversationRef{Session: root, Backend: snajpagentNewBackend,
		Member: "lead", Incarnation: strings.Repeat("b", 64), NativeID: strings.Repeat("c", 32)}
	owner := ownerlaunch.Owner{SessionID: strings.Repeat("d", 32), InstanceID: strings.Repeat("e", 32),
		BootID: "6c3244e2-d0ce-4a5b-9819-d84bdd0dab87", PID: 146, StartTicks: 10}
	member := agentbackend.ConversationRef{Session: root, Backend: snajpagentNewBackend,
		Member: "implementer0", Incarnation: strings.Repeat("f", 64), NativeID: owner.SessionID}
	successor := owner
	successor.InstanceID, successor.BootID = strings.Repeat("9", 32), "31939ec4-938a-4cf5-bd2f-ef7fca3200b4"
	seal := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Owner: owner, Sequence: 7, End: 880, SHA256: strings.Repeat("8", 64),
	}}
	initialFrontier := sessionview.DirectWatermark{Sequence: 4, End: 560, SHA256: strings.Repeat("4", 64)}
	resumedFrontier := sessionview.DirectWatermark{Sequence: seal.Sequence, End: seal.End, SHA256: seal.SHA256}
	admission := SnajpagentReceiptAdmission{ExpectedReceiptID: strings.Repeat("1", 64), ExpectedReceiptSHA256: strings.Repeat("2", 64)}
	for _, tc := range []struct {
		name                               string
		published, resumed, retired, allow bool
		status                             sessionview.ReceiptStatus
		change                             func(*snajpagentDirectDelivery)
		malformedProof                     bool
	}{
		{name: "predecessor during interrupted reopen", status: sessionview.Committed, allow: true},
		{name: "predecessor and successor after publication", status: sessionview.Committed, published: true, resumed: true, allow: true},
		{name: "successor before publication", status: sessionview.Committed, resumed: true},
		{name: "pending predecessor", status: sessionview.Pending},
		{name: "unknown successor outcome", status: sessionview.Unknown, published: true, resumed: true},
		{name: "unissued predecessor"},
		{name: "retired predecessor", retired: true, allow: true},
		{name: "wrong predecessor interval", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.intent.Frontier = resumedFrontier
		}},
		{name: "wrong successor interval", status: sessionview.Committed, published: true, resumed: true, change: func(d *snajpagentDirectDelivery) {
			d.intent.Frontier = initialFrontier
		}},
		{name: "wrong successor cut digest", status: sessionview.Committed, published: true, resumed: true, change: func(d *snajpagentDirectDelivery) {
			d.intent.Frontier.SHA256 = strings.Repeat("c", 64)
		}},
		{name: "wrong binding revision", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.bindingRevision++
		}},
		{name: "wrong writer birth", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.access.Owner.StartTicks++
		}},
		{name: "unknown seat", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.key.Member, d.intent.Recipient.Member = "implementer2", "implementer2"
		}},
		{name: "crossed writer and seat", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.key.Member, d.intent.Recipient.Member = "implementer1", "implementer1"
		}},
		{name: "wrong creation receipt", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.admission.ExpectedReceiptSHA256 = strings.Repeat("d", 64)
		}},
		{name: "malformed native proof", status: sessionview.Committed, malformedProof: true},
		{name: "worker upload", status: sessionview.Committed, change: func(d *snajpagentDirectDelivery) {
			d.intent.Files = &snajpagentDirectFiles{Scope: strings.Repeat("b", 64), IDs: []string{strings.Repeat("a", 32)},
				CaptionSHA256: strings.Repeat("b", 64), PrivateInputSHA256: strings.Repeat("c", 64)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			stateRoot := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(stateRoot, root.Workspace)), 0700); err != nil {
				t.Fatal(err)
			}
			store, err := inputdelivery.ProvisionManaged(ctx, stateRoot, inputdelivery.ManagedProvisionScope{
				WorkspaceName: "cold-member", Workspace: root.Workspace, StoreVersion: 2,
			}, func(_ context.Context, run func() error) error { return run() },
				func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := store.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
				t.Helper()
				if won, err := store.CAS(ctx, prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error {
					return ctx.Err()
				}); err != nil || !won {
					t.Fatalf("seed retained Direct: %t, %v", won, err)
				}
			}
			seed := func(d snajpagentDirectDelivery, id string, status sessionview.ReceiptStatus, retired, malformed bool) {
				t.Helper()
				row := d.reservation(id, 1)
				save(nil, row)
				if status == "" {
					if retired {
						next := row
						next.Retired = true
						save(&row, next)
					}
					return
				}
				req, err := d.directRequest(row, sessionview.Identity{SessionID: d.access.Owner.SessionID, InstanceID: d.access.Owner.InstanceID})
				if err != nil {
					t.Fatal(err)
				}
				issued := row
				issued.InputIssued = true
				save(&row, issued)
				reply := sessionview.DirectReceipt{Request: req, Scoped: true, Status: status}
				if status == sessionview.Committed {
					reply.Sequence, reply.Event = req.Watermark.Sequence+1, "input_received"
				}
				terminal := issued
				terminal.InputProof, err = snajpagentDirectProof(reply, req)
				if err != nil {
					t.Fatal(err)
				}
				if malformed {
					terminal.InputProof.Detail = json.RawMessage(`{"schema":2}`)
				}
				save(&issued, terminal)
			}
			writer := sessionlaunch.WriterContinuity{Owner: owner, FirstOwner: owner,
				Startup: &sessionview.StartupAnchor{
					Sequence: 1, End: 192, SHA256: strings.Repeat("6", 64), ContextSHA256: strings.Repeat("7", 64),
				},
				Intervals: []sessionlaunch.WriterInterval{{Owner: owner, FromRevision: 5,
					Binding: session.BackendBinding{Revision: 7}, Outgoing: &seal}},
			}
			if tc.published {
				writer.Owner, writer.Incoming = successor, &seal
				writer.Intervals = append(writer.Intervals, sessionlaunch.WriterInterval{Owner: successor, FromRevision: 7,
					Binding: session.BackendBinding{Revision: 7}, Incoming: &seal})
			}
			evidence := map[string]snajpagentColdDirectMember{
				member.Member: {ref: member, writers: writer, sealed: seal},
			}
			other := member
			other.Member, other.NativeID = "implementer1", strings.Repeat("7", 32)
			otherWriter := writer
			otherWriter.Intervals = append([]sessionlaunch.WriterInterval(nil), writer.Intervals...)
			otherWriter.Intervals[0].Owner.SessionID = other.NativeID
			evidence[other.Member] = snajpagentColdDirectMember{ref: other, writers: otherWriter, sealed: seal}
			id := "c18020bb-e140-4cc7-a236-2f8bd3d54e02"
			delivery := snajpagentDirectDelivery{
				key: inputdelivery.ManagedKey{Kind: inputdelivery.ManagedDirect, Session: root, Member: member.Member,
					Conversation: member.Incarnation, ExternalID: id},
				access: snajpagentDirectAccess{Owner: owner}, admission: admission, bindingRevision: 7,
				intent: snajpagentDirectIntent{Recipient: member, BrowserID: id, Text: "Synthetic selected member message",
					Selection: strings.Repeat("3", 64), Frontier: initialFrontier},
			}
			request := strings.Repeat("5", 32)
			if tc.resumed {
				seed(delivery, request, sessionview.Committed, false, false)
				id = "c18020bb-e140-4cc7-a236-2f8bd3d54e03"
				delivery.key.ExternalID, delivery.intent.BrowserID = id, id
				delivery.access.Owner, delivery.intent.Frontier = successor, resumedFrontier
				request = strings.Repeat("6", 32)
			}
			if tc.change != nil {
				tc.change(&delivery)
			}
			seed(delivery, request, tc.status, tc.retired, tc.malformedProof)
			files := snajpagentArchiveFiles{}
			err = readSnajpagentColdDirectFiles(ctx, store.ReadDirect, SnajpagentReceiptScope{}, lead, admission, sessionlaunch.LeadCustody{},
				ownerlaunch.StoppedJournalSnapshot{}, sessionlaunch.WriterContinuity{}, ownerlaunch.Owner{}, &files, evidence)
			if (err == nil) != tc.allow || len(files.proofs) != 0 {
				t.Fatalf("saved-link reopen = %v, lead upload proofs = %d, want admitted = %t", err, len(files.proofs), tc.allow)
			}
			if tc.allow {
				err := readSnajpagentColdDirectFiles(ctx, store.ReadDirect, SnajpagentReceiptScope{}, lead, admission, sessionlaunch.LeadCustody{},
					ownerlaunch.StoppedJournalSnapshot{}, sessionlaunch.WriterContinuity{}, ownerlaunch.Owner{}, &files, nil)
				if !errors.Is(err, inputdelivery.ErrInvalid) {
					t.Fatalf("Solo admitted a worker Direct: %v", err)
				}
			}
		})
	}
}

func TestDiscoverSnajpagentColdWriterProvesStoppedHistory(t *testing.T) {
	for _, tc := range []struct {
		name, member                            string
		fork, interrupted                       bool
		eofCommand                              string
		eofDeadline, crossedEOF                 bool
		peerContinuity, pageDeadline, pageLimit bool
	}{
		{name: "New", member: "lead"},
		{name: "lead EOF child deadline", member: "lead", eofDeadline: true},
		{name: "lead EOF opaque refusal", member: "lead", eofCommand: "exit 1"},
		{name: "lead EOF malformed reply", member: "lead", eofCommand: "echo malformed"},
		{name: "lead EOF crossed instance", member: "lead", crossedEOF: true},
		{name: "ordinary Startup peer", member: "implementer0"},
		{name: "retained Startup peer", member: "implementer0", peerContinuity: true},
		{name: "retained Startup peer EOF child deadline", member: "implementer0", peerContinuity: true, eofDeadline: true},
		{name: "retained Startup peer EOF limit refusal", member: "implementer0", peerContinuity: true,
			eofCommand: `printf '%s\n' '{"type":"error","code":"limit"}'; exit 2`},
		{name: "retained Startup peer EOF crossed instance", member: "implementer0", peerContinuity: true, crossedEOF: true},
		{name: "retained Startup peer protected page child deadline", member: "implementer0", peerContinuity: true, pageDeadline: true},
		{name: "retained Startup peer protected page limit refusal", member: "implementer0", peerContinuity: true, pageLimit: true},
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
			fileID := func(path string) ownerlaunch.JournalFileID {
				t.Helper()
				var stat unix.Stat_t
				if err := unix.Stat(path, &stat); err != nil {
					t.Fatal(err)
				}
				return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
			}
			wireID := func(path string) map[string]uint64 {
				id := fileID(path)
				return map[string]uint64{"device": id.Device, "inode": id.Inode}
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
			eofFields := map[string]any{"type": "settled_eof", "session_id": owner.SessionID, "instance_id": owner.InstanceID,
				"directory": wireID(dir), "lock": wireID(lock), "journal": wireID(journal), "through": bound(cutSequence, end)}
			authRevision := strings.Repeat("d", 32) + ".1.2.3.4"
			if tc.peerContinuity {
				eofFields["auth_revision"] = authRevision
			}
			eof := frame(eofFields)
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
			eofMarker := filepath.Join(root, "eof-read")
			script := fmt.Sprintf(`#!/bin/sh
set -eu
case "$1" in
--internal-stop-evidence-v1) printf . >> '%s'; %s ;;
--internal-history-v1)
  test "$4" = protected
  printf '{"type":"protected_ready","session":"%%s"}\n' "$3"
  while IFS= read -r request; do
    printf . >> '%s'
    HISTORY_COMMAND
    case "$request" in
      *'"seed_before"'*) page='%s' ;;
      *) page='%s' ;;
    esac
    test -n "$page" || exit 1
    printf '{"type":"protected_turns_page","session":"%%s","request":%%s,%%s\n' "$3" "$request" "$page"
  done ;;
*) exit 1 ;;
esac
`, eofMarker, "EOF_COMMAND", marker, older, newest[1:])
			validEOF := fmt.Sprintf("printf '%%s\\n' '%s'", eof)
			eofCommand := validEOF
			if tc.eofCommand != "" {
				eofCommand = tc.eofCommand
			}
			if tc.eofDeadline {
				sleep, err := exec.LookPath("sleep")
				if err != nil {
					t.Fatal(err)
				}
				eofCommand = fmt.Sprintf("exec %q 30", sleep)
			}
			pageCommand := ":"
			if tc.pageDeadline {
				sleep, err := exec.LookPath("sleep")
				if err != nil {
					t.Fatal(err)
				}
				pageCommand = fmt.Sprintf("exec %q 30", sleep)
			} else if tc.pageLimit {
				pageCommand = `printf '%s\n' '{"type":"error","code":"limit"}'; exit 0`
			}
			if tc.crossedEOF {
				eofCommand = strings.Replace(validEOF, owner.InstanceID, strings.Repeat("3", 32), 1)
			}
			writeHelper := func(eofCommand, pageCommand string) error {
				body := strings.NewReplacer("EOF_COMMAND", eofCommand, "HISTORY_COMMAND", pageCommand).Replace(script)
				return os.WriteFile(executable, []byte(body), 0700)
			}
			if err := writeHelper(eofCommand, pageCommand); err != nil {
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
			memberReads := 0
			var memberInputs []func(context.Context, uint64) (*history.MemberDirectInputs, error)
			if tc.peerContinuity {
				launch.Request.NativeTeamFallback = true
				seal := func(instance string, sequence, end uint64) *ownerlaunch.StoppedJournalSnapshot {
					prior := owner
					prior.InstanceID = strings.Repeat(instance, 32)
					return &ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
						Owner: prior, Dotdir: dotdir, Executable: executable, Directory: fileID(dir),
						Journal: fileID(journal), Sequence: sequence, End: end, SHA256: strings.Repeat("c", 64),
					}, Lock: fileID(lock)}
				}
				first, previous := seal("e", 4, 750), seal("f", 8, 900)
				writers.FirstOwner, writers.Incoming = first.Owner, previous
				writers.Intervals = []sessionlaunch.WriterInterval{
					{Owner: first.Owner, Outgoing: first},
					{Owner: previous.Owner, Incoming: first, Outgoing: previous},
					{Owner: owner, Incoming: previous},
				}
				stateRoot := t.TempDir()
				if err := os.MkdirAll(filepath.Dir(inputdelivery.ManagedProvisionPath(stateRoot, root)), 0700); err != nil {
					t.Fatal(err)
				}
				store, err := inputdelivery.ProvisionManaged(ctx, stateRoot, inputdelivery.ManagedProvisionScope{
					WorkspaceName: "cold-member", Workspace: root, StoreVersion: 2,
				}, func(_ context.Context, run func() error) error { return run() },
					func(ctx context.Context, _ inputdelivery.ManagedProvisionScope) error { return ctx.Err() })
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := store.Close(context.Background()); err != nil {
						t.Error(err)
					}
				})
				memberInputs = append(memberInputs, func(ctx context.Context, through uint64) (*history.MemberDirectInputs, error) {
					memberReads++
					if through != uint64(cutSequence) {
						t.Fatal("member Direct opened outside exact stopped EOF")
					}
					return readSnajpagentMemberDirectInputs(ctx, store, ref, writers, through, SnajpagentReceiptAdmission{
						ExpectedReceiptID: strings.Repeat("1", 64), ExpectedReceiptSHA256: strings.Repeat("2", 64),
					})
				})
			}
			discover := func() (snajpagentColdWriter, string, error) {
				if tc.peerContinuity {
					// The initial ordinary Full caller enables typed passive
					// deadlines at this production transfer boundary.
					return discoverSnajpagentTransferWriter(ctx, launch, ref, writers, strings.Repeat("1", 64),
						sequence, operation, startup, origin, check, "", false, nil, true, memberInputs...)
				}
				return discoverSnajpagentColdWriter(ctx, launch, ref, writers, strings.Repeat("1", 64),
					sequence, operation, startup, origin, check, nil)
			}
			got, revision, err := discover()
			if tc.pageDeadline || tc.pageLimit {
				if !errors.Is(err, sessionlaunch.ErrHeld) || got.pin != nil || ctx.Err() != nil ||
					memberReads != 1 || errors.Is(err, context.DeadlineExceeded) != tc.pageDeadline {
					t.Fatalf("protected page deadline eligibility: held=%t, lease=%t, parent=%v, memberReads=%d, err=%v",
						errors.Is(err, sessionlaunch.ErrHeld), got.pin != nil, ctx.Err(), memberReads, err)
				}
				if !tc.pageDeadline {
					return
				}
				if err := writeHelper(validEOF, ":"); err != nil {
					t.Fatal(err)
				}
				got, revision, err = discover()
				if reads, readErr := os.ReadFile(eofMarker); readErr != nil || string(reads) != ".." {
					t.Fatal("fresh proof did not reopen the exact EOF source after the page deadline")
				}
				expectedReads = ".."
			}
			if tc.eofDeadline || tc.eofCommand != "" || tc.crossedEOF {
				if err == nil || got.pin != nil || ctx.Err() != nil {
					t.Fatalf("EOF failure exposed a cut or canceled the parent: %v", err)
				}
				if errors.Is(err, context.DeadlineExceeded) != tc.eofDeadline || tc.eofDeadline && !errors.Is(err, sessionlaunch.ErrHeld) {
					t.Fatalf("EOF deadline eligibility = %t, want %t; error=%v", errors.Is(err, context.DeadlineExceeded), tc.eofDeadline, err)
				}
				if reads, readErr := os.ReadFile(eofMarker); readErr != nil || string(reads) != "." {
					t.Fatal("a failed admission did not execute exactly one EOF read")
				}
				if _, statErr := os.Lstat(marker); !errors.Is(statErr, os.ErrNotExist) || memberReads != 0 {
					t.Fatal("a failed EOF read reached the protected page")
				}
				if !tc.eofDeadline {
					return
				}
				if err := writeHelper(validEOF, ":"); err != nil {
					t.Fatal(err)
				}
				got, revision, err = discover()
				if reads, readErr := os.ReadFile(eofMarker); readErr != nil || string(reads) != ".." {
					t.Fatal("a fresh proof did not reopen the exact EOF source after unwind")
				}
			}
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
			expectedMemberReads := 1
			if tc.pageDeadline {
				expectedMemberReads++
			}
			if tc.peerContinuity && (revision != authRevision || memberReads != expectedMemberReads) {
				t.Fatal("retained Startup proof omitted the exact auth revision or member Direct inspection")
			}
			interval := got.continuity.Intervals[len(writers.Intervals)-1]
			if interval.Outgoing == nil || *interval.Outgoing != got.seal.Journal ||
				writers.Intervals[len(writers.Intervals)-1].Outgoing != nil || interval.Contains(uint64(cutSequence+1), uint64(cutSequence+1)) {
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
