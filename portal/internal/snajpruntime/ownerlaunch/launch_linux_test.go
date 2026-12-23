//go:build linux

package ownerlaunch

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv("SNAJP_TEST_MANAGED_FRONTEND"); mode != "" {
		os.Exit(managedFrontendFixture(mode))
	}
	if mode := os.Getenv("SNAJP_OWNERLAUNCH_TEST_FRONTEND"); mode != "" {
		if len(os.Args) != 7 || os.Args[1] != "--dotdir" || os.Args[3] != "--config" || os.Args[5] != "--name" {
			os.Exit(90)
		}
		root, err := os.Getwd()
		if err != nil || root != os.Getenv("HOME") || os.Getenv("TERM") != "xterm-256color" || os.Getenv("SNAJP_PARENT_ONLY") != "" {
			os.Exit(91)
		}
		identity := strings.Repeat("a", 32)
		if err := os.MkdirAll(filepath.Join(os.Args[2], "sessions", identity), 0o700); err != nil {
			os.Exit(92)
		}
		if mode == "wait" {
			time.Sleep(15 * time.Second)
		}
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func makeRequest(t *testing.T, executable string) Request {
	t.Helper()
	root := t.TempDir()
	store := filepath.Join(root, "native-store")
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work root")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "fixture config.ini")
	if err := os.WriteFile(config, []byte("[agent]\nmodel = none\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Request{Executable: executable, WorkingDirectory: work, Dotdir: store, ConfigPath: config, Name: "fixture name Ž"}
}

func TestPublicArgumentsAndWorkingRoot(t *testing.T) {
	req := makeRequest(t, "/bin/sn ajpagent")
	req.Environment = []string{"LANG=C.UTF-8", "HOME=/other", "TERM=dumb"}
	base := []string{req.Executable, "--dotdir", req.Dotdir, "--config", req.ConfigPath}
	cmd := req.command()
	if !reflect.DeepEqual(cmd.Args, append(slices.Clone(base), "--name", req.Name)) {
		t.Fatalf("start args %q", cmd.Args)
	}
	if cmd.Dir != req.WorkingDirectory || !reflect.DeepEqual(cmd.Environ(), []string{
		"LANG=C.UTF-8", "HOME=" + req.WorkingDirectory, "TERM=xterm-256color",
	}) {
		t.Fatalf("launch cwd=%q env=%q", cmd.Dir, cmd.Environ())
	}
	req.AuthDirectory = filepath.Join(req.WorkingDirectory, "workspace auth")
	withAuth := append(slices.Clone(base), "--auth-dir", req.AuthDirectory)
	if args := req.command().Args; !slices.Equal(args, append(slices.Clone(withAuth), "--name", req.Name)) {
		t.Fatalf("start args with shared auth %q", args)
	}
	req.Name, req.SessionID = "", strings.Repeat("a", 32)
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	if args := req.command().Args; !slices.Equal(args, append(withAuth, "--resume", req.SessionID)) {
		t.Fatalf("resume args %q", args)
	}
	cut := "1:2:1:3:1:4:42:8192:" + strings.Repeat("b", 64) + ":1:" + strings.Repeat("c", 32)
	req.ManagedNewV1, req.ConfigDigest = strings.Repeat("d", 64), strings.Repeat("e", 64)
	req.Cgroup, req.ResumeCut, req.AllowPrimarySelection = "/system.slice/managed.fixture", cut, true
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	wantManaged := []string{req.Executable, "--internal-managed-new-v1", "--dotdir", req.Dotdir, "--config", req.ConfigPath,
		"--auth-dir", req.AuthDirectory, "--resume", req.SessionID, "--config-sha256", req.ConfigDigest,
		"--resume-cut", cut, "--allow-primary-selection"}
	if args := req.command().Args; !slices.Equal(args, wantManaged) {
		t.Fatalf("managed resume args %q", args)
	}
	update := req
	update.UpdateOperationID = strings.Repeat("f", 32)
	if err := update.validate(); err != nil {
		t.Fatalf("exact managed update: %v", err)
	}
	wantUpdate := append(slices.Clone(wantManaged[:len(wantManaged)-1]), "--update-resume", update.UpdateOperationID, "--allow-primary-selection")
	if args := update.command().Args; !slices.Equal(args, wantUpdate) {
		t.Fatalf("held update args %q", args)
	}
	update.SessionID = ""
	if err := update.validate(); err == nil {
		t.Fatal("fresh launch admitted a held update")
	}
	req.ResumeCut = cut + ":" + strings.Repeat("f", 32) + ".7.8.9.10"
	if err := req.validate(); err != nil {
		t.Fatalf("mixed managed resume cut: %v", err)
	}
	for _, invalid := range []string{
		"", "01:2:1:3:1:4:42:8192:" + strings.Repeat("b", 64) + ":1:" + strings.Repeat("c", 32),
		"1:2:1:2:1:4:42:8192:" + strings.Repeat("b", 64) + ":1:" + strings.Repeat("c", 32),
		"1:2:1:3:1:4:42:8192:" + strings.Repeat("b", 64) + ":42:" + strings.Repeat("c", 32),
		cut + ":" + strings.Repeat("f", 32) + ".7.8.9.1000000000",
	} {
		req.ResumeCut = invalid
		if err := req.validate(); err == nil {
			t.Fatalf("invalid managed resume cut %q accepted", invalid)
		}
	}
	req.ManagedNewV1, req.ConfigDigest, req.Cgroup, req.ResumeCut, req.AllowPrimarySelection = "", "", "", "", false
	for _, id := range []string{"a", strings.Repeat("A", 32), "../../another"} {
		req.SessionID = id
		if err := req.validate(); err == nil {
			t.Fatalf("invalid exact ID %q accepted", id)
		}
	}
}

func TestLaunchRefusesOccupiedAndPreservesUncertainIdentity(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	req := makeRequest(t, binary)
	t.Setenv("SNAJP_PARENT_ONLY", "only in supervisor")
	req.Environment = []string{"SNAJP_OWNERLAUNCH_TEST_FRONTEND=1"}

	dotdir, err := openPrivateDir(req.Dotdir)
	if err != nil {
		t.Fatal(err)
	}
	defer dotdir.Close()
	if err := unix.Flock(int(dotdir.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, err := Launch(t.Context(), req); !errors.Is(err, ErrOccupied) {
		t.Fatalf("concurrent launch got %v", err)
	}
	dotdir.Close()

	identity, err := Launch(t.Context(), req)
	var exit *exec.ExitError
	if !errors.Is(err, ErrUncertain) || !errors.As(err, &exit) || exit.ExitCode() != 3 || identity.SessionID != strings.Repeat("a", 32) || identity.PID != 0 {
		t.Fatalf("post-exec result=%+v err=%v", identity, err)
	}
	if _, err := Launch(t.Context(), req); !errors.Is(err, ErrOccupied) {
		t.Fatalf("repeat uncertain start got %v", err)
	}
}

func TestCanceledLaunchPreservesPublishedNativeID(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	req := makeRequest(t, binary)
	req.Environment = []string{"SNAJP_OWNERLAUNCH_TEST_FRONTEND=wait"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := strings.Repeat("a", 32)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			if _, err := os.Stat(filepath.Join(req.Dotdir, "sessions", id)); err == nil {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	owner, err := Launch(ctx, req)
	if !errors.Is(err, ErrUncertain) || !errors.Is(err, context.Canceled) || owner.SessionID != id {
		t.Fatalf("canceled launch returned %+v, %v", owner, err)
	}
	if _, err := Launch(t.Context(), req); !errors.Is(err, ErrOccupied) {
		t.Fatalf("retry after canceled launch got %v", err)
	}
}

func TestTerminalStatusWithExactPeerAndReply(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	folder, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer folder.Close()
	address := "/proc/self/fd/" + strconv.FormatUint(uint64(folder.Fd()), 10) + "/terminal.sock"
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(address, 0o600); err != nil {
		t.Fatal(err)
	}
	reply := make(chan byte, 2)
	reply <- 0
	reply <- 2
	close(reply)
	checked := make(chan string, 2)
	go func() {
		for state := range reply {
			peer, err := listener.AcceptUnix()
			if err != nil {
				checked <- err.Error()
				return
			}
			_ = peer.SetDeadline(time.Now().Add(time.Second))
			var request [8]byte
			_, err = io.ReadFull(peer, request[:])
			if err == nil {
				_, _ = io.WriteString(peer, "SA\x05\x13\x01\x00\x00\x00"+string(state))
			}
			peer.Close()
			checked <- string(request[:])
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if attached, err := terminalStatus(ctx, dir, int32(os.Getpid())); err != nil || attached {
		t.Fatalf("detached status %v, %v", attached, err)
	}
	if _, err := terminalStatus(ctx, dir, int32(os.Getpid())); err == nil {
		t.Fatal("malformed status accepted")
	}
	for range 2 {
		if request := <-checked; request != "SA\x05\x13\x00\x00\x00\x00" {
			t.Fatalf("not the passive status request: %q", request)
		}
	}
	if _, err := terminalStatus(ctx, dir, int32(os.Getpid()+1)); err == nil || !strings.Contains(err.Error(), "peers differ") {
		t.Fatalf("wrong PID got %v", err)
	}
}

// Run through a registered fixture with the exact source-built worker and no
// live provider. Ordinary package tests do not require a snajpagent binary.
func TestPinnedNativeLaunchAttachResume(t *testing.T) {
	binary := os.Getenv("SNAJP_OWNERLAUNCH_FIXTURE_BINARY")
	if binary == "" {
		t.Skip("requires the pinned native fixture binary")
	}
	req := makeRequest(t, binary)
	if os.Getenv("SNAJP_OWNERLAUNCH_FIXTURE_SHARED_AUTH") == "1" {
		req.AuthDirectory = filepath.Join(t.TempDir(), "workspace auth")
		if err := os.Mkdir(req.AuthDirectory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	req.Environment = []string{"LANG=C.UTF-8"}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	owner, err := Launch(ctx, req)
	if err != nil {
		t.Fatalf("start %+v: %v", owner, err)
	}
	t.Cleanup(func() { cleanupNativeOwner(t, owner) })
	if !nativeID(owner.SessionID) || !nativeID(owner.InstanceID) || owner.PID <= 0 || owner.StartTicks == 0 || owner.BootID == "" {
		t.Fatalf("incomplete launched identity: %+v", owner)
	}
	if err := VerifyDetached(ctx, req.Dotdir, req.Executable, owner); err != nil {
		t.Fatalf("verify original detached owner: %v", err)
	}
	req.Name, req.SessionID = "", owner.SessionID
	if _, err := Launch(ctx, req); !errors.Is(err, ErrOccupied) {
		t.Fatalf("resume while live got %v", err)
	}

	dir := filepath.Join(req.Dotdir, "sessions", owner.SessionID)
	verifyNativeAttach(t, ctx, dir, req, owner)
	cleanupNativeOwner(t, owner)
	resumed, err := Launch(ctx, req)
	if err != nil {
		t.Fatalf("resume %+v: %v", resumed, err)
	}
	t.Cleanup(func() { cleanupNativeOwner(t, resumed) })
	if resumed.SessionID != owner.SessionID || resumed.InstanceID == owner.InstanceID || resumed.BootID != owner.BootID {
		t.Fatalf("unexpected resumed owner %+v after %+v", resumed, owner)
	}
	if err := VerifyDetached(ctx, req.Dotdir, req.Executable, owner); err == nil {
		t.Fatal("resumed owner matched the prior launch identity")
	}
	if err := VerifyDetached(ctx, req.Dotdir, req.Executable, resumed); err != nil {
		t.Fatalf("verify resumed detached owner: %v", err)
	}
	verifyNativeAttach(t, ctx, dir, req, resumed)
}

func verifyNativeAttach(t *testing.T, ctx context.Context, dir string, req Request, owner Owner) {
	t.Helper()
	cmd := exec.Command(req.Executable, "--dotdir", req.Dotdir, "--attach", req.SessionID)
	cmd.Dir = req.WorkingDirectory
	cmd.Env = []string{"LANG=C.UTF-8", "TERM=xterm-256color", "HOME=" + req.WorkingDirectory}
	terminal, err := startFrontend(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.close()
	for {
		lookup, cancel := context.WithTimeout(ctx, time.Second)
		attached, err := terminalStatus(lookup, dir, owner.PID)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if attached {
			break
		}
		select {
		case <-terminal.done:
			t.Fatalf("CLI attach did not bind: %v", terminal.startupError())
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(probeInterval):
		}
	}
	identity, peer, err := sessionview.Probe(ctx, filepath.Join(dir, "view.sock"), owner.SessionID)
	if err != nil || identity.InstanceID != owner.InstanceID || peer.PID != owner.PID {
		t.Fatalf("SV/1 observer sees %+v %+v, %v", identity, peer, err)
	}
}

func cleanupNativeOwner(t *testing.T, owner Owner) {
	t.Helper()
	pidfd, err := unix.PidfdOpen(int(owner.PID), 0)
	if errors.Is(err, unix.ESRCH) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pidfd)
	_, start, err := identifyProcess(owner.PID)
	if err != nil || start != owner.StartTicks {
		return
	}
	if err := unix.PidfdSendSignal(pidfd, unix.SIGTERM, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		t.Fatal(err)
	}
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	if ready, err := unix.Poll(fds, 5000); ready != 1 || err != nil {
		t.Fatalf("native fixture owner %d did not exit: %v", owner.PID, err)
	}
}
