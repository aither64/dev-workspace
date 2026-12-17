//go:build linux

package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func launchFixture(t *testing.T) (Launch, Descriptor) {
	t.Helper()
	root := t.TempDir()
	credentials := filepath.Join(root, "credentials")
	descriptor := Descriptor{
		Schema: 1, Workspace: root, Slug: "2026-12-11-supervisor-fixture", Incarnation: strings.Repeat("a", 64), BindingRevision: 7,
		InstanceID: "abf0a3bb-a39e-4ba9-8dcb-18711d3194fe", RequestID: "d00c2bbf-7814-4d84-b086-cf1e91e2ae71",
		AppStorePath: "/nix/store/" + strings.Repeat("c", 32) + "-workspace-fixture",
	}
	launch := Launch{
		LaunchRequest: filepath.Join(credentials, "launch.json"), CredentialsDir: credentials,
		InstanceDirectory: filepath.Join(root, "instances", descriptor.InstanceID), InstanceID: descriptor.InstanceID,
		RequestID: descriptor.RequestID, InvocationID: strings.Repeat("d", 32),
	}
	for _, dir := range []string{credentials, launch.InstanceDirectory} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	writeSnapshot(t, &launch, append(data, '\n'))
	return launch, descriptor
}

func writeSnapshot(t *testing.T, launch *Launch, data []byte) {
	t.Helper()
	if err := os.WriteFile(launch.LaunchRequest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	launch.Digest = hex.EncodeToString(sum[:])
}

func TestDescriptorRejectsUnsupportedSyntax(t *testing.T) {
	launch, _ := launchFixture(t)
	raw, err := os.ReadFile(launch.LaunchRequest)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutated := range map[string]string{
		"duplicate key":     strings.Replace(string(raw), `"schema":1`, `"schema":1,"schema":1`, 1),
		"wrong case":        strings.Replace(string(raw), `"schema":1`, `"Schema":1`, 1),
		"unknown field":     strings.Replace(string(raw), `"schema":1`, `"schema":1,"unknown":0`, 1),
		"null":              strings.Replace(string(raw), `"schema":1`, `"schema":null`, 1),
		"null predecessor":  strings.Replace(string(raw), `"schema":1`, `"schema":1,"replaces_request_id":null`, 1),
		"empty predecessor": strings.Replace(string(raw), `"schema":1`, `"schema":1,"replaces_request_id":""`, 1),
		"same predecessor":  strings.Replace(string(raw), `"schema":1`, `"schema":1,"replaces_request_id":"`+launch.RequestID+`"`, 1),
		"zero binding":      strings.Replace(string(raw), `"binding_revision":7`, `"binding_revision":0`, 1),
		"trailing object":   string(raw) + "{}",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeDescriptor([]byte(mutated)); !errors.Is(err, ErrIdentity) {
				t.Fatalf("bad descriptor returned %v", err)
			}
		})
	}
}

func TestLaunchRefusesMismatchedIdentityBeforeListening(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *Launch){
		"wrong digest":              func(_ *testing.T, l *Launch) { l.Digest = strings.Repeat("0", 64) },
		"wrong request":             func(_ *testing.T, l *Launch) { l.RequestID = l.InstanceID },
		"wrong credential snapshot": func(_ *testing.T, l *Launch) { l.CredentialsDir = filepath.Dir(l.CredentialsDir) },
		"wrong instance directory":  func(_ *testing.T, l *Launch) { l.InstanceDirectory = filepath.Dir(l.InstanceDirectory) },
		"no systemd invocation":     func(_ *testing.T, l *Launch) { l.InvocationID = strings.Repeat("0", 32) },
		"malformed auth path":       func(_ *testing.T, l *Launch) { l.AuthDirectory = "/fixture/dotdir/wrong" },
		"oversized descriptor":      func(t *testing.T, l *Launch) { writeSnapshot(t, l, []byte(strings.Repeat(" ", descriptorLimit+1))) },
		"inexact private mode": func(t *testing.T, l *Launch) {
			if err := os.Chmod(l.InstanceDirectory, 0o750); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			launch, _ := launchFixture(t)
			original := launch.InstanceDirectory
			change(t, &launch)
			if err := run(t.Context(), launch, func(string) error { return nil }); !errors.Is(err, ErrIdentity) {
				t.Fatalf("mismatched launch returned %v", err)
			}
			if _, err := os.Lstat(filepath.Join(original, "control.sock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("listener present after rejected launch: %v", err)
			}
		})
	}
}

func TestExecutableMustBeExactAdmittedApplication(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(root, "bin", "workspace-portal")); err != nil {
		t.Fatal(err)
	}
	if err := verifyAppExecutable(root); !errors.Is(err, ErrIdentity) {
		t.Fatalf("aliased executable returned %v", err)
	}
}

func TestPassiveSupervisorStartupObservationAndShutdown(t *testing.T) {
	launch, descriptor := launchFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, launch, func(root string) error {
			if root != descriptor.AppStorePath {
				return ErrIdentity
			}
			return nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("supervisor did not shut down")
		}
	})

	directory, err := os.Open(launch.InstanceDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	path := filepath.Join(launch.InstanceDirectory, "control.sock")
	address := filepath.Join("/proc/self/fd", strconv.FormatUint(uint64(directory.Fd()), 10), "control.sock")
	waitFor(t, func() bool {
		info, err := os.Lstat(path)
		return err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0o600
	})

	// A second bootstrap has no authority to adopt or unlink the live listener.
	if err := run(t.Context(), launch, func(string) error { return nil }); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("second bootstrap returned %v", err)
	}
	observeRequestFixture(t, address, "{\"version\":1,\"operation\":\"start--\"}\n", false)
	observation := observeRequestFixture(t, address, observeRequest, true)
	if observation.Version != protocolVersion || observation.Descriptor != descriptor || observation.Digest != launch.Digest ||
		observation.PID != os.Getpid() || observation.InvocationID != launch.InvocationID ||
		observation.PIDStart == "" || observation.BootID == "" || !strings.HasPrefix(observation.ControlGroup, "/") {
		t.Fatalf("unexpected observation: %+v", observation)
	}
	workerInput, err := (WorkerWireRequest{Version: WorkerWireVersion, Operation: WorkerWireStart,
		Host: observation.WorkerHost(), Worker: WorkerRequestRef{Member: "lead", RequestID: startID, Digest: strings.Repeat("a", 64)},
	}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	observeRequestFixture(t, address, string(workerInput), false)
	entries, err := os.ReadDir(launch.InstanceDirectory)
	if err != nil || len(entries) != 1 || entries[0].Name() != "control.sock" {
		t.Fatalf("unexpected passive effects: %v, %v", entries, err)
	}
	cancel()
	waitFor(t, func() bool {
		_, err := os.Lstat(path)
		return errors.Is(err, os.ErrNotExist)
	})
}

func observeRequestFixture(t *testing.T, address, request string, accepted bool) Observation {
	t.Helper()
	conn, err := net.DialTimeout("unix", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(conn)
	if err != nil && (accepted || !errors.Is(err, syscall.ECONNRESET)) {
		t.Fatal(err)
	}
	if !accepted {
		if len(body) != 0 {
			t.Fatalf("unsupported request returned %s", body)
		}
		return Observation{}
	}
	var observation Observation
	if err := json.Unmarshal(body, &observation); err != nil {
		t.Fatal(err)
	}
	return observation
}

func waitFor(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("supervisor fixture did not reach expected state")
}

func TestManagedNewMarkerRefusesUnqualifiedFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "share", "dev-workspace", "snajpagent-managed-new.json")
	if got, err := ReadManagedNewMarker(root); err != nil || got {
		t.Fatalf("unmarked app = %v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const exact = `{"schema":1,"managed_new_contract":1}`
	if err := os.WriteFile(path, []byte(exact+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadManagedNewMarker(root); err == nil || got {
		t.Fatalf("writable marker = %v, %v", got, err)
	}
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadManagedNewMarker(root); os.Geteuid() == 0 && (err != nil || !got) ||
		os.Geteuid() != 0 && (err == nil || got) {
		t.Fatalf("read-only marker with UID %d = %v, %v", os.Geteuid(), got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere"), path); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadManagedNewMarker(root); err == nil || got {
		t.Fatalf("symlink marker = %v, %v", got, err)
	}
}

func TestManagedSessionMarkerUsesExactSharedWire(t *testing.T) {
	for _, test := range []struct {
		name, file, wire string
		read             func(string) (bool, error)
	}{
		{"managed-session", "snajpagent-managed-session.json", `{"schema":1,"managed_session_contract":1}`, ReadManagedSessionMarker},
		{"native-team", "snajpagent-native-team.json", `{"schema":1,"native_team_contract":1}`, ReadNativeTeamMarker},
		{"native-team-fallback", "snajpagent-native-team-fallback.json", `{"schema":1,"native_team_fallback_contract":1}`, ReadNativeTeamFallbackMarker},
		{"native-team-goals", "snajpagent-native-team-goals.json", `{"schema":1,"native_team_goals_contract":1}`, ReadNativeTeamGoalsMarker},
		{"native-direct", "snajpagent-native-direct.json", `{"schema":1,"native_direct_contract":1}`, ReadNativeDirectMarker},
		{"native-file-continuity", "snajpagent-native-file-continuity.json", `{"schema":1,"native_file_continuity_contract":1}`, ReadNativeFileContinuityMarker},
	} {
		t.Run(test.name, func(t *testing.T) {
			testExactManagedMarker(t, test.file, test.wire, test.read)
		})
	}
}

func testExactManagedMarker(t *testing.T, file, wire string, read func(string) (bool, error)) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "share", "dev-workspace", file)
	if enabled, err := read(root); err != nil || enabled {
		t.Fatalf("unmarked output: %v, %v", enabled, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "\n\n", "\n"} {
		if err := os.WriteFile(path, []byte(wire+suffix), 0444); err != nil {
			t.Fatal(err)
		}
		enabled, err := read(root)
		want := suffix == "\n" && os.Geteuid() == 0
		if enabled != want || (err == nil) != want {
			t.Fatalf("shared marker: %v, %v, want %v", enabled, err, want)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
