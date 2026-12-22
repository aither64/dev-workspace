package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

type provisionFixture struct {
	root, state, workspace, registry, profile, authority, executable, packageRoot string
	transition, creation                                                          *os.File
	declaration                                                                   snajpagentNewAuthority
	args                                                                          []string
}

func newProvisionFixture(t *testing.T) provisionFixture {
	t.Helper()
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("provisioning requires the registered non-root owner")
	}
	root := t.TempDir()
	f := provisionFixture{
		root: root, state: filepath.Join(root, "state"), workspace: filepath.Join(root, "work"),
		registry: filepath.Join(root, "registry.json"), profile: filepath.Join(root, "profile"),
		authority:   filepath.Join(root, "runtime", "example", "authority"),
		packageRoot: filepath.Join(root, "package"),
	}
	f.executable = filepath.Join(f.packageRoot, "bin", "workspace-portal")
	for _, dir := range []string{f.state, f.workspace, f.authority, filepath.Dir(f.executable)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.write(t, f.executable, "fixture executable")
	f.write(t, f.registry, `{"schema":1,"workspaces":[{"name":"example","root":`+provisionJSON(t, f.workspace)+`,"hostname":"example.test"}]}`)
	if err := os.Symlink(f.packageRoot, f.profile); err != nil {
		t.Fatal(err)
	}
	var err error
	f.transition, err = os.OpenFile(filepath.Join(f.state, "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.transition.Close() })
	f.creation, err = os.Open(f.authority)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.creation.Close() })
	for _, file := range []*os.File{f.transition, f.creation} {
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := readCommunicationProfileIdentity(f.profile)
	if err != nil {
		t.Fatal(err)
	}
	token := provisionJSON(t, []any{profile.device, profile.inode, profile.ctimeSec, profile.ctimeNSec,
		profile.mtimeSec, profile.mtimeNSec, profile.target})
	f.declaration = snajpagentNewAuthority{
		Schema: 1, WorkspaceName: "example", WorkspaceRoot: f.workspace, GatewayProvider: "test-gateway",
		OwnerUID: os.Geteuid(), OwnerHome: f.root, StateRoot: filepath.Join(f.root, "native"),
		HostHelper: fixtureSnajpagentHostHelper, NixStore: fixtureSnajpagentNixStore,
	}
	f.args = []string{
		"--workspace", f.workspace, "--workspace-name", "example", "--registry", f.registry,
		"--state-root", f.state, "--package-root", f.packageRoot, "--host-profile", f.profile,
		"--transition-lock", f.transition.Name(), "--lock-mode", "exclusive", "--profile-identity", token,
		"--authority-dir", f.authority,
	}
	return f
}

func provisionJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f provisionFixture) write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f provisionFixture) decision(t *testing.T, phase string) snajpagentProvisionDecision {
	t.Helper()
	state, declaration := "first-use", f.declaration
	if phase == "verify-read" {
		state, declaration.Schema, declaration.GatewayTurns = "created", 3, "read"
	}
	return snajpagentProvisionDecision{
		Decision: state, Attempt: "recorded-fixture-attempt", Phase: phase, UID: os.Geteuid(),
		Name: "example", Workspace: f.workspace, StateRoot: f.state, Package: f.packageRoot,
		Declaration: json.RawMessage(provisionJSON(t, declaration)),
	}
}

func (f provisionFixture) invoke(t *testing.T, phase, data, fault string, transition, creation *os.File) ([]byte, error) {
	t.Helper()
	args := append([]string{"-test.run=^TestSnajpagentManagedProvisionChild$", "--"}, f.args...)
	args = append(args, "--phase", phase)
	cmd := exec.Command(os.Args[0], args...)
	cmd.ExtraFiles = []*os.File{nil, transition, creation} // FD 3 unused. The parent originals go to 4 and 5.
	cmd.Env = append(os.Environ(),
		"DEV_WORKSPACES_RUNTIME_DIR="+filepath.Join(f.root, "runtime"), "DEV_WORKSPACES_NAMESPACE=dev-workspaces",
		"PROVISION_FIXTURE_CHILD=1", "PROVISION_FIXTURE_FAULT="+fault, "PROVISION_FIXTURE_EXECUTABLE="+f.executable,
		"PROVISION_FIXTURE_DECLARATION="+string(f.decision(t, phase).Declaration))
	cmd.Stdin = strings.NewReader(data)
	return cmd.CombinedOutput()
}

func TestSnajpagentManagedProvisionChild(t *testing.T) {
	if os.Getenv("PROVISION_FIXTURE_CHILD") != "1" {
		return
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	if os.Getenv("PROVISION_FIXTURE_FAULT") == "runtime-dispatch" {
		if err := handleSnajpagentRuntime(append([]string{"provision-managed"}, args...)); !errors.Is(err, errSnajpagentProvision) {
			t.Fatalf("runtime provision dispatch did not refuse incomplete decision: %v", err)
		}
		return
	}
	options, err := parseSnajpagentProvision(args)
	if err != nil {
		t.Fatal(err)
	}
	decl, err := decodeSnajpagentNewAuthority([]byte(os.Getenv("PROVISION_FIXTURE_DECLARATION")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fault := os.Getenv("PROVISION_FIXTURE_FAULT")
	if fault == "wrong-runtime" {
		t.Setenv("DEV_WORKSPACES_RUNTIME_DIR", filepath.Dir(options.authorityDir))
	}
	executable := os.Getenv("PROVISION_FIXTURE_EXECUTABLE")
	if fault == "wrong-executable" {
		executable = os.Args[0]
	}
	checks := 0
	load := func() (snajpagentNewAuthority, error) {
		current := decl
		if fault == "declaration-drift" && checks > 0 {
			current.GatewayProvider = "other-gateway"
		}
		return current, nil
	}
	qualify := func(serve serveOptions, current snajpagentNewAuthority) (string, error) {
		if current != decl || serve.authorityDir != options.authorityDir ||
			serve.userStateRoot != options.scope.UserStateRoot || serve.packageRoot != options.packageRoot ||
			serve.workspace != options.scope.Workspace || serve.workspaceName != options.scope.WorkspaceName ||
			serve.hostProfile != options.profile || serve.transitionLock != options.lock {
			t.Fatal("package qualification received different scope")
		}
		checks++
		switch fault {
		case "qualification-missing":
			return "", errors.New("fixture qualification missing")
		case "native-drift":
			if checks > 1 {
				return "/fixture/other-native", nil
			}
		case "profile-drift", "registry-drift", "authority-drift", "transition-drift":
			if checks == 1 {
				switch fault {
				case "profile-drift":
					if err := os.Rename(options.profile, options.profile+".old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(options.packageRoot, options.profile); err != nil {
						t.Fatal(err)
					}
				case "registry-drift":
					if err := os.WriteFile(options.registry, []byte(`{"schema":1,"workspaces":[]}`), 0600); err != nil {
						t.Fatal(err)
					}
				case "authority-drift":
					if err := os.Rename(options.authorityDir, options.authorityDir+".old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(options.authorityDir, 0700); err != nil {
						t.Fatal(err)
					}
				case "transition-drift":
					if err := os.Rename(options.lock, options.lock+".old"); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(options.lock, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
		case "cancel-before-store":
			leaf := userstate.WorkspaceDirectory(serve.userStateRoot, "portal", serve.workspace)
			if _, err := os.Stat(leaf); err == nil {
				cancel()
			}
		case "lost-ack":
			record := inputdelivery.ManagedProvisionPath(serve.userStateRoot, serve.workspace)
			if _, err := os.Stat(record); err == nil {
				cancel()
			}
		}
		return "/fixture/native", nil
	}
	err = runSnajpagentManagedProvision(ctx, args, os.Stdin, executable, load, qualify)
	if err != nil {
		t.Fatalf("provision command refused: %v", err)
	}
	for _, fd := range []uintptr{retainedInventoryTransitionFD, snajpagentProvisionAuthorityFD} {
		if _, err := unix.FcntlInt(fd, unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
			t.Fatalf("successful child still owns FD %d: %v", fd, err)
		}
	}
}

func (f provisionFixture) run(t *testing.T, phase, fault string, wantOK bool) {
	t.Helper()
	out, err := f.invoke(t, phase, provisionJSON(t, f.decision(t, phase)), fault, f.transition, f.creation)
	if (err == nil) != wantOK || err != nil && !bytes.Contains(out, []byte("provision command refused:")) {
		t.Fatalf("%s %s success=%t, want %t: %v\n%s", phase, fault, err == nil, wantOK, err, out)
	}
	f.checkParentExclusion(t)
}

func (f provisionFixture) checkParentExclusion(t *testing.T) {
	t.Helper()
	for _, owner := range []*os.File{f.transition, f.creation} {
		if !retainedInventoryHasLock(int(owner.Fd()), "exclusive") {
			t.Fatalf("parent lost %s exclusion", filepath.Base(owner.Name()))
		}
		// Replaced names no longer refer to the original parent description.
		before, err := owner.Stat()
		if err != nil {
			t.Fatal(err)
		}
		path := owner.Name()
		if current, err := os.Stat(path); err != nil || !os.SameFile(before, current) {
			path += ".old"
		}
		other, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		err = unix.Flock(int(other.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		_ = other.Close()
		if !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("independent contender for %s got %v", filepath.Base(path), err)
		}
	}
}

func (f provisionFixture) requireNoStore(t *testing.T) {
	t.Helper()
	for _, path := range []string{inputdelivery.ManagedProvisionPath(f.state, f.workspace), inputdelivery.ManagedPath(f.state, f.workspace)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refusal created %s: %v", filepath.Base(path), err)
		}
	}
}

func TestSnajpagentManagedProvisionDispatch(t *testing.T) {
	f := newProvisionFixture(t)
	// An incomplete decision fails before consulting the installed declaration.
	out, err := f.invoke(t, "create", `{"phase":"create"}`, "runtime-dispatch", f.transition, f.creation)
	if err != nil {
		t.Fatalf("runtime dispatch: %v\n%s", err, out)
	}
	f.requireNoStore(t)
	f.checkParentExclusion(t)
}

func TestSnajpagentManagedProvisionCreateAndVerify(t *testing.T) {
	f := newProvisionFixture(t)
	f.run(t, "verify-read", "", false)
	f.requireNoStore(t)
	if _, err := os.Lstat(filepath.Join(f.state, "portal")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verify-read created the portal directory: %v", err)
	}
	f.run(t, "create", "", true)
	record := inputdelivery.ManagedProvisionPath(f.state, f.workspace)
	database := inputdelivery.ManagedPath(f.state, f.workspace)
	before := make(map[string]os.FileInfo)
	for _, path := range []string{record, database, filepath.Dir(record), filepath.Join(f.state, "portal")} {
		info, err := os.Lstat(path)
		want := os.FileMode(0600)
		if path == filepath.Dir(record) || path == filepath.Join(f.state, "portal") {
			want = 0700
		}
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("ownership path %s: %v (%v)", filepath.Base(path), info, err)
		}
		before[path] = info
	}
	f.run(t, "create", "", false)
	f.run(t, "verify-read", "", true)
	for _, path := range []string{record, database} {
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(before[path], after) || after.ModTime() != before[path].ModTime() {
			t.Fatalf("verify-read replaced or changed %s: %v", filepath.Base(path), err)
		}
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		f.run(t, "verify-read", "", false)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("verify-read rebuilt %s: %v", filepath.Base(path), err)
		}
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
	for _, namespace := range []string{"portal", "snajpagent"} {
		name := filepath.Join(f.state, namespace)
		if err := os.Rename(name, name+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(name+".saved", name); err != nil {
			t.Fatal(err)
		}
		f.run(t, "verify-read", "", false)
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(name+".saved", name); err != nil {
			t.Fatal(err)
		}
	}
	f.run(t, "verify-read", "", true)
}

func TestSnajpagentManagedProvisionAdmission(t *testing.T) {
	for _, fault := range []string{"wrong-runtime", "wrong-executable", "qualification-missing", "native-drift",
		"declaration-drift", "profile-drift", "registry-drift", "authority-drift", "transition-drift", "cancel-before-store"} {
		t.Run(fault, func(t *testing.T) {
			f := newProvisionFixture(t)
			f.run(t, "create", fault, false)
			f.requireNoStore(t)
		})
	}
	t.Run("lost acknowledgement", func(t *testing.T) {
		f := newProvisionFixture(t)
		f.run(t, "create", "lost-ack", false)
		f.run(t, "create", "", false)
		for _, path := range []string{inputdelivery.ManagedProvisionPath(f.state, f.workspace), inputdelivery.ManagedPath(f.state, f.workspace)} {
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("uncertainty discarded %s: %v", filepath.Base(path), err)
			}
		}
	})
}

func TestSnajpagentManagedProvisionRequiresActualExclusiveDescriptions(t *testing.T) {
	f := newProvisionFixture(t)
	data := provisionJSON(t, f.decision(t, "create"))
	for _, test := range []struct {
		name                  string
		transition, authority *os.File
	}{
		{name: "missing authority", transition: f.transition},
		{name: "swapped", transition: f.creation, authority: f.transition},
		{name: "wrong inode", transition: f.transition, authority: f.transition},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, err := f.invoke(t, "create", data, "", test.transition, test.authority)
			if err == nil || !bytes.Contains(out, []byte("provision command refused:")) {
				t.Fatalf("invalid inherited descriptors sent to provisioning: %v\n%s", err, out)
			}
			f.checkParentExclusion(t)
		})
	}
	for i, owner := range []*os.File{f.transition, f.creation} {
		t.Run(filepath.Base(owner.Name()), func(t *testing.T) {
			unlocked, err := os.Open(owner.Name())
			if err != nil {
				t.Fatal(err)
			}
			defer unlocked.Close()
			inherited := []*os.File{f.transition, f.creation}
			inherited[i] = unlocked
			out, err := f.invoke(t, "create", data, "", inherited[0], inherited[1])
			if err == nil || !bytes.Contains(out, []byte("provision command refused:")) {
				t.Fatalf("separately opened contended inode passed: %v\n%s", err, out)
			}
			f.checkParentExclusion(t)
			if err := unix.Flock(int(owner.Fd()), unix.LOCK_SH); err != nil {
				t.Fatal(err)
			}
			f.runAfterSharedRefusal(t, owner)
			f.checkParentExclusion(t)
		})
	}
	f.requireNoStore(t)
}

func (f provisionFixture) runAfterSharedRefusal(t *testing.T, owner *os.File) {
	t.Helper()
	out, err := f.invoke(t, "create", provisionJSON(t, f.decision(t, "create")), "", f.transition, f.creation)
	if err == nil || !bytes.Contains(out, []byte("provision command refused:")) ||
		!retainedInventoryHasLock(int(owner.Fd()), "shared") {
		t.Fatalf("shared lock admitted or changed: %v\n%s", err, out)
	}
	if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

func TestSnajpagentManagedProvisionDirectoryAndPriorAbsence(t *testing.T) {
	for _, unsafe := range []string{"writable parent", "symlink parent", "nonprivate leaf", "record", "db", "wal", "shm", "journal"} {
		t.Run(unsafe, func(t *testing.T) {
			f := newProvisionFixture(t)
			portal := filepath.Join(f.state, "portal")
			record := inputdelivery.ManagedProvisionPath(f.state, f.workspace)
			db := inputdelivery.ManagedPath(f.state, f.workspace)
			path, mode := "", os.FileMode(0)
			switch unsafe {
			case "writable parent":
				path, mode = portal, 0700
			case "symlink parent":
				if err := os.Symlink(f.workspace, portal); err != nil {
					t.Fatal(err)
				}
			case "nonprivate leaf":
				path, mode = filepath.Dir(record), 0750
			case "record":
				path = record
			case "db":
				path = db
			default:
				path = db + "-" + unsafe
			}
			if mode != 0 {
				if err := os.MkdirAll(path, mode); err != nil {
					t.Fatal(err)
				}
				if unsafe == "writable parent" {
					if err := os.Chmod(path, 0720); err != nil {
						t.Fatal(err)
					}
				}
			} else if path != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				f.write(t, path, "earlier attempt")
			}
			f.run(t, "create", "", false)
			for _, name := range []string{record, db} {
				if name != path {
					if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("refused setup created %s: %v", filepath.Base(name), err)
					}
				}
			}
			if mode == 0 && path != "" {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "earlier attempt" {
					t.Fatalf("refusal altered evidence: %v", err)
				}
			}
		})
	}
}

func TestSnajpagentManagedProvisionClosedDecision(t *testing.T) {
	f := newProvisionFixture(t)
	args := append(slices.Clone(f.args), "--phase", "create")
	options, err := parseSnajpagentProvision(args)
	if err != nil {
		t.Fatal(err)
	}
	valid := provisionJSON(t, f.decision(t, "create"))
	boundary := valid + strings.Repeat(" ", snajpagentProvisionInputLimit-len(valid))
	for _, data := range []string{valid, boundary} {
		if _, _, err := readSnajpagentProvisionDecision(strings.NewReader(data), options); err != nil {
			t.Fatalf("valid bounded decision refused: %v", err)
		}
	}
	for _, data := range []string{
		"", valid + "{}", boundary + " ", strings.Replace(valid, `"first-use"`, `null`, 1),
		strings.Replace(valid, `"first-use"`, `"created"`, 1),
		strings.Replace(valid, `"first-use"`, `true`, 1),
		strings.Replace(valid, `"create"`, `"verify-read"`, 1),
		strings.Replace(valid, `"example"`, `"another"`, 1),
		strings.Replace(valid, provisionJSON(t, f.state), `"/wrong-state"`, 1),
		strings.Replace(valid, provisionJSON(t, f.workspace), `"/wrong-workspace"`, 1),
		strings.Replace(valid, provisionJSON(t, f.packageRoot), `"/wrong-package"`, 1),
		strings.Replace(valid, `"uid":`+provisionJSON(t, os.Geteuid()), `"uid":0`, 1),
		strings.Replace(valid, `"owner_uid":`+provisionJSON(t, os.Geteuid()), `"owner_uid":`+provisionJSON(t, os.Geteuid()+1), 1),
		strings.Replace(valid, `"recorded-fixture-attempt"`, `""`, 1),
		strings.Replace(valid, `"attempt":`, `"additional":1,"attempt":`, 1),
		strings.Replace(valid, `"attempt":`, `"attempt":"shadow","attempt":`, 1),
		strings.Replace(valid, `"schema":1`, `"schema":1,"schema":1`, 1),
		strings.Replace(valid, `"schema":1`, `"schema":2,"gateway_text_v1":true`, 1),
	} {
		if _, _, err := readSnajpagentProvisionDecision(strings.NewReader(data), options); err == nil {
			t.Fatalf("accepted invalid decision of %d bytes", len(data))
		}
	}
	wrongProof := f.decision(t, "verify-read")
	options.phase = "verify-read"
	wrongProof.Decision = "first-use"
	if _, _, err := readSnajpagentProvisionDecision(strings.NewReader(provisionJSON(t, wrongProof)), options); err == nil {
		t.Fatal("verify-read accepted fresh-use proof")
	}
	wrongProof.Decision = "created"
	write := strings.Replace(provisionJSON(t, wrongProof), `"gateway_turns":"read"`, `"gateway_turns":"write"`, 1)
	if _, _, err := readSnajpagentProvisionDecision(strings.NewReader(write), options); err == nil {
		t.Fatal("verify-read accepted schema-3 write mode")
	}
	for _, key := range []string{"--profile-identity", "--lock-mode", "--authority-dir", "--phase"} {
		bad := slices.Clone(args)
		i := slices.Index(bad, key)
		if i < 0 {
			t.Fatalf("fixture missing %s", key)
		}
		if _, err := parseSnajpagentProvision(slices.Delete(bad, i, i+2)); err == nil {
			t.Fatalf("accepted missing %s", key)
		}
	}
	options.phase = "create"
	if _, _, err := readSnajpagentProvisionDecision(io.MultiReader(strings.NewReader(valid), failedProvisionInput{}), options); err == nil {
		t.Fatal("accepted unreadable stdin")
	}
}

type failedProvisionInput struct{}

func (failedProvisionInput) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
