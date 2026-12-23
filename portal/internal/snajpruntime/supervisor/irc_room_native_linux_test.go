//go:build linux

package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// Use the original Go-created FD5 endpoints. The only simulated boundaries
// are the enclosing Team authority, the watch signal, and the provider.
func TestIRCRoomRecoveryWithNativeWriters(t *testing.T) {
	binary := os.Getenv("SNAJP_OWNERLAUNCH_FIXTURE_BINARY")
	if binary == "" {
		t.Skip("requires the pinned Room-capable native fixture binary")
	}
	for _, delayRelease := range []bool{false, true} {
		t.Run(map[bool]string{false: "joined_pair", true: "delayed_pair_release"}[delayRelease], func(t *testing.T) {
			testNativeRoomRecovery(t, binary, delayRelease, false)
		})
	}
	t.Run("slow_eight_owner_cohort", func(t *testing.T) {
		testNativeRoomRecovery(t, binary, false, true)
	})
}

func testNativeRoomRecovery(t *testing.T, binary string, delayRelease, slowCohort bool) {
	t.Helper()
	timeout := 25 * time.Second
	if slowCohort {
		timeout = 72 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	const seed = "One original synthetic input"
	inputs := []string{seed, "One fresh synthetic input in epoch two", "One fresh synthetic input in epoch three"}
	var calls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer room-fixture" {
			t.Error("unexpected provider request")
			http.Error(w, "unexpected provider request", http.StatusBadRequest)
			return
		}
		id := calls.Add(1)
		var request struct {
			Input []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"input"`
		}
		err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&request)
		matches := 0
		if int(id) <= len(inputs) {
			for _, item := range request.Input {
				if item.Role == "user" && strings.Contains(string(item.Content), inputs[id-1]) {
					matches++
				}
			}
		}
		if err != nil || matches != 1 {
			t.Errorf("provider request %d contains %d matching inputs (decode=%v)", id, matches, err)
			http.Error(w, "unexpected fixture input", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"fixture-%d\",\"status\":\"in_progress\",\"output\":[]}}\n\n", id)
		fmt.Fprint(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"reply\",\"type\":\"message\",\"role\":\"assistant\",\"phase\":\"final_answer\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"fixture completion\",\"annotations\":[]}]}}\n\n")
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"fixture-%d\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n", id)
	}))
	defer gateway.Close()

	root := t.TempDir()
	auth := filepath.Join(root, "auth")
	key := filepath.Join(root, "gateway.key")
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(auth, "codex.chatgpt.json")
	enrollment := fmt.Sprintf(`{"kind":"chatgpt","base_url":"https://chatgpt.com/backend-api/codex","access_token":"synthetic-room-access","refresh_token":"synthetic-room-refresh","account_id":"synthetic-room-account","expires_at_ms":%d}`, time.Now().Add(time.Hour).UnixMilli())
	if err := os.WriteFile(credential, []byte(enrollment), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(credential, "user.snajpagent.auth-revision", []byte(strings.Repeat("3", 32)), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("room-fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	group, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	cgroup := strings.TrimPrefix(strings.TrimSpace(string(group)), "0::")
	if !filepath.IsAbs(cgroup) || cgroup == "/" {
		t.Fatal("fixture requires a private non-root cgroup")
	}
	server := workerServer{
		scope: WorkerScope{Host: Observation{ControlGroup: cgroup}, InstanceDirectory: root,
			Executable: binary, AuthDirectory: auth},
		teamContext: ctx, ircWriters: make(map[string]*ircWriter),
	}
	seedID := strings.Repeat("a", 32)
	grant := IRCRoomGrant{Endpoint: "team/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecoveryEpoch: 1}
	names := []string{"lead", "implementer0"}
	if slowCohort {
		names = []string{"lead", "architect0", "implementer0", "implementer1", "implementer2", "implementer3", "implementer4", "implementer5"}
	}
	for _, name := range names {
		owner := startRoomFixtureOwner(t, ctx, server.scope, name, key, gateway.URL, seedID, seed)
		grant.Owners = append(grant.Owners, IRCRoomOwner{Ref: WorkerRequestRef{Member: name}, Owner: owner.owner})
		server.ircWriters[name] = owner
		witness := workerOutcomeWitness{ref: WorkerRequestRef{Member: name}, receipt: WorkerReceipt{State: WorkerReady, Owner: owner.owner}}
		if name == "lead" {
			server.managedReady.Store(&witness)
		} else {
			server.memberOutcomes.Store(name, witness)
		}
	}
	connect := func(name string) *sessionview.Client {
		t.Helper()
		view, _, err := ownerlaunch.ConnectView(ctx, filepath.Join(root, "members", name, "dotdir"),
			binary, server.ircWriters[name].owner, cgroup)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = view.Close() })
		return view
	}
	lead := connect("lead")
	controller, err := lead.AcquireController(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reopenLead := func() {
		t.Helper()
		// The longer passes deliberately leave the original View idle.
		// Reopen on the same proved owner before the next observation.
		_ = lead.Close()
		lead = connect("lead")
		controller, err = lead.AcquireController(ctx)
		if err != nil {
			t.Fatalf("reopen fixture lead controller: %v", err)
		}
	}
	submit := func(id, text string) sessionview.Receipt {
		t.Helper()
		receipt, err := lead.Submit(ctx, controller, id, text)
		if err == nil && receipt.Status == sessionview.Pending {
			receipt, err = lead.AwaitReceipt(ctx, id)
		}
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	complete := func(sequence uint64) {
		t.Helper()
		for {
			state, err := lead.NextState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !state.Active && state.LastCompleted.Sequence > sequence {
				return
			}
		}
	}
	original := submit(seedID, seed)
	if original.Status != sessionview.Committed || original.Event != "input_received" {
		t.Fatalf("seed was not committed: %+v", original)
	}

	generation := func(epoch uint64) string { return fmt.Sprintf("%032x", epoch) }
	phase := "enabled"
	var retirement []string
	admissions := make(map[uint64]int)
	var pending *ircPair
	resume := func() {}
	wire := ircRoomWireRecovery{server: &server}
	authority := IRCRoomAuthority{
		Watch: func(ctx context.Context, _ Observation, _ IRCWireRequest, _ func() bool, arm func(func() error), _ func(error)) error {
			arm(func() error { return nil })
			<-ctx.Done()
			return ctx.Err()
		},
		Admit: func(ctx context.Context, _ Observation, req IRCWireRequest, use func(IRCRoomGrant) error) error {
			if req.Generation != generation(grant.RecoveryEpoch) || phase != "enabled" || ctx.Err() != nil {
				return ErrIdentity
			}
			return use(grant)
		},
		Fence: func(context.Context, Observation, IRCWireRequest) error {
			t.Error("capable fixture unexpectedly used legacy Fence")
			return ErrIdentity
		},
		Recovery: &IRCRoomRecoveryAuthority{
			Fence: func(_ context.Context, _ Observation, key IRCRoomRecoveryEpoch) error {
				if phase != "enabled" || key.Epoch != grant.RecoveryEpoch || server.ircRoom.live() {
					return ErrIdentity
				}
				phase = "closing"
				resume()
				return nil
			},
			Admit: func(ctx context.Context, _ Observation, key IRCRoomRecoveryEpoch, closing bool, issue func(IRCRoomGrant) error) error {
				if key.Generation != generation(key.Epoch) || key.Epoch != grant.RecoveryEpoch ||
					closing && phase != "closing" || !closing && phase != "enabled" {
					return ErrIdentity
				}
				if !closing {
					admissions[key.Epoch]++
					if slowCohort {
						delay := 560 * time.Millisecond
						if key.Epoch == 1 {
							switch {
							case admissions[1] <= 20:
								delay = 650 * time.Millisecond
							case admissions[1] == 21:
								delay = 2800 * time.Millisecond
							default:
								delay = 20 * time.Millisecond
							}
						}
						timer := time.NewTimer(delay)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return issue(grant)
				}
				before := make([]*ircPair, len(grant.Owners))
				for i, seat := range grant.Owners {
					before[i] = server.ircWriters[seat.Ref.Member].pendingRelease
				}
				err := issue(grant)
				for i, seat := range grant.Owners {
					name := seat.Ref.Member
					writer := server.ircWriters[name]
					if writer.pendingRelease != nil && writer.pendingRelease != before[i] {
						retirement = append(retirement, "ordinary RELEASE "+name)
					}
					state := server.ircRoom.epochWriters[name]
					switch writer.pendingRun {
					case &state.hold.ircRoomCommand:
						retirement = append(retirement, "HOLD "+name)
						if pending != nil && !pending.releaseProved[1] {
							t.Error("HOLD issued before the pending member RELEASE was proved")
						}
					case &state.release.ircRoomCommand:
						retirement = append(retirement, "scoped RELEASE "+name)
					}
				}
				return err
			},
			Revoke: func(_ context.Context, _ Observation, key IRCRoomRecoveryEpoch) error {
				if phase != "closing" || key.Epoch != grant.RecoveryEpoch {
					return ErrIdentity
				}
				phase = "revoked"
				return nil
			},
			Next: func(_ context.Context, _ Observation, key IRCRoomRecoveryEpoch) (IRCRoomRecoveryEpoch, IRCRoomGrant, error) {
				if phase != "revoked" || key.Epoch != grant.RecoveryEpoch {
					return IRCRoomRecoveryEpoch{}, IRCRoomGrant{}, ErrIdentity
				}
				grant.RecoveryEpoch++
				phase = "enabled"
				return IRCRoomRecoveryEpoch{Generation: generation(grant.RecoveryEpoch), Epoch: grant.RecoveryEpoch}, grant, nil
			},
		},
		recoveryNative: wire,
	}
	start := IRCWireRequest{Version: 2, Host: server.scope.Host.WorkerHost(), Generation: generation(1)}
	defer func() {
		if room := server.ircRoom; room != nil {
			room.cutStreams()
			room.stop()
			for _, pair := range room.pairs {
				pair.shutdownStreams()
			}
		}
	}()
	if slowCohort {
		server.team = &TeamAuthority{RoomIRC: authority}
		start.Operation, start.Member = IRCRoomAttach, names[1]
		firstAttach := time.Now()
		reply := server.handleIRCRoom(ctx, start)
		if reply.Outcome != "held" || calls.Load() != 0 {
			t.Fatalf("first Attach must yield before RUN and provider work: %s provider=%d", reply.Outcome, calls.Load())
		}
		firstRoom := server.ircRoom
		for status := start; ; {
			status.Operation, status.Member = IRCRoomStatus, ""
			if reply := server.handleIRCRoom(ctx, status); reply.Outcome == "running" {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("ordinary first Room did not finish through the same-epoch task")
			case <-time.After(25 * time.Millisecond):
			}
		}
		if server.ircRoom != firstRoom || phase != "enabled" || len(retirement) != 0 ||
			len(firstRoom.pairs) != 7 || server.ircWriters["lead"].transfer != 7 || admissions[1] != 59 {
			t.Fatalf("initial cohort must finish once on the same epoch: phase=%s retirement=%v admissions=%d",
				phase, retirement, admissions[1])
		}
		t.Logf("first Attach yielded and original epoch reached running Status after %s", time.Since(firstAttach).Round(time.Millisecond))
		reopenLead()
	} else {
		server.ircRoom = server.startIRCRoom(ctx, start, grant, authority)
		if server.ircRoom == nil {
			t.Fatal("first epoch did not arm")
		}
		if err := server.restoreIRCRoomEpoch(ctx, server.ircRoom, authority, true); err != nil {
			t.Fatalf("first native join: %v", err)
		}
	}
	complete(original.Sequence)
	if calls.Load() != 1 {
		t.Fatalf("seed provider calls: %d", calls.Load())
	}

	cuts := uint64(2)
	if slowCohort {
		cuts = 1
	}
	for epoch := uint64(1); epoch <= cuts; epoch++ {
		room := server.ircRoom
		oldPair := room.pairs["implementer0"]
		oldControls := [2]*ircWriter{server.ircWriters["lead"], server.ircWriters["implementer0"]}
		retirement = nil
		pending = nil
		resume = func() {}
		if delayRelease && epoch == 1 {
			pending = oldPair
			resume = stopRoomFixtureOwner(t, server.ircWriters["implementer0"].owner)
			wait, stop := context.WithTimeout(ctx, 200*time.Millisecond)
			err := pending.releasePair(wait, true)
			stop()
			if !ircControlDelayed(err) || !pending.releaseIssued[1] || pending.releaseProved[1] ||
				server.ircWriters["implementer0"].pendingRelease != pending {
				t.Fatalf("expected one outstanding native member RELEASE: %v", err)
			}
			room.holdPeer("implementer0")
		}
		// Cut transport before any HOLD. Cancel the synthetic watcher so the
		// test can enter the normal recovery loop synchronously.
		room.cutStreams()
		room.stop()
		recoveryStart := time.Now()
		server.recoverCutIRCRoom(room, room.recoveryRequest(server.scope.Host), authority)
		if phase != "enabled" || grant.RecoveryEpoch != epoch+1 || server.ircRoom == room {
			t.Fatalf("epoch %d stayed %s: retirement=%v lead-control=%v member-control=%v", epoch, phase, retirement,
				writerChannelOpen(server.ircWriters["lead"].channel), writerChannelOpen(server.ircWriters["implementer0"].channel))
		}
		want := make([]string, 0, 2*len(names))
		for _, name := range names {
			want = append(want, "HOLD "+name)
		}
		for _, name := range append(append([]string(nil), names[1:]...), "lead") {
			want = append(want, "scoped RELEASE "+name)
		}
		if !reflect.DeepEqual(retirement, want) {
			t.Fatalf("epoch %d retirement = %v, want %v", epoch, retirement, want)
		}
		if slowCohort && (admissions[2] != 59 || server.ircWriters["lead"].transfer != 14 || len(server.ircRoom.pairs) != 7) {
			t.Fatalf("successor epoch duplicated or omitted a unit: admissions=%d lead transfers=%d pairs=%d",
				admissions[2], server.ircWriters["lead"].transfer, len(server.ircRoom.pairs))
		}
		if slowCohort {
			t.Logf("later epoch reached all eight RUNs after %s", time.Since(recoveryStart).Round(time.Millisecond))
			reopenLead()
		}
		if err := server.ircRoom.verifyEpochReady(ctx); err != nil {
			t.Fatalf("epoch %d did not reopen: %v", epoch+1, err)
		}
		if oldPair.streams != [2][2]int{{-1, -1}, {-1, -1}} ||
			server.ircRoom.pairs["implementer0"].writers != oldControls ||
			!writerChannelOpen(oldControls[0].channel) || !writerChannelOpen(oldControls[1].channel) {
			t.Fatal("successor failed to retain the original controls after closing the old pair")
		}
		if retained, err := lead.LookupReceipt(ctx, seedID); err != nil || retained != original {
			t.Fatalf("epoch %d original receipt changed: %+v %v", epoch+1, retained, err)
		}
		if got := submit(fmt.Sprintf("%032x", epoch), inputs[epoch]); got.Status != sessionview.Committed || got.Event != "input_received" {
			t.Fatalf("epoch %d fresh input: %+v", epoch+1, got)
		} else {
			complete(got.Sequence)
		}
		if calls.Load() != int32(epoch+1) {
			t.Fatalf("epoch %d replayed work: %d provider calls", epoch+1, calls.Load())
		}
		t.Logf("epoch %d retired with %v and original controls joined epoch %d", epoch, retirement, epoch+1)
	}
}

func startRoomFixtureOwner(t *testing.T, ctx context.Context, scope WorkerScope, name, key, endpoint, seedID, seed string) *ircWriter {
	t.Helper()
	dir := filepath.Join(scope.InstanceDirectory, "members", name)
	dotdir := filepath.Join(dir, "dotdir")
	if err := os.MkdirAll(dotdir, 0700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`[agent]
provider = codex-lb
model = gpt-6.2-sol
reasoning_effort = high
fallback_model = codex/gpt-6-luna/low
retry_auto = false
auto_update = false
read_agents_md = false
[provider codex-lb]
auth = api_key
base_url = %s/v1
api_key = %s
exact_token_count = false
[provider codex]
auth = chatgpt
base_url = https://chatgpt.com/backend-api/codex
exact_token_count = false
fallback_daybreak = true
[model-limit codex/gpt-6-luna]
reasoning_efforts = ["low"]
[model-limit codex-lb/fixture-other-model]
reasoning_efforts = ["high"]
[model-limit codex/fixture-other-model]
reasoning_efforts = ["high"]
[irc]
room_name = team
model_nick = %s
operator_nick = operator_%s
`, endpoint, key, name, name)
	file := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(file, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	instructions := []byte(fmt.Sprintf(`{"v":1,"type":"host_context","instructions":"Scope for fixture role %s."}`, name))
	control, child, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeWriterChannels(control); _ = child.Close() })
	host, contextChild, err := newWriterChannel()
	if err != nil {
		t.Fatal(err)
	}
	defer closeWriterChannels(host)
	defer contextChild.Close()
	if err := writeWriterPacket(ctx, host, instructions); err != nil {
		t.Fatal(err)
	}
	peer := name != "lead"
	req := ownerlaunch.Request{
		Executable: scope.Executable, WorkingDirectory: dir, Dotdir: dotdir, ConfigPath: file,
		AuthDirectory: scope.AuthDirectory, Name: name,
		Environment: []string{"LANG=C.UTF-8", "HTTPS_PROXY=" + endpoint, "https_proxy=" + endpoint,
			"ALL_PROXY=" + endpoint, "NO_PROXY=127.0.0.1"},
		ConfigDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(config))), Cgroup: scope.Host.ControlGroup,
		HostTool: contextChild, HostContextSHA256: fmt.Sprintf("%x", sha256.Sum256(instructions)), IRCControl: child,
		IRCStartupPeer: peer, FixedPrimarySelection: !peer, NativeTeamFallback: true,
	}
	if !peer {
		req.ManagedNewV1 = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s%x", seedID, sha256.Sum256([]byte(seed))))))
	}
	owner, err := ownerlaunch.Launch(ctx, req)
	if owner.PID > 0 {
		fd, pidErr := unix.PidfdOpen(int(owner.PID), 0)
		if pidErr != nil {
			t.Fatal(pidErr)
		}
		t.Cleanup(func() {
			defer unix.Close(fd)
			_ = unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0)
			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			if n, _ := unix.Poll(fds, 2000); n != 1 {
				_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
				if n, err := unix.Poll(fds, 2000); n != 1 || err != nil {
					t.Errorf("fixture owner left after cleanup: %v", err)
				}
			}
		})
	}
	if err != nil {
		t.Fatalf("launch %s: %v", name, err)
	}
	writer, err := registerIRCWriterVersion(ctx, control, owner, func(ctx context.Context) error {
		return ownerlaunch.VerifyDetached(ctx, dotdir, scope.Executable, owner)
	}, 2)
	if err != nil {
		t.Fatalf("register %s: %v", name, err)
	}
	writer.nativeTeamFallback = true
	return writer
}

func stopRoomFixtureOwner(t *testing.T, owner ownerlaunch.Owner) func() {
	t.Helper()
	fd, err := unix.PidfdOpen(int(owner.PID), 0)
	if err != nil {
		t.Fatal(err)
	}
	resume := func() {
		if fd >= 0 {
			_ = unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0)
			_ = unix.Close(fd)
			fd = -1
		}
	}
	t.Cleanup(resume)
	if err := unix.PidfdSendSignal(fd, unix.SIGSTOP, nil, 0); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", owner.PID))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(string(stat)[strings.LastIndexByte(string(stat), ')')+1:], " T ") {
			return resume
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("fixture writer did not stop")
	return resume
}
