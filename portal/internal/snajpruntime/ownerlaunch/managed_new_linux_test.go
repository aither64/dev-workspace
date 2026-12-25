//go:build linux

package ownerlaunch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const managedFixtureCommitment = "2f3b4ca422a6f76f209f9f45e835ee41a8cf1c5d849e1a82cd4a5b1e1540dea8"
const startupReady = "SA\x05\x02\x20\x00\x00\x00"

func TestManagedNewLaunchAndDetach(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	group, err := workerCgroup(int32(os.Getpid()))
	if err != nil || group == "/" || filepath.Clean(group) != group {
		t.Skipf("requires an existing non-root cgroup v2: %q, %v", group, err)
	}
	for _, mode := range []string{"exact", "tasks", "tools", "lost-report", "wrong-session", "wrong-config", "no-policy", "wrong-cgroup",
		"select-exact", "select-no-policy", "select-wrong-policy", "select-both-policy", "select-malformed-policy",
		"select-no-capability", "select-missing-revision", "select-flip-policy", "select-lost-attachment",
		"direct-exact", "direct-wrong-provider", "direct-wrong-directory"} {
		t.Run(mode, func(t *testing.T) {
			req := makeRequest(t, executable)
			req.AuthDirectory = t.TempDir()
			req.Environment = []string{"SNAJP_TEST_MANAGED_FRONTEND=" + mode}
			req.Cgroup, req.ManagedNewV1 = group, managedFixtureCommitment
			req.AllowPrimarySelection = strings.HasPrefix(mode, "select-")
			req.NativeDirect = strings.HasPrefix(mode, "direct-")
			if req.NativeDirect {
				if err := os.Chmod(req.AuthDirectory, 0700); err != nil {
					t.Fatal(err)
				}
			}
			req.ConfigDigest = fmt.Sprintf("%x", sha256.Sum256([]byte("[agent]\nmodel = none\n")))
			if mode == "wrong-cgroup" {
				req.Cgroup += "/unadmitted"
			}
			if mode == "wrong-config" {
				req.ConfigDigest = strings.Repeat("a", 64)
			}
			want := []string{executable, "--internal-managed-new-v1", "--dotdir", req.Dotdir, "--config",
				req.ConfigPath, "--auth-dir", req.AuthDirectory, "--name", req.Name,
				"--config-sha256", req.ConfigDigest, "--initial-sha256", req.ManagedNewV1}
			if req.AllowPrimarySelection {
				want = append(want, "--allow-primary-selection")
			}
			if mode == "tasks" || mode == "tools" {
				flag := "--host-tasks-v1"
				files := []string{req.ConfigPath}
				if mode == "tools" {
					flag = "--host-tool-v2"
					extra := filepath.Join(t.TempDir(), "second")
					if err := os.WriteFile(extra, []byte("second"), 0600); err != nil {
						t.Fatal(err)
					}
					files = append(files, extra)
				}
				for _, path := range files {
					file, err := os.Open(path)
					if err != nil {
						t.Fatal(err)
					}
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					digest := fmt.Sprintf("%x", sha256.Sum256(data))
					req.HostTools = append(req.HostTools, HostTool{File: file, Digest: digest, LegacyTasks: mode == "tasks"})
					want = append(want, flag, digest)
				}
			}
			if cmd := req.command(); !slices.Equal(cmd.Args, want) || cmd.Dir != req.WorkingDirectory {
				t.Fatal("managed bootstrap changed its pinned argv or work root")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			owner, err := Launch(ctx, req)
			if owner.PID > 0 {
				t.Cleanup(func() { cleanupNativeOwner(t, owner) })
			}
			switch mode {
			case "exact", "tasks", "tools", "select-exact", "direct-exact":
				if err != nil || owner.SessionID != observeSession || owner.InstanceID != observeInstance ||
					owner.PID <= 0 || owner.StartTicks == 0 || owner.BootID == "" {
					t.Fatalf("managed launch = %+v, %v", owner, err)
				}
				if err := VerifyDetached(ctx, req.Dotdir, executable, owner); err != nil {
					t.Fatal(err)
				}
			case "wrong-cgroup":
				if err == nil || errors.Is(err, ErrUncertain) || owner != (Owner{}) {
					t.Fatalf("unadmitted caller = %+v, %v", owner, err)
				}
			case "wrong-config":
				if !errors.Is(err, ErrUncertain) || owner != (Owner{}) {
					t.Fatalf("digest refusal = %+v, %v", owner, err)
				}
			default:
				wantOwner := mode == "no-policy" || strings.HasPrefix(mode, "select-") && mode != "select-lost-attachment" || req.NativeDirect
				if !errors.Is(err, ErrUncertain) || owner.SessionID != observeSession ||
					(owner.PID > 0) != wantOwner {
					t.Fatalf("startup refusal = %+v, %v", owner, err)
				}
			}
			if mode == "wrong-cgroup" || mode == "wrong-config" {
				if _, err := os.Stat(filepath.Join(req.Dotdir, "sessions")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("held startup created native session state: %v", err)
				}
			} else if _, err := Launch(ctx, req); !errors.Is(err, ErrOccupied) {
				t.Fatalf("repeat start of the same store got %v", err)
			}
		})
	}
	t.Run("selection requires a managed commitment", func(t *testing.T) {
		req := makeRequest(t, executable)
		req.AllowPrimarySelection = true
		if err := req.validate(); err == nil {
			t.Fatal("ordinary launch accepted managed primary selection")
		}
		if slices.Contains(req.command().Args, "--allow-primary-selection") {
			t.Fatal("ordinary argv acquired the managed primary selection option")
		}
	})
}

func TestManagedNewReportRequiresExactFrameAndEOF(t *testing.T) {
	for name, payload := range map[string]string{
		"exact": startupReady + observeSession, "truncated": startupReady + observeSession[:31],
		"extra": startupReady + observeSession + "x", "different-type": "SA\x05\x03" + startupReady[4:] + observeSession,
		"not-lowercase": startupReady + strings.ToUpper(observeSession),
	} {
		t.Run(name, func(t *testing.T) {
			conn, child, err := startupSocket()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(child, payload); err != nil {
				child.Close()
				t.Fatal(err)
			}
			child.Close()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			session, err := readStartupReport(ctx, conn)
			if name == "exact" && (session != observeSession || err != nil) || name != "exact" && (session != "" || err == nil) {
				t.Fatalf("startup report = %q, %v", session, err)
			}
		})
	}
	conn, child, err := startupSocket()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	defer child.Close()
	if _, err := io.WriteString(child, startupReady+observeSession); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if session, err := readStartupReport(ctx, conn); session != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("frame with live duplicate returned %q, %v", session, err)
	}
}

func TestManagedForkUsesExactSealedDescriptorAndArguments(t *testing.T) {
	seed := ForkSeed{
		Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ForkWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32), User: "exact user text", Assistant: "exact assistant text",
	}
	body, digest, err := seed.payload()
	if err != nil {
		t.Fatal(err)
	}
	wantBody := `{"version":1,"child":"` + seed.Child + `","source":"` + seed.Source +
		`","watermark":{"seq":42,"end":8192,"sha256":"` + seed.Watermark.SHA256 +
		`"},"operation":"` + seed.Operation + `","user":"exact user text","assistant":"exact assistant text"}`
	if string(body) != wantBody {
		t.Fatalf("fork payload bytes = %s", body)
	}
	if exported, err := seed.SHA256(); err != nil || exported != digest {
		t.Fatalf("fork payload commitment = %q, %v", exported, err)
	}
	file, err := forkPayloadFile(seed)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	got, err := io.ReadAll(file)
	if err != nil || !bytes.Equal(got, body) || len(got) == 0 || got[len(got)-1] == '\n' {
		t.Fatalf("fork payload mismatch: %q, %v", got, err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(got)) != digest {
		t.Fatal("fork payload digest changed")
	}
	seals, err := unix.FcntlInt(file.Fd(), unix.F_GET_SEALS, 0)
	wantSeals := unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	if err != nil || seals != wantSeals {
		t.Fatalf("fork payload seals = %#x, %v", seals, err)
	}

	req := makeRequest(t, "/bin/snajpagent")
	req.AuthDirectory, req.Cgroup = t.TempDir(), "/system.slice/managed.fixture"
	req.ManagedNewV1, req.ConfigDigest, req.Fork = digest, strings.Repeat("b", 64), seed
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	want := []string{req.Executable, "--internal-managed-new-v1", "--dotdir", req.Dotdir, "--config", req.ConfigPath,
		"--auth-dir", req.AuthDirectory, "--name", req.Name, "--config-sha256", req.ConfigDigest,
		"--fork-sha256", digest}
	if got := req.command().Args; !slices.Equal(got, want) {
		t.Fatalf("fork argv = %q", got)
	}

	for name, mutate := range map[string]func(*Request){
		"digest":    func(r *Request) { r.ManagedNewV1 = strings.Repeat("c", 64) },
		"selection": func(r *Request) { r.AllowPrimarySelection = true },
		"resume":    func(r *Request) { r.SessionID, r.Name = strings.Repeat("4", 32), "" },
		"same child": func(r *Request) {
			r.Fork.Child = r.Fork.Source
		},
		"empty text": func(r *Request) { r.Fork.Assistant = "" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := req
			mutate(&changed)
			if err := changed.validate(); err == nil {
				t.Fatal("invalid managed Fork accepted")
			}
		})
	}
}

func TestManagedGoalForkUsesDistinctSealedCommitment(t *testing.T) {
	seed := ForkSeed{Child: strings.Repeat("1", 32), Source: strings.Repeat("2", 32),
		Watermark: ForkWatermark{Sequence: 42, End: 8192, SHA256: strings.Repeat("a", 64)},
		Operation: strings.Repeat("3", 32), User: "first", Assistant: "second"}
	v1, digest1, err := seed.payload()
	if err != nil {
		t.Fatal(err)
	}
	row := ForkGoal{ID: strings.Repeat("4", 32), Status: "active", Revision: 5, Objective: "unfinished"}
	goals, err := NewForkGoals([]ForkGoal{row})
	if err != nil {
		t.Fatal(err)
	}
	seed.GoalSetRevision, seed.Goals = 41, goals
	v2, digest2, err := seed.payload()
	if err != nil || digest1 == digest2 || !bytes.HasPrefix(v1, []byte(`{"version":1,`)) ||
		!bytes.HasPrefix(v2, []byte(`{"version":2,`)) ||
		!bytes.HasSuffix(v2, []byte(`,"goal_set_revision":41,"goals":`+string(goals)+`}`)) {
		t.Fatalf("v2 fork envelope = %s, %v", v2, err)
	}
	req := makeRequest(t, "/bin/snajpagent")
	req.AuthDirectory, req.Cgroup = t.TempDir(), "/system.slice/managed.fixture"
	plain := seed
	plain.GoalSetRevision, plain.Goals = 0, ""
	req.ManagedNewV1, req.ConfigDigest, req.Fork = digest1, strings.Repeat("b", 64), plain
	req.GoalPolicyV1 = true
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	argv := req.command().Args
	if got := argv[len(argv)-3:]; !slices.Equal(got, []string{"--fork-sha256", digest1, "--goal-policy-v1"}) {
		t.Fatalf("qualified v1 fork tail = %q", got)
	}
	req.GoalPolicyV1 = false
	req.ManagedNewV1, req.ConfigDigest, req.Fork = digest2, strings.Repeat("b", 64), seed
	if err := req.validate(); err == nil {
		t.Fatal("v2 seed accepted on an unqualified launch")
	}
	req.GoalPolicyV1 = true
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	argv = req.command().Args
	if got := argv[len(argv)-3:]; !slices.Equal(got, []string{"--fork-sha256", digest2, "--goal-policy-v1"}) {
		t.Fatalf("v2 fork tail = %q", got)
	}
	row.Parent = &row.ID
	if _, err := NewForkGoals([]ForkGoal{row}); err == nil {
		t.Fatal("self-referential lineage accepted")
	}
}

func managedFrontendFixture(mode string) int {
	if mode == "tasks" || mode == "tools" {
		count, flag := 1, "--host-tasks-v1"
		if mode == "tools" {
			count, flag = 2, "--host-tool-v2"
		}
		if len(os.Args) != 14+2*count {
			return 90
		}
		for i := range count {
			tool := os.NewFile(uintptr(7+i), "tool fixture")
			data, err := io.ReadAll(tool)
			tool.Close()
			if err != nil || os.Args[14+2*i] != flag || fmt.Sprintf("%x", sha256.Sum256(data)) != os.Args[15+2*i] {
				return 90
			}
		}
		os.Args = os.Args[:14]
	}
	allowSelection := len(os.Args) == 15 && os.Args[14] == "--allow-primary-selection"
	if len(os.Args) != 14 && !allowSelection || !slices.Equal([]string{os.Args[1], os.Args[2], os.Args[4], os.Args[6], os.Args[8], os.Args[10], os.Args[12]},
		[]string{"--internal-managed-new-v1", "--dotdir", "--config", "--auth-dir", "--name", "--config-sha256", "--initial-sha256"}) {
		return 90
	}
	report := os.NewFile(3, "startup")
	defer report.Close()
	peer, err := unix.GetsockoptUcred(3, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil || peer.Pid != int32(os.Getppid()) || peer.Uid != uint32(os.Geteuid()) {
		return 98
	}
	root, err := os.Getwd()
	if err != nil || root != os.Getenv("HOME") || os.Getenv("TERM") != "xterm-256color" || os.Args[13] != managedFixtureCommitment {
		return 91
	}
	config, err := os.ReadFile(os.Args[5])
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(config)) != os.Args[11] {
		return 92
	}
	dir := filepath.Join(os.Args[3], "sessions", observeSession)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 93
	}
	switch mode {
	case "lost-report":
		return 94
	case "wrong-session":
		_, _ = io.WriteString(report, startupReady+strings.Repeat("1", 32))
		return 95
	}
	child := exec.Command(os.Args[0], "-test.run=^TestManagedNewOwnerPeer$")
	child.Env = []string{"SNAJP_MANAGED_FIXTURE_OWNER=" + dir, "SNAJP_MANAGED_FIXTURE_MODE=" + mode}
	if strings.HasPrefix(mode, "direct-") {
		child.Env = append(child.Env, "SNAJP_MANAGED_FIXTURE_AUTH="+os.Args[7])
	}
	if allowSelection {
		child.Env = append(child.Env, "SNAJP_MANAGED_FIXTURE_SELECT=1")
	}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	child.ExtraFiles = []*os.File{report}
	// The native owner is outside the frontend's controlling terminal group.
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	lease, err := child.StdinPipe()
	if err != nil {
		return 96
	}
	defer lease.Close()
	if err := child.Start(); err != nil {
		return 97
	}
	report.Close()
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

func TestManagedNewOwnerPeer(t *testing.T) {
	dir := os.Getenv("SNAJP_MANAGED_FIXTURE_OWNER")
	if dir == "" {
		t.Skip("subprocess fixture")
	}
	defer time.AfterFunc(8*time.Second, func() { os.Exit(99) }).Stop()
	writer, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := unix.FcntlFlock(writer.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart}); err != nil {
		t.Fatal(err)
	}
	view := listenAttestationFixture(t, dir, "view.sock")
	term := listenAttestationFixture(t, dir, "terminal.sock")
	var attached atomic.Bool
	attached.Store(true)
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		attached.Store(false)
	}()
	mode := os.Getenv("SNAJP_MANAGED_FIXTURE_MODE")
	allowSelection := os.Getenv("SNAJP_MANAGED_FIXTURE_SELECT") == "1"
	provider, authDirectory := "fixture", ""
	if dir := os.Getenv("SNAJP_MANAGED_FIXTURE_AUTH"); dir != "" {
		var info unix.Stat_t
		if err := unix.Lstat(dir, &info); err != nil {
			t.Fatal(err)
		}
		if mode != "direct-wrong-provider" {
			provider = "codex"
		}
		if mode == "direct-wrong-directory" {
			info.Ino++
		}
		authDirectory = fmt.Sprintf(`,"managed_auth_directory_v1":{"dev":"%d","ino":"%d"}`, info.Dev, info.Ino)
	}
	go serveManagedFixture(view, func(conn *net.UnixConn) bool {
		hello := fixtureStateFrame(`{"type":"hello","version":1}`)
		got := make([]byte, len(hello))
		if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(hello, got) {
			return false
		}
		features := `"observe","control","submit","receipts"`
		if allowSelection && mode != "select-no-capability" {
			features += `,"select_primary"`
		}
		managedFlag := `,"managed_new_off_v1":1`
		if allowSelection {
			managedFlag = `,"managed_new_select_v1":1`
		}
		switch mode {
		case "no-policy", "select-no-policy":
			managedFlag = ""
		case "select-wrong-policy":
			managedFlag = `,"managed_new_off_v1":1`
		case "select-both-policy":
			managedFlag = `,"managed_new_off_v1":1,"managed_new_select_v1":1`
		case "select-malformed-policy":
			managedFlag = `,"managed_new_select_v1":true`
		case "select-flip-policy":
			if !attached.Load() {
				managedFlag = `,"managed_new_off_v1":1`
			}
		}
		settings := ""
		if allowSelection && mode != "select-missing-revision" {
			settings = `,"settings_revision":"` + strings.Repeat("a", 64) + `"`
		}
		caps := fmt.Sprintf(`{"type":"capabilities","version":1,"session":%q,"instance":%q,"features":[%s]}`, observeSession, observeInstance, features)
		state := fmt.Sprintf(`{"type":"state","state":{"seq":0,"end":0,"schema":4,"sha256":%q,"active":false,"provider":%q,"model":"none","effort":"low","service_tier":""%s%s%s}}`, strings.Repeat("0", 64), provider, settings, managedFlag, authDirectory)
		_, _ = conn.Write(fixtureStateFrame(caps))
		_, _ = conn.Write(fixtureStateFrame(state))
		var extra [1]byte
		n, err := conn.Read(extra[:])
		return n == 0 && (err == io.EOF || errors.Is(err, unix.ECONNRESET))
	})
	go serveManagedFixture(term, func(conn *net.UnixConn) bool {
		var status [8]byte
		if _, err := io.ReadFull(conn, status[:]); err != nil || string(status[:]) != "SA\x05\x13\x00\x00\x00\x00" {
			return false
		}
		value := byte(0)
		if attached.Load() && mode != "select-lost-attachment" {
			value = 1
		}
		_, err := io.WriteString(conn, "SA\x05\x13\x01\x00\x00\x00"+string(value))
		return err == nil
	})
	report := os.NewFile(3, "ready report")
	if _, err := io.WriteString(report, startupReady+observeSession); err != nil {
		t.Fatal(err)
	}
	report.Close()
	select {}
}

func serveManagedFixture(listener *net.UnixListener, respond func(*net.UnixConn) bool) {
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		ok := respond(conn)
		conn.Close()
		if !ok {
			// A Go launch must remain strictly passive with both endpoints.
			os.Exit(98)
		}
	}
}
