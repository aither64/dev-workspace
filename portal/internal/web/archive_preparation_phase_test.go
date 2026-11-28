package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/processgroup"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

// The selected command fixture enters the real team dispatcher, not a test
// admission port. Keep compilation outside the measured two-case execution.
func TestArchivePreparationPostRepairReconciliationToRealHelper(t *testing.T) {
	selected := filepath.Join(t.TempDir(), "selected-cli.test")
	mode := "-mod=readonly"
	if _, err := os.Stat("../../vendor/modules.txt"); err == nil {
		mode = "-mod=vendor"
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("post-repair seam requires a bounded test deadline")
	}
	compileCtx, cancel := context.WithDeadline(context.Background(), deadline.Add(-5*time.Second))
	defer cancel()
	started := time.Now()
	compiled, err := processgroup.RunDetailed(compileCtx, exec.Command("go", "test", mode, "-c", "-o", selected, "../../cmd/workspace-portal"), nil)
	t.Logf("selected helper compile elapsed=%s (separate from focused execution)", time.Since(started))
	if err != nil || !compiled.WaitReturned || !compiled.GroupAbsent || !compiled.PipesComplete || compiled.OutputTruncated {
		t.Fatalf("selected helper compile/join: %v %+v\n%s", err, compiled, compiled.Output)
	}
	started = time.Now()
	for _, refresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("refresh=%t", refresh), func(t *testing.T) { archivePostRepairSeam(t, selected, refresh) })
	}
	elapsed := time.Since(started)
	t.Logf("post-repair focused execution elapsed=%s", elapsed)
	if elapsed > 60*time.Second {
		t.Error("post-repair focused execution exceeded its 60s batch")
	}
}

type archivePhaseBarrierEvent struct {
	Stage  string   `json:"stage"`
	Args   []string `json:"args"`
	PID    int      `json:"pid"`
	PGID   int      `json:"pgid"`
	Status int      `json:"status"`
	Stdout string   `json:"stdout"`
	Stderr string   `json:"stderr"`
}

// The barrier only schedules the real invocation. It forwards the original
// argv/stdin/stdout/stderr and joins the fresh Ruby/Go child before reporting.
const archivePhaseBarrierRuby = `require 'json'
require 'socket'
require 'open3'
peer=UNIXSocket.new(ENV.fetch('ARCHIVE_PHASE_BARRIER'))
peer.puts JSON.generate('stage'=>'before','args'=>ARGV,'pid'=>Process.pid,'pgid'=>Process.getpgrp)
abort 'launch barrier canceled' unless peer.gets == "go\n"
input=STDIN.read(64*1024+1)
out,err,status=Open3.capture3(ENV.fetch('ARCHIVE_PHASE_RUBY'),ENV.fetch('ARCHIVE_PHASE_READER'),*ARGV,stdin_data:input)
STDOUT.write(out); STDERR.write(err); STDOUT.flush; STDERR.flush
peer.puts JSON.generate('stage'=>'after','status'=>status.exitstatus,'stdout'=>out,'stderr'=>err)
abort 'return barrier canceled' unless peer.gets == "done\n"
peer.close
exit(status.exitstatus || 1)
`

// Only host selection/tmux is a fixture. The production CLI, archive_check,
// CommunicationInvocation, CommandRunner and selected Go helper remain real.
const archivePhaseReaderRuby = `require File.join(ENV.fetch('ARCHIVE_PHASE_REPO'),'test/dev_session_test')
root=ENV.fetch('ARCHIVE_PHASE_WORKSPACE'); profile=ENV.fetch('DEV_WORKSPACES_PROFILE')
fixture=DevSessionTest.new('post_repair_reader')
runner=fixture.send(:runner_for,root,env:ENV.to_h)
runner.instance_variable_set(:@portal_command,[ENV.fetch('ARCHIVE_PHASE_HELPER'),'-test.run=^TestArchivePreparationTeamProcess$','--'])
runner.instance_variable_set(:@codex_socket,ENV.fetch('ARCHIVE_PHASE_SOCKET'))
runner.instance_variable_set(:@codex_version,'0.172.0')
runner.instance_variable_set(:@authority_dir,ENV.fetch('ARCHIVE_PHASE_AUTHORITY'))
runner.instance_variable_set(:@host_profile,profile)
argv=['--workspace',root,'--transition-lock',ENV.fetch('ARCHIVE_PHASE_TRANSITION'),
 '--host-profile',profile,'--expected-host-generation',File.realpath(profile),
 '--expected-host-profile-token',DevWorkspaceProfileIdentity.token(profile),'--',*ARGV]
cli=DevSession::CLI.new(argv,input:STDIN,out:STDOUT,err:STDERR,env:ENV.to_h)
cli.instance_variable_set(:@runner,runner)
status=cli.run
STDOUT.flush; STDERR.flush
exit!(status)
`

func archivePostRepairSeam(t *testing.T, selected string, refresh bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	short, err := os.MkdirTemp("/tmp", "archive-phase-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	root, state, pkg := t.TempDir(), t.TempDir(), t.TempDir()
	socket, authority := filepath.Join(short, "app-server.sock"), filepath.Join(short, "authority")
	profile, transition := filepath.Join(short, "profile"), filepath.Join(short, "transition.lock")
	write := func(path string, body []byte, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(pkg, profile); err != nil {
		t.Fatal(err)
	}
	write(transition, nil, 0600)
	helper := filepath.Join(pkg, "bin", "workspace-portal")
	data, err := os.ReadFile(selected)
	if err != nil {
		t.Fatal(err)
	}
	write(helper, data, 0700)
	write(filepath.Join(pkg, "share/dev-workspace/package.json"), []byte(`{"schema":1,"activationEnvironmentAliases":[],"routerSocket":"/run/test-router.sock","userNamespace":"dev-workspaces","agent_teams":{"managed":false}}`), 0600)
	write(filepath.Join(pkg, "share/workspace-portal/runtime-contract.json"), []byte(`{}`), 0600)
	t.Setenv("DEV_WORKSPACES_CODEX_PROVIDERS", filepath.Join(state, "absent-catalog.json"))
	t.Setenv("DEV_WORKSPACES_STATE", state)
	t.Setenv("DEV_WORKSPACES_PROFILE", profile)
	t.Setenv("DEV_WORKSPACE_CODEX_HOME", root)
	t.Setenv("ARCHIVE_PREPARATION_CHILD", "1")
	store, err := newLifecycleOperationStore(root, state)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := readHostProfileIdentity(profile)
	if err != nil {
		t.Fatal(err)
	}
	// This isolated worker fixture has no timer-driven refresh. We invoke the
	// ordinary production refresh exactly at the two relevant state boundaries.
	s := &Server{config: Config{Workspace: root, UserStateRoot: state, PackageRoot: pkg, HostProfile: profile, TransitionLock: transition, AuthorityDir: authority, CodexSocket: socket, CodexVersion: "0.172.0", Logger: log.New(io.Discard, "", 0)}, hostProfile: identity, operationStore: store, operations: map[string]lifecycleOperation{}, operationRevisions: map[string]uint64{}, messageLocks: map[string]conversation.MutationLocker{}, operationContext: ctx}
	const thread = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	summary := browserTargetFixture(t, s, "work", "active", thread)
	manifest := fmt.Sprintf("schema: 1\nslug: example\nrepositories: []\nartifacts: []\ncodex:\n  thread_id: %s\n  socket_path: %s\n  client_version: 0.172.0\n", thread, socket)
	write(filepath.Join(root, "work/example/portal.yml"), []byte(manifest), 0600)
	for _, dir := range []string{"repos", "worktrees/.locks"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(authority, "example.json"), mustArchivePhaseJSON(t, session.RuntimeAuthority{Schema: 1, State: "ready", Workspace: root, Slug: "example", TmuxSocket: filepath.Join(short, "tmux.sock"), TmuxSessionID: "$1", TmuxIdentity: strings.Repeat("a", 64), CodexThreadID: thread, CodexSocketPath: socket, CodexClientVersion: "0.172.0"}), 0600)
	write(filepath.Join(authority, "example.lock"), nil, 0600)
	for _, args := range [][]string{{"init", "-b", "master", root}, {"-C", root, "config", "user.name", "Fixture"}, {"-C", root, "config", "user.email", "fixture@example.invalid"}, {"-C", root, "config", "gc.autoDetach", "false"}, {"-C", root, "add", "work/example"}} {
		runWebGit(t, args...)
	}
	message := filepath.Join(short, "commit-message")
	write(message, []byte("Fixture active tracking\n"), 0600)
	runWebGit(t, "-C", root, "commit", "-F", message)
	blocker := filepath.Join(root, "worktrees/example/owned-blocker")
	write(blocker, []byte("repair this owned loose file\n"), 0600)
	op := failedBrowserOperation(t, summary, "archive")
	op.State = "running"
	op.Options.Mode = "archived"
	saveBrowserOperation(t, s, op)
	if err := s.beginArchivePreparation(op); err != nil {
		t.Fatal(err)
	}
	repair := &archiveRepairFixture{browserContractCodex: &browserContractCodex{}, workspace: root, accepted: map[string]codex.SendReceipt{}}
	s.config.Codex = repair
	repair.turnState = func(call context.Context, id string) (codex.TurnState, error) {
		p, ok := s.archivePreparationFor(op.Slug)
		if !ok || p.State != "lead_fixing_blockers" || p.MessageID == "" || p.Delivery == nil || repair.sends != 1 {
			return codex.TurnState{}, errors.New("real worker did not publish one repair delivery")
		}
		if err := s.refreshDisplaySnapshots(call, false); err != nil {
			return codex.TurnState{}, err
		}
		rows, err := store.loadArchivePreparation()
		if err != nil {
			return codex.TurnState{}, err
		}
		if rows[op.Slug].Phase != "lead_fixing_blockers" || !sameLifecycleRequest(rows[op.Slug], op) {
			return codex.TurnState{}, errors.New("ordinary refresh did not persist original repair phase")
		}
		if err := os.Remove(blocker); err != nil {
			return codex.TurnState{}, err
		}
		return codex.TurnState{ThreadID: id, LatestTurnID: "repair-1", LatestTurnStatus: "completed", Status: "idle"}, nil
	}
	var nativeReads atomic.Int32
	nativeListener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var handlers sync.WaitGroup
	nativeErrors := make(chan error, 4)
	nativeServer := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			nativeErrors <- err
			return
		}
		handlers.Add(1)
		defer handlers.Done()
		defer conn.CloseNow()
		for {
			_, body, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					Thread string `json:"threadId"`
				} `json:"params"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				nativeErrors <- err
				return
			}
			if len(req.ID) == 0 {
				if req.Method != "initialized" {
					nativeErrors <- fmt.Errorf("unexpected notification %q", req.Method)
				}
				continue
			}
			var result any
			switch req.Method {
			case "initialize":
				result = map[string]any{"userAgent": "codex-cli/fixture"}
			case "thread/read":
				if req.Params.Thread != thread {
					nativeErrors <- errors.New("identity read escaped original root")
					return
				}
				nativeReads.Add(1)
				result = map[string]any{"thread": map[string]any{"id": thread, "cwd": filepath.Join(root, "work/example"), "source": "vscode", "path": nil, "status": map[string]any{"type": "idle"}}}
			default:
				nativeErrors <- fmt.Errorf("non-observer request %q", req.Method)
				return
			}
			response, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			if err := conn.Write(ctx, websocket.MessageText, response); err != nil {
				return
			}
		}
	})}
	nativeDone := make(chan error, 1)
	go func() { nativeDone <- nativeServer.Serve(nativeListener) }()
	defer func() {
		nativeServer.Close()
		<-nativeDone
		handlers.Wait()
		select {
		case err := <-nativeErrors:
			t.Error(err)
		default:
		}
	}()
	barrierPath := filepath.Join(short, "launch.sock")
	barrier, err := net.ListenUnix("unix", &net.UnixAddr{Name: barrierPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Close()
	deadline, _ := ctx.Deadline()
	barrier.SetDeadline(deadline)
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Fatal(err)
	}
	reader := filepath.Join(short, "reader.rb")
	write(reader, []byte(archivePhaseReaderRuby), 0600)
	launcher := filepath.Join(short, "dev-session")
	write(launcher, []byte("#!"+ruby+"\n"+archivePhaseBarrierRuby), 0700)
	for key, value := range map[string]string{"ARCHIVE_PHASE_BARRIER": barrierPath, "ARCHIVE_PHASE_RUBY": ruby, "ARCHIVE_PHASE_READER": reader, "ARCHIVE_PHASE_REPO": repo, "ARCHIVE_PHASE_WORKSPACE": root, "ARCHIVE_PHASE_HELPER": helper, "ARCHIVE_PHASE_SOCKET": socket, "ARCHIVE_PHASE_AUTHORITY": authority, "ARCHIVE_PHASE_TRANSITION": transition} {
		t.Setenv(key, value)
	}
	s.config.DevSession = launcher
	workerDone := make(chan error, 1)
	go func() { workerDone <- s.runArchivePreparation(ctx, op) }()
	var active *net.UnixConn
	var ownedGroups []int
	workerJoined := false
	defer func() {
		cancel()
		if active != nil {
			active.Close()
		}
		if !workerJoined {
			<-workerDone
		}
		for _, pgid := range ownedGroups {
			if err := unix.Kill(-pgid, 0); !errors.Is(err, unix.ESRCH) {
				t.Errorf("joined readiness process group %d remains or is uncertain: %v", pgid, err)
			}
		}
	}()
	for invocation := 1; invocation <= 2; invocation++ {
		active, err = barrier.AcceptUnix()
		if err != nil {
			t.Fatal("real readiness launch barrier", err)
		}
		active.SetDeadline(deadline)
		decoder := json.NewDecoder(io.LimitReader(active, 1<<20))
		var event archivePhaseBarrierEvent
		if err := decoder.Decode(&event); err != nil {
			t.Fatal(err)
		}
		wantArgs := []string{"archive-check", "example", "--as-is", "--json", "--archive-preparation-input"}
		if event.Stage != "before" || !reflect.DeepEqual(event.Args, wantArgs) {
			t.Fatal("barrier changed actual argv", event)
		}
		if event.PID <= 1 || event.PGID != event.PID {
			t.Fatal("readiness launcher did not own its process group", event)
		}
		ownedGroups = append(ownedGroups, event.PGID)
		if invocation == 2 {
			p, _ := s.archivePreparationFor(op.Slug)
			if p.State != "rechecking" || p.MessageID != "" || p.Message != "" || p.Options != nil || p.Delivery != nil || p.Round != 1 || !p.matches(op) {
				t.Fatal("worker did not clear original repair", p)
			}
			phase := "lead_fixing_blockers"
			rows, err := store.loadArchivePreparation()
			if err != nil || rows[op.Slug].Phase != phase {
				t.Fatal("stale durable repair phase absent", rows, err)
			}
			if refresh {
				if err := s.refreshDisplaySnapshots(ctx, false); err != nil {
					t.Fatal(err)
				}
				phase = "rechecking"
			}
			rows, err = store.loadArchivePreparation()
			if err != nil || rows[op.Slug].State != "running" || rows[op.Slug].Phase != phase || !sameLifecycleRequest(rows[op.Slug], op) {
				t.Fatal("durable original receipt phase", rows, err)
			}
			t.Logf("real worker cleared repair; durable phase=%s via normal reconciliation; same receipt/attempt/target", phase)
		}
		before := archivePhaseSnapshot(t, root, state, authority)
		readsBefore := nativeReads.Load()
		if _, err := active.Write([]byte("go\n")); err != nil {
			t.Fatal(err)
		}
		if err := decoder.Decode(&event); err != nil {
			t.Fatal("joined actual readiness output", err)
		}
		if event.Stage != "after" || event.Status != 0 {
			t.Fatal("real Ruby/helper invocation", event)
		}
		after := archivePhaseSnapshot(t, root, state, authority)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("observer changed state", archivePhaseChanged(before, after))
		}
		var result archiveCheckResult
		if err := json.Unmarshal([]byte(event.Stdout), &result); err != nil {
			t.Fatal("original readiness output", err, event.Stdout, event.Stderr)
		}
		if invocation == 1 {
			if result.Ready || len(result.Blockers) != 1 || result.Blockers[0].Code != "unmanaged_entry" || nativeReads.Load() != readsBefore+1 {
				t.Fatal("initial real check did not isolate owned blocker", result, event.Stderr)
			}
		} else {
			t.Logf("post-repair real helper ready=%t identity_reads_delta=%d blockers=%+v", result.Ready, nativeReads.Load()-readsBefore, result.Blockers)
			if !result.Ready || nativeReads.Load() != readsBefore+1 {
				t.Fatalf("post-repair real read admission failed before identity: ready=%t native_delta=%d blockers=%+v", result.Ready, nativeReads.Load()-readsBefore, result.Blockers)
			}
		}
		if _, err := active.Write([]byte("done\n")); err != nil {
			t.Fatal(err)
		}
		active.Close()
		active = nil
	}
	outcome := <-workerDone
	workerJoined = true
	if outcome != nil {
		t.Fatal(outcome)
	}
	p, _ := s.archivePreparationFor(op.Slug)
	if p.State != "archiving" || repair.sends != 1 || p.Round != 1 || !p.matches(op) {
		t.Fatal("preparation handoff changed owner or repeated repair", p, repair.sends)
	}
	if progress, err := session.PendingLifecycleProgress(root, op.Slug); err != nil || progress != nil {
		t.Fatal("control dispatched cleanup", progress, err)
	}
	t.Log("one repair send, two original archive-check launches, no executor; worker/barrier/Ruby/helper/socket handles joined")
}

func mustArchivePhaseJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
func archivePhaseSnapshot(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	result := map[string]string{}
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if strings.Contains(path, "/monitor-operations/") && strings.HasSuffix(path, ".json.lock") {
				return nil
			}
			row := fmt.Sprintln(info.Mode())
			if entry.Type().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				row += string(data)
			}
			result[path] = row
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return result
}
func archivePhaseChanged(before, after map[string]string) []string {
	result := []string{}
	for path, body := range before {
		if after[path] != body {
			result = append(result, path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			result = append(result, path)
		}
	}
	return result
}

func TestArchivePreparationReadClosedPhasePairs(t *testing.T) {
	for _, state := range []string{"checking", "rechecking", "lead_fixing_blockers", "paused", "canceled", "failed", "archiving", "complete", "unknown"} {
		phases := []string{"checking"}
		if state == "checking" || state == "rechecking" {
			phases = []string{"starting", "checking", "lead_fixing_blockers", "rechecking", "thread_retiring", "archiving", "complete", "unknown"}
		}
		for _, phase := range phases {
			t.Run(state+"/"+phase, func(t *testing.T) {
				s, op, _, _ := archivePreparationFixture(t)
				p, _ := s.archivePreparationFor(op.Slug)
				p.State = state
				op.Phase = phase
				if err := s.operationStore.save(map[string]lifecycleOperation{op.Slug: op}); err != nil {
					t.Fatal(err)
				}
				if err := s.saveArchivePreparationLocked(p); err != nil {
					t.Fatal(err)
				}
				want := (state == "checking" || state == "rechecking") && (phase == "starting" || phase == "checking") || state == "rechecking" && (phase == "lead_fixing_blockers" || phase == "rechecking")
				err := ValidateArchivePreparationRead(s.config.Workspace, s.config.UserStateRoot, archivePreparationReadExpectation(t, s, op))
				if (err == nil) != want {
					t.Fatal("unexpected phase pair admission", state, phase, err)
				}
			})
		}
	}
}

func TestArchivePreparationReadRejectsUnclearedRepairFields(t *testing.T) {
	for _, field := range []string{"MessageID", "Message", "Options", "Delivery"} {
		t.Run(field, func(t *testing.T) {
			s, op, _, _ := archivePreparationFixture(t)
			p, _ := s.archivePreparationFor(op.Slug)
			p.State = "rechecking"
			op.Phase = "lead_fixing_blockers"
			switch field {
			case "MessageID":
				p.MessageID = "11111111-1111-4111-8111-111111111111"
			case "Message":
				p.Message = "uncleared original repair"
			case "Options":
				p.Options = &codex.TurnOptions{}
			case "Delivery":
				p.Delivery = &codex.SendReceipt{TurnID: "repair-1"}
			}
			if err := s.operationStore.save(map[string]lifecycleOperation{op.Slug: op}); err != nil {
				t.Fatal(err)
			}
			if err := s.saveArchivePreparationLocked(p); err != nil {
				t.Fatal(err)
			}
			if err := ValidateArchivePreparationRead(s.config.Workspace, s.config.UserStateRoot, archivePreparationReadExpectation(t, s, op)); err == nil {
				t.Fatal("stale phase authorized outstanding repair", field)
			}
		})
	}
}
