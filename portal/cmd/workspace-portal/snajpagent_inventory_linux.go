package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const (
	retainedInventoryTransitionFD    = 4
	retainedInventoryScanTimeout     = 8 * time.Second
	retainedInventoryRecoveryTimeout = 16 * time.Second
)

var errSnajpagentInventory = errors.New("snajpagent retained inventory unavailable")

type retainedInventoryOptions struct {
	scope                                      portalweb.SnajpagentInventoryScope
	registry, profile, lock, packageRoot, mode string
	profileIdentity                            *communicationProfileIdentity
}

func parseRetainedInventory(args []string) (retainedInventoryOptions, error) {
	var options retainedInventoryOptions
	var identity string
	fields := map[string]*string{
		"--workspace": &options.scope.Workspace, "--workspace-name": &options.scope.WorkspaceName,
		"--registry": &options.registry, "--state-root": &options.scope.UserStateRoot,
		"--package-root": &options.packageRoot, "--host-profile": &options.profile,
		"--transition-lock": &options.lock, "--lock-mode": &options.mode,
		"--profile-identity": &identity,
	}
	if len(args) != 2*len(fields) {
		return options, errSnajpagentInventory
	}
	for i := 0; i < len(args); i += 2 {
		value := fields[args[i]]
		if value == nil || *value != "" || args[i+1] == "" {
			return options, errSnajpagentInventory
		}
		*value = args[i+1]
	}
	for _, path := range []string{options.scope.Workspace, options.registry, options.scope.UserStateRoot,
		options.packageRoot, options.profile, options.lock} {
		if path == "/" || !canonicalAbsolutePath(path) || len(path) > 4096 || !utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return options, errSnajpagentInventory
		}
	}
	if !workspaceNamePattern.MatchString(options.scope.WorkspaceName) ||
		options.lock != filepath.Join(options.scope.UserStateRoot, "transition.lock") ||
		(options.mode != "shared" && options.mode != "exclusive") {
		return options, errSnajpagentInventory
	}
	if identity != "null" {
		value, err := decodeCommunicationProfileIdentity(identity)
		if err != nil {
			return options, errSnajpagentInventory
		}
		options.profileIdentity = &value
	}
	return options, nil
}

func handleSnajpagentInventory(args []string) error {
	recovery, retired := len(args) > 0 && args[0] == "--forward-recovery", len(args) > 0 && args[0] == "--verify-retired"
	release := len(args) > 0 && args[0] == "--paired-writer-release"
	if recovery || retired || release {
		args = args[1:]
	}
	options, err := parseRetainedInventory(args)
	if err != nil || (recovery || retired || release) && (options.mode != "exclusive" || options.profileIdentity == nil) {
		return errSnajpagentInventory
	}
	if _, err := unix.FcntlInt(retainedInventoryTransitionFD, unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
		return errSnajpagentInventory
	}
	transition := os.NewFile(retainedInventoryTransitionFD, "retained-inventory-transition")
	defer transition.Close()
	executable, err := os.Executable()
	if err != nil {
		return errSnajpagentInventory
	}
	ctx, cancel := retainedInventoryReadContext(context.Background(), recovery || retired)
	defer cancel()
	checkRegistration := workspaceRegistrationCheck(options.registry)
	admit := func(ctx context.Context) error {
		if ctx.Err() != nil || verifyRetainedInventoryInvocation(options, executable, int(transition.Fd())) != nil ||
			checkRegistration(ctx, options.scope.WorkspaceName, options.scope.Workspace) != nil {
			return errSnajpagentInventory
		}
		return nil
	}
	var answer portalweb.SnajpagentInventoryResult
	if recovery || retired {
		answer, err = readSnajpagentForwardRecovery(ctx, options, admit, retired)
	} else if release {
		answer, err = readPairedWriterRelease(ctx, options, admit)
	} else {
		answer, err = readRetainedSnajpagentInventory(ctx, options.scope, admit, loadInstalledSnajpagentNewAuthority)
	}
	if err != nil {
		return err
	}
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		return errSnajpagentInventory
	}
	return nil
}

func readPairedWriterRelease(ctx context.Context, options retainedInventoryOptions,
	admit func(context.Context) error) (portalweb.SnajpagentInventoryResult, error) {
	var zero portalweb.SnajpagentInventoryResult
	if err := admit(ctx); err != nil {
		return zero, err
	}
	runtime, err := filepath.EvalSymlinks(options.profile)
	if err != nil || runtime == options.packageRoot {
		return zero, errSnajpagentInventory
	}
	raw, err := readSnajpagentAuthorityFile(filepath.Join(options.packageRoot, "share/dev-workspace/portal-serving.json"), 0)
	if err != nil {
		return zero, err
	}
	scope := options.scope
	decl, err := decodePortalServingDeclaration(raw, serveOptions{packageRoot: runtime,
		workspace: scope.Workspace, workspaceName: scope.WorkspaceName}, false)
	if err != nil || !decl.FreshManagedNew {
		return zero, errSnajpagentInventory
	}
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || authority.Schema != snajpagentGatewayTurnsSchema || authority.OwnerUID != os.Geteuid() ||
		authority.WorkspaceRoot != scope.Workspace || authority.WorkspaceName != scope.WorkspaceName {
		return zero, errSnajpagentInventory
	}
	original, err := readSnajpagentRecoveryPackage(runtime, authority)
	if err != nil || !original.managedSessionV1 {
		return zero, errSnajpagentInventory
	}
	scope.ReleaseApp, scope.HostStateRoot, scope.HostHelper = options.packageRoot, authority.StateRoot, authority.HostHelper
	scope.NixStore, scope.AuthDirectory = authority.NixStore, snajpagentNewAuthDirectory(authority)
	scope.ManagedSessionV1 = original.managedSessionV1
	var recovery *portalServingSelection
	check := func(ctx context.Context) error {
		current, err := loadInstalledSnajpagentNewAuthority()
		if err != nil || current != authority || recovery != nil && recovery.check() != nil {
			return errSnajpagentInventory
		}
		return admit(ctx)
	}
	if decl.RecoveryPackage != "" {
		paths, err := readSnajpagentTeamPaths(authority.HostHelper)
		if err != nil || paths.Registry != options.registry {
			return zero, errSnajpagentInventory
		}
		serve := serveOptions{packageRoot: runtime, workspace: scope.Workspace, workspaceName: scope.WorkspaceName,
			hostProfile: options.profile, userStateRoot: scope.UserStateRoot, transitionLock: options.lock,
			authorityDir: paths.AuthorityDir, registrationMarker: options.registry, pairedCommand: true}
		recovery, err = openFreshPortalServingSelection(serve)
		if err != nil || recovery.executable != filepath.Join(options.packageRoot, "bin", "workspace-portal") ||
			recovery.recoveryPackage != decl.RecoveryPackage {
			return zero, errSnajpagentInventory
		}
		_, scope.CheckReleasedRecovery, err = composeSnajpagentCommandRecovery(serve, authority, recovery, check)
		if err != nil {
			return zero, errSnajpagentInventory
		}
		scope.ReleaseRecoveryApp = recovery.recoveryPackage
	}
	return portalweb.ReadSnajpagentInventory(ctx, scope, check), nil
}

func retainedInventoryReadContext(parent context.Context, recovery bool) (context.Context, context.CancelFunc) {
	if recovery {
		// Stopped archives and completed removals require serial host proofs.
		return context.WithTimeout(parent, retainedInventoryRecoveryTimeout)
	}
	return context.WithTimeout(parent, retainedInventoryScanTimeout)
}

func readSnajpagentForwardRecovery(ctx context.Context, options retainedInventoryOptions,
	admit func(context.Context) error, retired bool,
) (portalweb.SnajpagentInventoryResult, error) {
	var zero portalweb.SnajpagentInventoryResult
	if admit(ctx) != nil {
		return zero, errSnajpagentInventory
	}
	authority, err := loadInstalledSnajpagentNewAuthority()
	scope := options.scope
	if errors.Is(err, os.ErrNotExist) ||
		err == nil && (authority.WorkspaceRoot != scope.Workspace || authority.WorkspaceName != scope.WorkspaceName) {
		return readRetainedSnajpagentInventory(ctx, scope, admit, loadInstalledSnajpagentNewAuthority)
	}
	if err != nil || authority.Schema != snajpagentGatewayTurnsSchema || authority.GatewayTurns != "read" ||
		authority.OwnerUID != os.Getuid() || authority.OwnerUID != os.Geteuid() {
		return zero, errSnajpagentInventory
	}
	readPair := func(app string) (snajpagentPairedPackage, error) {
		return readSnajpagentRecoveryPackage(app, authority)
	}
	selected, err := filepath.EvalSymlinks(options.profile)
	if err != nil {
		return zero, errSnajpagentInventory
	}
	pair, err := readPair(options.packageRoot)
	if err != nil {
		return zero, err
	}
	selectedPair := pair
	if selected != options.packageRoot {
		selectedPair, err = readPair(selected)
		if err != nil || selectedPair.managedSessionV1 != pair.managedSessionV1 || retired && selectedPair != pair {
			return zero, errSnajpagentInventory
		}
	}
	scope.ManagedSessionV1 = pair.managedSessionV1
	scope.HostStateRoot, scope.HostHelper, scope.NixStore = authority.StateRoot, authority.HostHelper, authority.NixStore
	scope.AuthDirectory = snajpagentNewAuthDirectory(authority)
	if retired {
		scope.IncludeRetired = true
	} else {
		scope.RecoveryApp, scope.RecoveryNative = options.packageRoot, pair.native
		scope.RequireForeignSoloArchive = selectedPair.native != pair.native
		scope.ReadArchivedNative = func(app string) (string, error) {
			archivedPair, err := readPair(app)
			if err != nil || archivedPair.managedSessionV1 != pair.managedSessionV1 {
				return "", errSnajpagentInventory
			}
			return archivedPair.native, nil
		}
	}
	return portalweb.ReadSnajpagentInventory(ctx, scope, func(ctx context.Context) error {
		current, err := loadInstalledSnajpagentNewAuthority()
		if err != nil || current != authority {
			return errSnajpagentInventory
		}
		if candidate, err := readPair(options.packageRoot); err != nil || candidate != pair {
			return errSnajpagentInventory
		}
		if selected != options.packageRoot {
			if installed, err := readPair(selected); err != nil || installed != selectedPair {
				return errSnajpagentInventory
			}
		}
		return admit(ctx)
	}), nil
}

func readSnajpagentRecoveryPackage(app string, authority snajpagentNewAuthority) (snajpagentPairedPackage, error) {
	native, err := verifySnajpagentGatewayTurnsPackageWith(serveOptions{
		packageRoot: app, workspace: authority.WorkspaceRoot, workspaceName: authority.WorkspaceName,
	}, authority, 0, verifySnajpagentNewPackageFiles, snajpagentReadNative)
	if err != nil {
		return snajpagentPairedPackage{}, err
	}
	managed, err := supervisor.ReadManagedSessionMarker(app)
	return snajpagentPairedPackage{native: native, managedSessionV1: managed}, err
}

func readRetainedSnajpagentInventory(ctx context.Context, scope portalweb.SnajpagentInventoryScope,
	admit func(context.Context) error, load func() (snajpagentNewAuthority, error)) (portalweb.SnajpagentInventoryResult, error) {
	if admit(ctx) != nil {
		return portalweb.SnajpagentInventoryResult{}, errSnajpagentInventory
	}
	pinnedHost, err := loadRetainedInventoryHost(scope, load)
	if err != nil {
		return portalweb.SnajpagentInventoryResult{}, err
	}
	if pinnedHost != nil {
		scope.HostStateRoot, scope.HostHelper = pinnedHost.StateRoot, pinnedHost.HostHelper
	}
	answer := portalweb.ReadSnajpagentInventory(ctx, scope, func(ctx context.Context) error {
		if err := admit(ctx); err != nil {
			return err
		}
		if pinnedHost != nil {
			current, err := load()
			if err != nil || current != *pinnedHost {
				return errSnajpagentInventory
			}
		}
		return nil
	})
	if pinnedHost == nil && answer.Disposition == "absent" {
		// The scan did not account for a host layout. Check that premise
		// again while the command still holds transition admission.
		current, err := loadRetainedInventoryHost(scope, load)
		if err != nil || current != nil || ctx.Err() != nil {
			return portalweb.SnajpagentInventoryResult{}, errSnajpagentInventory
		}
	}
	return answer, nil
}

func loadRetainedInventoryHost(scope portalweb.SnajpagentInventoryScope, load func() (snajpagentNewAuthority, error)) (*snajpagentNewAuthority, error) {
	authority, err := load()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errSnajpagentInventory
	}
	if authority.WorkspaceRoot != scope.Workspace || authority.WorkspaceName != scope.WorkspaceName {
		return nil, nil
	}
	if authority.Schema == snajpagentGatewayTurnsSchema {
		return nil, errSnajpagentInventory
	}
	// A historical launch can be compared only within the trusted host layout.
	if authority.OwnerUID != os.Getuid() || authority.OwnerUID != os.Geteuid() {
		return nil, nil
	}
	return &authority, nil
}

func verifyRetainedInventoryInvocation(options retainedInventoryOptions, executable string, fd int) error {
	var path, held unix.Stat_t
	if unix.Lstat(options.lock, &path) != nil || unix.Fstat(fd, &held) != nil ||
		path.Mode&unix.S_IFMT != unix.S_IFREG || held.Mode&unix.S_IFMT != unix.S_IFREG ||
		path.Dev != held.Dev || path.Ino != held.Ino || held.Uid != uint32(os.Geteuid()) ||
		held.Mode&0777 != 0600 || !retainedInventoryHasLock(fd, options.mode) {
		return errSnajpagentInventory
	}
	if !snajpagentNewStorePath.MatchString(options.packageRoot) {
		return errSnajpagentInventory
	}
	reader, err := filepath.EvalSymlinks(executable)
	if err != nil || reader != filepath.Join(options.packageRoot, "bin", "workspace-portal") {
		return errSnajpagentInventory
	}
	if options.profileIdentity == nil {
		if _, err := os.Lstat(options.profile); !errors.Is(err, os.ErrNotExist) {
			return errSnajpagentInventory
		}
	} else if identity, err := readCommunicationProfileIdentity(options.profile); err != nil || identity != *options.profileIdentity {
		return errSnajpagentInventory
	}
	return nil
}

func retainedInventoryHasLock(fd int, mode string) bool {
	want := "READ"
	if mode == "exclusive" {
		want = "WRITE"
	}
	file, err := os.Open(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return false
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, 4096))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 9 && fields[0] == "lock:" && fields[2] == "FLOCK" &&
			fields[3] == "ADVISORY" && fields[4] == want && fields[7] == "0" && fields[8] == "EOF" {
			return true
		}
	}
	return false
}
