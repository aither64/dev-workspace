package main

import (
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

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const (
	snajpagentProvisionAuthorityFD = 5
	snajpagentProvisionInputLimit  = 32 << 10
)

var errSnajpagentProvision = errors.New("snajpagent managed provisioning held")

type snajpagentProvisionOptions struct {
	retainedInventoryOptions
	phase, authorityDir string
}

type snajpagentProvisionDecision struct {
	Decision    string          `json:"decision"`
	Attempt     string          `json:"attempt"`
	Phase       string          `json:"phase"`
	UID         int             `json:"uid"`
	Name        string          `json:"name"`
	Workspace   string          `json:"workspace"`
	StateRoot   string          `json:"state_root"`
	Package     string          `json:"package"`
	Declaration json.RawMessage `json:"declaration"`
}

func parseSnajpagentProvision(args []string) (snajpagentProvisionOptions, error) {
	var options snajpagentProvisionOptions
	var identityArgs []string
	if len(args)%2 != 0 {
		return options, errSnajpagentProvision
	}
	for i := 0; i < len(args); i += 2 {
		var value *string
		switch args[i] {
		case "--phase":
			value = &options.phase
		case "--authority-dir":
			value = &options.authorityDir
		default:
			identityArgs = append(identityArgs, args[i:i+2]...)
			continue
		}
		if *value != "" || args[i+1] == "" {
			return options, errSnajpagentProvision
		}
		*value = args[i+1]
	}
	identity, err := parseRetainedInventory(identityArgs)
	if err != nil || identity.mode != "exclusive" || identity.profileIdentity == nil ||
		(options.phase != "create" && options.phase != "verify-read") ||
		!canonicalAbsolutePath(options.authorityDir) || len(options.authorityDir) > 4096 ||
		!utf8.ValidString(options.authorityDir) || strings.ContainsFunc(options.authorityDir, unicode.IsControl) {
		return options, errSnajpagentProvision
	}
	options.retainedInventoryOptions = identity
	return options, nil
}

func readSnajpagentProvisionDecision(input io.Reader, options snajpagentProvisionOptions) (snajpagentProvisionDecision, snajpagentNewAuthority, error) {
	var decision snajpagentProvisionDecision
	var authority snajpagentNewAuthority
	data, err := io.ReadAll(io.LimitReader(input, snajpagentProvisionInputLimit+1))
	if err != nil || len(data) > snajpagentProvisionInputLimit ||
		decodeSnajpagentInstalledObject(data, &decision, "decision", "attempt", "phase", "uid", "name", "workspace",
			"state_root", "package", "declaration") != nil {
		return decision, authority, errSnajpagentProvision
	}
	if strings.TrimSpace(decision.Attempt) == "" || strings.ContainsFunc(decision.Attempt, unicode.IsControl) ||
		decision.Phase != options.phase || decision.UID <= 0 ||
		decision.UID != os.Getuid() || decision.UID != os.Geteuid() ||
		decision.Name != options.scope.WorkspaceName || decision.Workspace != options.scope.Workspace ||
		decision.StateRoot != options.scope.UserStateRoot || decision.Package != options.packageRoot {
		return decision, authority, errSnajpagentProvision
	}
	authority, err = decodeSnajpagentNewAuthority(decision.Declaration)
	if err != nil || authority.OwnerUID != decision.UID || authority.WorkspaceName != decision.Name ||
		authority.WorkspaceRoot != decision.Workspace {
		return decision, authority, errSnajpagentProvision
	}
	switch options.phase {
	case "create":
		if decision.Decision == "first-use" && authority.Schema == 1 {
			return decision, authority, nil
		}
	case "verify-read":
		if decision.Decision == "created" && authority.Schema == snajpagentGatewayTurnsSchema && authority.GatewayTurns == "read" {
			return decision, authority, nil
		}
	}
	return decision, authority, errSnajpagentProvision
}

type snajpagentProvisionLock struct {
	device, inode uint64
}

func readSnajpagentProvisionLock(path string, fd int, mode uint32) (snajpagentProvisionLock, error) {
	var named, held unix.Stat_t
	if unix.Lstat(path, &named) != nil || unix.Fstat(fd, &held) != nil ||
		held.Mode != mode || named.Mode != mode || held.Uid != uint32(os.Geteuid()) ||
		named.Dev != held.Dev || named.Ino != held.Ino || !retainedInventoryHasLock(fd, "exclusive") {
		return snajpagentProvisionLock{}, errSnajpagentProvision
	}
	return snajpagentProvisionLock{uint64(held.Dev), held.Ino}, nil
}

// Match workspace-host's registered instance layout without requiring an HTTP audience.
func snajpagentProvisionAuthorityPath(name string) string {
	namespace := os.Getenv("DEV_WORKSPACES_NAMESPACE")
	if namespace == "" {
		namespace = "dev-workspaces"
	}
	runtime := os.Getenv("DEV_WORKSPACES_RUNTIME_DIR")
	if runtime == "" {
		base := os.Getenv("XDG_RUNTIME_DIR")
		if base == "" {
			base = fmt.Sprintf("/run/user/%d", os.Geteuid())
		}
		runtime = filepath.Join(base, namespace)
	}
	if !workspaceNamePattern.MatchString(namespace) || !canonicalAbsolutePath(runtime) || runtime == "/" {
		return ""
	}
	return filepath.Join(runtime, name, "authority")
}

// The parent owns the one-use decision and the original descriptions. The
// command only borrows its inherited copies and reports success after close.
func handleSnajpagentManagedProvision(args []string, qualify func(serveOptions, snajpagentNewAuthority) (string, error)) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return runSnajpagentManagedProvision(context.Background(), args, os.Stdin, executable,
		loadInstalledSnajpagentNewAuthority, qualify)
}

func runSnajpagentManagedProvision(ctx context.Context, args []string, input io.Reader, executable string,
	load func() (snajpagentNewAuthority, error), qualify func(serveOptions, snajpagentNewAuthority) (string, error)) (result error) {
	options, err := parseSnajpagentProvision(args)
	if err != nil || load == nil || qualify == nil ||
		options.authorityDir != snajpagentProvisionAuthorityPath(options.scope.WorkspaceName) {
		return errSnajpagentProvision
	}
	const transitionFD, authorityFD = retainedInventoryTransitionFD, snajpagentProvisionAuthorityFD
	transition, err := readSnajpagentProvisionLock(options.lock, transitionFD, unix.S_IFREG|0600)
	if err != nil {
		return err
	}
	authority, err := readSnajpagentProvisionLock(options.authorityDir, authorityFD, unix.S_IFDIR|0700)
	if err != nil || authority == transition {
		return errSnajpagentProvision
	}
	for _, fd := range []int{transitionFD, authorityFD} {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			return err
		}
		defer func() { result = errors.Join(result, unix.Close(fd)) }()
	}
	decision, expected, err := readSnajpagentProvisionDecision(input, options)
	if err != nil {
		return err
	}

	// The store borrows only exclusion, including when a canceled attempt
	// needs to close after its higher-level admission has been withdrawn.
	gate := func(ctx context.Context, run func() error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		actualTransition, err := readSnajpagentProvisionLock(options.lock, transitionFD, unix.S_IFREG|0600)
		if err != nil || actualTransition != transition {
			return errSnajpagentProvision
		}
		actualAuthority, err := readSnajpagentProvisionLock(options.authorityDir, authorityFD, unix.S_IFDIR|0700)
		if err != nil || actualAuthority != authority {
			return errSnajpagentProvision
		}
		return run()
	}
	parent := communicationAdmission{
		options: communicationAdmissionOptions{packageRoot: options.packageRoot, profile: options.profile, lockPath: options.lock},
		fd:      transitionFD, profile: *options.profileIdentity, executable: executable,
	}
	checkRegistration := workspaceRegistrationCheck(options.registry)
	serve := serveOptions{
		workspace: options.scope.Workspace, workspaceName: options.scope.WorkspaceName,
		userStateRoot: options.scope.UserStateRoot, authorityDir: options.authorityDir,
		packageRoot: options.packageRoot, hostProfile: options.profile, transitionLock: options.lock,
	}
	var pair snajpagentPairedPackage
	admit := func(ctx context.Context) error {
		return gate(ctx, func() error {
			if parent.recheckParentInvocation() != nil ||
				!privateWorkspaceRuntimeDirectory(filepath.Dir(options.authorityDir)) ||
				checkRegistration(ctx, serve.workspaceName, serve.workspace) != nil {
				return errSnajpagentProvision
			}
			current, err := load()
			if err != nil || current != expected {
				return errSnajpagentProvision
			}
			qualified, err := qualify(serve, current)
			if err != nil || qualified == "" {
				return errSnajpagentProvision
			}
			managed, err := supervisor.ReadManagedSessionMarker(serve.packageRoot)
			next := snajpagentPairedPackage{native: qualified, managedSessionV1: managed}
			if err != nil || (pair.native != "" && pair != next) {
				return errSnajpagentProvision
			}
			pair = next
			return ctx.Err()
		})
	}
	if err := admit(ctx); err != nil {
		return err
	}
	scope := inputdelivery.ManagedProvisionScope{WorkspaceName: serve.workspaceName, Workspace: serve.workspace,
		StoreVersion: inputdelivery.ManagedStoreVersion(pair.managedSessionV1)}
	portalDirectory := userstate.WorkspaceDirectory(serve.userStateRoot, "portal", serve.workspace)
	var store *inputdelivery.ManagedStore
	if options.phase == "create" {
		inventoryScope := options.scope
		inventoryScope.HostStateRoot, inventoryScope.HostHelper = expected.StateRoot, expected.HostHelper
		inventoryCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		inventory := portalweb.ReadSnajpagentInventory(inventoryCtx, inventoryScope, admit)
		cancel()
		if inventory.Disposition != "absent" {
			return fmt.Errorf("%w: inventory did not prove absence", errSnajpagentProvision)
		}
		if err := admit(ctx); err != nil {
			return err
		}
		if err := checkSnajpagentProvisionDirectory(serve.userStateRoot, portalDirectory, true); err != nil {
			return err
		}
		if err := admit(ctx); err != nil {
			return err
		}
		firstUse := func(ctx context.Context, current inputdelivery.ManagedProvisionScope) error {
			if current != scope || decision.Decision != "first-use" || decision.Attempt == "" || inventory.Disposition != "absent" {
				return errSnajpagentProvision
			}
			return ctx.Err()
		}
		store, err = inputdelivery.ProvisionManaged(ctx, serve.userStateRoot, scope, gate, firstUse)
	} else {
		for _, directory := range []string{portalDirectory, filepath.Dir(inputdelivery.ManagedPath(serve.userStateRoot, serve.workspace))} {
			if err := checkSnajpagentProvisionDirectory(serve.userStateRoot, directory, false); err != nil {
				return err
			}
		}
		store, err = inputdelivery.OpenProvisionedManaged(ctx, serve.userStateRoot, scope, gate)
	}
	if err != nil {
		return err
	}
	if err := store.Close(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	return admit(ctx)
}

// Walk the two components of a userstate workspace directory without
// following symlinks or repairing an existing directory.
func checkSnajpagentProvisionDirectory(root, leaf string, create bool) error {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errSnajpagentProvision
	}
	parent, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	var st unix.Stat_t
	if unix.Fstat(parent, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 {
		return errSnajpagentProvision
	}
	for i, component := range []string{filepath.Base(filepath.Dir(leaf)), filepath.Base(leaf)} {
		fd, err := unix.Openat(parent, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if create && errors.Is(err, os.ErrNotExist) {
			if err := unix.Mkdirat(parent, component, 0700); err != nil {
				return err
			}
			if err := unix.Fsync(parent); err != nil {
				return err
			}
			fd, err = unix.Openat(parent, component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		if unix.Fstat(fd, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0022 != 0 ||
			(i == 1 && st.Mode&07777 != 0700) {
			return errSnajpagentProvision
		}
		parent = fd
	}
	return nil
}
