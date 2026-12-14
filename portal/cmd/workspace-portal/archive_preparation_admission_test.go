package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/processgroup"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

// This entry only strips Go's test argv. Ruby invokes the real team dispatcher.
func TestArchivePreparationTeamProcess(t *testing.T) {
	if os.Getenv("ARCHIVE_PREPARATION_CHILD") != "1" {
		t.Skip("CLI child only")
	}
	for i, arg := range os.Args {
		if arg == "--" && i+1 < len(os.Args) && os.Args[i+1] == "team" {
			if err := teamCommand(os.Args[i+2:]); err != nil {
				fmt.Fprintln(os.Stderr, "workspace-portal:", err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(2)
}

func TestArchivePreparationFreshRubyReceiptRegression(t *testing.T) {
	for _, kind := range []string{"legacy", "marked", "worker", "worker-upgraded", "worker-authority", "authority-drift", "identity-error", "receipt-drift", "target-drift"} {
		t.Run(kind, func(t *testing.T) { testArchivePreparationFreshRuby(t, kind) })
	}
}

func testArchivePreparationFreshRuby(t *testing.T, kind string) {
	marked := kind == "marked" || strings.HasPrefix(kind, "worker")
	bindingSchema := 3
	if strings.HasPrefix(kind, "worker") {
		bindingSchema = 4
	}
	root := t.TempDir()
	slug, thread := "archive-reader", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	cwd := filepath.Join(root, "work", slug)
	state := filepath.Join(root, ".xdg-state", "dev-workspaces")
	var dir string
	// userstate's workspace namespace uses the first eight digest bytes.
	digest := sha256.Sum256([]byte(root))
	dir = filepath.Join(state, "portal", fmt.Sprintf("%s-%x", filepath.Base(root), digest[:8]))
	for _, path := range []string{cwd, filepath.Join(root, "worktrees", ".locks"), filepath.Join(dir, "archive-preparations")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	var reads atomic.Int32
	var authority, receiptPath, transitionPath string
	var options communicationAdmissionOptions
	done := make(chan error, 1)
	fixtureReady := make(chan struct{})
	seen := map[string]int{}
	changes := map[string]string{}
	allowed := map[string]bool{thread: true}
	nativeRoot, nativeMember, originalMember := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	if marked {
		allowed[nativeRoot] = true
		allowed[nativeMember] = true
		allowed[originalMember] = true
	}
	socket := threadCommandAppServer(t, func(c *websocket.Conn) (result error) {
		defer func() { c.CloseNow(); done <- result }()
		<-fixtureReady
		if err := threadCommandHandshake(c); err != nil {
			return err
		}
		for {
			req, err := threadCommandReadObject(c)
			if err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return err
				}
				return nil
			} // The command closes its joined client at return.
			count := reads.Add(1)
			params, _ := req["params"].(map[string]any)
			id, _ := params["threadId"].(string)
			if req["method"] != "thread/read" || !allowed[id] {
				return fmt.Errorf("passive identity scope escaped: %v %s", req["method"], id)
			}
			seen[id]++
			if count == 1 {
				for _, path := range []string{filepath.Join(authority, slug+".lock"), transitionPath} {
					probe, err := os.Open(path)
					if err != nil {
						return err
					}
					err = unix.Flock(int(probe.Fd()), unix.LOCK_SH|unix.LOCK_NB)
					if err != nil {
						probe.Close()
						return fmt.Errorf("compatible reader refused: %w", err)
					}
					probe.Close()
					probe, err = os.Open(path)
					if err != nil {
						return err
					}
					err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
					probe.Close()
					if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
						return errors.New("read admission did not exclude EX")
					}
				}
				// A passive helper must neither answer this request nor resume a thread.
				if err := threadCommandWriteObject(c, map[string]any{"id": "inbound-sentinel", "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": id}}); err != nil {
					return err
				}
				if kind == "authority-drift" {
					path := filepath.Join(authority, slug+".json")
					data, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					data = bytes.Replace(data, []byte("0.172.0"), []byte("0.175.0"), 1)
					if err = os.WriteFile(path, data, 0600); err != nil {
						return err
					}
					changes[path] = string(data)
				}
				if kind == "receipt-drift" {
					data, err := os.ReadFile(receiptPath)
					if err != nil {
						return err
					}
					data = bytes.Replace(data, []byte(`"attempt":1`), []byte(`"attempt":2`), 1)
					if err = os.WriteFile(receiptPath, data, 0600); err != nil {
						return err
					}
					changes[receiptPath] = string(data)
				}
				if kind == "target-drift" {
					path := filepath.Join(cwd, "portal.yml")
					data, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					data = bytes.Replace(data, []byte(thread), []byte("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"), 1)
					if err = os.WriteFile(path, data, 0600); err != nil {
						return err
					}
					changes[path] = string(data)
				}
			}
			if kind == "identity-error" {
				if err := threadCommandWriteObject(c, map[string]any{"id": req["id"], "error": map[string]any{"code": -32000, "message": "identity-read-sentinel"}}); err != nil {
					return err
				}
				continue
			}
			metadata := map[string]any{"id": id, "cwd": cwd, "source": "vscode", "path": nil, "status": map[string]any{"type": "idle"}}
			if marked {
				metadata = threadCommandFreshMetadata(id, cwd, filepath.Join(root, "sessions", "rollout-2026-11-28T12-00-00-"+id+".jsonl"))
				if id == nativeRoot {
					metadata["forkedFromId"] = thread
				} else if id == nativeMember {
					metadata["forkedFromId"] = originalMember
				}
			}
			if err := threadCommandWriteObject(c, map[string]any{"id": req["id"], "result": map[string]any{"thread": metadata}}); err != nil {
				return err
			}
		}
	})
	authority = filepath.Join(filepath.Dir(socket), "authority")
	if err := os.Mkdir(authority, 0700); err != nil {
		t.Fatal(err)
	}
	authorityData, _ := json.Marshal(session.RuntimeAuthority{Schema: 1, State: "ready", Slug: slug, Workspace: root, TmuxSocket: filepath.Join(root, "tmux.sock"), TmuxSessionID: "$1", TmuxIdentity: strings.Repeat("a", 64), CodexThreadID: thread, CodexSocketPath: socket, CodexClientVersion: "0.172.0"})
	if err := os.WriteFile(filepath.Join(authority, slug+".json"), authorityData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authority, slug+".lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("schema: 1\nslug: %s\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.172.0\n", slug, thread, socket)
	for name, body := range map[string]string{"portal.yml": manifest, "state.md": "---\nlifecycle: active\n---\n", "plan.md": "Disposable archive reader fixture.\n"} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var st unix.Stat_t
	if err := unix.Lstat(cwd, &st); err != nil {
		t.Fatal(err)
	}
	target := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("2%c%s%c%s%cwork%c%d%c%d%cpresent%c%s", 0, root, 0, slug, 0, 0, st.Dev, 0, st.Ino, 0, 0, thread))))
	receipt, journal := strings.Repeat("d", 64), strings.Repeat("e", 64)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	operation := map[string]any{"slug": slug, "kind": "archive", "state": "running", "phase": "checking", "startedAt": now, "updatedAt": now, "receiptId": receipt, "attempt": 1, "targetIdentityVersion": 2, "redirect": "/", "options": map[string]any{"mode": "archived", "targetId": target, "targetLocation": "work", "journalId": journal}}
	data, _ := json.Marshal(map[string]any{"schema": 2, "workspace": root, "operations": []any{operation}})
	if err := os.WriteFile(filepath.Join(dir, "lifecycle-operations.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	prep, _ := json.Marshal(map[string]any{"schema": 1, "workspace": root, "slug": slug, "receiptId": receipt, "attempt": 1, "journalId": journal, "targetId": target, "thread": thread, "state": "checking", "round": 0, "noProgress": 0, "bestStage": -1, "bestCount": 0})
	if err := os.WriteFile(filepath.Join(dir, "archive-preparations", slug+".json"), prep, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	var transition *os.File
	options, transition = communicationAdmissionFixture(t)
	transitionPath = options.lockPath
	if err := os.MkdirAll(filepath.Join(options.packageRoot, "share/dev-workspace"), 0700); err != nil {
		t.Fatal(err)
	}
	metadata := `{"schema":1,"activationEnvironmentAliases":[],"routerSocket":"/run/test-router.sock","userNamespace":"dev-workspaces","agent_teams":{"managed":false}}`
	if err := os.WriteFile(filepath.Join(options.packageRoot, "share/dev-workspace/package.json"), []byte(metadata), 0600); err != nil {
		t.Fatal(err)
	}

	source, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(options.packageRoot, "bin/workspace-portal")
	dest, err := os.OpenFile(copied, os.O_WRONLY|os.O_TRUNC, 0700)
	if err != nil {
		source.Close()
		t.Fatal(err)
	}
	_, copyErr := io.Copy(dest, source)
	source.Close()
	closeErr := dest.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatal(copyErr, closeErr)
	}
	var targets *session.CodexTargets
	if marked {
		manifest = strings.Replace(manifest, "schema: 1", fmt.Sprintf("schema: %d", bindingSchema+3), 1) + fmt.Sprintf("  binding_schema: %d\n  binding_origin_schema: 1\n", bindingSchema)
		if err := os.WriteFile(filepath.Join(cwd, "portal.yml"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		store, err := teamruntime.NewStore(state, root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.Update(context.Background(), slug, thread, true, func(r *teamruntime.Roster) error {
			r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", Index: 0, Thread: originalMember, Model: "fixture-model", Effort: "high", Behavior: "implementer", Purpose: "implementation", Instructions: "Read the fixture", Access: "workspace_write", State: "ready", AddedAt: time.Now().UTC()}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		name, inc, op := filepath.Base(filepath.Dir(socket)), strings.Repeat("a", 64), "ffffffff-ffff-4fff-8fff-ffffffffffff"
		evidence := codexproviders.BindingEvidence{Schema: 1, OperationID: op, Workspace: name, Root: root, Socket: socket, PreviousBindingRevision: 1, CommittedBindingRevision: 2, SnapshotDigest: strings.Repeat("e", 64)}
		for _, row := range [][3]string{{"lead", thread, nativeRoot}, {"implementer0", originalMember, nativeMember}} {
			evidence.Participants = append(evidence.Participants, codexproviders.BindingParticipant{Key: codexproviders.BindingKey{Workspace: root, Slug: slug, RootThreadID: thread, Incarnation: inc, Member: row[0], OriginalThreadID: row[1]}, OldThreadID: row[1], NewThreadID: row[2], OldProvider: "openai", NewProvider: "openai"})
		}
		sealed, _ := json.Marshal(evidence)
		sum := sha256.Sum256(sealed)
		providerState := codexproviders.State{Schema: bindingSchema, Workspace: name, Root: root, Socket: socket, Active: "openai", BindingRevision: 2, Bindings: map[string]codexproviders.SessionBinding{slug: {RootThreadID: thread, Incarnation: inc, Revision: 2, Conversations: map[string]codexproviders.ConversationBinding{thread: {Member: "lead", ThreadID: nativeRoot, Provider: "openai", OperationID: op, EvidenceDigest: hex.EncodeToString(sum[:])}, originalMember: {Member: "implementer0", ThreadID: nativeMember, Provider: "openai", OperationID: op, EvidenceDigest: hex.EncodeToString(sum[:])}}}}}
		if bindingSchema == 4 {
			providerState.Workers = map[string]codexproviders.WorkerSelection{}
		}
		pd := filepath.Join(state, "providers", name)
		if err := os.MkdirAll(pd, 0700); err != nil {
			t.Fatal(err)
		}
		for path, body := range map[string][]byte{filepath.Join(pd, op+".snapshot.json.evidence"): sealed, filepath.Join(pd, "state.json"): mustArchiveJSON(t, providerState), filepath.Join(state, "catalog.json"): []byte(`{"schema":1,"initialProvider":"openai","providers":[{"id":"openai","label":"OpenAI","kind":"subscription"}]}`)} {
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(state, "catalog.json"))
		t.Setenv("DEV_WORKSPACES_STATE", state)
		t.Setenv("DEV_WORKSPACE_NAME", name)
		authoritySchema := bindingSchema
		if kind == "worker-authority" {
			authoritySchema = 3
		}
		clientVersion := "0.172.0"
		if kind == "worker-upgraded" {
			clientVersion = "0.175.0" // The manifest still records the original client.
		}
		authorityData, _ = json.Marshal(session.RuntimeAuthority{Schema: authoritySchema, State: "ready", Slug: slug, Workspace: root, TmuxSocket: filepath.Join(root, "tmux.sock"), TmuxSessionID: "$1", TmuxIdentity: inc, CodexThreadID: thread, CodexActiveThreadID: nativeRoot, CodexBindingRevision: 2, CodexSocketPath: socket, CodexClientVersion: clientVersion})
		if err := os.WriteFile(filepath.Join(authority, slug+".json"), authorityData, 0600); err != nil {
			t.Fatal(err)
		}
		targets = &session.CodexTargets{Incarnation: inc, Revision: 2, ThreadID: nativeRoot, Members: []session.CodexTargetMember{{Member: "implementer0", OriginalThreadID: &originalMember, ThreadID: &nativeMember}}}
		operation["options"].(map[string]any)["codex_targets"] = targets
		data = mustArchiveJSON(t, map[string]any{"schema": 2, "workspace": root, "operations": []any{operation}})
		if err := os.WriteFile(filepath.Join(dir, "lifecycle-operations.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		var preparation map[string]any
		if err := json.Unmarshal(prep, &preparation); err != nil {
			t.Fatal(err)
		}
		preparation["thread"] = nativeRoot
		if err := os.WriteFile(filepath.Join(dir, "archive-preparations", slug+".json"), mustArchiveJSON(t, preparation), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(options.packageRoot, "share/workspace-portal/runtime-contract.json"), []byte(`{"codexProviderBindingStateSchema":4,"codexProviderForkTransitionPolicy":2,"codexRuntimeAuthoritySchema":4}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "sessions"), 0700); err != nil {
			t.Fatal(err)
		}
		for id := range allowed {
			if err := os.WriteFile(filepath.Join(root, "sessions", "rollout-2026-11-28T12-00-00-"+id+".jsonl"), []byte("{}\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	receiptPath = filepath.Join(dir, "lifecycle-operations.json")
	expected := portalweb.ArchivePreparationInput{Workspace: root, Slug: slug, OriginalRoot: thread, ReceiptID: receipt, Attempt: 1, JournalID: journal, TargetID: target, CodexTargets: targets}
	envelope, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	before := archivePreparationFileSnapshot(t, root, authority)
	close(fixtureReady)

	script := `
require File.join(ENV.fetch('ARCHIVE_REPO'),'test/dev_session_test')
class ArchivePreparationRubySeam < DevSessionTest
 def test_actual_archive_receipt_reader
  root=ENV.fetch('ARCHIVE_ROOT'); slug='archive-reader'
  environment=ENV.to_h.merge('XDG_STATE_HOME'=>File.join(root,'.xdg-state'),'DEV_WORKSPACE_CODEX_HOME'=>root)
  helper=[ENV.fetch('ARCHIVE_BINARY'),'-test.run=^TestArchivePreparationTeamProcess$','--'].shelljoin
  kind=ENV.fetch('ARCHIVE_KIND')
  [false,true].each do |preparation|
   output=StringIO.new; errors=StringIO.new
   r=runner_for(root,env:environment)
   r.instance_variable_set(:@portal_command,Shellwords.split(helper))
   r.instance_variable_set(:@codex_socket,ENV.fetch('ARCHIVE_SOCKET'))
   r.instance_variable_set(:@codex_version,'0.172.0')
   r.instance_variable_set(:@authority_dir,ENV.fetch('ARCHIVE_AUTHORITY'))
   profile=ENV.fetch('ARCHIVE_PROFILE')
   r.instance_variable_set(:@host_profile,profile)
   argv=['--workspace',root,'--transition-lock',ENV.fetch('ARCHIVE_TRANSITION'),
     '--host-profile',profile,'--expected-host-generation',ENV.fetch('ARCHIVE_PACKAGE'),
     '--expected-host-profile-token',DevWorkspaceProfileIdentity.token(profile),'--',
     'archive-check',slug,'--as-is','--json']
   argv << '--archive-preparation-input' if preparation
   cli=DevSession::CLI.new(argv,input:StringIO.new(ENV.fetch('ARCHIVE_ENVELOPE')),out:output,err:errors,env:environment)
   cli.instance_variable_set(:@runner,r)
   assert_equal(0,cli.run,errors.string)
   result=JSON.parse(output.string)
   blocker=result.fetch('blockers').find{|b|b['code']=='conversation'}
   if preparation
    case kind
    when 'worker-authority'
     refute_nil(blocker)
    when 'identity-error'
     assert_includes(blocker.fetch('message'),'identity-read-sentinel')
    when 'authority-drift'
     assert_includes(blocker.fetch('message'),'archive preparation ready authority changed')
    when 'receipt-drift'
     assert_includes(blocker.fetch('message'),'archive preparation receipt changed')
    when 'target-drift'
     assert_includes(blocker.fetch('message'),'original tracking is unavailable or changed')
    else
     assert_nil(blocker,blocker.inspect)
    end
   else
    refute_nil(blocker)
    unless kind=='worker-authority'
     assert_includes(blocker.fetch('message'),(kind=='marked' || kind.start_with?('worker')) ? 'bound lifecycle requires its saved input and admitted parent' : 'accepted lifecycle command receipt changed or is complete')
    end
   end
   assert_nil(r.instance_variable_get(:@lifecycle_access))
   assert_nil(r.instance_variable_get(:@communication_invocation))
  end
 end
end
`
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.Command("ruby", "-e", script, "--", "--name", "ArchivePreparationRubySeam#test_actual_archive_receipt_reader")
	command.Env = append(os.Environ(), "ARCHIVE_PREPARATION_CHILD=1", "ARCHIVE_ROOT="+root, "ARCHIVE_REPO="+repo, "ARCHIVE_BINARY="+copied, "ARCHIVE_SOCKET="+socket, "ARCHIVE_AUTHORITY="+authority)
	command.Env = append(command.Env, "DEV_WORKSPACE_CODEX_HOME="+root, "ARCHIVE_KIND="+kind, "ARCHIVE_PROFILE="+options.profile, "ARCHIVE_PACKAGE="+options.packageRoot, "ARCHIVE_TRANSITION="+options.lockPath, "ARCHIVE_ENVELOPE="+string(envelope))
	_ = transition // Parent fixture retains its SH descriptor through the Ruby child.

	joined, err := processgroup.RunDetailed(ctx, command, nil)
	output := joined.Output
	if !joined.Started || !joined.WaitReturned || !joined.GroupAbsent || !joined.PipesComplete || joined.OutputTruncated {
		t.Fatalf("Ruby/helper process or output joins unproved: %#v\n%s", joined, output)
	}
	if reads.Load() > 0 {
		select {
		case nativeErr := <-done:
			if nativeErr != nil {
				t.Error(nativeErr)
			}
		case <-ctx.Done():
			t.Fatal("native socket owner did not join")
		}
	}
	if err != nil {
		t.Fatalf("fresh Ruby -> real team receipt regression: %v\n%s", err, output)
	}
	if kind == "worker-authority" {
		if reads.Load() != 0 {
			t.Fatal("mismatched authority reached native identity reads")
		}
	} else if reads.Load() == 0 {
		t.Fatal("identity was not read")
	}
	if marked && kind != "worker-authority" && len(seen) != 4 {
		t.Fatal("incomplete sealed lead/member lineage", seen)
	}
	after := archivePreparationFileSnapshot(t, root, authority)
	for path, body := range changes {
		row := before[path]
		before[path] = row[:strings.IndexByte(row, '\n')+1] + body
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("identity observation changed persisted state", archivePreparationSnapshotDifference(before, after))
	}
	if _, err := transition.Stat(); err != nil {
		t.Fatal("parent transition descriptor closed", err)
	}
	probe, err := os.Open(transition.Name())
	if err != nil {
		t.Fatal(err)
	}
	err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	probe.Close()
	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		t.Fatal("child released parent transition SH", err)
	}
}

func mustArchiveJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func archivePreparationFileSnapshot(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if strings.Contains(path, string(filepath.Separator)+"monitor-operations"+string(filepath.Separator)) && strings.HasSuffix(path, ".json.lock") {
				return nil
			} // Existing monitor Store.Get synchronization only.
			row := fmt.Sprintf("%v\n", info.Mode())
			if entry.Type().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				row += string(data)
			}
			snapshot[path] = row
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

func archivePreparationSnapshotDifference(before, after map[string]string) []string {
	paths := []string{}
	for path, row := range before {
		if after[path] != row {
			paths = append(paths, path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			paths = append(paths, path)
		}
	}
	return paths
}

func TestArchivePreparationRuntimeLockIsExistingSharedAndOwned(t *testing.T) {
	for _, kind := range []string{"shared", "exclusive", "absent", "missing-directory", "mode", "directory-mode", "symlink", "wrong-type"} {
		t.Run(kind, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "authority")
			if kind != "missing-directory" {
				if err := os.Mkdir(directory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(directory, "fixture.lock")
			var parent *os.File
			if kind != "absent" && kind != "missing-directory" {
				var err error
				parent, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer parent.Close()
				mode := unix.LOCK_SH
				if kind == "exclusive" {
					mode = unix.LOCK_EX
				}
				if err = unix.Flock(int(parent.Fd()), mode|unix.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "mode":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "directory-mode":
				if err := os.Chmod(directory, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".original", path); err != nil {
					t.Fatal(err)
				}
			case "wrong-type":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0600); err != nil {
					t.Fatal(err)
				}
			}
			child, err := lockArchivePreparationRuntime(directory, "fixture")
			if kind != "shared" {
				if child != nil {
					child.Close()
					t.Fatal("invalid existing lock admitted")
				}
				if err == nil {
					t.Fatal("invalid runtime accepted")
				}
				if kind == "absent" || kind == "missing-directory" {
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("observer initialized runtime", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			probe, err := os.Open(path)
			if err != nil {
				child.Close()
				t.Fatal(err)
			}
			err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			probe.Close()
			if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EWOULDBLOCK) {
				t.Fatal("shared admission did not exclude EX", err)
			}
			if err := child.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := parent.Stat(); err != nil {
				t.Fatal("closed parent descriptor", err)
			}
			probe, err = os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			err = unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			probe.Close()
			if !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EWOULDBLOCK) {
				t.Fatal("child released parent's SH", err)
			}
		})
	}
}

func TestArchivePreparationParentProofRejectsPartialStaleAndWrongGeneration(t *testing.T) {
	for _, kind := range []string{"equal", "partial", "descriptor", "inode", "profile", "package", "helper"} {
		t.Run(kind, func(t *testing.T) {
			options, _ := communicationAdmissionFixture(t)
			identity, err := decodeCommunicationProfileIdentity(options.identity)
			if err != nil {
				t.Fatal(err)
			}
			fd, err := strconv.Atoi(options.descriptor)
			if err != nil {
				t.Fatal(err)
			}
			a := &communicationAdmission{options: options, fd: fd, profile: identity, executable: filepath.Join(options.packageRoot, "bin/workspace-portal")}
			switch kind {
			case "partial":
				a.options.profile = ""
			case "descriptor":
				a.fd = 999999
			case "inode":
				a.options.lockPath = filepath.Join(t.TempDir(), "other.lock")
				if err := os.WriteFile(a.options.lockPath, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "profile":
				if err := os.Remove(options.profile); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(options.packageRoot, options.profile); err != nil {
					t.Fatal(err)
				}
			case "package":
				a.options.packageRoot = filepath.Dir(options.packageRoot)
			case "helper":
				a.executable = filepath.Join(options.packageRoot, "bin/other")
			}
			err = a.recheckParentInvocation()
			if (err == nil) != (kind == "equal") {
				t.Fatal(kind, err)
			}
		})
	}
}

func TestArchivePreparationModeNeverDispatchesMutation(t *testing.T) {
	root := t.TempDir()
	for _, command := range []string{"archive", "archive-explicit", "retire", "revive", "prepare-delete", "require-archive-ready", "fork", "delete", "list"} {
		for _, mode := range []string{"--archive-preparation-input", "--archive-preparation-input=false"} {
			err := teamCommand([]string{command, "--workspace", root, "--user-state-root", root, "--session-slug", "fixture", "--root-thread-id", "root", mode})
			if err == nil || !strings.Contains(err.Error(), "archive preparation input") {
				t.Fatal("private mode reached another command", command, err)
			}
		}
	}
}
