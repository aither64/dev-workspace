//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func TestServeCodexClientUsesSelectedRuntime(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stock := filepath.Dir(filepath.Dir(exe))
	root := t.TempDir()
	options := serveOptions{
		workspace: root, hostProfile: filepath.Join(root, "profile"),
		packageRoot: filepath.Join(root, "runtime"), codexSocket: filepath.Join(root, "codex.sock"),
		userStateRoot: filepath.Join(root, "state"),
	}
	for _, tc := range []struct {
		name      string
		selection *portalServingSelection
		want      string
	}{
		{"stock", nil, stock},
		{"display", &portalServingSelection{executable: exe}, options.packageRoot},
		{"paired", &portalServingSelection{executable: exe, freshManagedNew: true}, options.packageRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options.serving = tc.selection
			client := newServeCodexClient(&options, nil)
			defer client.Close()
			if client.PackageRoot != tc.want || client.HostProfile != options.hostProfile {
				t.Fatalf("Codex package %q, profile %q", client.PackageRoot, client.HostProfile)
			}
		})
	}
}

func TestNamingPackageFollowsServingExecutable(t *testing.T) {
	options := serveOptions{packageRoot: "/runtime"}
	if got := options.namingPackageRoot(); got != "/runtime" {
		t.Fatalf("stock naming package %q", got)
	}
	options.serving = &portalServingSelection{
		executable: "/viewer/bin/workspace-portal", packageRoot: "/incumbent",
	}
	if got := options.namingPackageRoot(); got != "/viewer" {
		t.Fatalf("paired naming package %q", got)
	}
}

func TestPortalServingDeclaration(t *testing.T) {
	root := "/nix/store/" + strings.Repeat("a", 32) + "-dev-workspace-runtime"
	reader := "/nix/store/" + strings.Repeat("b", 32) + "-snajpagent-reader/bin/snajpagent"
	options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: root}
	valid := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
		RuntimeRoot: root, Reader: reader}
	for _, name := range []string{"exact", "fresh-writer", "original-reader", "other-workspace", "other-root", "other-runtime", "wrong-reader"} {
		t.Run(name, func(t *testing.T) {
			decl := valid
			switch name {
			case "fresh-writer":
				decl.FreshManagedNew = true
			case "original-reader":
				decl.Reader = ""
			case "other-workspace":
				decl.WorkspaceName = "other"
			case "other-root":
				decl.WorkspaceRoot = "/workspace/other"
			case "other-runtime":
				decl.RuntimeRoot = strings.Replace(root, "-runtime", "-other", 1)
			case "wrong-reader":
				decl.Reader = "/tmp/snajpagent"
			}
			data, err := json.Marshal(decl)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodePortalServingDeclaration(data, options, false)
			if name == "exact" || name == "fresh-writer" || name == "original-reader" {
				if err != nil || got != decl {
					t.Fatalf("declared pair was refused: %v", err)
				}
			} else if err == nil {
				t.Fatal("foreign pair was accepted")
			}
		})
	}
}

func TestPortalServingPackagePinsIncumbent(t *testing.T) {
	runtime := "/nix/store/" + strings.Repeat("a", 32) + "-runtime"
	reader := "/nix/store/" + strings.Repeat("b", 32) + "-reader/bin/snajpagent"
	paired := "/nix/store/" + strings.Repeat("c", 32) + "-paired"
	web := "/nix/store/" + strings.Repeat("d", 32) + "-web"
	options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: runtime,
		devSession: filepath.Join(paired, "bin", "dev-session")}
	incumbent := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
		RuntimeRoot: runtime, Reader: reader, FreshManagedNew: true}
	for _, name := range []string{
		"exact", "ordinary", "display-child", "command", "attach", "wrong-cli", "missing-pair", "foreign-workspace", "foreign-runtime",
		"missing-original-reader", "missing-display-reader", "invalid-display-reader", "without-intake",
		"chained-pair", "self-pair", "runtime-pair",
	} {
		t.Run(name, func(t *testing.T) {
			opts := options
			declaration, selected := incumbent, incumbent
			declaration.PairedPackage = paired
			root := web
			child := strings.Replace(reader, "-reader", "-child", 1)
			switch name {
			case "ordinary":
				root = paired
			case "wrong-cli":
				opts.devSession = filepath.Join(web, "bin", "dev-session")
			case "foreign-workspace":
				selected.WorkspaceRoot = "/workspace/other"
			case "foreign-runtime":
				selected.RuntimeRoot = web
			case "display-child":
				declaration.Reader = child
			case "attach":
				declaration.Reader = child
				opts.devSession = ""
				opts.pairedCommand = true
			case "missing-original-reader":
				selected.Reader = ""
			case "missing-display-reader":
				declaration.Reader = ""
			case "invalid-display-reader":
				declaration.Reader = "/tmp/snajpagent"
			case "without-intake":
				selected.FreshManagedNew = false
			case "chained-pair":
				selected.PairedPackage = web
			case "self-pair":
				declaration.PairedPackage = web
				opts.devSession = filepath.Join(web, "bin", "dev-session")
			case "runtime-pair":
				declaration.PairedPackage = runtime
			}
			read := func(root string) ([]byte, error) {
				switch root {
				case web:
					return json.Marshal(declaration)
				case paired:
					if name != "missing-pair" {
						return json.Marshal(selected)
					}
				}
				return nil, os.ErrNotExist
			}
			allowServeOnly := name != "command" && name != "attach" && name != "ordinary"
			executable := filepath.Join(root, "bin", "workspace-portal")
			got, err := readPortalServingPackage(opts, executable, allowServeOnly, read)
			if name == "exact" || name == "ordinary" || name == "display-child" || name == "attach" {
				if err != nil || got.packageRoot != paired || got.executable != executable ||
					!got.freshManagedNew || got.reader != incumbent.Reader {
					t.Fatalf("selected package was not the incumbent: %v", err)
				}
				want := ""
				if name == "display-child" || name == "attach" {
					want = child
				}
				if got.pairedReader != want {
					t.Fatalf("selected different display reader: %q, want %q", got.pairedReader, want)
				}
				wantCLI := filepath.Join(web, "bin", "dev-session")
				if name == "ordinary" {
					wantCLI = ""
				}
				if gotCLI := got.pairedLifecycleCLI(); gotCLI != wantCLI {
					t.Fatalf("lifecycle CLI = %q, want %q", gotCLI, wantCLI)
				}
			} else if !errors.Is(err, errPortalServingSelection) {
				t.Fatalf("invalid serving pair was not refused: %v", err)
			}
		})
	}
}

func TestPortalServingSelectionRechecksProfileAndUnit(t *testing.T) {
	directory := t.TempDir()
	profile, unitLink := filepath.Join(directory, "profile"), filepath.Join(directory, "selected.service")
	runtime, unit := filepath.Join(directory, "runtime"), filepath.Join(directory, "reviewed.service")
	if err := os.Mkdir(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	relink := func(path, target string) {
		t.Helper()
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	relink(profile, runtime)
	relink(unitLink, unit)
	stamp, err := readCommunicationProfileIdentity(profile)
	if err != nil {
		t.Fatal(err)
	}
	check := func() error { return checkPortalServingSelection(profile, stamp, runtime, unitLink, unit) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	relink(unitLink, unit+".other")
	if check() == nil {
		t.Fatal("replaced service link kept serving authority")
	}
	relink(unitLink, unit)
	relink(profile, runtime)
	if check() == nil {
		t.Fatal("reselected profile kept stale authority")
	}
}

func TestPortalServingWorktreeChecksOwnerLinksFromSessionHome(t *testing.T) {
	root := t.TempDir()
	home, session := filepath.Join(root, "owner"), filepath.Join(root, "session")
	runtime, paired := filepath.Join(root, "runtime"), filepath.Join(root, "paired")
	unitName := "workspace-portal@fixture.service"
	unitLink := filepath.Join(home, ".config", "systemd", "user", unitName)
	cliLink := filepath.Join(home, "bin", "dev-session")
	unit := filepath.Join(paired, "share", "dev-workspace", "portal-serving", unitName)
	cli := filepath.Join(paired, "bin", "dev-session")
	profile := filepath.Join(home, "profile")
	for _, directory := range []string{session, runtime, filepath.Dir(unitLink), filepath.Dir(cliLink), filepath.Dir(unit), filepath.Dir(cli)} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{unit, cli} {
		if err := os.WriteFile(file, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range [][2]string{{runtime, profile}, {unit, unitLink}, {cli, cliLink}} {
		if err := os.Symlink(link[0], link[1]); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", session)
	t.Setenv("DEV_WORKSPACE_HOST_HOME", "")
	command := snajpagentArchiveOptions{workspaceName: "fixture", packageRoot: runtime, hostProfile: profile, worktree: true}
	selection := portalServingSelection{packageRoot: paired, freshManagedNew: true}
	if err := bindPortalServingLinks(snajpagentArchiveServeOptions(command), &selection); err == nil {
		t.Fatal("paired worktree proof found host links under session HOME")
	}

	t.Setenv("DEV_WORKSPACE_HOST_HOME", home)
	if err := bindPortalServingLinks(snajpagentArchiveServeOptions(command), &selection); err != nil {
		t.Fatalf("paired worktree proof did not find the owner's real links: %v", err)
	}
	if os.Getenv("HOME") != session {
		t.Fatal("link selection changed the session HOME")
	}
	archive := command
	archive.worktree = false
	ordinary := portalServingSelection{packageRoot: paired, freshManagedNew: true}
	if err := bindPortalServingLinks(snajpagentArchiveServeOptions(archive), &ordinary); err == nil {
		t.Fatal("another command inherited the worktree-only link selection")
	}
	if err := os.Remove(cliLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(runtime, "bin", "dev-session"), cliLink); err != nil {
		t.Fatal(err)
	}
	if selection.check() == nil {
		t.Fatal("crossed public CLI link retained paired worktree authority")
	}
}

func TestPortalServingReaderKeepsOriginalWriter(t *testing.T) {
	writer := filepath.Join(t.TempDir(), "writer")
	if err := os.WriteFile(writer, nil, 0600); err != nil {
		t.Fatal(err)
	}
	pairedWriter := filepath.Join(filepath.Dir(writer), "paired-writer")
	if err := os.WriteFile(pairedWriter, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ownWriter := filepath.Join(filepath.Dir(writer), "own-writer")
	if err := os.WriteFile(ownWriter, nil, 0600); err != nil {
		t.Fatal(err)
	}
	previousWriter := filepath.Join(filepath.Dir(writer), "previous-writer")
	if err := os.WriteFile(previousWriter, nil, 0600); err != nil {
		t.Fatal(err)
	}
	reader := filepath.Join(t.TempDir(), "reader")
	child := filepath.Join(filepath.Dir(reader), "child")
	var withheld bool
	selection := portalServingSelection{writer: writer, pairedWriter: pairedWriter, primaryWriter: ownWriter,
		previousPrimaryWriter: previousWriter, reader: reader, pairedReader: child, check: func() error {
			if withheld {
				return errPortalServingSelection
			}
			return nil
		}}
	if got, err := selection.openHistoryReader(t.Context(), writer); got != reader || err != nil || selection.supportsHistoryActivity(got) {
		t.Fatalf("original writer did not select the legacy reader without Activity: %v", err)
	}
	if got, err := selection.openHistoryReader(t.Context(), pairedWriter); got != child || err != nil || !selection.supportsHistoryActivity(got) {
		t.Fatalf("paired writer did not select the child display reader with Activity: %v", err)
	}
	for _, primary := range []string{ownWriter, previousWriter} {
		if got, err := selection.openHistoryReader(t.Context(), primary); got != child || err != nil || !selection.supportsHistoryActivity(got) {
			t.Fatalf("primary writer did not select the child reader with Activity: %v", err)
		}
	}
	for _, foreign := range []string{reader, child} {
		if err := os.WriteFile(foreign, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := selection.openHistoryReader(t.Context(), foreign); err == nil {
			t.Fatal("display executable was accepted as a writer")
		}
	}
	withheld = true
	for _, native := range []string{writer, pairedWriter, ownWriter, previousWriter} {
		if _, err := selection.openHistoryReader(t.Context(), native); err == nil {
			t.Fatal("withdrawn serving selection kept reader authority")
		}
	}
}

func TestPortalServingReaderRefusesOriginalNative(t *testing.T) {
	writer := "/nix/store/" + strings.Repeat("a", 32) + "-snajpagent/bin/snajpagent"
	if err := checkPortalServingReader(writer, writer); !errors.Is(err, errPortalServingSelection) {
		t.Fatalf("the original writer was admitted as the passive reader: %v", err)
	}
	if err := checkPortalServingReader("", writer); err != nil {
		t.Fatalf("the optional reader was required: %v", err)
	}
}

func TestPortalServingGoalFieldRequiresExactPairedReader(t *testing.T) {
	previous := portalServingGoalFieldReader
	t.Cleanup(func() { portalServingGoalFieldReader = previous })
	selection := portalServingSelection{reader: "/original/bin/snajpagent", pairedReader: "/old/bin/snajpagent"}
	portalServingGoalFieldReader = ""
	if selection.supportsHistoryGoalField(selection.pairedReader) {
		t.Fatal("unconfigured portal enabled optional fields")
	}
	portalServingGoalFieldReader = "/qualified/bin/snajpagent"
	if selection.supportsHistoryGoalField(selection.pairedReader) || selection.supportsHistoryGoalField(portalServingGoalFieldReader) {
		t.Fatal("qualified reader was enabled under a different serving pair")
	}
	selection.pairedReader = portalServingGoalFieldReader
	if !selection.supportsHistoryGoalField(selection.pairedReader) {
		t.Fatal("selected exact successor was not enabled")
	}
	selection.reader = selection.pairedReader
	if selection.supportsHistoryGoalField(selection.reader) {
		t.Fatal("original writer's reader was enabled")
	}
}

func TestPortalServingReadStepsRequiresExactPairedReader(t *testing.T) {
	previous := portalServingReadStepsReader
	t.Cleanup(func() { portalServingReadStepsReader = previous })
	selection := portalServingSelection{reader: "/original/bin/snajpagent", pairedReader: "/old/bin/snajpagent"}
	portalServingReadStepsReader = ""
	if selection.supportsHistoryReadSteps(selection.pairedReader) {
		t.Fatal("unconfigured portal enabled optional fields")
	}
	portalServingReadStepsReader = "/qualified/bin/snajpagent"
	if selection.supportsHistoryReadSteps(selection.pairedReader) || selection.supportsHistoryReadSteps(portalServingReadStepsReader) {
		t.Fatal("qualified reader was enabled under a different serving pair")
	}
	selection.pairedReader = portalServingReadStepsReader
	if !selection.supportsHistoryReadSteps(selection.pairedReader) {
		t.Fatal("selected exact successor was not enabled")
	}
	selection.reader = selection.pairedReader
	if selection.supportsHistoryReadSteps(selection.reader) {
		t.Fatal("original writer's reader was enabled")
	}
}

func TestPortalServingRetainedReaderQualification(t *testing.T) {
	previousSHA := portalServingRetainedReaderSHA256
	previousSteps, previousTiming, previousEarlier := portalServingReadStepsReader, portalServingSessionTimingReader, portalServingEarlierReader
	previousFrontier := portalServingEarlierFrontierReader
	t.Cleanup(func() {
		portalServingRetainedReaderSHA256 = previousSHA
		portalServingReadStepsReader, portalServingSessionTimingReader = previousSteps, previousTiming
		portalServingEarlierReader = previousEarlier
		portalServingEarlierFrontierReader = previousFrontier
	})
	const incumbent = "5a1c448ffb345ddd3b7984a140972736d285e87aa41a3d1973fc7da43d8b2562"
	selection := portalServingSelection{
		reader: "/original/bin/snajpagent", pairedReader: "/retained/bin/snajpagent", pairedWriter: "/original-b/bin/snajpagent",
	}
	for _, tc := range []struct {
		name, expectedSHA, steps, timing, earlier, frontier, actualSHA string
		wrongWriter, wantError                                         bool
	}{
		{name: "legacy"},
		{name: "steps", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader},
		{name: "timing", expectedSHA: "retained", actualSHA: "retained", timing: selection.pairedReader},
		{name: "both", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader, timing: selection.pairedReader},
		{name: "earlier", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader, earlier: selection.pairedReader},
		{name: "earlier frontier", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader,
			earlier: selection.pairedReader, frontier: selection.pairedReader},
		{name: "earlier frontier without earlier", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader,
			frontier: selection.pairedReader, wantError: true},
		{name: "crossed earlier frontier", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader,
			earlier: selection.pairedReader, frontier: selection.reader, wantError: true},
		{name: "earlier without steps", expectedSHA: "retained", actualSHA: "retained", earlier: selection.pairedReader, wantError: true},
		{name: "unmeasured earlier", steps: selection.pairedReader, earlier: selection.pairedReader, wantError: true},
		{name: "crossed earlier", expectedSHA: "retained", actualSHA: "retained", steps: selection.pairedReader, earlier: selection.reader, wantError: true},
		{name: "unmeasured", steps: selection.pairedReader, wantError: true},
		{name: "wrong ELF", expectedSHA: "retained", actualSHA: "foreign", wantError: true},
		{name: "wrong B writer", expectedSHA: "retained", actualSHA: "retained", wrongWriter: true, wantError: true},
		{name: "crossed flags", expectedSHA: "retained", actualSHA: "retained", timing: selection.reader, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			portalServingRetainedReaderSHA256 = tc.expectedSHA
			portalServingReadStepsReader, portalServingSessionTimingReader = tc.steps, tc.timing
			portalServingEarlierReader = tc.earlier
			portalServingEarlierFrontierReader = tc.frontier
			err := selection.checkRetainedHistoryReader(func(path string) string {
				switch path {
				case selection.pairedReader:
					return tc.actualSHA
				case selection.pairedWriter:
					if tc.wrongWriter {
						return "foreign"
					}
					return incumbent
				default:
					t.Fatalf("digest requested for the wrong executable: %s", path)
					return ""
				}
			})
			if tc.wantError && !errors.Is(err, errPortalServingSelection) || !tc.wantError && err != nil {
				t.Fatalf("retained reader qualification = %v, want refusal %t", err, tc.wantError)
			}
			if !tc.wantError && (selection.supportsHistoryReadSteps(selection.pairedReader) != (tc.steps != "") ||
				selection.supportsHistorySessionTiming(selection.pairedReader) != (tc.timing != "") ||
				selection.supportsHistoryEarlier(selection.pairedReader) != (tc.earlier != "") ||
				selection.supportsHistoryEarlierFrontier(selection.pairedReader) != (tc.frontier != "")) {
				t.Fatal("retained capability selection did not match opt-ins")
			}
		})
	}
}

func TestPortalServingPairedIntakeRequiresReadyPair(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.lock")
	intake := filepath.Join(dir, "fixture-writer")
	ready := intake + ".ready"
	expected := "fixture\n/workspace/fixture\n/nix/store/original\n/nix/store/paired\n"
	checkPair := func() error { return nil }
	lock := func() (func(), error) {
		return lockPairedWriterIntake(path, checkPair, pairedWriterIntake{path: intake, expected: expected})
	}
	check := func() error {
		release, err := lock()
		if release != nil {
			release()
		}
		return err
	}
	if err := check(); err == nil {
		t.Fatal("fresh intake admitted without the workspace serving lock")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ready, []byte(expected), 0600); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("fresh intake admitted while the serving operation was in progress")
	}
	if err := os.Remove(ready); err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("interrupted installation admitted fresh intake without readiness proof")
	}
	if err := os.WriteFile(ready, []byte(strings.Replace(expected, "/nix/store/original", "/nix/store/other", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("fresh intake accepted another runtime's readiness proof")
	}
	if err := os.Rename(ready, ready+".other"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ready+".other", []byte(expected), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ready+".other", ready); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("fresh intake accepted redirected readiness proof")
	}
	if err := os.Rename(ready+".other", ready); err != nil {
		t.Fatal(err)
	}
	checkPair = func() error {
		if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Fatalf("pair recheck did not hold the shared lock: %v", err)
		}
		return errPortalServingSelection
	}
	if err := check(); err == nil {
		t.Fatal("positive readiness proof bypassed current pair checks")
	}
	checkPair = func() error { return nil }
	release, err := lock()
	if err != nil || release == nil {
		t.Fatalf("completed serving selection held fresh intake: %v", err)
	}
	busy := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	release()
	if !errors.Is(busy, unix.EWOULDBLOCK) {
		t.Fatalf("admitted intake did not hold the serving lock: %v", busy)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("releasing fresh intake blocked a serving change: %v", err)
	}
	if err := os.WriteFile(intake+".closed", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Fatal("positive readiness proof reopened closed intake")
	}
}

func TestPortalServingOwnWriterUnderIncumbent(t *testing.T) {
	runtime := "/nix/store/" + strings.Repeat("a", 32) + "-runtime"
	incumbent := "/nix/store/" + strings.Repeat("b", 32) + "-incumbent"
	own := "/nix/store/" + strings.Repeat("c", 32) + "-own"
	incumbentReader := incumbent + "/bin/snajpagent"
	ownReader := own + "/bin/snajpagent"
	for _, name := range []string{
		"serve", "command", "wrong-serve-cli", "empty-serve-cli", "wrong-command-cli",
		"missing-incumbent", "no-reader", "no-incumbent-reader", "no-fresh", "no-pair", "false", "null", "unknown",
		"self-pair", "runtime-pair", "chained-pair",
	} {
		t.Run(name, func(t *testing.T) {
			options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: runtime,
				devSession: filepath.Join(own, "bin", "dev-session")}
			base := map[string]any{"schema": 1, "workspaceName": options.workspaceName, "workspaceRoot": options.workspace,
				"runtimeRoot": runtime, "reader": incumbentReader, "freshManagedNew": true}
			declaration := map[string]any{"schema": 1, "workspaceName": options.workspaceName, "workspaceRoot": options.workspace,
				"runtimeRoot": runtime, "reader": ownReader, "freshManagedNew": true, "pairedPackage": incumbent, "useOwnWriter": true}
			http := true
			switch name {
			case "command":
				http = false
				options.devSession = ""
			case "wrong-serve-cli", "wrong-command-cli":
				http = name == "wrong-serve-cli"
				options.devSession = filepath.Join(incumbent, "bin", "dev-session")
			case "empty-serve-cli":
				options.devSession = ""
			case "no-reader":
				declaration["reader"] = ""
			case "no-incumbent-reader":
				base["reader"] = ""
			case "no-fresh":
				delete(declaration, "freshManagedNew")
			case "no-pair":
				delete(declaration, "pairedPackage")
			case "false":
				declaration["useOwnWriter"] = false
			case "null":
				declaration["useOwnWriter"] = nil
			case "unknown":
				declaration["writer"] = ownReader
			case "self-pair":
				declaration["pairedPackage"] = own
			case "runtime-pair":
				declaration["pairedPackage"] = runtime
			case "chained-pair":
				base["useOwnWriter"] = true
				base["pairedPackage"] = own
			}
			executable := filepath.Join(own, "bin", "workspace-portal")
			got, err := readPortalServingPackage(options, executable, http, func(root string) ([]byte, error) {
				switch root {
				case own:
					return json.Marshal(declaration)
				case incumbent:
					if name != "missing-incumbent" {
						return json.Marshal(base)
					}
				}
				return nil, os.ErrNotExist
			})
			if name != "serve" && name != "command" {
				if !errors.Is(err, errPortalServingSelection) {
					t.Fatalf("invalid own-writer declaration got %v", err)
				}
				return
			}
			if err != nil || got.executable != executable || got.packageRoot != incumbent ||
				got.reader != incumbentReader || got.pairedReader != ownReader || !got.freshManagedNew {
				t.Fatalf("corrected selection under incumbent links: %+v, %v", got, err)
			}
			if got.primaryPackage() != own || !got.includesPairedPackage(own) || !got.includesPairedPackage(incumbent) ||
				got.includesPairedPackage(runtime) || got.includesPairedPackage("/foreign") {
				t.Fatal("selected the wrong application for fresh or retained work")
			}
		})
	}
}

func TestPortalServingViewerKeepsExactPrimary(t *testing.T) {
	runtime := "/nix/store/" + strings.Repeat("a", 32) + "-runtime"
	retained := "/nix/store/" + strings.Repeat("b", 32) + "-retained"
	primary := "/nix/store/" + strings.Repeat("c", 32) + "-primary"
	viewer := "/nix/store/" + strings.Repeat("d", 32) + "-viewer"
	passiveReader := "/nix/store/" + strings.Repeat("e", 32) + "-passive/bin/snajpagent"
	previous := "/nix/store/" + strings.Repeat("f", 32) + "-previous"
	updatedReader := "/nix/store/" + strings.Repeat("g", 32) + "-updated/bin/snajpagent"
	retainedReader := "/nix/store/" + strings.Repeat("h", 32) + "-retained-reader/bin/snajpagent"
	previousReader := "/nix/store/" + strings.Repeat("i", 32) + "-previous-reader/bin/snajpagent"
	executable := filepath.Join(viewer, "bin", "workspace-portal")

	for _, name := range []string{
		"serve", "command", "wrong-cli", "missing-primary", "crossed-primary",
		"self-primary", "runtime-primary", "retained-primary", "viewer-writer", "primary-chain", "missing-reader",
		"serve-with-previous", "command-with-previous", "missing-previous", "crossed-previous",
		"nested-previous", "viewer-as-previous", "primary-as-previous", "primary-application-reader-with-previous",
		"serve-updated-reader-with-previous", "command-updated-reader-with-previous",
		"viewer-application-reader-with-previous", "retained-reader-with-previous", "older-reader-with-previous",
		"malformed-reader-with-previous", "viewer-declares-previous",
	} {
		t.Run(name, func(t *testing.T) {
			options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: runtime,
				devSession: filepath.Join(primary, "bin", "dev-session")}
			base := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName,
				WorkspaceRoot: options.workspace, RuntimeRoot: runtime, FreshManagedNew: true}
			fromRetained, fromPrimary, fromViewer := base, base, base
			fromRetained.Reader = retained + "/bin/snajpagent"
			fromPrimary.Reader, fromPrimary.PairedPackage, fromPrimary.UseOwnWriter =
				primary+"/bin/snajpagent", retained, true
			fromViewer.Reader, fromViewer.PairedPackage, fromViewer.PrimaryPackage = passiveReader, retained, primary
			fromPrevious := fromPrimary
			fromPrevious.Reader = previous + "/bin/snajpagent"
			withPrevious := strings.Contains(name, "previous")
			if withPrevious {
				fromRetained.Reader = retainedReader
				fromPrimary.Reader = passiveReader
				fromPrimary.PreviousPrimaryPackage = previous
				fromPrevious.Reader = previousReader
			}

			allowServeOnly := !strings.HasPrefix(name, "command")
			switch name {
			case "command", "command-with-previous", "command-updated-reader-with-previous":
				options.devSession, options.pairedCommand = "", true
			case "wrong-cli":
				options.devSession = filepath.Join(viewer, "bin", "dev-session")
			case "crossed-primary":
				fromPrimary.PairedPackage = viewer
			case "self-primary":
				fromViewer.PrimaryPackage = viewer
			case "runtime-primary":
				fromViewer.PrimaryPackage = runtime
			case "retained-primary":
				fromViewer.PrimaryPackage = retained
			case "viewer-writer":
				fromViewer.UseOwnWriter = true
			case "primary-chain":
				fromPrimary.UseOwnWriter, fromPrimary.PrimaryPackage = false, viewer
			case "missing-reader":
				fromPrimary.Reader = ""
			case "crossed-previous":
				fromPrevious.PairedPackage = viewer
			case "nested-previous":
				fromPrevious.PreviousPrimaryPackage = primary
			case "viewer-as-previous":
				fromPrimary.PreviousPrimaryPackage = viewer
			case "primary-as-previous":
				fromPrimary.PreviousPrimaryPackage = primary
			case "primary-application-reader-with-previous":
				fromPrimary.Reader = primary + "/bin/snajpagent"
			case "viewer-application-reader-with-previous":
				fromViewer.Reader = viewer + "/bin/snajpagent"
			case "retained-reader-with-previous":
				fromViewer.Reader = retainedReader
			case "older-reader-with-previous":
				fromViewer.Reader = previousReader
			case "malformed-reader-with-previous":
				fromViewer.Reader = "/outside/bin/snajpagent"
			case "viewer-declares-previous":
				fromViewer.PreviousPrimaryPackage = previous
			}
			if strings.Contains(name, "updated-reader") {
				fromViewer.Reader = updatedReader
			}
			declarations := map[string]portalServingDeclaration{
				viewer: fromViewer, primary: fromPrimary, retained: fromRetained,
			}
			if name == "missing-primary" {
				delete(declarations, primary)
			}
			if withPrevious && name != "missing-previous" {
				declarations[previous] = fromPrevious
			}
			selection, err := readPortalServingPackage(options, executable, allowServeOnly, func(root string) ([]byte, error) {
				if declaration, ok := declarations[root]; ok {
					return json.Marshal(declaration)
				}
				return nil, os.ErrNotExist
			})
			switch name {
			case "serve", "command", "serve-with-previous", "command-with-previous",
				"serve-updated-reader-with-previous", "command-updated-reader-with-previous":
			default:
				if !errors.Is(err, errPortalServingSelection) {
					t.Fatalf("invalid primary reference: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if selection.executable != executable || selection.packageRoot != retained ||
				selection.primaryPackage() != primary || selection.useOwnWriter || selection.displayPair() ||
				selection.reader != fromRetained.Reader || selection.pairedReader != fromViewer.Reader ||
				!selection.includesPairedPackage(primary) || !selection.includesPairedPackage(retained) ||
				selection.includesPairedPackage(viewer) || selection.includesPairedPackage(runtime) {
				t.Fatalf("viewer changed the retained writer pair: %+v", selection)
			}
			if withPrevious {
				if selection.previousPrimary != previous || !selection.includesPairedPackage(previous) ||
					!slices.Equal(selection.intakePackages(primary), []string{primary, previous, retained}) ||
					!slices.Equal(selection.intakePackages(previous), []string{previous, retained}) ||
					len(selection.intakePackages(viewer)) != 0 {
					t.Fatalf("viewer changed New or Whole Fork intake: %+v", selection)
				}
			} else if selection.previousPrimary != "" || !slices.Equal(selection.intakePackages(primary), []string{primary, retained}) {
				t.Fatalf("viewer changed flat primary intake: %+v", selection)
			}
			wantLifecycleCLI := ""
			if withPrevious {
				wantLifecycleCLI = filepath.Join(viewer, "bin", "dev-session")
			}
			if got := selection.pairedLifecycleCLI(); got != wantLifecycleCLI {
				t.Fatalf("viewer lifecycle CLI = %q, want %q", got, wantLifecycleCLI)
			}
		})
	}
}

func TestPortalServingOwnWriterWithPreviousPrimary(t *testing.T) {
	runtime := "/nix/store/" + strings.Repeat("a", 32) + "-runtime"
	retained := "/nix/store/" + strings.Repeat("b", 32) + "-retained"
	previous := "/nix/store/" + strings.Repeat("c", 32) + "-previous"
	own := "/nix/store/" + strings.Repeat("d", 32) + "-own"
	reader := "/nix/store/" + strings.Repeat("e", 32) + "-passive/bin/snajpagent"
	executable := filepath.Join(own, "bin", "workspace-portal")

	for _, name := range []string{"exact", "wrong-cli", "missing-previous", "crossed-pair", "nested", "self", "runtime", "retained", "viewer"} {
		t.Run(name, func(t *testing.T) {
			options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: runtime,
				devSession: filepath.Join(own, "bin", "dev-session")}
			base := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName,
				WorkspaceRoot: options.workspace, RuntimeRoot: runtime, FreshManagedNew: true}
			fromRetained, fromPrevious, fromOwn := base, base, base
			fromRetained.Reader = retained + "/bin/snajpagent"
			fromPrevious.Reader, fromPrevious.PairedPackage, fromPrevious.UseOwnWriter = previous+"/bin/snajpagent", retained, true
			fromOwn.Reader, fromOwn.PairedPackage, fromOwn.UseOwnWriter, fromOwn.PreviousPrimaryPackage = reader, retained, true, previous
			switch name {
			case "wrong-cli":
				options.devSession = filepath.Join(previous, "bin", "dev-session")
			case "crossed-pair":
				fromPrevious.PairedPackage = own
			case "nested":
				fromPrevious.PreviousPrimaryPackage = own
			case "self":
				fromOwn.PreviousPrimaryPackage = own
			case "runtime":
				fromOwn.PreviousPrimaryPackage = runtime
			case "retained":
				fromOwn.PreviousPrimaryPackage = retained
			case "viewer":
				fromOwn.UseOwnWriter, fromOwn.PrimaryPackage = false, previous
			}
			declarations := map[string]portalServingDeclaration{own: fromOwn, previous: fromPrevious, retained: fromRetained}
			if name == "missing-previous" {
				delete(declarations, previous)
			}
			selection, err := readPortalServingPackage(options, executable, true, func(root string) ([]byte, error) {
				if declaration, ok := declarations[root]; ok {
					return json.Marshal(declaration)
				}
				return nil, os.ErrNotExist
			})
			if name != "exact" {
				if !errors.Is(err, errPortalServingSelection) {
					t.Fatalf("invalid previous primary reference: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if selection.primaryPackage() != own || selection.previousPrimary != previous || selection.pairedReader != reader ||
				!selection.includesPairedPackage(previous) || !selection.includesPairedPackage(retained) || selection.includesPairedPackage(runtime) {
				t.Fatalf("wrong own or retained writer: %+v", selection)
			}
			if got := selection.pairedLifecycleCLI(); got != "" {
				t.Fatalf("own writer unexpectedly selected a paired lifecycle CLI: %q", got)
			}
			if !slices.Equal(selection.intakePackages(own), []string{own, previous, retained}) ||
				!slices.Equal(selection.intakePackages(previous), []string{previous, retained}) ||
				len(selection.intakePackages(retained)) != 0 {
				t.Fatal("New and Fork did not require their distinct intake boundaries")
			}
		})
	}
}

func TestPortalServingFreshOwnWriterRequiresBothIntakes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.lock")
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	authority := snajpagentNewAuthority{WorkspaceName: "fixture", WorkspaceRoot: "/workspace/fixture"}
	incumbent := newPairedWriterIntake(dir, authority, "/nix/store/runtime", "/nix/store/incumbent")
	own := newPairedWriterIntake(dir, authority, "/nix/store/runtime", "/nix/store/own")
	if incumbent.path == own.path || own.expected != "fixture\n/workspace/fixture\n/nix/store/runtime\n/nix/store/own\n" {
		t.Fatal("readiness records do not distinguish their package roots")
	}
	for _, tc := range []struct {
		name          string
		incumbentData string
		ownData       string
		closed        string
	}{
		{"both ready", incumbent.expected, own.expected, ""},
		{"no own ready", incumbent.expected, "", ""},
		{"no incumbent ready", "", own.expected, ""},
		{"crossed ready", own.expected, incumbent.expected, ""},
		{"incumbent closed", incumbent.expected, own.expected, incumbent.path},
		{"own closed", incumbent.expected, own.expected, own.path},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for path, data := range map[string]string{incumbent.path + ".ready": tc.incumbentData, own.path + ".ready": tc.ownData} {
				if data != "" {
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Remove(path) })
				}
			}
			if tc.closed != "" {
				if err := os.WriteFile(tc.closed+".closed", nil, 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(tc.closed + ".closed") })
			}
			checked := false
			release, err := lockPairedWriterIntake(path, func() error {
				checked = true
				return nil
			}, own, incumbent)
			if tc.name == "both ready" {
				if err != nil || release == nil || !checked {
					t.Fatalf("fresh intake held after both became ready: %v", err)
				}
				busy := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
				release()
				if !errors.Is(busy, unix.EWOULDBLOCK) {
					t.Fatalf("fresh reservation did not hold the serving lock: %v", busy)
				}
			} else if !errors.Is(err, errPortalServingSelection) || release != nil || checked {
				t.Fatalf("fresh intake did not hold for %s: %v", tc.name, err)
			}
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatalf("serving lock was not released: %v", err)
			}
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPortalServingSavedPrimaryChain(t *testing.T) {
	store := func(character, name string) string { return "/nix/store/" + strings.Repeat(character, 32) + "-" + name }
	runtime, paired, oldest := store("a", "runtime"), store("b", "paired"), store("c", "oldest")
	saved, primary, viewer := store("d", "saved"), store("e", "primary"), store("f", "viewer")
	reader := func(character, name string) string { return filepath.Join(store(character, name), "bin", "snajpagent") }
	originalReader, oldReader, newReader := reader("g", "original"), reader("h", "previous"), reader("i", "new")
	options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: runtime,
		devSession: filepath.Join(primary, "bin", "dev-session")}
	base := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
		RuntimeRoot: runtime, FreshManagedNew: true, Reader: originalReader}
	legacy := base
	legacy.UseOwnWriter, legacy.PairedPackage, legacy.Reader = true, paired, reader("j", "oldest")
	former := legacy
	former.PreviousPrimaryPackage, former.Reader = oldest, reader("k", "saved")
	next := former
	next.PreviousPrimaryPackage, next.Reader = saved, newReader
	display := base
	display.PairedPackage, display.PrimaryPackage, display.Reader = paired, primary, oldReader

	for _, name := range []string{"viewer", "viewer-split-reader", "viewer-original-reader", "viewer-retained-reader", "own-cli", "stale-cli", "missing-saved", "crossed-tail", "aliased-tail", "deeper", "one-reader", "original-reader", "old-writer-reader"} {
		t.Run(name, func(t *testing.T) {
			declarations := map[string]portalServingDeclaration{paired: base, oldest: legacy, saved: former, primary: next, viewer: display}
			candidateOptions := options
			application, expectedReader := viewer, newReader
			originalLink := portalServingPrimaryReader
			t.Cleanup(func() { portalServingPrimaryReader = originalLink })
			switch name {
			case "viewer-split-reader":
				expectedReader = reader("m", "viewer-primary")
				portalServingPrimaryReader = expectedReader
			case "viewer-original-reader":
				portalServingPrimaryReader = next.Reader
			case "viewer-retained-reader":
				portalServingPrimaryReader = display.Reader
			case "own-cli":
				application = primary
				candidateOptions.devSession = ""
			case "stale-cli":
				candidateOptions.devSession = filepath.Join(saved, "bin", "dev-session")
			case "missing-saved":
				delete(declarations, saved)
			case "crossed-tail":
				tail := legacy
				tail.PairedPackage = saved
				declarations[oldest] = tail
			case "aliased-tail":
				head := former
				head.PreviousPrimaryPackage = primary
				declarations[saved] = head
			case "deeper":
				tail := legacy
				tail.PreviousPrimaryPackage = store("l", "another")
				declarations[oldest], declarations[tail.PreviousPrimaryPackage] = tail, legacy
			case "one-reader", "original-reader", "old-writer-reader":
				head := next
				head.Reader = map[string]string{
					"one-reader": oldReader, "original-reader": originalReader,
					"old-writer-reader": filepath.Join(saved, "bin", "snajpagent"),
				}[name]
				declarations[primary] = head
			}
			selection, err := readPortalServingPackage(candidateOptions, filepath.Join(application, "bin", "workspace-portal"),
				name != "own-cli", func(root string) ([]byte, error) {
					if declaration, ok := declarations[root]; ok {
						return json.Marshal(declaration)
					}
					return nil, os.ErrNotExist
				})
			if name != "viewer" && name != "viewer-split-reader" && name != "own-cli" {
				if !errors.Is(err, errPortalServingSelection) {
					t.Fatalf("invalid chain: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if selection.primaryPackage() != primary || selection.savedPrimary != saved || selection.previousPrimary != oldest ||
				selection.primaryReader != expectedReader || !selection.includesPairedPackage(saved) || !selection.includesPairedPackage(oldest) {
				t.Fatalf("wrong roles: %+v", selection)
			}
			if !slices.Equal(selection.intakePackages(primary), []string{primary, saved, oldest, paired}) ||
				!slices.Equal(selection.intakePackages(oldest), []string{oldest, paired}) ||
				len(selection.intakePackages(saved)) != 0 {
				t.Fatal("New, Fork and saved work share the wrong intake records")
			}
			if name == "viewer-split-reader" && selection.originalPrimaryReader != next.Reader {
				t.Fatalf("original N reader was lost: %+v", selection)
			}
			if name != "own-cli" && (selection.pairedReader != oldReader || selection.pairedLifecycleCLI() != filepath.Join(viewer, "bin", "dev-session")) {
				t.Fatalf("wrong retained reader or viewer CLI: %+v", selection)
			}
		})
	}
}

func TestPortalServingSavedPrimaryHistoryReader(t *testing.T) {
	root := t.TempDir()
	program := func(name string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	selection := portalServingSelection{
		declaredPrimary: "primary", savedPrimary: "saved",
		writer: program("A"), pairedWriter: program("B"), previousPrimaryWriter: program("D"),
		savedPrimaryWriter: program("H"), primaryWriter: program("N"),
		reader: "original-reader", pairedReader: "retained-reader", primaryReader: "new-reader",
		check: func() error { return nil },
	}
	original := portalServingPrimaryReader
	t.Cleanup(func() { portalServingPrimaryReader = original })
	for _, mismatched := range []string{"", selection.pairedReader} {
		portalServingPrimaryReader = mismatched
		if got, err := selection.openHistoryReader(t.Context(), selection.primaryWriter); got != "" || !errors.Is(err, errPortalServingSelection) {
			t.Fatalf("unqualified primary fell back to %q (%v)", got, err)
		}
		if selection.supportsHistoryGoalField(selection.primaryReader) {
			t.Fatal("unqualified reader advertises GoalField")
		}
	}
	portalServingPrimaryReader = selection.primaryReader
	for writer, expected := range map[string]string{
		selection.writer: selection.reader, selection.pairedWriter: selection.pairedReader,
		selection.previousPrimaryWriter: selection.pairedReader, selection.savedPrimaryWriter: selection.pairedReader,
		selection.primaryWriter: selection.primaryReader,
	} {
		if got, err := selection.openHistoryReader(t.Context(), writer); got != expected || err != nil {
			t.Fatalf("reader for %s = %q, %v; want %q", writer, got, err, expected)
		}
	}
	for _, qualified := range []func(string) bool{selection.supportsHistoryActivity, selection.supportsHistoryNativePlain,
		selection.supportsHistoryTimerDue, selection.supportsHistoryGoalField} {
		if !qualified(selection.primaryReader) || qualified(selection.reader) || qualified("foreign") {
			t.Fatal("reader capability escaped its bound path")
		}
	}
}

func TestPortalServingPairedWriterDirectCapabilities(t *testing.T) {
	const n = "bcd9a8ddc4fb8412a42c682eac5195623be2fa81bf8b59cf1327ecfd80ae785e"
	const h = "0c25f0d216b43dc8204d86b852371c8b0340cdf9e22b5985bf51e65bc5eec8e1"
	const d = "576f4bf307bae53acd06040f8fd381dfc4bd025eeacac94f56d4d09a8932dbc3"
	layered := portalServingSelection{declaredPrimary: "N", savedPrimary: "H", previousPrimary: "D", packageRoot: "B"}
	legacy := portalServingSelection{declaredPrimary: "H", previousPrimary: "D", packageRoot: "B"}
	own := portalServingSelection{executable: "/N/bin/workspace-portal", useOwnWriter: true, savedPrimary: "H"}
	for _, tc := range []struct {
		name               string
		selection          portalServingSelection
		app, digest        string
		readmission, ready bool
		held               bool
	}{
		{"new current primary", layered, "N", n, true, false, false},
		{"own-writer command", own, "/N", n, true, false, false},
		{"saved H", layered, "H", h, true, false, false},
		{"legacy H", legacy, "H", h, true, false, false},
		{"original D", layered, "D", d, false, true, false},
		{"legacy D", legacy, "D", d, false, true, false},
		{"incumbent B", layered, "B", "", false, false, false},
		{"missing N digest", layered, "N", "", false, false, true},
		{"previous N digest", layered, "N", "a411f4b9c5ded6b6ceec8785687880e85d76e45f7cff265c271720a0f58dff7e", false, false, true},
		{"older N digest", layered, "N", "654a07299ee2f796aa3f28791636dc40086520622fc916ef8e22f1fc1ce3ae46", false, false, true},
		{"wrong N digest", layered, "N", strings.Repeat("0", 64), false, false, true},
		{"H digest in N slot", layered, "N", h, false, false, true},
		{"N digest in saved H slot", layered, "H", n, false, false, true},
		{"N digest in Fork slot", layered, "D", n, false, false, true},
		{"N digest outside bounded chain", legacy, "H", n, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotReadmission, gotReady, err := tc.selection.pairedWriterDirectCapabilities(tc.app, tc.digest)
			if gotReadmission != tc.readmission || gotReady != tc.ready ||
				tc.held && !errors.Is(err, errPortalServingSelection) || !tc.held && err != nil {
				t.Fatalf("readmission=%t snapshot-ready=%t err=%v", gotReadmission, gotReady, err)
			}
		})
	}
}

func TestPortalServingSavedPrimaryIntake(t *testing.T) {
	for _, tc := range []struct{ primary, savedN string }{{"N", ""}, {"R", "N"}} {
		t.Run(tc.primary, func(t *testing.T) {
			checkPortalServingPrimaryIntake(t, tc.primary, tc.savedN)
		})
	}
}

func TestPortalServingFreshDurableComposerWriter(t *testing.T) {
	const successorDigest = "4d93dcef9fab035bade8a962845b70d5ee52bc5892064b7ed13f019036ee2ede"
	activeS := portalServingSelection{declaredPrimary: "S", savedR: "R", savedN: "N", savedPrimary: "H", previousPrimary: "D", packageRoot: "B"}
	savedS := activeS
	savedS.declaredPrimary = "successor"
	savedS.ordinaryPredecessors = []portalServingOrdinaryPredecessor{{App: "S", WriterSHA256: composerSWriterSHA256}}
	noPredecessor := savedS
	noPredecessor.ordinaryPredecessors = nil
	noSavedR := savedS
	noSavedR.savedR = ""
	savedSuccessor := savedS
	savedSuccessor.declaredPrimary = "later"
	savedSuccessor.ordinaryPredecessors = []portalServingOrdinaryPredecessor{
		{App: "successor", WriterSHA256: successorDigest},
		{App: "S", WriterSHA256: composerSWriterSHA256},
	}
	savedTasks := savedSuccessor
	savedTasks.declaredPrimary = "host-tools"
	savedTasks.ordinaryPredecessors = append([]portalServingOrdinaryPredecessor{
		{App: "later", WriterSHA256: composerTaskWriterSHA256},
	}, savedSuccessor.ordinaryPredecessors...)
	legacy := portalServingSelection{declaredPrimary: "N", savedPrimary: "H", previousPrimary: "D", packageRoot: "B"}
	display := portalServingSelection{packageRoot: "B"}
	for _, tt := range []struct {
		name        string
		selection   portalServingSelection
		app, digest string
		allowed     bool
	}{
		{"S primary", activeS, "S", composerSWriterSHA256, true},
		{"S saved", savedS, "S", composerSWriterSHA256, true},
		{"S primary crossed writer", activeS, "S", rebasedWriterSHA256, false},
		{"S saved crossed writer", savedS, "S", originalNWriterSHA256, false},
		{"S saved missing hash", savedS, "S", "", false},
		{"qualified successor", savedS, "successor", successorDigest, true},
		{"successor missing predecessor", noPredecessor, "successor", successorDigest, false},
		{"successor missing saved R", noSavedR, "successor", successorDigest, false},
		{"crossed immediate predecessor with older S", savedSuccessor, "later", successorDigest, false},
		{"successor crossed app", savedS, "other", successorDigest, false},
		{"successor crossed writer", savedS, "successor", rebasedWriterSHA256, false},
		{"saved successor", savedSuccessor, "successor", successorDigest, true},
		{"saved crossed digest", savedSuccessor, "successor", composerSWriterSHA256, false},
		{"host tools writer", savedTasks, "host-tools", composerHostToolsWriterSHA256, true},
		{"host tools missing task writer", savedSuccessor, "later", composerHostToolsWriterSHA256, false},
		{"host tools crossed app", savedTasks, "later", composerHostToolsWriterSHA256, false},
		{"retained task writer", savedTasks, "later", composerTaskWriterSHA256, true},
		{"retained successor", savedTasks, "successor", successorDigest, true},
		{"retained S", savedTasks, "S", composerSWriterSHA256, true},
		{"task writer", savedSuccessor, "later", composerTaskWriterSHA256, true},
		{"task writer missing successor", savedS, "successor", composerTaskWriterSHA256, false},
		{"task writer crossed app", savedSuccessor, "successor", composerTaskWriterSHA256, false},
		{"S saved below successor", savedSuccessor, "S", composerSWriterSHA256, true},
		{"R crossed S writer", savedS, "R", composerSWriterSHA256, false},
		{"N crossed S writer", savedS, "N", composerSWriterSHA256, false},
		{"H crossed S writer", savedS, "H", composerSWriterSHA256, false},
		{"D crossed S writer", savedS, "D", composerSWriterSHA256, false},
		{"B crossed S writer", savedS, "B", composerSWriterSHA256, false},
		{"unselected S", legacy, "S", composerSWriterSHA256, false},
		{"older primary crossed S writer", legacy, "N", composerSWriterSHA256, false},
		{"display pair crossed S writer", display, "B", composerSWriterSHA256, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.selection.pairedWriterAllowsFreshDurableComposer(tt.app, tt.digest); got != tt.allowed {
				t.Fatalf("fresh durable Composer = %t, want %t", got, tt.allowed)
			}
		})
	}
}

func checkPortalServingPrimaryIntake(t *testing.T, primary, savedN string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	selection := &portalServingSelection{declaredPrimary: primary, savedN: savedN, savedPrimary: "H", previousPrimary: "D", packageRoot: "B"}
	authority := snajpagentNewAuthority{WorkspaceName: "fixture", WorkspaceRoot: "/workspace/fixture"}
	check := func(app string) error {
		var intakes []pairedWriterIntake
		for _, required := range selection.intakePackages(app) {
			intakes = append(intakes, newPairedWriterIntake(dir, authority, "A", required))
		}
		release, err := lockPairedWriterIntake(path, func() error { return nil }, intakes...)
		if release != nil {
			release()
		}
		return err
	}
	for _, app := range selection.intakePackages(primary) {
		intake := newPairedWriterIntake(dir, authority, "A", app)
		if err := os.WriteFile(intake.path+".ready", []byte(intake.expected), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(primary); err != nil {
		t.Fatalf("New held with all required records: %v", err)
	}
	for _, app := range selection.intakePackages(primary) {
		closed := newPairedWriterIntake(dir, authority, "A", app).path + ".closed"
		if err := os.WriteFile(closed, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := check(primary); !errors.Is(err, errPortalServingSelection) {
			t.Fatalf("New ignored closed %s: %v", app, err)
		}
		if err := check("D"); (err != nil) != (app == "D" || app == "B") {
			t.Fatalf("D Fork depended on the wrong record when %s closed: %v", app, err)
		}
		if err := os.Remove(closed); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPortalServingFailedDirectReaderModes(t *testing.T) {
	originalPrimary, originalRetained := portalServingPrimaryReader, portalServingRetainedReaderSHA256
	originalSteps, originalTiming := portalServingPrimaryReadStepsReader, portalServingPrimarySessionTimingReader
	originalBoundWriter, originalBoundReader := portalServingBoundFailedDirectWriterSHA256, portalServingBoundFailedDirectReaderSHA256
	t.Cleanup(func() {
		portalServingPrimaryReader, portalServingRetainedReaderSHA256 = originalPrimary, originalRetained
		portalServingPrimaryReadStepsReader, portalServingPrimarySessionTimingReader = originalSteps, originalTiming
		portalServingBoundFailedDirectWriterSHA256, portalServingBoundFailedDirectReaderSHA256 = originalBoundWriter, originalBoundReader
	})
	const (
		incumbent      = "5a1c448ffb345ddd3b7984a140972736d285e87aa41a3d1973fc7da43d8b2562"
		legacy         = "8948338875ff0822333c65b1e61a1d9f5ff79a45e07c395505e9f49ef02cd31f"
		boundWriter    = "bcd9a8ddc4fb8412a42c682eac5195623be2fa81bf8b59cf1327ecfd80ae785e"
		boundReader    = "eb5c46e609676ae1692b04283ee591ade9f91e93b161ad382031c8b0e5b6e9e0"
		originalReader = "6924e59d074d2ebed099d1cebefb1ec69c923c5ecb2bcf39af362ac1e3dd0b3b"
	)
	root := t.TempDir()
	makeLink := func(app, writer string) string {
		t.Helper()
		link := filepath.Join(app, "bin", "snajpagent")
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(writer, link); err != nil {
			t.Fatal(err)
		}
		return link
	}
	bApp, nApp := filepath.Join(root, "b-app"), filepath.Join(root, "n-app")
	bWriter, nWriter := filepath.Join(root, "b-native"), filepath.Join(root, "n-native")
	hWriter, dWriter := filepath.Join(root, "h-native"), filepath.Join(root, "d-native")
	for _, writer := range []string{bWriter, nWriter, hWriter, dWriter} {
		if err := os.WriteFile(writer, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	bLink := makeLink(bApp, bWriter)
	nLink := makeLink(nApp, nWriter)
	hApp, dApp := filepath.Join(root, "h-app"), filepath.Join(root, "d-app")
	hLink, dLink := makeLink(hApp, hWriter), makeLink(dApp, dWriter)
	foreignLink := makeLink(filepath.Join(root, "foreign-app"), nWriter)
	selection := portalServingSelection{
		reader: "/a-reader", pairedWriter: bWriter, pairedReader: "/legacy",
		packageRoot: bApp, declaredPrimary: nApp, savedPrimary: hApp, previousPrimary: dApp,
		primaryWriter: nWriter, primaryReader: "/bound", originalPrimaryReader: "/own", savedPrimaryWriter: hWriter, previousPrimaryWriter: dWriter,
		check: func() error { return nil },
	}
	portalServingPrimaryReader, portalServingRetainedReaderSHA256 = selection.primaryReader, legacy
	digests := map[string]string{bWriter: incumbent, "/legacy": legacy, nWriter: boundWriter, "/bound": boundReader, "/own": originalReader}
	digest := func(path string) string { return digests[path] }
	assertMode := func(writer, reader string, want history.FailedDirectProofMode) {
		t.Helper()
		if got := selection.failedDirectReaderMode(writer, reader); got != want {
			t.Fatalf("private proof mode for %s / %s = %v, want %v", writer, reader, got, want)
		}
	}

	portalServingBoundFailedDirectWriterSHA256, portalServingBoundFailedDirectReaderSHA256 = "", ""
	selection.loadFailedDirectReaders(digest)
	assertMode(bWriter, "/legacy", history.FailedDirectLegacy)
	assertMode(nWriter, "/bound", 0)
	portalServingBoundFailedDirectWriterSHA256 = boundWriter
	selection.loadFailedDirectReaders(digest)
	assertMode(nWriter, "/bound", 0) // Both digest bindings are required.

	portalServingBoundFailedDirectReaderSHA256 = boundReader
	selection.loadFailedDirectReaders(digest)
	assertMode(nWriter, "/bound", history.FailedDirectBound)
	for _, flags := range []struct{ steps, timing string }{
		{}, {steps: "/bound"}, {timing: "/bound"}, {steps: "/bound", timing: "/bound"},
	} {
		portalServingPrimaryReadStepsReader, portalServingPrimarySessionTimingReader = flags.steps, flags.timing
		if err := selection.checkPrimaryHistoryReader(digest); err != nil ||
			selection.supportsHistoryReadSteps("/bound") != (flags.steps != "") ||
			selection.supportsHistorySessionTiming("/bound") != (flags.timing != "") ||
			selection.supportsHistoryReadSteps("/own") || selection.supportsHistorySessionTiming("/own") {
			t.Fatalf("wrong viewer primary flags %+v: %v", flags, err)
		}
	}
	portalServingPrimaryReadStepsReader = "/legacy"
	if err := selection.checkPrimaryHistoryReader(digest); !errors.Is(err, errPortalServingSelection) {
		t.Fatalf("crossed primary opt-in was admitted: %v", err)
	}
	portalServingPrimaryReadStepsReader, portalServingPrimarySessionTimingReader = "", ""
	digests["/own"] = boundReader
	selection.loadFailedDirectReaders(digest)
	assertMode(nWriter, "/bound", 0)
	digests["/own"] = originalReader
	selection.loadFailedDirectReaders(digest)
	for _, route := range []struct {
		link, reader string
		mode         history.FailedDirectProofMode
	}{
		{bLink, selection.pairedReader, history.FailedDirectLegacy},
		{nLink, selection.primaryReader, history.FailedDirectBound},
	} {
		// The idle journal snapshot preserves this receipt-derived app path.
		reader, err := selection.openHistoryReader(t.Context(), route.link)
		if err != nil || reader != route.reader {
			t.Fatalf("ordinary reader selection = %q, %v", reader, err)
		}
		assertMode(route.link, reader, route.mode)
	}
	for _, retainedLink := range []string{hLink, dLink} {
		reader, err := selection.openHistoryReader(t.Context(), retainedLink)
		if err != nil || reader != selection.pairedReader {
			t.Fatalf("retained History route for %s = %q, %v", retainedLink, reader, err)
		}
		assertMode(retainedLink, selection.legacyFailedDirectReader, 0)
		assertMode(retainedLink, selection.boundFailedDirectReader, 0)
	}
	for _, entry := range [][2]string{
		{nLink, "/legacy"}, {bLink, "/bound"},
		{bLink, "/a-reader"}, {"", "/bound"}, {nLink, ""},
		{foreignLink, "/bound"}, {filepath.Join(root, "missing"), "/legacy"},
	} {
		assertMode(entry[0], entry[1], 0)
	}
	digests["/bound"] = "17234aea7803c1bd8faf31fd2ca442ee09d608254e8e2499e341548d9c825e94"
	selection.loadFailedDirectReaders(digest)
	assertMode(nWriter, "/bound", 0)
	digests["/bound"] = boundReader
	digests[nWriter] = "654a07299ee2f796aa3f28791636dc40086520622fc916ef8e22f1fc1ce3ae46"
	selection.loadFailedDirectReaders(digest)
	assertMode(nLink, "/bound", 0)
	digests[nWriter] = boundWriter

	// A crossed or uncorrected reader can be declared for other purposes,
	// but it never earns the legacy proof form.
	digests["/legacy"] = strings.Repeat("e", 64)
	selection.loadFailedDirectReaders(digest)
	assertMode(bLink, "/legacy", 0)
	digests["/legacy"] = legacy
	selection.loadFailedDirectReaders(digest)

	t.Run("saved ordinary receipt", func(t *testing.T) {
		savedApp := filepath.Join(root, "s-app")
		savedWriter := filepath.Join(root, "s-native")
		if err := os.WriteFile(savedWriter, nil, 0700); err != nil {
			t.Fatal(err)
		}
		savedLink := makeLink(savedApp, savedWriter)
		savedAlias := makeLink(filepath.Join(root, "s-unselected"), savedWriter)
		selection.ordinaryPredecessors = []portalServingOrdinaryPredecessor{{App: savedApp, writer: savedWriter, BoundFailedDirect: true}}
		defer func() { selection.ordinaryPredecessors = nil }()
		reader, err := selection.openHistoryReader(t.Context(), savedLink)
		if err != nil || reader != selection.primaryReader {
			t.Fatalf("saved ordinary History route = %q, %v", reader, err)
		}
		assertMode(savedLink, reader, history.FailedDirectBound)
		assertMode(savedLink, selection.pairedReader, 0)
		for _, alias := range []string{savedWriter, savedAlias} {
			if _, err := selection.openHistoryReader(t.Context(), alias); !errors.Is(err, errPortalServingSelection) {
				t.Fatalf("alias %s admitted to saved History: %v", alias, err)
			}
			assertMode(alias, reader, 0)
		}
	})

	for _, crossed := range []struct {
		link, target string
	}{
		{bLink, nWriter},
		{nLink, bWriter},
	} {
		if err := os.Remove(crossed.link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(crossed.target, crossed.link); err != nil {
			t.Fatal(err)
		}
		assertMode(crossed.link, "/legacy", 0)
		assertMode(crossed.link, "/bound", 0)
	}
	if err := os.Remove(nWriter); err != nil {
		t.Fatal(err)
	}
	assertMode(bLink, "/bound", 0)   // Dangling receipt path.
	assertMode(nWriter, "/bound", 0) // Missing canonical path.
}

func TestPortalServingRebasedChain(t *testing.T) {
	store := func(letter, name string) string { return "/nix/store/" + strings.Repeat(letter, 32) + "-" + name }
	read := func(letter string) string { return store(letter, "reader") + "/bin/snajpagent" }
	a, b, d, h := store("a", "runtime"), store("b", "retained"), store("d", "previous"), store("h", "saved")
	n, r, v := store("n", "saved-n"), store("r", "rebased"), store("v", "viewer")
	opts := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: a,
		devSession: filepath.Join(r, "bin", "dev-session")}
	originalPrimary, originalN := portalServingPrimaryReader, portalServingSavedNReader
	t.Cleanup(func() { portalServingPrimaryReader, portalServingSavedNReader = originalPrimary, originalN })
	for _, name := range []string{"viewer", "command", "own", "missing N", "missing H", "missing D",
		"extra", "crossed B", "crossed workspace", "alias", "swapped reader", "missing proof", "stale CLI"} {
		t.Run(name, func(t *testing.T) {
			options := opts
			executable := filepath.Join(v, "bin", "workspace-portal")
			base := portalServingDeclaration{Schema: 1, WorkspaceName: opts.workspaceName,
				WorkspaceRoot: opts.workspace, RuntimeRoot: a, FreshManagedNew: true}
			base.Reader = read("b")
			declarations := map[string]portalServingDeclaration{b: base}
			own := base
			own.PairedPackage, own.UseOwnWriter = b, true
			for _, row := range []struct{ root, previous, reader string }{
				{d, "", read("d")}, {h, d, read("h")}, {n, h, read("n")}, {r, n, read("r")},
			} {
				own.PreviousPrimaryPackage, own.Reader = row.previous, row.reader
				declarations[row.root] = own
			}
			viewer := base
			viewer.PairedPackage, viewer.PrimaryPackage, viewer.Reader = b, r, read("v")
			declarations[v] = viewer
			portalServingPrimaryReader, portalServingSavedNReader = read("s"), read("t")
			switch name {
			case "command":
				options.pairedCommand = true
			case "own":
				executable = filepath.Join(r, "bin", "workspace-portal")
				options.devSession = ""
				portalServingPrimaryReader, portalServingSavedNReader = "", ""
			case "missing N":
				delete(declarations, n)
			case "missing H":
				delete(declarations, h)
			case "missing D":
				delete(declarations, d)
			case "extra":
				extra := declarations[d]
				extra.PreviousPrimaryPackage = store("x", "extra")
				declarations[d], declarations[extra.PreviousPrimaryPackage] = extra, declarations[d]
			case "crossed B":
				saved := declarations[n]
				saved.PairedPackage = store("x", "other-retained")
				declarations[n] = saved
			case "crossed workspace":
				saved := declarations[n]
				saved.WorkspaceName = "other"
				declarations[n] = saved
			case "alias":
				saved := declarations[n]
				saved.PreviousPrimaryPackage = r
				declarations[n] = saved
			case "swapped reader":
				portalServingSavedNReader = portalServingPrimaryReader
			case "missing proof":
				portalServingSavedNReader = ""
			case "stale CLI":
				options.devSession = filepath.Join(n, "bin", "dev-session")
			}
			reads := 0
			s, err := readPortalServingPackage(options, executable, name == "viewer", func(root string) ([]byte, error) {
				reads++
				decl, ok := declarations[root]
				if !ok {
					return nil, os.ErrNotExist
				}
				return json.Marshal(decl)
			})
			if name != "viewer" && name != "command" && name != "own" {
				if !errors.Is(err, errPortalServingSelection) {
					t.Fatalf("invalid graph: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantReads := 6
			if name == "own" {
				wantReads = 5
			}
			if reads != wantReads {
				t.Fatalf("read %d declarations, want %d", reads, wantReads)
			}
			if s.primaryPackage() != r || s.savedN != n || s.savedPrimary != h || s.previousPrimary != d || s.packageRoot != b ||
				!s.includesPairedPackage(n) || s.includesPairedPackage(a) || s.includesPairedPackage(v) {
				t.Fatalf("unexpected roles: %+v", s)
			}
			if !slices.Equal(s.intakePackages(r), []string{r, n, h, d, b}) ||
				!slices.Equal(s.intakePackages(d), []string{d, b}) ||
				len(s.intakePackages(n)) != 0 || len(s.intakePackages(h)) != 0 || len(s.intakePackages(b)) != 0 {
				t.Fatal("New, Fork and saved intake selected the wrong roots")
			}
			if s.originalSavedNReader != read("n") || (name == "own" && s.primaryReader != read("r")) ||
				(name != "own" && (s.primaryReader != read("s") || s.savedNReader != read("t") ||
					s.originalPrimaryReader != read("r") || s.pairedLifecycleCLI() != filepath.Join(v, "bin", "dev-session"))) {
				t.Fatalf("wrong original or passive reader: %+v", s)
			}
		})
	}
}

func TestPortalServingRebasedProofs(t *testing.T) {
	root := t.TempDir()
	path := func(name string) string { return filepath.Join(root, name) }
	link := func(app, writer string) string {
		t.Helper()
		p := filepath.Join(app, "bin", "snajpagent")
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(writer, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	checks := 0
	s := portalServingSelection{
		reader: path("Areader"), writer: path("A"), packageRoot: path("b"), pairedWriter: path("B"), pairedReader: path("legacy"),
		declaredPrimary: path("r"), primaryWriter: path("R"), originalPrimaryReader: path("Rown"), primaryReader: path("Rreader"),
		savedN: path("n"), savedNWriter: path("N"), originalSavedNReader: path("Nown"), savedNReader: path("Nreader"),
		savedPrimary: path("h"), savedPrimaryWriter: path("H"), previousPrimary: path("d"), previousPrimaryWriter: path("D"),
		check: func() error { checks++; return nil },
	}
	for _, writer := range []string{s.writer, s.pairedWriter, s.primaryWriter, s.savedNWriter, s.savedPrimaryWriter, s.previousPrimaryWriter} {
		if err := os.WriteFile(writer, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	rLink, nLink := link(s.declaredPrimary, s.primaryWriter), link(s.savedN, s.savedNWriter)
	bLink := link(s.packageRoot, s.pairedWriter)
	alias := link(path("alias"), s.savedNWriter)
	for setting, value := range map[*string]string{
		&portalServingPrimaryReader: s.primaryReader, &portalServingPrimaryReadStepsReader: s.primaryReader,
		&portalServingPrimarySessionTimingReader:    s.primaryReader,
		&portalServingBoundFailedDirectWriterSHA256: rebasedWriterSHA256,
		&portalServingBoundFailedDirectReaderSHA256: rebasedViewerReaderSHA256,
		&portalServingSavedNReader:                  s.savedNReader, &portalServingSavedNReadStepsReader: s.savedNReader,
		&portalServingSavedNSessionTimingReader:      s.savedNReader,
		&portalServingSavedNFailedDirectWriterSHA256: originalNWriterSHA256,
		&portalServingSavedNFailedDirectReaderSHA256: originalNViewerReaderSHA256,
		&portalServingRetainedReaderSHA256:           "legacy", &portalServingEarlierReader: s.pairedReader,
	} {
		prior := *setting
		t.Cleanup(func() { *setting = prior })
		*setting = value
	}
	digests := map[string]string{s.pairedWriter: originalBWriterSHA256, s.pairedReader: "legacy",
		s.primaryWriter: rebasedWriterSHA256, s.originalPrimaryReader: rebasedOwnReaderSHA256, s.primaryReader: rebasedViewerReaderSHA256,
		s.savedNWriter: originalNWriterSHA256, s.originalSavedNReader: originalNOwnReaderSHA256, s.savedNReader: originalNViewerReaderSHA256,
		s.savedPrimaryWriter: originalHWriterSHA256, s.previousPrimaryWriter: originalDWriterSHA256}
	digest := func(path string) string { return digests[path] }
	if err := s.checkPrimaryHistoryReader(digest); err != nil {
		t.Fatal(err)
	}
	s.loadFailedDirectReaders(digest)
	for writer, reader := range map[string]string{rLink: s.primaryReader, nLink: s.savedNReader, bLink: s.pairedReader,
		s.savedPrimaryWriter: s.pairedReader, s.previousPrimaryWriter: s.pairedReader, s.writer: s.reader} {
		previous := checks
		if got, err := s.openHistoryReader(context.Background(), writer); got != reader || err != nil {
			t.Fatalf("reader for %s = %s, %v", writer, got, err)
		}
		if checks != previous+1 {
			t.Fatalf("reader for %s rechecked authority %d times", writer, checks-previous)
		}
	}
	for _, reader := range []string{s.savedNReader, s.primaryReader} {
		if !s.supportsHistoryActivity(reader) || !s.supportsHistoryNativePlain(reader) || !s.supportsHistoryTimerDue(reader) ||
			!s.supportsHistoryGoalField(reader) || !s.supportsHistoryReadSteps(reader) || !s.supportsHistorySessionTiming(reader) ||
			s.supportsHistoryEarlier(reader) {
			t.Fatalf("wrong capabilities for %s", reader)
		}
	}
	if !s.supportsHistoryEarlier(s.pairedReader) || s.supportsHistoryActivity(s.reader) ||
		s.failedDirectReaderMode(rLink, s.primaryReader) != history.FailedDirectBound ||
		s.failedDirectReaderMode(nLink, s.savedNReader) != history.FailedDirectBound ||
		s.failedDirectReaderMode(bLink, s.pairedReader) != history.FailedDirectLegacy ||
		s.failedDirectReaderMode(s.savedPrimaryWriter, s.pairedReader) != 0 ||
		s.failedDirectReaderMode(s.previousPrimaryWriter, s.pairedReader) != 0 ||
		s.failedDirectReaderMode(rLink, s.savedNReader) != 0 || s.failedDirectReaderMode(nLink, s.primaryReader) != 0 ||
		s.failedDirectReaderMode(alias, s.savedNReader) != 0 {
		t.Fatal("crossed failed proof or changed retained capabilities")
	}
	if _, err := s.openHistoryReader(context.Background(), alias); !errors.Is(err, errPortalServingSelection) {
		t.Fatal("foreign app acquired saved N reader")
	}
	if err := os.Remove(nLink); err != nil {
		t.Fatal(err)
	}
	link(s.savedN, s.savedPrimaryWriter)
	if _, err := s.openHistoryReader(context.Background(), nLink); !errors.Is(err, errPortalServingSelection) {
		t.Fatal("crossed N link fell back to the H reader")
	}
	for path, want := range digests {
		if path == s.pairedReader {
			continue
		}
		digests[path] = "crossed"
		if s.checkPrimaryHistoryReader(digest) == nil {
			t.Fatalf("accepted crossed executable digest: %s", path)
		}
		digests[path] = want
	}
	portalServingSavedNReadStepsReader = s.primaryReader
	if s.checkPrimaryHistoryReader(digest) == nil {
		t.Fatal("accepted crossed steps flag")
	}
	portalServingSavedNReadStepsReader = s.savedNReader
	for app, want := range map[string][2]bool{s.primaryPackage(): {true, false}, s.savedN: {true, false},
		s.savedPrimary: {true, false}, s.previousPrimary: {false, true}, s.packageRoot: {false, false}} {
		writer := map[string]string{s.primaryPackage(): s.primaryWriter, s.savedN: s.savedNWriter,
			s.savedPrimary: s.savedPrimaryWriter, s.previousPrimary: s.previousPrimaryWriter, s.packageRoot: s.pairedWriter}[app]
		got, snapshot, err := s.pairedWriterDirectCapabilities(app, digest(writer))
		if err != nil || got != want[0] || snapshot != want[1] {
			t.Fatalf("unexpected Direct capabilities for %s: %v %v %v", app, got, snapshot, err)
		}
	}
}

func TestPortalServingRecoveredCommandsKeepPrimary(t *testing.T) {
	store := func(c, suffix string) string { return "/nix/store/" + strings.Repeat(c, 32) + "-" + suffix }
	runtime, paired, primary := store("a", "runtime"), store("b", "paired"), store("c", "primary")
	recovered, viewer := store("d", "recovered-own"), store("e", "viewer")
	reader, primaryReader := filepath.Join(store("f", "reader"), "bin", "snajpagent"), filepath.Join(store("1", "reader"), "bin", "snajpagent")
	options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: runtime}
	incumbent := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName, WorkspaceRoot: options.workspace,
		RuntimeRoot: runtime, Reader: reader, FreshManagedNew: true}
	originalWriter := incumbent
	originalWriter.Reader, originalWriter.PairedPackage, originalWriter.UseOwnWriter = primaryReader, paired, true

	for _, mode := range []string{"qualified", "ordinary", "qualified helper", "helper without recovery",
		"wrong helper", "helper on own", "crossed primary", "crossed viewer", "conflated own"} {
		t.Run(mode, func(t *testing.T) {
			decl := incumbent
			decl.PairedPackage, decl.PrimaryPackage, decl.RecoveryPackage = paired, primary, recovered
			helper := filepath.Join(store("3", "helper"), "bin", "workspace-snajpagent-update-host")
			switch mode {
			case "ordinary":
				decl.RecoveryPackage = ""
			case "qualified helper":
				decl.UpdateHost = helper
			case "helper without recovery":
				decl.RecoveryPackage, decl.UpdateHost = "", helper
			case "wrong helper":
				decl.UpdateHost = filepath.Join(store("3", "helper"), "bin", "workspace-snajpagent-host")
			case "helper on own":
				decl = originalWriter
				decl.UpdateHost = helper
			case "crossed primary":
				decl.RecoveryPackage = primary
			case "crossed viewer":
				decl.RecoveryPackage = viewer
			case "conflated own":
				decl.UseOwnWriter = true
			}
			read := func(root string) ([]byte, error) {
				switch root {
				case viewer:
					return json.Marshal(decl)
				case paired:
					return json.Marshal(incumbent)
				case primary:
					return json.Marshal(originalWriter)
				default:
					t.Fatalf("unexpected package read: %s", root)
					return nil, nil
				}
			}
			selected, err := readPortalServingPackage(options, filepath.Join(viewer, "bin", "workspace-portal"), false, read)
			switch mode {
			case "qualified", "ordinary", "qualified helper":
				if err != nil || selected.primaryPackage() != primary ||
					!slices.Equal(selected.intakePackages(primary), []string{primary, paired}) ||
					selected.includesPairedPackage(recovered) || len(selected.intakePackages(recovered)) != 0 {
					t.Fatalf("recovered selection displaced ordinary intake: %v", err)
				}
				if selected.recoveryPackage != decl.RecoveryPackage {
					t.Fatal("recovered package role did not survive the pair check")
				}
				if selected.updateHost != decl.UpdateHost {
					t.Fatal("the held helper role did not survive the pair check")
				}
			default:
				if err == nil {
					t.Fatal("crossed recovery package was accepted")
				}
			}
		})
	}
}

func TestPortalServingRecoveryIntervalReader(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "recovery")
	writer := filepath.Join(root, "writer")
	link := filepath.Join(app, "bin", "snajpagent")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(writer, nil, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	for _, path := range []string{link, alias} {
		if err := os.Symlink(writer, path); err != nil {
			t.Fatal(err)
		}
	}
	selection := portalServingSelection{
		recoveryPackage: app,
		recoveryWriter:  writer,
		recoveryReader:  filepath.Join(root, "passive"),
		check:           func() error { return nil },
	}
	for _, tc := range []struct {
		name, app, writer string
		allowed           bool
	}{
		{"owner link", app, link, true},
		{"resolved owner", app, writer, true},
		{"crossed app", root, writer, false},
		{"crossed link", app, alias, false},
		{"missing writer", app, filepath.Join(root, "missing"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selection.openRecoveryIntervalReader(t.Context(), tc.app, tc.writer)
			if tc.allowed {
				if err != nil || got != selection.recoveryReader {
					t.Fatalf("qualified interval reader held: %v", err)
				}
			} else if !errors.Is(err, errPortalServingSelection) || got != "" {
				t.Fatalf("unqualified interval reader selected: %v", err)
			}
		})
	}
	if got, err := selection.openHistoryReader(t.Context(), link); !errors.Is(err, errPortalServingSelection) || got != "" {
		t.Fatal("ordinary History borrowed recovery reader")
	}
	selection.check = func() error { return errPortalServingSelection }
	if got, err := selection.openRecoveryIntervalReader(t.Context(), app, link); !errors.Is(err, errPortalServingSelection) || got != "" {
		t.Fatal("withdrawn serving selection retained recovery reader")
	}
}

func TestPortalServingOrdinaryChain(t *testing.T) {
	store := func(letter, name string) string { return "/nix/store/" + strings.Repeat(letter, 32) + "-" + name }
	read := func(letter string) string { return store(letter, "reader") + "/bin/snajpagent" }
	a, b, d, h := store("a", "runtime"), store("b", "retained"), store("d", "previous"), store("h", "saved")
	n, r, current, viewer := store("n", "saved-n"), store("r", "saved-r"), store("s", "successor"), store("v", "viewer")
	savedS := store("t", "saved-ordinary")
	savedSDigest := strings.Repeat("a", 64)
	for _, name := range []string{"viewer", "command", "own", "missing R", "extra", "loop", "crossed reader",
		"stale CLI", "combined recovery", "recovery without helper", "recovery aliases R",
		"missing R reader", "crossed writer digest", "half Direct proof", "Direct proof",
		"S viewer", "S missing", "S wrong pin", "S crossed reader", "S crossed digest", "S missing timing", "S mixed recovery", "S Update", "S Update aliases S", "S Update aliases R", "S Update with recovery"} {
		t.Run(name, func(t *testing.T) {
			options := serveOptions{workspaceName: "fixture", workspace: "/workspace/fixture", packageRoot: a,
				devSession: filepath.Join(current, "bin", "dev-session"), pairedCommand: name == "command"}
			base := portalServingDeclaration{Schema: 1, WorkspaceName: options.workspaceName,
				WorkspaceRoot: options.workspace, RuntimeRoot: a, FreshManagedNew: true}
			base.Reader = read("b")
			declarations := map[string]portalServingDeclaration{b: base}
			own := base
			own.PairedPackage, own.UseOwnWriter = b, true
			for _, row := range []struct{ root, previous, reader string }{
				{d, "", read("d")}, {h, d, read("h")}, {n, h, read("n")}, {r, n, read("r")}, {current, r, read("s")},
			} {
				own.PreviousPrimaryPackage, own.Reader = row.previous, row.reader
				declarations[row.root] = own
			}
			decl := base
			decl.PairedPackage, decl.PrimaryPackage, decl.Reader = b, current, read("v")
			declarations[viewer] = decl
			executable := filepath.Join(viewer, "bin", "workspace-portal")
			for setting, value := range map[*string]string{
				&portalServingPrimaryReader: read("w"), &portalServingSavedRReader: read("x"), &portalServingSavedNReader: read("y"),
				&portalServingOrdinaryWriterSHA256: "ordinary", &portalServingOrdinaryOwnReaderSHA256: "ordinary-own",
				&portalServingOrdinaryViewerReaderSHA256:     "ordinary-viewer",
				&portalServingSavedRFailedDirectWriterSHA256: rebasedWriterSHA256,
				&portalServingSavedRFailedDirectReaderSHA256: rebasedViewerReaderSHA256,
				&portalServingSavedNFailedDirectWriterSHA256: originalNWriterSHA256,
				&portalServingSavedNFailedDirectReaderSHA256: originalNViewerReaderSHA256,
				&portalServingBoundFailedDirectWriterSHA256:  "",
				&portalServingBoundFailedDirectReaderSHA256:  "",
				&portalServingPrimaryReadStepsReader:         "",
				&portalServingPrimarySessionTimingReader:     "",
			} {
				prior := *setting
				*setting = value
				t.Cleanup(func() { *setting = prior })
			}
			var predecessors []portalServingOrdinaryPredecessor
			if strings.HasPrefix(name, "S ") {
				pin := portalServingOrdinaryPredecessor{App: savedS, WriterSHA256: savedSDigest, BoundFailedDirect: true}
				if name == "S wrong pin" {
					pin.App = r
				}
				if name != "S missing" {
					declarations[savedS] = declarations[current]
					decl := declarations[current]
					decl.PreviousPrimaryPackage = savedS
					declarations[current] = decl
				}
				if name == "S crossed reader" {
					decl := declarations[savedS]
					decl.Reader = read("t")
					declarations[savedS] = decl
				}
				portalServingPrimaryReadStepsReader = read("w")
				if name != "S missing timing" {
					portalServingPrimarySessionTimingReader = read("w")
				}
				predecessors = []portalServingOrdinaryPredecessor{pin}
			}
			switch name {
			case "own":
				executable = filepath.Join(current, "bin", "workspace-portal")
				options.devSession = ""
				portalServingPrimaryReader, portalServingSavedRReader, portalServingSavedNReader = "", "", ""
				portalServingOrdinaryViewerReaderSHA256 = ""
				portalServingSavedRFailedDirectWriterSHA256, portalServingSavedRFailedDirectReaderSHA256 = "", ""
				portalServingSavedNFailedDirectWriterSHA256, portalServingSavedNFailedDirectReaderSHA256 = "", ""
			case "missing R":
				delete(declarations, r)
			case "missing R reader":
				portalServingSavedRReader = ""
			case "extra":
				end := declarations[d]
				end.PreviousPrimaryPackage = store("e", "extra")
				declarations[d], declarations[end.PreviousPrimaryPackage] = end, declarations[d]
			case "loop":
				saved := declarations[r]
				saved.PreviousPrimaryPackage = current
				declarations[r] = saved
			case "crossed reader":
				portalServingSavedRReader = portalServingSavedNReader
			case "stale CLI":
				options.devSession = filepath.Join(r, "bin", "dev-session")
			case "combined recovery", "recovery without helper", "recovery aliases R", "S mixed recovery":
				decl.RecoveryPackage = store("u", "transfer")
				decl.UpdateHost = filepath.Join(store("z", "helper"), "bin", "workspace-snajpagent-update-host")
				if name == "recovery without helper" {
					decl.UpdateHost = ""
				}
				if name == "recovery aliases R" {
					decl.RecoveryPackage = r
				}
				declarations[viewer] = decl
			case "S Update", "S Update aliases S", "S Update aliases R", "S Update with recovery":
				decl.UpdatePackage = store("u", "update")
				decl.UpdateHost = filepath.Join(store("z", "helper"), "bin", "workspace-snajpagent-update-host")
				switch name {
				case "S Update aliases S":
					decl.UpdatePackage = savedS
				case "S Update aliases R":
					decl.UpdatePackage = r
				case "S Update with recovery":
					decl.RecoveryPackage = store("q", "recovery")
				}
				declarations[viewer] = decl
			case "half Direct proof":
				portalServingBoundFailedDirectWriterSHA256 = "ordinary"
			case "Direct proof":
				portalServingBoundFailedDirectWriterSHA256 = "ordinary"
				portalServingBoundFailedDirectReaderSHA256 = "ordinary-viewer"
			}
			reads := 0
			readDeclaration := func(root string) ([]byte, error) {
				reads++
				decl, ok := declarations[root]
				if !ok {
					return nil, os.ErrNotExist
				}
				return json.Marshal(decl)
			}
			s, err := readPortalServingPackageWithPredecessors(options, executable, name == "viewer" || name == "S viewer", readDeclaration, predecessors)
			switch name {
			case "viewer", "command", "own", "combined recovery", "crossed writer digest", "half Direct proof", "Direct proof", "S viewer", "S crossed digest", "S missing timing", "S Update":
				if err != nil {
					t.Fatal(err)
				}
			default:
				if !errors.Is(err, errPortalServingSelection) {
					t.Fatalf("invalid graph: %v", err)
				}
				return
			}
			wantReads := 7
			intake := []string{current, r, n, h, d, b}
			if len(predecessors) != 0 {
				wantReads++
				intake = []string{current, savedS, r, n, h, d, b}
				predecessor := s.ordinaryPredecessor(savedS)
				if predecessor == nil || predecessor.previous != r || len(s.intakePackages(savedS)) != 0 || !s.includesPairedPackage(savedS) {
					t.Fatal("saved S must be retained without fresh intake")
				}
				predecessor.writer = "S"
			}
			if name == "own" {
				wantReads--
			}
			if reads != wantReads || s.primaryPackage() != current || s.savedR != r || s.savedN != n ||
				s.savedPrimary != h || s.previousPrimary != d || s.originalSavedRReader != read("r") ||
				!slices.Equal(s.intakePackages(current), intake) ||
				!slices.Equal(s.intakePackages(d), []string{d, b}) || len(s.intakePackages(r)) != 0 ||
				s.includesPairedPackage(a) || s.includesPairedPackage(viewer) {
				t.Fatalf("wrong roles or number of reads (%d): %+v", reads, s)
			}
			if name == "S Update" {
				if s.updatePackage != decl.UpdatePackage || s.primaryPackage() != current ||
					s.attachCLI() != filepath.Join(viewer, "bin", "dev-session") || s.includesPairedPackage(s.updatePackage) || len(s.intakePackages(s.updatePackage)) != 0 {
					t.Fatal("Update displaced an existing app or inherited fresh intake")
				}
			}
			if name == "combined recovery" {
				pair := portalweb.SnajpagentRecoveryInstalledPair{
					ViewerApp: viewer, SourceApp: h, TargetApp: decl.RecoveryPackage, UpdateHost: decl.UpdateHost,
				}
				if s.recoveryPackage != pair.TargetApp || s.updateHost != pair.UpdateHost || s.includesPairedPackage(pair.TargetApp) {
					t.Fatal("combined recovery changed an ordinary role")
				}
				digests := map[string]string{r: rebasedWriterSHA256, n: originalNWriterSHA256}
				native := func(root string) (string, error) { return root, nil }
				digest := func(path string) string { return digests[path] }
				selected, err := projectRecoverySupervisorViewer(options, pair, readDeclaration, native, digest)
				if err != nil || selected.primaryPackage() != current || selected.savedR != r || selected.savedN != n ||
					selected.savedPrimary != h || selected.previousPrimary != d || selected.recoveryWriter != pair.TargetApp {
					t.Fatalf("wrong held five-role selection: %+v, %v", selected, err)
				}
				marker := snajpagentRecoveryPair{Schema: 2, Sources: []string{h, d}, Reader: read("u")}
				if _, err := checkSnajpagentRecoverySources(selected, pair.SourceApp, pair.TargetApp, marker); err != nil {
					t.Fatal(err)
				}
				marker.Sources = []string{d, h}
				if _, err := checkSnajpagentRecoverySources(selected, pair.SourceApp, pair.TargetApp, marker); err == nil {
					t.Fatal("accepted reversed H/D sources")
				}
				crossed := pair
				crossed.UpdateHost += "-changed"
				if _, err := projectRecoverySupervisorViewer(options, crossed, readDeclaration, native, digest); err == nil {
					t.Fatal("accepted a crossed helper")
				}
				digests[r] = originalNWriterSHA256
				if _, err := projectRecoverySupervisorViewer(options, pair, readDeclaration, native, digest); err == nil {
					t.Fatal("accepted a shifted saved R writer")
				}
				decl.PrimaryPackage = r
				declarations[viewer] = decl
				four, err := projectRecoverySupervisorViewer(options, pair, readDeclaration, native, digest)
				if err != nil || four.primaryPackage() != r || four.savedR != "" || four.savedN != n ||
					four.savedPrimary != h || four.previousPrimary != d {
					t.Fatalf("wrong held four-role selection: %+v, %v", four, err)
				}
			}
			s.pairedWriter, s.primaryWriter, s.savedRWriter = "B", "new", "R"
			s.savedNWriter, s.savedPrimaryWriter, s.previousPrimaryWriter = "N", "H", "D"
			digests := map[string]string{
				"B": originalBWriterSHA256, "new": "ordinary", "R": rebasedWriterSHA256,
				"N": originalNWriterSHA256, "H": originalHWriterSHA256, "D": originalDWriterSHA256,
				read("s"): "ordinary-own", read("w"): "ordinary-viewer", read("r"): rebasedOwnReaderSHA256,
				read("x"): rebasedViewerReaderSHA256, read("n"): originalNOwnReaderSHA256, read("y"): originalNViewerReaderSHA256,
			}
			digests["S"] = savedSDigest
			if name == "S crossed digest" {
				digests["S"] = rebasedWriterSHA256
			}
			if name == "crossed writer digest" {
				digests["R"] = originalNWriterSHA256
			}
			digest := func(path string) string { return digests[path] }
			err = s.checkPrimaryHistoryReader(digest)
			if name == "crossed writer digest" || name == "half Direct proof" || name == "S crossed digest" || name == "S missing timing" {
				if err == nil {
					t.Fatal("accepted crossed writer or incomplete proof")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if name == "own" {
				return
			}
			if name == "S viewer" {
				if readmit, _, err := s.pairedWriterDirectCapabilities(savedS, savedSDigest); err != nil || !readmit {
					t.Fatalf("saved S readmission: %v", err)
				}
				if _, _, err := s.pairedWriterDirectCapabilities(r, savedSDigest); err == nil {
					t.Fatal("saved S proof crossed onto R")
				}
			}
			s.loadFailedDirectReaders(digest)
			if s.savedRFailedDirectReader != read("x") || s.savedNFailedDirectReader != read("y") ||
				(s.boundFailedDirectReader != "") != (name == "Direct proof") {
				t.Fatal("crossed or unqualified Direct reader")
			}
		})
	}
}
