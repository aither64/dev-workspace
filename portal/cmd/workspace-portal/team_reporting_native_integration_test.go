//go:build live_switch_integration

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const nativeReportingRolloutReadLimit = 64 * 1024 * 1024

func nativeReportingScanRollout(path string, visit func([]byte)) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("thread/read returned an invalid rollout path")
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open native reporting rollout: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("native reporting rollout is not a regular file")
	}
	offset := int64(0)
	if info.Size() > nativeReportingRolloutReadLimit {
		offset = info.Size() - nativeReportingRolloutReadLimit
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			return fmt.Errorf("seek native reporting rollout: %w", err)
		}
	}
	reader := bufio.NewReader(io.LimitReader(file, info.Size()-offset))
	if offset > 0 {
		for {
			_, err := reader.ReadSlice('\n')
			if err == nil {
				break
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if errors.Is(err, io.EOF) {
				return errors.New("native reporting rollout tail has no complete record")
			}
			return fmt.Errorf("read native reporting rollout tail: %w", err)
		}
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), nativeReportingRolloutReadLimit)
	for scanner.Scan() {
		visit(scanner.Bytes())
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan native reporting rollout: %w", err)
	}
	return nil
}

func nativeReportingSavedCollaborationMode(path string) (string, error) {
	mode := ""
	err := nativeReportingScanRollout(path, func(record []byte) {
		var entry struct {
			Type    string `json:"type"`
			Payload struct {
				Type              string `json:"type"`
				CollaborationMode struct {
					Mode string `json:"mode"`
				} `json:"collaboration_mode"`
				ThreadSettings struct {
					CollaborationMode struct {
						Mode string `json:"mode"`
					} `json:"collaboration_mode"`
				} `json:"thread_settings"`
			} `json:"payload"`
		}
		if json.Unmarshal(record, &entry) != nil {
			return
		}
		candidate := ""
		if entry.Type == "turn_context" {
			candidate = entry.Payload.CollaborationMode.Mode
		} else if entry.Type == "event_msg" && entry.Payload.Type == "thread_settings_applied" {
			candidate = entry.Payload.ThreadSettings.CollaborationMode.Mode
		}
		if candidate != "" && len(candidate) <= 1024 {
			mode = candidate
		}
	})
	if err != nil {
		return "", err
	}
	if mode == "" {
		return "", errors.New("native reporting rollout has no collaboration mode")
	}
	return mode, nil
}

func nativeReportingRequireSavedForkSettings(path, childID string, expected codex.ThreadSettings) error {
	if childID == "" {
		return errors.New("fork child identity is empty")
	}
	var latest json.RawMessage
	err := nativeReportingScanRollout(path, func(record []byte) {
		var entry struct {
			Type    string `json:"type"`
			Payload struct {
				Type           string          `json:"type"`
				ThreadID       string          `json:"thread_id"`
				ThreadSettings json.RawMessage `json:"thread_settings"`
			} `json:"payload"`
		}
		if json.Unmarshal(record, &entry) != nil || entry.Type != "event_msg" ||
			entry.Payload.Type != "thread_settings_applied" || entry.Payload.ThreadID != childID {
			return
		}
		latest = append(latest[:0], entry.Payload.ThreadSettings...)
	})
	if err != nil {
		return err
	}
	if len(latest) == 0 {
		return errors.New("fork rollout has no child-owned settings snapshot")
	}
	var saved struct {
		Model             *string `json:"model"`
		ModelProviderID   *string `json:"model_provider_id"`
		ReasoningEffort   *string `json:"reasoning_effort"`
		CollaborationMode *struct {
			Mode     *string `json:"mode"`
			Settings *struct {
				Model           *string `json:"model"`
				ReasoningEffort *string `json:"reasoning_effort"`
			} `json:"settings"`
		} `json:"collaboration_mode"`
	}
	if err := json.Unmarshal(latest, &saved); err != nil {
		return fmt.Errorf("decode child-owned settings snapshot: %w", err)
	}
	if saved.Model == nil || saved.ModelProviderID == nil || saved.ReasoningEffort == nil ||
		saved.CollaborationMode == nil || saved.CollaborationMode.Mode == nil ||
		saved.CollaborationMode.Settings == nil || saved.CollaborationMode.Settings.Model == nil ||
		saved.CollaborationMode.Settings.ReasoningEffort == nil {
		return errors.New("child-owned settings snapshot is incomplete")
	}
	if *saved.Model == "" || *saved.ModelProviderID == "" || *saved.ReasoningEffort == "" ||
		*saved.CollaborationMode.Mode == "" || *saved.CollaborationMode.Settings.Model == "" ||
		*saved.CollaborationMode.Settings.ReasoningEffort == "" {
		return errors.New("child-owned settings snapshot contains an empty selection")
	}
	if *saved.Model != expected.Model || *saved.ModelProviderID != expected.ModelProvider ||
		*saved.ReasoningEffort != expected.ReasoningEffort ||
		*saved.CollaborationMode.Mode != expected.CollaborationMode ||
		*saved.CollaborationMode.Settings.Model != expected.Model ||
		*saved.CollaborationMode.Settings.ReasoningEffort != expected.ReasoningEffort {
		return fmt.Errorf("child-owned settings snapshot does not match the saved selection")
	}
	return nil
}

func TestNativeReportingSavedCollaborationModeUsesLatestValidatedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	records := "{malformed\n" +
		`{"type":"turn_context","payload":{"collaboration_mode":{"mode":"default"}}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"collaboration_mode":{"mode":"plan"}}}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"unrelated","thread_settings":{"collaboration_mode":{"mode":"ignored"}}}}` + "\n"
	if err := os.WriteFile(path, []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	mode, err := nativeReportingSavedCollaborationMode(path)
	if err != nil || mode != "plan" {
		t.Fatalf("latest saved collaboration mode = %q, %v", mode, err)
	}
}

// Child roles use only disposable fixture state. The dispatcher stands in for
// the stable profile CLI; ordinary CLI locks/deduplication are covered separately.
func TestNativeReportingHelper(t *testing.T) {
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) == 0 {
		t.Skip("fixture child only")
	}
	var err error
	if args[0] == "team-mcp" {
		err = teamMCPCommand(args[1:], os.Stdin, os.Stdout, os.Stderr, teamMCPDependencies{})
	} else {
		err = func() error {
			trace := args[0]
			args = args[1:]
			if len(args) != 11 || args[0] != "team" || args[1] != "assign" || args[4] != "--from" || args[6] != "--to" || args[7] != "lead" || args[8] != "--message-stdin" {
				return fmt.Errorf("invalid host CLI arguments")
			}
			text, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			thread := os.Getenv("DEV_SESSION_EXPECTED_MEMBER_THREAD_ID")
			if thread == "" || os.Getenv("DEV_SESSION_MEMBER_ADDRESS") != args[5] || os.Getenv("DEV_SESSION_EXPECTED_ROOT_THREAD_ID") == "" {
				return fmt.Errorf("host identity missing")
			}
			f, err := os.OpenFile(trace, os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				return err
			}
			defer f.Close()
			if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
				return err
			}
			defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
			data, err := io.ReadAll(f)
			if err != nil {
				return err
			}
			rows := map[string]map[string]string{}
			if len(data) > 0 {
				if err := json.Unmarshal(data, &rows); err != nil {
					return err
				}
			}
			id := args[10]
			row := map[string]string{"thread": thread, "slug": args[2], "from": args[5], "lead": os.Getenv("DEV_SESSION_EXPECTED_ROOT_THREAD_ID"), "text": string(text)}
			if old, ok := rows[id]; ok {
				if fmt.Sprint(old) != fmt.Sprint(row) {
					return fmt.Errorf("retry changed identity or text")
				}
			} else {
				rows[id] = row
			}
			encoded, _ := json.Marshal(rows)
			if _, err := f.Seek(0, 0); err != nil {
				return err
			}
			if err := f.Truncate(0); err != nil {
				return err
			}
			if _, err := f.Write(encoded); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(codex.SendReceipt{TurnID: "fixture-lead-turn", ClientUserMessageID: id})
		}()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func nativeReportingRequireBinary(t *testing.T, path, version, digest string) {
	t.Helper()
	if !filepath.IsAbs(path) {
		t.Fatal("state-upgrade fixture requires absolute native paths")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		t.Fatal("state-upgrade fixture native identity mismatch")
	}
	output, err := exec.Command(path, "--version").Output()
	if err != nil || string(output) != "codex-cli "+version+"\n" {
		t.Fatal("state-upgrade fixture native version mismatch", err)
	}
}

func TestNativeWorkspaceReportingStateUpgrade(t *testing.T) {
	native := os.Getenv("LIVE_SWITCH_CODEX")
	previousNative := os.Getenv("LIVE_SWITCH_PREVIOUS_CODEX")
	nativeReportingRequireBinary(t, native, "0.177.3", "a7a026cc54e2270db709f2e2f4420eb62c3e2fc3000c077b3044127e49abcfd8")
	nativeReportingRequireBinary(t, previousNative, "0.175.0", "27c5550bc39d2f4a424cc5ab9220392c2e54bca4f0ebe56dc06b9fe802e87b59")
	t.Log("native state upgrade 0.175.0 -> 0.177.3")
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")
	profile := filepath.Join(root, "custom-profile")
	trace := filepath.Join(root, "host-reports.json")
	receipts := filepath.Join(root, "client-receipts")
	for _, dir := range []string{home, filepath.Join(profile, "bin"), receipts} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Use the production helper's exact argv for real /proc ownership checks.
	packageRoot := filepath.Join(root, "reporting-package")
	portalCommand := filepath.Join(packageRoot, "bin/workspace-portal")
	contractDir := filepath.Join(packageRoot, "share/workspace-portal")
	for _, dir := range []string{filepath.Dir(portalCommand), contractDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.Command("go", "build", "-mod=readonly", "-o", portalCommand, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build production reporting helper: %v %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(contractDir, "runtime-contract.json"), []byte(`{"workspaceReportingPolicy":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	// The long-lived reporting helper forwards calls through the selected profile.
	if err := os.Symlink(portalCommand, filepath.Join(profile, "bin/workspace-portal")); err != nil {
		t.Fatal(err)
	}
	// Exact test-only path quoting; no credentials or live host dispatch.
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' -test.run=^TestNativeReportingHelper$ -- '" + trace + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(profile, "bin/dev-session"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	sequence := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []map[string]any `json:"input"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, "bad fixture request", 400)
			return
		}
		text := ""
		toolOutput := false
		for _, item := range request.Input {
			if item["role"] == "user" {
				data, _ := json.Marshal(item["content"])
				text = string(data)
				toolOutput = false
			}
			if item["type"] == "function_call_output" {
				toolOutput = true
			}
		}
		mu.Lock()
		sequence++
		n := sequence
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(v any) { data, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", data) }
		id := fmt.Sprintf("report-fixture-%d", n)
		event(map[string]any{"type": "response.created", "response": map[string]any{"id": id}})
		if strings.Contains(text, "send-report") && !toolOutput {
			// Prompt embeds a stable UUID after send-report. The pinned native expects
			// namespace and unflattened name, matching real model-generated calls.
			start := strings.Index(text, "send-report ") + len("send-report ")
			messageID := text[start : start+32]
			arguments, _ := json.Marshal(map[string]string{"message": "native-model-report", "message_id": messageID})
			item := map[string]any{"type": "function_call", "id": id + "-tool", "call_id": id + "-call", "namespace": "mcp__team_reporting", "name": "report_to_lead", "arguments": string(arguments)}
			event(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item})
			event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
		} else {
			event(map[string]any{"type": "response.output_item.done", "item": map[string]any{"type": "message", "role": "assistant", "id": id + "-answer", "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": "report-fixture-complete"}}}})
		}
		event(map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}}})
	}))
	defer backend.Close()
	config := "model_provider=\"fixture\"\nmodel=\"gpt-5.5\"\napproval_policy=\"never\"\n[model_providers.fixture]\nname=\"Fixture\"\nwire_api=\"responses\"\nsupports_websockets=false\nenv_key=\"OPENAI_API_KEY\"\nbase_url=" + strconv.Quote(backend.URL+"/v1") + "\n"
	unrelatedInvocation := []string{binary, "-test.run=^TestNativeReportingHelper$", "--", "team-mcp", "--user-state-root", state, "--workspace", root, "--host-profile", profile}
	unrelatedArgs, _ := json.Marshal(unrelatedInvocation[1:])
	config += "[mcp_servers.unrelated]\ncommand=" + strconv.Quote(binary) + "\nargs=" + string(unrelatedArgs) + "\nenabled_tools=[\"report_to_lead\"]\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	socket := filepath.Join(root, "app.sock")
	log, err := os.Create(filepath.Join(root, "native.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	var daemon *exec.Cmd
	var client *codex.Client
	var commitBarrier *nativeReportingCommitBarrier
	var reportingArgv []string
	clientReceiptRoot := receipts
	newClient := func() *codex.Client {
		return codex.NewWithOptions(socket, codex.ClientOptions{
			PreserveThreadInstructionsOnResume: true,
			SubmissionDatabasePath:             filepath.Join(clientReceiptRoot, "submissions.sqlite"),
			SubmissionLedgerPath:               filepath.Join(clientReceiptRoot, "predecessor.json"),
		})
	}
	stop := func() {
		if commitBarrier != nil {
			commitBarrier.close()
			commitBarrier = nil
		}
		if client != nil {
			client.Close()
			client = nil
		}
		if daemon != nil {
			syscall.Kill(-daemon.Process.Pid, syscall.SIGTERM)
			daemon.Wait()
			daemon = nil
		}
	}
	defer stop()
	start := func(selectedNative, selectedHome string, reporting bool) {
		t.Helper()
		os.Remove(socket)
		argv := []string{}
		if reporting {
			launch := map[string]any{"command": portalCommand, "args": []string{"team-mcp", "--user-state-root", state, "--workspace", root, "--host-profile", profile}, "required": true, "enabled_tools": []string{"report_to_lead"}, "tools.report_to_lead.approval_mode": "approve"}
			// Only this owned subtree changes; the unowned fixture server survives.
			for _, key := range []string{"command", "args", "required", "enabled_tools", "tools.report_to_lead.approval_mode"} {
				data, _ := json.Marshal(launch[key])
				argv = append(argv, "-c", "mcp_servers.team_reporting."+key+"="+string(data))
			}
			reportingArgv = append([]string(nil), argv...)
		}
		argv = append(argv, "app-server", "--listen", "unix://"+socket)
		daemon = exec.CommandContext(ctx, selectedNative, argv...)
		daemon.Env = []string{"HOME=" + root, "CODEX_HOME=" + selectedHome, "PATH=" + os.Getenv("PATH"), "OPENAI_API_KEY=synthetic-only"}
		daemon.Dir = root
		daemon.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		daemon.Stdout = log
		daemon.Stderr = log
		if err := daemon.Start(); err != nil {
			t.Fatal(err)
		}
		for {
			if info, err := os.Stat(socket); err == nil && info.Mode()&os.ModeSocket != 0 {
				break
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(20 * time.Millisecond)
		}
		client = newClient()
		barrier, err := newNativeReportingCommitBarrier(ctx, socket)
		if err != nil {
			t.Fatal(err)
		}
		commitBarrier = barrier
	}
	start(previousNative, home, false)
	settings := codex.ThreadSettings{Model: "gpt-5.5", ModelProvider: "fixture", ReasoningEffort: "low", CollaborationMode: "default", Policy: codex.ThreadPolicy{Sandbox: "read-only"}}
	resumeSettings := codex.ThreadSettings{Policy: settings.Policy}
	store, err := teamruntime.NewStore(state, root)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(id, text string) {
		t.Helper()
		arm, err := commitBarrier.arm(id)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if err := client.Request(ctx, "turn/start", map[string]any{"threadId": id, "input": []any{map[string]any{"type": "text", "text": text}}, "model": "gpt-5.5", "effort": "low"}, &result); err != nil {
			t.Fatal(err)
		}
		if err := commitBarrier.awaitCommittedTurn(ctx, client, arm, result.Turn.ID, text, "", nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	requirePredecessor := func(predecessor nativeReportingPredecessor) {
		t.Helper()
		var response struct {
			Thread struct {
				ID, Cwd, Model, ModelProvider, ReasoningEffort string
				ProjectID                                      *string `json:"projectId"`
				Path                                           *string `json:"path"`
			} `json:"thread"`
		}
		if err := client.Request(ctx, "thread/read", map[string]any{"threadId": predecessor.id, "excludeTurns": true}, &response); err != nil {
			t.Fatal(err)
		}
		thread := response.Thread
		if thread.ID != predecessor.id || thread.Cwd != root || thread.ProjectID == nil || *thread.ProjectID != predecessor.project ||
			thread.Model != predecessor.settings.Model || thread.ModelProvider != predecessor.settings.ModelProvider ||
			thread.ReasoningEffort != predecessor.settings.ReasoningEffort {
			t.Fatalf("saved predecessor identity/settings changed: %+v want %+v", thread, predecessor)
		}
		project, err := client.ReadProject(ctx, predecessor.project)
		if err != nil || project.ID != predecessor.project {
			t.Fatalf("saved predecessor project changed: %+v %v", project, err)
		}
		saved, err := client.ReadThreadSettings(ctx, predecessor.id)
		if err != nil || saved.Model != predecessor.settings.Model || saved.ReasoningEffort != predecessor.settings.ReasoningEffort {
			t.Fatalf("saved predecessor thread settings changed: %+v %v", saved, err)
		}
		if response.Thread.Path == nil {
			t.Fatal("saved predecessor has no rollout path")
		}
		mode, err := nativeReportingSavedCollaborationMode(*response.Thread.Path)
		if err != nil || mode != predecessor.settings.CollaborationMode {
			t.Fatalf("saved predecessor collaboration mode = %q, want %q: %v", mode, predecessor.settings.CollaborationMode, err)
		}
		if err := nativeReportingRequireSavedPredecessor(ctx, client, predecessor.id, predecessor); err != nil {
			t.Fatal(err)
		}
		receipt, found, err := client.ReconcileSend(ctx, predecessor.id, predecessor.text, predecessor.receipt.ClientUserMessageID, "")
		if err != nil || !found || receipt != predecessor.receipt {
			t.Fatalf("saved predecessor receipt changed: %+v want %+v found=%v: %v", receipt, predecessor.receipt, found, err)
		}
	}
	newPredecessor := func(label, text string) nativeReportingPredecessor {
		t.Helper()
		predecessor, err := nativeReportingNewPredecessor(ctx, client, commitBarrier, root, settings, label, text)
		if err != nil {
			t.Fatal(err)
		}
		requirePredecessor(predecessor)
		return predecessor
	}
	predecessors := []nativeReportingPredecessor{
		newPredecessor("member-zero", "distinct predecessor history zero"),
		newPredecessor("member-one", "distinct predecessor history one"),
		newPredecessor("held", "distinct predecessor history held"),
	}
	ids := []string{predecessors[0].id, predecessors[1].id}
	heldID := predecessors[2].id
	var ignored any
	if err := client.Request(ctx, "thread/unsubscribe", map[string]any{"threadId": heldID}, &ignored); err != nil {
		t.Fatal(err)
	}
	for {
		loaded, err := client.LoadedThreadIDs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, id := range loaded {
			found = found || id == heldID
		}
		if !found {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(20 * time.Millisecond)
	}
	heldQueue := make([]codex.QueueEntry, 0, 2)
	for i, text := range []string{"held upgrade request first", "held upgrade request second"} {
		entry, err := client.Queue(ctx, heldID, text, fmt.Sprintf("native-reporting-held-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		heldQueue = append(heldQueue, entry)
	}
	requireHeldQueue := func() {
		t.Helper()
		queue, err := client.ListQueue(ctx, heldID)
		if err != nil || !reflect.DeepEqual(queue, heldQueue) {
			t.Fatalf("held queue identity/order changed: %+v want %+v: %v", queue, heldQueue, err)
		}
		loaded, err := client.LoadedThreadIDs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range loaded {
			if id == heldID {
				t.Fatalf("held queue thread was loaded: %v", loaded)
			}
		}
	}
	requireFork := func(id string, parent nativeReportingPredecessor) {
		t.Helper()
		metadata, err := client.ReadThreadMetadata(ctx, id, true)
		if err != nil {
			t.Fatal(err)
		}
		if metadata.ID != id || metadata.Cwd != root || metadata.ForkedFromID != parent.id {
			t.Fatalf("fork identity/history parent changed: %+v", metadata)
		}
		var response struct {
			Thread struct {
				Model, ModelProvider, ReasoningEffort string
				Path                                  *string `json:"path"`
			} `json:"thread"`
		}
		if err := client.Request(ctx, "thread/read", map[string]any{"threadId": id, "excludeTurns": true}, &response); err != nil {
			t.Fatal(err)
		}
		if response.Thread.Model != parent.settings.Model || response.Thread.ModelProvider != parent.settings.ModelProvider || response.Thread.ReasoningEffort != parent.settings.ReasoningEffort {
			t.Fatalf("fork did not retain predecessor settings: %+v", response.Thread)
		}
		if response.Thread.Path == nil {
			t.Fatal("fork has no saved rollout path")
		}
		if err := nativeReportingRequireSavedForkSettings(*response.Thread.Path, id, parent.settings); err != nil {
			t.Fatalf("fork child-owned saved settings: %v", err)
		}
		if err := nativeReportingRequireSavedPredecessor(ctx, client, id, parent); err != nil {
			t.Fatal(err)
		}
	}
	requireHeldQueue()
	// Warm members were materialized before the reporting server existed.
	for i, id := range ids {
		slug := fmt.Sprintf("session-%d", i)
		dir := filepath.Join(root, "work", slug)
		os.MkdirAll(dir, 0700)
		os.WriteFile(filepath.Join(dir, "portal.yml"), []byte(fmt.Sprintf("schema: 1\nslug: %s\ncodex:\n  thread_id: lead-%d\n", slug, i)), 0600)
		os.WriteFile(filepath.Join(dir, "state.md"), []byte("---\nlifecycle: active\n---\n"), 0600)
		os.WriteFile(filepath.Join(dir, "plan.md"), []byte("fixture\n"), 0600)
		_, err := store.Update(ctx, slug, fmt.Sprintf("lead-%d", i), true, func(r *teamruntime.Roster) error {
			r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", State: "ready", Thread: id, AddedAt: time.Now().UTC(), Behavior: "implementer", Access: "workspace_write"}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	stop()
	start(native, home, true)
	for _, predecessor := range predecessors {
		requirePredecessor(predecessor)
	}
	requireHeldQueue()
	for _, id := range ids {
		if _, err := client.ResumeThreadWithSettings(ctx, id, root, map[string]string{}, resumeSettings); err != nil {
			t.Fatal(err)
		}
	}
	var inventory map[string]any
	if err := client.Request(ctx, "mcpServerStatus/list", map[string]any{"threadId": ids[0]}, &inventory); err != nil {
		t.Fatal(err)
	}
	inventoryJSON, _ := json.Marshal(inventory)
	if !bytes.Contains(inventoryJSON, []byte(`"name":"team_reporting"`)) || !bytes.Contains(inventoryJSON, []byte(`"name":"unrelated"`)) {
		t.Fatalf("MCP startup replaced unrelated servers: %s", inventoryJSON)
	}

	for i, id := range ids {
		seed(id, "send-report "+strings.Repeat(strconv.Itoa(i+1), 32))
	}
	check := func(count int) {
		t.Helper()
		data, err := os.ReadFile(trace)
		if err != nil {
			body, _ := os.ReadFile(log.Name())
			t.Fatalf("no actual host report: %v %s", err, body)
		}
		var rows map[string]map[string]string
		if json.Unmarshal(data, &rows) != nil || len(rows) != count {
			t.Fatalf("host reports %s", data)
		}
		for i, id := range ids {
			key := strings.Repeat(strconv.Itoa(i+1), 32)
			if rows[key]["thread"] != id || rows[key]["slug"] != fmt.Sprintf("session-%d", i) {
				t.Fatalf("wrong native routing %s", data)
			}
		}
	}
	check(2)
	assertRestartOwnership := func() {
		t.Helper()
		argv, _ := json.Marshal(reportingArgv)
		unrelatedArgv, _ := json.Marshal(unrelatedInvocation)
		guard := exec.CommandContext(ctx, "ruby", "../../../test/fixtures/native_reporting_restart_guard.rb",
			"../../../libexec/workspace-host", root, state, profile, packageRoot, native,
			strconv.Itoa(daemon.Process.Pid), string(argv), string(unrelatedArgv))
		if output, err := guard.CombinedOutput(); err != nil {
			t.Fatalf("real provider restart ownership: %v %s", err, output)
		} else {
			t.Logf("%s", bytes.TrimSpace(output))
		}
	}
	assertRestartOwnership()
	// A forged _meta is overwritten by native; duplicate ID gets the same receipt
	// and does not produce another host message. Reconnect resumes a warm member.
	client.Close()
	client = newClient()
	for _, predecessor := range predecessors {
		requirePredecessor(predecessor)
	}
	requireHeldQueue()
	for i, id := range ids {
		if _, err := client.ResumeThreadWithSettings(ctx, id, root, map[string]string{}, resumeSettings); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := client.Request(ctx, "mcpServer/tool/call", map[string]any{"threadId": id, "server": "team_reporting", "tool": "report_to_lead", "arguments": map[string]string{"message": "native-model-report", "message_id": strings.Repeat(strconv.Itoa(i+1), 32)}, "_meta": map[string]string{"threadId": "forged-thread"}}, &result); err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(result)
		if !bytes.Contains(encoded, []byte("fixture-lead-turn")) {
			t.Fatalf("retry receipt %s", encoded)
		}
	}
	check(2)
	stop()
	start(native, home, true)
	for _, predecessor := range predecessors {
		requirePredecessor(predecessor)
	}
	requireHeldQueue()
	for i, id := range ids {
		if _, err := client.ResumeThreadWithSettings(ctx, id, root, map[string]string{}, resumeSettings); err != nil {
			t.Fatal(err)
		}
		seed(id, "send-report "+strings.Repeat(strconv.Itoa(i+1), 32))
	}
	check(2)
	assertRestartOwnership()
	// A new thread and a native fork obtain the same daemon-start tool without
	// adding anything through resume. Their independent saved roster is unchanged.
	fresh, err := client.StartThreadWithSettings(ctx, root, map[string]string{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	fork, err := nativeReportingForkThread(ctx, client, predecessors[0], root, map[string]string{}, settings.Policy)
	if err != nil {
		t.Fatal(err)
	}
	requireFork(fork, predecessors[0])
	for i, id := range []string{fresh, fork} {
		slug := fmt.Sprintf("new-%d", i)
		dir := filepath.Join(root, "work", slug)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{"portal.yml": fmt.Sprintf("schema: 1\nslug: %s\ncodex:\n  thread_id: new-lead-%d\n", slug, i), "state.md": "---\nlifecycle: active\n---\n", "plan.md": "new fixture\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		roster, err := store.Update(ctx, slug, fmt.Sprintf("new-lead-%d", i), true, func(r *teamruntime.Roster) error {
			r.Members = []teamruntime.Member{{Address: "implementer0", Role: "implementer", State: "ready", Thread: id, AddedAt: time.Now().UTC(), Behavior: "implementer", Access: "workspace_write"}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		before, _ := json.Marshal(roster)
		seed(id, "send-report "+strings.Repeat(strconv.Itoa(i+3), 32))
		after, err := store.Load(slug, roster.RootThreadID)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(after)
		if !bytes.Equal(before, encoded) {
			t.Fatal("report changed saved roster/settings")
		}
	}
	check(4)
	// Prove the fork, predecessor receipts/history/settings and held queue again
	// after a second 0.177.3 process start, before supplying any saved settings.
	stop()
	start(native, home, true)
	for _, predecessor := range predecessors {
		requirePredecessor(predecessor)
	}
	requireHeldQueue()
	requireFork(fork, predecessors[0])

	// An old-reader probe uses a full disposable snapshot. It can establish
	// readability only; the upgraded writer's home is never reopened by 0.175.0.
	stop()
	readerHome := filepath.Join(root, "old-reader-snapshot")
	if err := os.Mkdir(readerHome, 0700); err != nil {
		t.Fatal(err)
	}
	copySnapshot := exec.Command("cp", "-a", home+"/.", readerHome)
	if output, err := copySnapshot.CombinedOutput(); err != nil {
		t.Fatalf("copy full old-reader snapshot: %v %s", err, output)
	}
	readerReceipts := filepath.Join(root, "old-reader-client-receipts")
	if err := os.Mkdir(readerReceipts, 0700); err != nil {
		t.Fatal(err)
	}
	copyReceipts := exec.Command("cp", "-a", receipts+"/.", readerReceipts)
	if output, err := copyReceipts.CombinedOutput(); err != nil {
		t.Fatalf("copy full old-reader client receipt snapshot: %v %s", err, output)
	}
	clientReceiptRoot = readerReceipts
	start(previousNative, readerHome, false)
	if _, err := client.ResumeThreadWithSettings(ctx, ids[0], root, map[string]string{}, resumeSettings); err != nil {
		t.Fatal("retained 0.175.0 reader could not resume the upgraded snapshot", err)
	}
	if state, err := client.ReadTurnState(ctx, ids[0]); err != nil || state.Status == "" {
		t.Fatal("retained 0.175.0 reader could not read the upgraded snapshot", state, err)
	}
	stop()
}
