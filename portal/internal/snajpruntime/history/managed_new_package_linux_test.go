//go:build snajpagent_managed_new_package

package history

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	snajpstop "github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"golang.org/x/sys/unix"
)

const (
	packageInitialID   = "ab200000000000000000000000000001"
	packageActiveKey   = "synthetic-package-gateway-active"
	packageSpareKey    = "synthetic-package-gateway-spare"
	packageQuestion    = "question " + packageActiveKey + " then " + packageSpareKey
	packageAnswer      = "answer " + packageActiveKey + " then " + packageSpareKey
	packageMaskedPair  = " <redacted:secret> then <redacted:secret>"
	packageProofPassed = "managed New protected page package proof passed"
)

// TestManagedNewPackageProtectedPage qualifies the actual protected helper
// exchange on the same installed link used by the independent PTY launch test.
// The builder has an original live writer, but no installed service cgroup.
func TestManagedNewPackageProtectedPage(t *testing.T) {
	binary := os.Getenv("SNAJP_PACKAGE_BINARY")
	python := os.Getenv("SNAJP_PACKAGE_PYTHON")
	script := os.Getenv("SNAJP_PACKAGE_SCRIPT")
	for _, path := range []string{binary, python, script} {
		if !canonicalPath(path) {
			t.Fatal("package probe requires exact absolute fixture paths")
		}
	}

	root, err := os.MkdirTemp("/tmp", "snajp-page.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	defer cancel()
	var calls, responses atomic.Int32
	gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 {
			http.Error(w, "extra fixture request", http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" ||
			r.Header.Get("Authorization") != "Bearer "+packageActiveKey {
			t.Error("initial fixture request did not use the expected Responses endpoint and synthetic key")
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		var request struct {
			Input []struct {
				Role    string
				Content json.RawMessage
			}
			Previous json.RawMessage `json:"previous_response_id"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&request) != nil ||
			len(request.Previous) != 0 || len(request.Input) == 0 {
			t.Error("initial fixture request did not contain fresh Responses input")
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		// Native host-generated context can follow the original user input.
		matches := 0
		for _, input := range request.Input {
			var prompt string
			if input.Role == "user" && json.Unmarshal(input.Content, &prompt) == nil && prompt == packageQuestion {
				matches++
			}
		}
		if matches != 1 {
			t.Error("initial fixture request must carry the original user input exactly once")
			http.Error(w, "wrong fixture input", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Connection", "close")
		_, err := fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n",
			`{"type":"response.created","response":{"id":"package-response","status":"in_progress","output":[]}}`,
			fmt.Sprintf(`{"type":"response.completed","response":{"id":"package-response","status":"completed","output":[{"id":"message","type":"message","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":%q,"annotations":[]}]}]}}`, packageAnswer))
		if err == nil {
			responses.Add(1)
		}
	}))
	gateway.Config.ReadTimeout = 5 * time.Second
	gateway.Config.WriteTimeout = 5 * time.Second
	gateway.Start()
	defer gateway.Close()

	port := strconv.Itoa(gateway.Listener.Addr().(*net.TCPAddr).Port)
	owner, stop := startPackageOwner(t, ctx, root, binary, python, script, port)
	defer stop()
	dotdir := filepath.Join(root, "page", "state")
	directory := filepath.Join(dotdir, "sessions", owner.SessionID)
	baseline, err := ownerlaunch.ObserveState(ctx, dotdir, binary, owner)
	if err != nil || baseline.Active || baseline.Provider != "codex-lb" {
		t.Fatalf("observe original idle package writer: %v", err)
	}
	client, peer, err := sessionview.DialWithPeer(ctx, filepath.Join(directory, "view.sock"),
		sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if peer.PID != owner.PID {
		t.Fatal("first input peer differs from the original owner")
	}
	controller, err := client.AcquireController(ctx)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := client.Submit(ctx, controller, packageInitialID, packageQuestion)
	if err == nil && receipt.Status == sessionview.Pending {
		receipt, err = client.AwaitReceipt(ctx, packageInitialID)
	}
	if err != nil || receipt.Status != sessionview.Committed || receipt.RequestID != packageInitialID ||
		receipt.Event != "input_received" || receipt.Sequence <= baseline.Sequence {
		t.Fatalf("exact first input did not commit: %v (%s)", err, receipt.Status)
	}
	var finished sessionview.State
	for {
		finished, err = client.NextState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The ordinary terminal turn has at least start, response and close.
		// Only the helper can establish whether the optional proof exists.
		if !finished.Active && finished.Sequence >= receipt.Sequence+3 {
			break
		}
	}

	if calls.Load() != 1 || responses.Load() != 1 {
		t.Fatal("original turn did not receive exactly one successful loopback Responses request")
	}
	verifyPackageProtectedPage(t, ctx, binary, dotdir, directory, owner, receipt, finished)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	stop()
	if calls.Load() != 1 || responses.Load() != 1 {
		t.Fatal("package probe requires exactly one successful loopback Responses request")
	}
	fmt.Println(packageProofPassed)
}

func startPackageOwner(t *testing.T, ctx context.Context, root, binary, python, script, port string) (ownerlaunch.Owner, func()) {
	t.Helper()
	wire := sha256.Sum256([]byte(packageQuestion))
	commitment := sha256.Sum256([]byte(fmt.Sprintf("%s%x", packageInitialID, wire)))
	return startPackageProbeOwner(t, ctx, root, binary, python, script, "--first-page", port, fmt.Sprintf("%x", commitment))
}

func startPackageProbeOwner(t *testing.T, ctx context.Context, root, binary, python, script string, args ...string) (ownerlaunch.Owner, func()) {
	t.Helper()
	cmd := exec.CommandContext(ctx, python, append([]string{script, binary}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{
		"HOME=" + root, "TMPDIR=" + root, "LC_ALL=C.UTF-8", "LOCALE_ARCHIVE=" + os.Getenv("LOCALE_ARCHIVE"),
		"NO_PROXY=127.0.0.1", "ALL_PROXY=http://127.0.0.1:1",
		"SNAJP_PROBE_SYNTHETIC_KEY=" + packageActiveKey, "SNAJP_PROBE_SYNTHETIC_SPARE=" + packageSpareKey,
	}
	// Let the Python fixture reap its native child even when the probe fails.
	cmd.Cancel = func() error { return cmd.Process.Signal(unix.SIGTERM) }
	cmd.WaitDelay = 8 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("managed New fixture shutdown: %v", err)
		}
	})
	t.Cleanup(stop)
	var owner ownerlaunch.Owner
	if err := json.NewDecoder(io.LimitReader(stdout, 1024)).Decode(&owner); err != nil {
		t.Fatalf("read native fixture identity: %v", err)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	owner.BootID = strings.TrimSpace(string(boot))
	return owner, stop
}

func verifyPackageProtectedPage(t *testing.T, ctx context.Context, binary, dotdir, path string,
	owner ownerlaunch.Owner, initial sessionview.Receipt, bound sessionview.State) {
	t.Helper()
	directory, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	fd, err := unix.Openat(int(directory.Fd()), "journal.bin", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	journal := os.NewFile(uintptr(fd), "fixture journal")
	defer journal.Close()

	// Do not fabricate a production JournalPin. This fixture owns the native
	// process and proves the reader's actual opened source and live writer.
	var dirStat, logStat unix.Stat_t
	if err := unix.Fstat(int(directory.Fd()), &dirStat); err != nil {
		t.Fatal(err)
	}
	if err := unix.Fstat(fd, &logStat); err != nil {
		t.Fatal(err)
	}
	if dirStat.Uid != uint32(os.Geteuid()) || logStat.Uid != dirStat.Uid ||
		dirStat.Mode&unix.S_IFMT != unix.S_IFDIR || logStat.Mode&unix.S_IFMT != unix.S_IFREG ||
		dirStat.Mode&0o077 != 0 || logStat.Mode&0o077 != 0 || bound.End > protectedBoundBytes {
		t.Fatal("invalid private fixture file or bound")
	}
	identity := func(stat unix.Stat_t) ownerlaunch.JournalFileID {
		return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
	}
	check := func() {
		t.Helper()
		state, err := ownerlaunch.ObserveState(ctx, dotdir, binary, owner)
		if err != nil || state.Active || state.Sequence != bound.Sequence ||
			state.End != bound.End || state.SHA256 != bound.SHA256 {
			t.Fatalf("protected read lost the original idle journal boundary: %v", err)
		}
		var dirName, logName unix.Stat_t
		if unix.Lstat(path, &dirName) != nil ||
			unix.Fstatat(int(directory.Fd()), "journal.bin", &logName, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			identity(dirName) != identity(dirStat) || identity(logName) != identity(logStat) ||
			logName.Size != int64(bound.End) {
			t.Fatal("protected read lost the open journal names or exact length")
		}
	}
	digest := func() []byte {
		t.Helper()
		sum := sha256.New()
		if n, err := io.Copy(sum, io.NewSectionReader(journal, 0, int64(bound.End))); err != nil || uint64(n) != bound.End {
			t.Fatalf("read exact retained journal bytes: %v", err)
		}
		return sum.Sum(nil)
	}
	ref := agentbackend.ConversationRef{Backend: "snajpagent", NativeID: owner.SessionID,
		Session: agentbackend.SessionRef{Workspace: dotdir, Slug: "synthetic-package-new", Incarnation: strings.Repeat("a", 64)},
		Member:  "lead", Incarnation: strings.Repeat("b", 64)}
	scope := protectedScope{
		source: ownerlaunch.JournalSnapshot{
			Dotdir: dotdir, Executable: binary, Owner: owner, Directory: identity(dirStat), Journal: identity(logStat),
			Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
		},
		initial: protectedInitial{Sequence: initial.Sequence, ID: initial.RequestID},
	}
	pool := NewHelperPool()
	defer pool.Close()
	source, err := pool.protectedSource(ref, "package-probe", scope)
	if err != nil {
		t.Fatal(err)
	}
	check()
	before := digest()
	first, err := source.readProtected(ctx)
	if err != nil || first.Target != ref || first.Watermark != scope.watermark() ||
		first.More || first.NextBefore != 0 || len(first.Rows) != 2 {
		t.Fatalf("protected helper did not return the exact complete page: %v", err)
	}
	user, assistant := first.Rows[0], first.Rows[1]
	if user.Role != "user" || user.ID != fmt.Sprintf("event/%d/input_received", initial.Sequence) ||
		user.Text != "question"+packageMaskedPair || assistant.Role != "assistant" ||
		len(assistant.ID) != 34 || !strings.HasSuffix(assistant.ID, "/0") ||
		assistant.Text != "answer"+packageMaskedPair || !lowerHex(user.TurnID, 32) || user.TurnID != assistant.TurnID {
		t.Fatal("protected helper rows differ from the expected masked first turn")
	}
	check()
	second, err := source.readProtected(ctx)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("protected helper repeated read differs: %v", err)
	}
	check()
	if !reflect.DeepEqual(before, digest()) {
		t.Fatal("protected helper changed native journal bytes")
	}
}

// TestManagedNewPackageGatewayTurns qualifies the paging and conditional input
// protocols on the same live package writer. Installed cgroup admission is
// separately proved by the guest.
func TestManagedNewPackageGatewayTurns(t *testing.T) {
	binary := os.Getenv("SNAJP_PACKAGE_BINARY")
	python := os.Getenv("SNAJP_PACKAGE_PYTHON")
	script := os.Getenv("SNAJP_PACKAGE_SCRIPT")
	for _, path := range []string{binary, python, script} {
		if !canonicalPath(path) {
			t.Fatal("package probe requires exact absolute fixture paths")
		}
	}
	root, err := os.MkdirTemp("/tmp", "snajp-turns.")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	defer cancel()

	prompts := []string{"question", "second question", "third question"}
	answers := []string{"answer", "second answer", "third answer"}
	tail := " " + packageActiveKey + " then " + packageSpareKey
	var calls, responses atomic.Int32
	gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := int(calls.Add(1)) - 1
		var request struct {
			Model     string
			Reasoning struct{ Effort string }
			Input     []struct {
				Role    string
				Content json.RawMessage
			}
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		if index >= len(prompts) || r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/responses" ||
			!reflect.DeepEqual(r.Header.Values("Authorization"), []string{"Bearer " + packageActiveKey}) ||
			decoder.Decode(&request) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
			request.Model != "host-model" || request.Reasoning.Effort != "medium" {
			t.Error("unexpected gateway request for the frozen fixture model and effort")
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		matches := 0
		for _, input := range request.Input {
			var prompt string
			if input.Role == "user" && json.Unmarshal(input.Content, &prompt) == nil && prompt == prompts[index]+tail {
				matches++
			}
		}
		if matches != 1 {
			t.Error("gateway request did not carry its exact new prompt once")
			http.Error(w, "wrong fixture input", http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("package-response-%d", index+1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Connection", "close")
		_, err := fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n",
			fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"status":"in_progress","output":[]}}`, id),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","output":[{"id":%q,"type":"message","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":%q,"annotations":[]}]}]}}`, id, id+"-message", answers[index]+tail))
		if err == nil {
			responses.Add(1)
		}
	}))
	gateway.Config.ReadTimeout = 5 * time.Second
	gateway.Config.WriteTimeout = 5 * time.Second
	gateway.Start()
	defer gateway.Close()

	port := strconv.Itoa(gateway.Listener.Addr().(*net.TCPAddr).Port)
	owner, stop := startPackageOwner(t, ctx, root, binary, python, script, port)
	defer stop()
	dotdir := filepath.Join(root, "page", "state")
	directory := filepath.Join(dotdir, "sessions", owner.SessionID)
	identity := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	connect := func() *sessionview.Client {
		t.Helper()
		client, peer, err := sessionview.DialWithPeer(ctx, filepath.Join(directory, "view.sock"), identity)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		if peer.PID != owner.PID || peer.UID != uint32(os.Geteuid()) {
			t.Fatal("package client did not reach the original owner")
		}
		return client
	}
	observer := connect()
	defer observer.Close()
	bound, err := ownerlaunch.ObserveState(ctx, dotdir, binary, owner)
	if err != nil || !packageGatewayIdle(bound) {
		t.Fatalf("original gateway writer did not reach the initial idle state: %v", err)
	}

	pool := newHelperPool(1, defaultHelperTimeout)
	defer pool.Close()
	var initial sessionview.Receipt
	var rows []Row
	var slot *helperSlot
	var generation uint64
	var receipts []sessionview.DirectReceipt
	for i, prompt := range prompts {
		writer := connect()
		controller, err := writer.AcquireController(ctx)
		if err != nil || controller.Generation <= generation {
			t.Fatalf("gateway turn %d did not obtain a fresh controller: %v", i+1, err)
		}
		generation = controller.Generation
		current, err := ownerlaunch.ObserveState(ctx, dotdir, binary, owner)
		if err != nil || current != bound {
			t.Fatalf("gateway turn %d lost the previous idle boundary: %v", i+1, err)
		}
		text := prompt + tail
		var sequence uint64
		if i == 0 {
			receipt, err := writer.Submit(ctx, controller, packageInitialID, text)
			if err == nil && receipt.Status == sessionview.Pending {
				receipt, err = writer.AwaitReceipt(ctx, packageInitialID)
			}
			if err != nil || receipt.Status != sessionview.Committed || receipt.RequestID != packageInitialID ||
				receipt.Event != "input_received" || receipt.Sequence <= bound.Sequence {
				t.Fatalf("original gateway input did not commit: %v", err)
			}
			sequence = receipt.Sequence
			initial = receipt
		} else {
			request, err := sessionview.NewDirectRequest(identity, fmt.Sprintf("ab21%028x", i), controller.Generation,
				sessionview.DirectWatermark{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}, text)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := writer.SubmitDirect(ctx, controller, request, text)
			if err == nil && receipt.Status == sessionview.Pending && receipt.ScopedFor(request) {
				receipt, err = writer.AwaitDirectReceipt(ctx, request)
			}
			if err != nil || receipt.Status != sessionview.Committed || !receipt.ScopedFor(request) {
				t.Fatalf("conditional gateway input %d did not commit at the exact next sequence: %v", i, err)
			}
			sequence = receipt.Sequence
			receipts = append(receipts, receipt)
		}

		for {
			bound, err = observer.NextState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if packageGatewayIdle(bound) && bound.Sequence >= sequence+3 {
				break
			}
		}
		if err := writer.Detach(ctx, controller); err != nil {
			t.Fatal(err)
		}
		page, sourceSlot := readPackageGatewayPage(t, ctx, pool, binary, dotdir, directory, owner, initial, bound, receipts, observer, false)
		if sourceSlot == nil || (slot != nil && sourceSlot != slot) ||
			len(page.Rows) != 2*(i+1) || (i > 0 && !reflect.DeepEqual(rows, page.Rows[:2*i])) {
			t.Fatalf("gateway page %d did not preserve the warm helper and exact masked overlap", i+1)
		}
		slot, rows = sourceSlot, page.Rows
		user, assistant := rows[2*i], rows[2*i+1]
		if user.Role != "user" || user.ID != fmt.Sprintf("event/%d/input_received", sequence) ||
			user.Text != prompt+packageMaskedPair || assistant.Role != "assistant" ||
			len(assistant.ID) != 34 || !strings.HasSuffix(assistant.ID, "/0") ||
			assistant.Text != answers[i]+packageMaskedPair || !lowerHex(user.TurnID, 32) || user.TurnID != assistant.TurnID {
			t.Fatalf("gateway page %d did not project the exact masked pair", i+1)
		}
		if calls.Load() != int32(i+1) || responses.Load() != int32(i+1) {
			t.Fatalf("gateway page %d changed the exact loopback response budget", i+1)
		}
		t.Logf("gateway turn %d: input=%d idle=%d journal bytes=%d masked rows=%d",
			i+1, sequence, bound.Sequence, bound.End, len(rows))
	}
	pool.Close()
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	stop()
	if calls.Load() != 3 || responses.Load() != 3 {
		t.Fatal("gateway turns probe requires exactly three loopback responses")
	}
	fmt.Println("gateway turns package proof passed")
}

func packageGatewayIdle(state sessionview.State) bool {
	return !state.Active && state.ManagedNewOffV1 && state.Provider == "codex-lb" &&
		state.Model == "host-model" && state.Effort == "medium" && state.ActiveGoals.ActiveGoalCount == 0
}

func readPackageGatewayPage(t *testing.T, ctx context.Context, pool *HelperPool, binary, dotdir, path string,
	owner ownerlaunch.Owner, initial sessionview.Receipt, bound sessionview.State, receipts []sessionview.DirectReceipt,
	observer *sessionview.Client, turns bool) (NativePage, *helperSlot) {
	t.Helper()
	directory, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	fd, err := unix.Openat(int(directory.Fd()), "journal.bin", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	journal := os.NewFile(uintptr(fd), "fixture gateway journal")
	defer journal.Close()

	var dirStat, logStat unix.Stat_t
	if unix.Fstat(int(directory.Fd()), &dirStat) != nil || unix.Fstat(fd, &logStat) != nil ||
		dirStat.Uid != uint32(os.Geteuid()) || logStat.Uid != dirStat.Uid ||
		dirStat.Mode&unix.S_IFMT != unix.S_IFDIR || logStat.Mode&unix.S_IFMT != unix.S_IFREG ||
		dirStat.Mode&0o077 != 0 || logStat.Mode&0o077 != 0 || bound.End > protectedBoundBytes {
		t.Fatal("invalid private gateway fixture file or bound")
	}
	fileID := func(stat unix.Stat_t) ownerlaunch.JournalFileID {
		return ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
	}
	check := func(ctx context.Context) error {
		current, err := ownerlaunch.ObserveState(ctx, dotdir, binary, owner)
		if err != nil || current != bound {
			return ErrSourceLost
		}
		var dirName, logName unix.Stat_t
		if unix.Lstat(path, &dirName) != nil ||
			unix.Fstatat(int(directory.Fd()), "journal.bin", &logName, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			fileID(dirName) != fileID(dirStat) || fileID(logName) != fileID(logStat) ||
			dirName.Mode != dirStat.Mode || logName.Mode != logStat.Mode ||
			dirName.Uid != dirStat.Uid || logName.Uid != logStat.Uid || logName.Size != int64(bound.End) {
			return ErrSourceLost
		}
		return nil
	}
	digest := func() []byte {
		t.Helper()
		sum := sha256.New()
		if n, err := io.Copy(sum, io.NewSectionReader(journal, 0, int64(bound.End))); err != nil || uint64(n) != bound.End {
			t.Fatalf("read exact gateway journal bytes: %v", err)
		}
		return sum.Sum(nil)
	}
	ref := agentbackend.ConversationRef{Backend: "snajpagent", NativeID: owner.SessionID,
		Session: agentbackend.SessionRef{Workspace: dotdir, Slug: "synthetic-package-new", Incarnation: strings.Repeat("a", 64)},
		Member:  "lead", Incarnation: strings.Repeat("b", 64)}
	scope := protectedScope{
		source: ownerlaunch.JournalSnapshot{
			Dotdir: dotdir, Executable: binary, Owner: owner, Directory: fileID(dirStat), Journal: fileID(logStat),
			Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256,
		},
		initial: protectedInitial{initial.Sequence, initial.RequestID}, paging: true, turns: turns,
	}
	source, err := pool.protectedSource(ref, "gateway-turns-probe", scope)
	if err != nil {
		t.Fatal(err)
	}
	rechecks := 0
	source.checkPagingPin = func(ctx context.Context) error {
		rechecks++
		return check(ctx)
	}
	before := digest()
	page, err := source.readProtectedPaging(ctx, PageRequest{Target: ref, Watermark: scope.watermark(), Before: bound.Sequence + 1})
	if err != nil || rechecks != 2 || page.Target != ref ||
		page.Watermark != scope.watermark() || page.More || page.NextBefore != 0 {
		t.Fatalf("protected gateway helper did not return the exact complete page: %v", err)
	}
	if got, err := observer.LookupReceipt(ctx, initial.RequestID); err != nil || got != initial {
		t.Fatalf("passive lookup did not prove the original New receipt: %v", err)
	}
	for _, want := range receipts {
		got, err := observer.LookupDirectReceipt(ctx, want.Request)
		if err != nil || got != want {
			t.Fatalf("passive lookup did not prove the original scoped receipt: %v", err)
		}
	}
	stopTarget := snajpstop.Target{
		Execution:    agentbackend.ExecutionHandle{Conversation: ref, Generation: owner.InstanceID},
		OriginalRoot: owner.SessionID, BindingRevision: 3, Owner: owner,
	}
	stopBound := snajpstop.Bound{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
	duplicate := func(file *os.File, name string) (*os.File, error) {
		fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return nil, err
		}
		return os.NewFile(uintptr(fd), name), nil
	}
	evidence := snajpstop.EvidenceReader{
		Admit: func(ctx context.Context, target snajpstop.Target) (snajpstop.EvidenceSource, error) {
			if target != stopTarget || check(ctx) != nil {
				return snajpstop.EvidenceSource{}, snajpstop.ErrHeld
			}
			dirCopy, err := duplicate(directory, "fixture gateway evidence directory")
			if err != nil {
				return snajpstop.EvidenceSource{}, err
			}
			journalCopy, err := duplicate(journal, "fixture gateway evidence journal")
			if err != nil {
				dirCopy.Close()
				return snajpstop.EvidenceSource{}, err
			}
			live := bound
			return snajpstop.EvidenceSource{Target: target, Dotdir: dotdir, Executable: binary,
				Directory: dirCopy, Journal: journalCopy, Live: &live, Recheck: check}, nil
		},
		VerifyHelper: func(_ context.Context, executable string) error {
			if executable != binary {
				return snajpstop.ErrHeld
			}
			return nil
		},
	}
	if err := evidence.VerifyChain(ctx, stopTarget, stopBound, stopBound); err != nil {
		t.Fatalf("installed Stop evidence helper did not verify the exact idle boundary: %v", err)
	}
	if check(ctx) != nil || !reflect.DeepEqual(before, digest()) {
		t.Fatal("paging or passive receipt lookup changed the gateway journal")
	}
	return page, source.slot
}

// TestManagedSessionPackage checks the combined startup and wire contracts on
// the installed executable. All requests stay on the fixture's loopback server.
func TestManagedSessionPackage(t *testing.T) {
	binary, python, script := os.Getenv("SNAJP_PACKAGE_BINARY"), os.Getenv("SNAJP_PACKAGE_PYTHON"), os.Getenv("SNAJP_PACKAGE_SCRIPT")
	for _, path := range []string{binary, python, script} {
		if !canonicalPath(path) {
			t.Fatal("package probe requires exact absolute fixture paths")
		}
	}
	root, err := os.MkdirTemp("/tmp", "sj-session.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	ctx, cancel := context.WithTimeout(t.Context(), 46*time.Second)
	defer cancel()

	const privateLiteral = "package-synthetic-private-fragment"
	const memberText = "package member assignment"
	const memberInstruction = "[snajpagent host continuation — not a new user message]\n" +
		"Use host_record_fixture for a report."
	const leadText = packageQuestion + "\n" + privateLiteral
	const forkUser = "fixture seed question"
	const forkAnswer = "fixture seed answer"
	const forkText = "fork follow-up " + packageActiveKey + " then " + packageSpareKey
	rounds := []struct {
		prompt    string
		hostTools int
	}{{leadText, 0}, {packageQuestion, 0}, {memberText, 1}, {forkText, 0}}
	var calls atomic.Int32
	gateway := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		var request struct {
			Input []struct {
				Role    string
				Content json.RawMessage
			}
			Tools []struct {
				Name        string
				Description string
			}
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		if int(call) > len(rounds) || r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/responses" ||
			r.Header.Get("Authorization") != "Bearer "+packageActiveKey || decoder.Decode(&request) != nil ||
			decoder.Decode(new(json.RawMessage)) != io.EOF {
			t.Error("unexpected combined fixture provider request")
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		expected := rounds[call-1]
		inputs, instructions, tools := 0, 0, 0
		var forkInputs []string
		for _, input := range request.Input {
			var content string
			if json.Unmarshal(input.Content, &content) != nil {
				continue
			}
			if expected.prompt == forkText && (content == forkUser || content == forkAnswer || content == forkText) {
				forkInputs = append(forkInputs, input.Role+":"+content)
			}
			if input.Role != "user" {
				continue
			}
			switch content {
			case expected.prompt:
				inputs++
			case memberInstruction:
				instructions++
			}
		}
		for _, tool := range request.Tools {
			if tool.Name == "host_record_fixture" && tool.Description == "Record fixture evidence." {
				tools++
			}
		}
		forkOrder := []string{"user:" + forkUser, "assistant:" + forkAnswer, "user:" + forkText}
		if inputs != 1 || tools != expected.hostTools || instructions != expected.hostTools ||
			(expected.prompt == forkText && !reflect.DeepEqual(forkInputs, forkOrder)) {
			t.Errorf("fixture request %d has %d matching inputs, %d host instructions and %d host tools",
				call, inputs, instructions, tools)
			http.Error(w, "invalid fixture input", http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("package-managed-response-%d", call)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Connection", "close")
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n",
			fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"status":"in_progress","output":[]}}`, id),
			fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","output":[{"id":"message","type":"message","status":"completed","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":%q,"annotations":[]}]}]}}`, id, packageAnswer))
	}))
	gateway.Config.ReadTimeout = 5 * time.Second
	gateway.Config.WriteTimeout = 5 * time.Second
	gateway.Start()
	defer gateway.Close()
	port := strconv.Itoa(gateway.Listener.Addr().(*net.TCPAddr).Port)
	commitment := func(text, annotation string) string {
		wire := sha256.Sum256([]byte(text))
		return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s%x%s", packageInitialID, wire, annotation))))
	}
	annotation := sessionview.PrivateInput{VisibleBytes: len(packageQuestion), Literals: []string{privateLiteral}}
	digest, err := annotation.Digest(leadText)
	if err != nil {
		t.Fatal(err)
	}
	lead, stopLead := startPackageProbeOwner(t, ctx, root, binary, python, script, "--session-lead", port, commitment(leadText, digest))
	defer stopLead()
	leadDotdir := filepath.Join(root, "page", "state")
	leadDir := filepath.Join(leadDotdir, "sessions", lead.SessionID)
	observer, _ := packageSessionPeer(t, ctx, leadDir, lead, true)
	defer observer.Close()
	writer, _ := packageSessionPeer(t, ctx, leadDir, lead, true)
	defer writer.Close()
	controller, err := writer.AcquireController(ctx)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := writer.SubmitPrivate(ctx, controller, packageInitialID, leadText, annotation)
	initial = packageInputReceipt(t, ctx, writer, initial, err)
	bound := packageCompleted(t, ctx, writer, initial.Sequence)
	if bound.GoalPolicy != (sessionview.ManagedGoalPolicy{Selectable: true, Phase: sessionview.GoalPolicyActive}) ||
		!writer.Supports(sessionview.SelectPrimaryCapability) || !writer.Supports(sessionview.DirectSubmitCapability) {
		t.Fatal("original writer lost its selectable manual goal policy")
	}
	pool := newHelperPool(1, defaultHelperTimeout)
	defer pool.Close()
	page, _ := readPackageGatewayPage(t, ctx, pool, binary, leadDotdir, leadDir, lead, initial, bound, nil, observer, true)
	if len(page.Rows) != 2 || page.Rows[0].Role != "user" || page.Rows[0].Text != "question"+packageMaskedPair ||
		page.Rows[1].Role != "assistant" || page.Rows[1].Text != "answer"+packageMaskedPair ||
		page.Rows[0].TurnID == "" || page.Rows[0].TurnID != page.Rows[1].TurnID {
		t.Fatal("protected v4 page did not prove the complete masked private-input turn")
	}

	packageSealForResume(t, ctx, writer, controller, lead, binary, leadDotdir, initial.Sequence, initial.RequestID, bound, false)
	writer.Close()
	observer.Close()
	stopLead()
	parentJournal := filepath.Join(leadDir, "journal.bin")
	parent := packageJournalDigest(t, parentJournal)

	// Resume of a selectable owner requires a clean protected prefix.
	cleanRoot := filepath.Join(root, "clean")
	if err := os.Mkdir(cleanRoot, 0700); err != nil {
		t.Fatal(err)
	}
	clean, stopClean := startPackageProbeOwner(t, ctx, cleanRoot, binary, python, script, "--session-lead", port, commitment(packageQuestion, ""))
	defer stopClean()
	cleanDotdir := filepath.Join(cleanRoot, "page", "state")
	cleanDir := filepath.Join(cleanDotdir, "sessions", clean.SessionID)
	cleanWriter, _ := packageSessionPeer(t, ctx, cleanDir, clean, true)
	defer cleanWriter.Close()
	cleanController, err := cleanWriter.AcquireController(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cleanInput, err := cleanWriter.Submit(ctx, cleanController, packageInitialID, packageQuestion)
	cleanInput = packageInputReceipt(t, ctx, cleanWriter, cleanInput, err)
	cleanBound := packageCompleted(t, ctx, cleanWriter, cleanInput.Sequence)
	cut, _ := packageSealForResume(t, ctx, cleanWriter, cleanController, clean, binary, cleanDotdir,
		cleanInput.Sequence, cleanInput.RequestID, cleanBound, true)
	cleanWriter.Close()
	stopClean()

	resumed, stopResume := startPackageProbeOwner(t, ctx, cleanRoot, binary, python, script, "--session-resume", port, cut, clean.SessionID)
	defer stopResume()
	resumeView, _ := packageSessionPeer(t, ctx, cleanDir, resumed, true)
	defer resumeView.Close()
	resumedState, err := resumeView.NextState(ctx)
	if err != nil || resumed.SessionID != clean.SessionID || resumed.InstanceID == clean.InstanceID ||
		resumedState.GoalPolicy != (sessionview.ManagedGoalPolicy{Selectable: true, Phase: sessionview.GoalPolicyHeld}) ||
		resumedState.Sequence != cleanBound.Sequence || resumedState.End != cleanBound.End ||
		resumedState.SHA256 != cleanBound.SHA256 || calls.Load() != 2 {
		t.Fatalf("resumed writer did not retain the sealed manual turn: %v", err)
	}
	stopResume()

	// The seed is a fixed complete fixture exchange. The preceding masked turn
	// cannot serve as a Fork source. Exercise the sealed v2 child and its directory.
	budget := int64(250)
	goals, err := ownerlaunch.NewForkGoals([]ownerlaunch.ForkGoal{{
		ID: "ab200000000000000000000000000005", Status: "active", Revision: 1,
		Objective: "Synthetic retained goal", TokenBudget: &budget,
	}})
	if err != nil {
		t.Fatal(err)
	}
	seed := ownerlaunch.ForkSeed{Child: "ab200000000000000000000000000003", Source: lead.SessionID,
		Watermark: ownerlaunch.ForkWatermark{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256},
		Operation: "ab200000000000000000000000000004", User: forkUser, Assistant: forkAnswer,
		GoalSetRevision: 1, Goals: goals}
	seedBytes, err := json.Marshal(struct {
		Version int `json:"version"`
		ownerlaunch.ForkSeed
	}{2, seed})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fork.json"), seedBytes, 0600); err != nil {
		t.Fatalf("write closed Fork seed: %v", err)
	}
	seedDigest, err := seed.SHA256()
	if err != nil {
		t.Fatal(err)
	}
	fork, stopFork := startPackageProbeOwner(t, ctx, root, binary, python, script, "--session-fork", port, seedDigest)
	defer stopFork()
	forkDotdir := filepath.Join(root, "fork", "state")
	forkDir := filepath.Join(forkDotdir, "sessions", fork.SessionID)
	forkView, forkIdentity := packageSessionPeer(t, ctx, forkDir, fork, false)
	defer forkView.Close()
	forkState, err := forkView.NextState(ctx)
	if err != nil || fork.SessionID != seed.Child || forkState.GoalPolicy != (sessionview.ManagedGoalPolicy{Phase: sessionview.GoalPolicyHeld}) ||
		forkState.Active || forkState.ActiveGoals.ActiveGoalCount != 0 || calls.Load() != 2 {
		t.Fatalf("Fork did not start held on its exact new identity: %v", err)
	}
	forkGoalScope := sessionview.GoalReadScope{Owner: forkIdentity,
		GoalSetRevision: forkState.ActiveGoals.GoalSetRevision, Policy: forkState.GoalPolicy}
	directory, err := forkView.ReadGoalAccountingPage(ctx, forkGoalScope, nil)
	if err != nil || len(directory.Goals) != 1 || directory.Next != nil || directory.Goals[0].Status != sessionview.GoalPaused ||
		directory.Goals[0].Turns != 0 || directory.Goals[0].Accounting == nil || directory.Goals[0].Accounting.TokenBudget == nil ||
		*directory.Goals[0].Accounting.TokenBudget != 250 {
		t.Fatalf("held Fork did not publish its paused inherited budget: %v", err)
	}
	wording, err := forkView.ReadGoalField(ctx, forkGoalScope, directory.Goals[0].ID, sessionview.GoalObjective)
	if err != nil || wording == nil || *wording != "Synthetic retained goal" {
		t.Fatalf("fresh Fork did not publish the copied goal objective: %v", err)
	}
	member, stopMember := startPackageProbeOwner(t, ctx, root, binary, python, script, "--session-member", port, commitment(memberText, ""))
	defer stopMember()
	memberDir := filepath.Join(root, "member", "state", "sessions", member.SessionID)
	memberView, _ := packageSessionPeer(t, ctx, memberDir, member, true)
	defer memberView.Close()
	memberWriter, _ := packageSessionPeer(t, ctx, memberDir, member, true)
	defer memberWriter.Close()
	memberController, err := memberWriter.AcquireController(ctx)
	if err != nil {
		t.Fatal(err)
	}
	memberInput, err := memberWriter.Submit(ctx, memberController, packageInitialID, memberText)
	memberInput = packageInputReceipt(t, ctx, memberWriter, memberInput, err)
	if done := packageCompleted(t, ctx, memberView, memberInput.Sequence); calls.Load() != 3 || !done.ManagedNewOffV1 || done.GoalPolicy.Present() {
		t.Fatal("member tool and inert IRC did not retain independent startup modes")
	}
	stopMember()

	if !t.Run("fork-lifecycle", func(t *testing.T) {
		origin := ForkPageOrigin{Source: seed.Source, Operation: seed.Operation, SeedSHA256: seedDigest,
			Watermark: Watermark(seed.Watermark), SnapshotSHA256: ForkSnapshotSHA256(seed.User, seed.Assistant)}
		childJournal := filepath.Join(forkDir, "journal.bin")
		untouched := packageJournalDigest(t, childJournal)
		controller, err := forkView.AcquireController(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cut, original := packageSealForResume(t, ctx, forkView, controller, fork, binary, forkDotdir, 2, seed.Operation, forkState, true)
		forkView.Close()
		stopFork()
		inherited := packageStoppedForkPage(t, ctx, pool, original, origin, nil)
		if len(inherited) != 2 || inherited[0].Kind != "userMessage" || inherited[0].Text != seed.User ||
			inherited[1].Kind != "agentMessage" || inherited[1].Text != seed.Assistant ||
			inherited[0].TurnID == "" || inherited[0].TurnID != inherited[1].TurnID {
			t.Fatal("seed-only cold page did not preserve the inherited exchange")
		}

		next, stopNext := startPackageProbeOwner(t, ctx, root, binary, python, script, "--session-fork-resume", port, cut, fork.SessionID)
		defer stopNext()
		client, identity := packageSessionPeer(t, ctx, forkDir, next, false)
		defer client.Close()
		state, err := client.NextState(ctx)
		if err != nil || next.SessionID != fork.SessionID || next.InstanceID == fork.InstanceID {
			t.Fatalf("Fork replacement did not publish its new writer identity: %v", err)
		}
		wantGoals := forkState.ActiveGoals
		wantGoals.Owner = identity
		if state.Active || state.GoalPolicy != forkState.GoalPolicy || state.ActiveGoals != wantGoals {
			t.Fatal("Fork replacement did not stay idle with its goal policy held")
		}
		if (Watermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}) != snapshotWatermark(original.JournalSnapshot) ||
			calls.Load() != 3 || packageJournalDigest(t, childJournal) != untouched {
			t.Fatal("Fork replacement changed its seed-only cut, journal or provider request count")
		}
		goalScope := sessionview.GoalReadScope{Owner: identity, GoalSetRevision: state.ActiveGoals.GoalSetRevision, Policy: state.GoalPolicy}
		copied, err := client.ReadGoalAccountingPage(ctx, goalScope, nil)
		if err != nil || !reflect.DeepEqual(copied, directory) {
			t.Fatalf("Fork replacement changed its paused goal or accounting: %v", err)
		}
		restoredWording, err := client.ReadGoalField(ctx, goalScope, copied.Goals[0].ID, sessionview.GoalObjective)
		if err != nil || restoredWording == nil || *restoredWording != *wording {
			t.Fatalf("Fork replacement did not preserve the protected goal objective: %v", err)
		}
		controller, err = client.AcquireController(ctx)
		if err != nil {
			t.Fatal(err)
		}
		activatePackageForkPolicy(t, ctx, client, controller, goalScope, original.JournalSnapshot)
		request, err := sessionview.NewDirectRequest(identity, "ab200000000000000000000000000006", controller.Generation,
			sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}, forkText)
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := client.SubmitDirect(ctx, controller, request, forkText)
		if err == nil && receipt.Status == sessionview.Pending {
			receipt, err = client.AwaitDirectReceipt(ctx, request)
		}
		if err != nil || receipt.Status != sessionview.Committed || !receipt.ScopedFor(request) {
			t.Fatalf("Fork follow-up did not commit at the unchanged held boundary: %v", err)
		}
		done := packageCompleted(t, ctx, client, receipt.Sequence)
		if done.ActiveGoals != state.ActiveGoals || calls.Load() != 4 {
			t.Fatal("explicit Fork follow-up changed the goal set or provider request count")
		}
		_, resealed := packageSealForResume(t, ctx, client, controller, next, binary, forkDotdir, 2, seed.Operation, done, true)
		client.Close()
		stopNext()
		continuity, err := NewProtectedContinuity([]ownerlaunch.StoppedJournalSnapshot{original})
		if err != nil {
			t.Fatal(err)
		}
		current := packageJournalDigest(t, childJournal)
		entries := packageStoppedForkPage(t, ctx, pool, resealed, origin, continuity)
		if len(entries) != 4 || !reflect.DeepEqual(entries[:2], inherited) ||
			entries[2].ItemID != fmt.Sprintf("event/%d/input_received", receipt.Sequence) ||
			entries[2].Kind != "userMessage" || entries[2].Text != "fork follow-up"+packageMaskedPair ||
			entries[3].Kind != "agentMessage" || entries[3].Text != "answer"+packageMaskedPair ||
			entries[2].TurnID == "" || entries[2].TurnID == inherited[0].TurnID || entries[2].TurnID != entries[3].TurnID ||
			packageJournalDigest(t, childJournal) != current || packageJournalDigest(t, parentJournal) != parent {
			t.Fatal("Fork reseal did not preserve the seed, masked child turn and both journals")
		}
	}) {
		return
	}
	fmt.Println("managed session package proof passed")
}

func packageSessionPeer(t *testing.T, ctx context.Context, directory string, owner ownerlaunch.Owner, irc bool) (*sessionview.Client, sessionview.Identity) {
	t.Helper()
	id := sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}
	client, peer, err := sessionview.DialWithPeer(ctx, filepath.Join(directory, "view.sock"), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if peer.PID != owner.PID || peer.UID != uint32(os.Geteuid()) {
		t.Fatal("combined package probe reached a foreign writer")
	}
	if irc {
		routes, err := client.IRCRoutes(ctx, "team/"+id.SessionID)
		if err != nil || !client.Supports("irc_read") || len(routes) != 0 {
			t.Fatalf("managed IRC was not inert on startup: %v", err)
		}
	}
	return client, id
}

func packageInputReceipt(t *testing.T, ctx context.Context, client *sessionview.Client, receipt sessionview.Receipt, err error) sessionview.Receipt {
	t.Helper()
	if err == nil && receipt.Status == sessionview.Pending {
		receipt, err = client.AwaitReceipt(ctx, packageInitialID)
	}
	if err != nil || receipt.Status != sessionview.Committed || receipt.RequestID != packageInitialID ||
		receipt.Event != "input_received" || receipt.Sequence == 0 {
		t.Fatalf("guarded fixture input did not commit: %v (%s)", err, receipt.Status)
	}
	return receipt
}

func packageCompleted(t *testing.T, ctx context.Context, client *sessionview.Client, input uint64) sessionview.State {
	t.Helper()
	for {
		state, err := client.NextState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !state.Active && state.Sequence >= input+3 {
			return state
		}
	}
}

func packageSealForResume(t *testing.T, ctx context.Context, client *sessionview.Client, controller sessionview.Controller,
	owner ownerlaunch.Owner, binary, dotdir string, originSeq uint64, originID string, state sessionview.State, wantCovered bool,
) (string, ownerlaunch.StoppedJournalSnapshot) {
	t.Helper()
	request := sessionview.PrepareShutdownRequest{Owner: client.Identity(), RequestID: "ab200000000000000000000000000002",
		Generation: controller.Generation, Watermark: sessionview.DirectWatermark{Sequence: state.Sequence, End: state.End, SHA256: state.SHA256}}
	result, err := client.PrepareShutdown(ctx, controller, request)
	if err == nil && result.Status == sessionview.Pending {
		result, err = client.AwaitPrepareShutdownReceipt(ctx, request)
	}
	if err != nil || result.Status != sessionview.Prepared || !result.ScopedFor(request) ||
		result.Proof.DirectCovered != wantCovered ||
		result.Proof.InitialSequence != originSeq || result.Proof.InitialRequestID != originID {
		t.Fatalf("managed shutdown status %s, proof %+v, detail %q, want exact original admission with coverage %t: %v",
			result.Status, result.Proof, result.Detail, wantCovered, err)
	}
	if !wantCovered {
		return "", ownerlaunch.StoppedJournalSnapshot{}
	}
	directory := filepath.Join(dotdir, "sessions", owner.SessionID)
	snapshot := ownerlaunch.StoppedJournalSnapshot{JournalSnapshot: ownerlaunch.JournalSnapshot{
		Dotdir: dotdir, Executable: binary, Owner: owner, Sequence: state.Sequence, End: state.End, SHA256: state.SHA256,
	}}
	parts := make([]string, 0, 12)
	paths := []string{directory, filepath.Join(directory, "lock"), filepath.Join(directory, "journal.bin")}
	ids := []*ownerlaunch.JournalFileID{&snapshot.Directory, &snapshot.Lock, &snapshot.Journal}
	for i, file := range paths {
		var stat unix.Stat_t
		if err := unix.Lstat(file, &stat); err != nil {
			t.Fatal(err)
		}
		*ids[i] = ownerlaunch.JournalFileID{Device: uint64(stat.Dev), Inode: stat.Ino}
		parts = append(parts, strconv.FormatUint(uint64(stat.Dev), 10), strconv.FormatUint(stat.Ino, 10))
	}
	parts = append(parts, strconv.FormatUint(state.Sequence, 10), strconv.FormatUint(state.End, 10), state.SHA256,
		strconv.FormatUint(originSeq, 10), originID)
	if result.Proof.AuthRevision != "" {
		parts = append(parts, result.Proof.AuthRevision)
	}
	cut := strings.Join(parts, ":")
	if !ownerlaunch.ValidResumeCut(cut) {
		t.Fatal("native seal did not identify a usable resume cut")
	}
	return cut, snapshot
}

func packageJournalDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	journal, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(journal)
}

func packageStoppedForkPage(t *testing.T, ctx context.Context, pool *HelperPool, stopped ownerlaunch.StoppedJournalSnapshot,
	origin ForkPageOrigin, continuity *ProtectedContinuity,
) []backend.TranscriptEntry {
	t.Helper()
	id := backend.Identity{BackendID: "snajpagent", ScopeKey: "managed-package-fork",
		ConversationID: stopped.Owner.SessionID, Generation: stopped.Owner.InstanceID,
		Directory: filepath.Join(stopped.Dotdir, "sessions", stopped.Owner.SessionID)}
	admission := StoppedProtectedAdmission{
		Conversation: agentbackend.ConversationRef{Backend: "snajpagent", NativeID: id.ConversationID,
			Session: agentbackend.SessionRef{Workspace: stopped.Dotdir, Slug: id.ScopeKey, Incarnation: strings.Repeat("a", 64)},
			Member:  "lead", Incarnation: strings.Repeat("b", 64)},
		Identity: id, Journal: stopped, PolicyRevision: "fork-package-probe", Fork: &origin, Turns: true, Continuity: continuity,
	}
	// The package fixture has exclusive custody and has joined the original
	// PTY supervisor before entering the stopped read.
	reader, err := pool.OpenStoppedProtectedReader(ctx, admission, [32]byte{1},
		func(ctx context.Context, supplied StoppedProtectedAdmission) error {
			if supplied != admission {
				return ErrSourceLost
			}
			return ctx.Err()
		})
	if err != nil {
		t.Fatalf("open stopped Fork history: %v", err)
	}
	defer reader.Close()
	page, err := reader.ReadPage(ctx, id, "")
	if err != nil || page.Transcript.ThreadID != id.ConversationID || page.HasOlder || page.OlderCursor != nil {
		t.Fatalf("read exact stopped Fork history: %v", err)
	}
	if err := reader.Recheck(ctx); err != nil {
		t.Fatalf("recheck stopped Fork history: %v", err)
	}
	return page.Transcript.Entries
}

func activatePackageForkPolicy(t *testing.T, ctx context.Context, client *sessionview.Client, controller sessionview.Controller,
	scope sessionview.GoalReadScope, sealed ownerlaunch.JournalSnapshot,
) {
	t.Helper()
	for i, step := range []struct {
		action sessionview.GoalAction
		phase  sessionview.GoalPolicyPhase
	}{{sessionview.GoalHoldPolicy, sessionview.GoalPolicyHeld}, {sessionview.GoalInstall, sessionview.GoalPolicyInstalled},
		{sessionview.GoalActivate, sessionview.GoalPolicyActive}} {
		request := sessionview.GoalRequest{Owner: scope.Owner, RequestID: fmt.Sprintf("ab22000000000000000000000000000%x", i),
			GoalSetRevision: scope.GoalSetRevision, PolicyGeneration: scope.Policy.Generation, Action: step.action}
		result, err := client.ApplyGoal(ctx, controller, request)
		if err == nil && result.Status == sessionview.Pending {
			result, err = client.AwaitGoalReceipt(ctx, request)
		}
		if err != nil || result.Status != sessionview.Committed || !result.Scoped || result.Request != request ||
			result.Policy != (sessionview.ManagedGoalPolicy{Generation: 1, Phase: step.phase}) ||
			result.GoalSetRevision != scope.GoalSetRevision ||
			result.Watermark != (sessionview.SelectionBoundary{Sequence: sealed.Sequence, End: sealed.End, SHA256: sealed.SHA256}) {
			t.Fatalf("activate disabled Fork policy (%s): %v", step.action, err)
		}
		scope.Policy = result.Policy
	}
}
