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
	cmd := exec.CommandContext(ctx, python, script, binary, "--first-page", port, fmt.Sprintf("%x", commitment))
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
		page, sourceSlot := readPackageGatewayPage(t, ctx, pool, binary, dotdir, directory, owner, initial, bound, receipts, observer)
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
	observer *sessionview.Client) (NativePage, *helperSlot) {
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
		initial: protectedInitial{initial.Sequence, initial.RequestID}, paging: true,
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
