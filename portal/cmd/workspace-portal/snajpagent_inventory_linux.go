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

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const retainedInventoryTransitionFD = 4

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
	options, err := parseRetainedInventory(args)
	if err != nil {
		return err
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
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	checkRegistration := workspaceRegistrationCheck(options.registry)
	var pinnedHost *snajpagentNewAuthority
	admit := func(ctx context.Context) error {
		if ctx.Err() != nil || verifyRetainedInventoryInvocation(options, executable, int(transition.Fd())) != nil ||
			checkRegistration(ctx, options.scope.WorkspaceName, options.scope.Workspace) != nil {
			return errSnajpagentInventory
		}
		if pinnedHost != nil {
			data, err := readSnajpagentAuthorityFile(snajpagentNewAuthorityPath, 0)
			if err != nil {
				return errSnajpagentInventory
			}
			current, err := decodeSnajpagentNewAuthority(data)
			if err != nil || current != *pinnedHost {
				return errSnajpagentInventory
			}
		}
		return nil
	}
	if admit(ctx) != nil {
		return errSnajpagentInventory
	}
	scope := options.scope
	// A historical launch can be compared only within the trusted host layout.
	// An unrelated or absent declaration conveys no launch path.
	if raw, err := readSnajpagentAuthorityFile(snajpagentNewAuthorityPath, 0); err == nil {
		if authority, err := decodeSnajpagentNewAuthority(raw); err == nil &&
			authority.WorkspaceRoot == scope.Workspace && authority.WorkspaceName == scope.WorkspaceName &&
			authority.OwnerUID == os.Getuid() && authority.OwnerUID == os.Geteuid() {
			scope.HostStateRoot, scope.HostHelper = authority.StateRoot, authority.HostHelper
			pinnedHost = &authority
		}
	}
	answer := portalweb.ReadSnajpagentInventory(ctx, scope, admit)
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		return errSnajpagentInventory
	}
	return nil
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
