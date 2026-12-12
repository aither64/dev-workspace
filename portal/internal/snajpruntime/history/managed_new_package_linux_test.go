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
