//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

type portalServingDeclaration struct {
	Schema          int    `json:"schema"`
	WorkspaceName   string `json:"workspaceName"`
	WorkspaceRoot   string `json:"workspaceRoot"`
	RuntimeRoot     string `json:"runtimeRoot"`
	Reader          string `json:"reader"`
	FreshManagedNew bool   `json:"freshManagedNew,omitempty"`
	PairedPackage   string `json:"pairedPackage,omitempty"`
}

func openPortalServingSelection(options serveOptions, allowServeOnly bool) (*portalServingSelection, error) {
	if !options.compatibleServing {
		return nil, nil
	}
	selection, err := readPortalServingPair(options, allowServeOnly)
	if err != nil {
		return nil, err
	}
	profile, err := readCommunicationProfileIdentity(options.hostProfile)
	if err != nil {
		return nil, errPortalServingSelection
	}
	home, err := os.UserHomeDir()
	if err != nil || !canonicalAbsolutePath(home) {
		return nil, errPortalServingSelection
	}
	name := "workspace-portal@" + options.workspaceName + ".service"
	unitLink := filepath.Join(home, ".config/systemd/user", name)
	root := selection.packageRoot
	unit := filepath.Join(root, "share/dev-workspace/portal-serving", name)
	selection.check = func() error {
		if err := checkPortalServingSelection(options.hostProfile, profile, options.packageRoot, unitLink, unit); err != nil {
			return err
		}
		if selection.freshManagedNew {
			target, err := os.Readlink(filepath.Join(home, "bin", "dev-session"))
			if err != nil || target != filepath.Join(root, "bin", "dev-session") {
				return errPortalServingSelection
			}
		}
		return nil
	}
	if err := selection.check(); err != nil {
		return nil, err
	}
	return selection, nil
}

// The host checks the profile and unit separately before changing the link.
// Preflight only reads the immutable executable and native pair used at serve.
func checkPortalServingPair(args []string) error {
	if len(args) != 3 {
		return errPortalServingSelection
	}
	_, err := readPortalServingPair(serveOptions{workspaceName: args[0], workspace: args[1], packageRoot: args[2]}, false)
	return err
}

func readPortalServingPair(options serveOptions, allowServeOnly bool) (*portalServingSelection, error) {
	executable, err := os.Executable()
	if err != nil || !snajpagentStoreProgram(executable, "workspace-portal") {
		return nil, errPortalServingSelection
	}
	selection, err := readPortalServingPackage(options, executable, allowServeOnly, func(root string) ([]byte, error) {
		return readSnajpagentAuthorityFile(filepath.Join(root, "share/dev-workspace/portal-serving.json"), 0)
	})
	if err != nil {
		return nil, err
	}
	writer, err := snajpagentReadNative(options.packageRoot)
	if err != nil {
		return nil, errPortalServingSelection
	}
	for _, reader := range []string{selection.reader, selection.pairedReader} {
		if err := checkPortalServingReader(reader, writer); err != nil {
			return nil, err
		}
	}
	selection.writer = writer
	return selection, nil
}

// The HTTP executable may pin an existing paired package without becoming
// the selected package. The incumbent retains its own declaration and reader.
func readPortalServingPackage(options serveOptions, executable string, allowServeOnly bool,
	readDeclaration func(string) ([]byte, error)) (*portalServingSelection, error) {
	root := filepath.Dir(filepath.Dir(executable))
	raw, err := readDeclaration(root)
	if err != nil {
		return nil, errPortalServingSelection
	}
	decl, err := decodePortalServingDeclaration(raw, options, allowServeOnly)
	if err != nil || root == decl.RuntimeRoot {
		return nil, errPortalServingSelection
	}
	selection := &portalServingSelection{executable: executable, packageRoot: root, reader: decl.Reader,
		freshManagedNew: decl.FreshManagedNew}
	paired := decl.PairedPackage
	if paired == "" {
		return selection, nil
	}
	if paired == root || options.devSession != filepath.Join(paired, "bin", "dev-session") {
		return nil, errPortalServingSelection
	}
	raw, err = readDeclaration(paired)
	if err != nil {
		return nil, errPortalServingSelection
	}
	incumbent, err := decodePortalServingDeclaration(raw, options, false)
	if err != nil {
		return nil, errPortalServingSelection
	}
	if incumbent.Reader != decl.Reader {
		if incumbent.Reader == "" || decl.Reader == "" {
			return nil, errPortalServingSelection
		}
		selection.pairedReader = decl.Reader
	}
	decl.PairedPackage = ""
	decl.Reader = incumbent.Reader
	if incumbent != decl {
		return nil, errPortalServingSelection
	}
	selection.reader = incumbent.Reader
	selection.packageRoot = paired
	return selection, nil
}

func checkPortalServingReader(reader, writer string) error {
	if reader == "" {
		return nil
	}
	if reader == writer {
		return errPortalServingSelection
	}
	info, err := os.Lstat(reader)
	actual, resolveErr := filepath.EvalSymlinks(reader)
	if err != nil || resolveErr != nil || actual != reader {
		return errPortalServingSelection
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != 0 || !info.Mode().IsRegular() ||
		info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0222 != 0 {
		return errPortalServingSelection
	}
	return nil
}

func decodePortalServingDeclaration(raw []byte, options serveOptions, allowServeOnly bool) (portalServingDeclaration, error) {
	var decl portalServingDeclaration
	if decodeSnajpagentInstalledValue(raw, &decl) != nil ||
		decl.Schema != 1 || !workspaceNamePattern.MatchString(decl.WorkspaceName) ||
		decl.WorkspaceName != options.workspaceName || decl.WorkspaceRoot != options.workspace ||
		!canonicalAbsolutePath(decl.WorkspaceRoot) || decl.WorkspaceRoot == "/" ||
		decl.RuntimeRoot != options.packageRoot || !snajpagentNewStorePath.MatchString(decl.RuntimeRoot) ||
		decl.Reader != "" && !snajpagentStoreProgram(decl.Reader, "snajpagent") {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	fields := []string{"schema", "workspaceName", "workspaceRoot", "runtimeRoot", "reader"}
	if decl.FreshManagedNew {
		fields = append(fields, "freshManagedNew")
	}
	if allowServeOnly && decl.PairedPackage != "" && decl.FreshManagedNew && decl.PairedPackage != decl.RuntimeRoot &&
		snajpagentNewStorePath.MatchString(decl.PairedPackage) {
		fields = append(fields, "pairedPackage")
	}
	if requireSnajpagentInstalledFields(raw, fields) != nil {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	return decl, nil
}

func openFreshPortalServingSelection(options serveOptions) (*portalServingSelection, error) {
	options.compatibleServing = true
	selection, err := openPortalServingSelection(options, false)
	if err != nil || !selection.freshManagedNew {
		return nil, errPortalServingSelection
	}
	return selection, nil
}

func loadServePairedSnajpagentWriter(ctx context.Context, options serveOptions, selection *portalServingSelection) (*portalweb.SnajpagentPairedWriter, error) {
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil {
		return nil, err
	}
	pair, err := preparePairedSnajpagentWriter(ctx, options, authority, selection)
	if err != nil {
		return nil, err
	}
	bindSnajpagentPairedFiles(pair, authority, func() ([]byte, error) {
		return readSnajpagentAuthorityFile(snajpagentPairedFilesPath, 0)
	})
	return pair, nil
}

func checkInstalledSnajpagentWriter(ctx context.Context, options serveOptions, authority snajpagentNewAuthority, app string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if app == options.packageRoot {
		_, err := verifySnajpagentGatewayTurnsPackage(options, authority)
		return err
	}
	selection, err := openFreshPortalServingSelection(options)
	if err != nil || selection.executable != filepath.Join(app, "bin", "workspace-portal") {
		return errPortalServingSelection
	}
	_, err = preparePairedSnajpagentWriter(ctx, options, authority, selection)
	return err
}

func preparePairedSnajpagentWriter(ctx context.Context, options serveOptions, authority snajpagentNewAuthority,
	selection *portalServingSelection) (*portalweb.SnajpagentPairedWriter, error) {
	app := selection.packageRoot
	original := options.packageRoot
	replacement := options
	replacement.packageRoot = app
	paths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil || paths.HostProfile != options.hostProfile || authority.OwnerUID != os.Geteuid() ||
		authority.WorkspaceRoot != options.workspace || authority.WorkspaceName != options.workspaceName {
		return nil, errPortalServingSelection
	}
	check := func(ctx context.Context) error {
		if err := selection.check(); err != nil {
			return err
		}
		if err := paths.checkCurrent(ctx, original, authority, selection.writer); err != nil {
			return err
		}
		_, err := verifySnajpagentGatewayTurnsPackageWith(replacement, authority, 0,
			verifySnajpagentNewPackageFiles, snajpagentReadNative)
		return err
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	authoritative, err := agentteams.LoadInstalled(original)
	proposed, nextErr := agentteams.LoadInstalled(app)
	if err != nil || nextErr != nil || !authoritative.Managed || !proposed.Managed ||
		authoritative.Catalog == nil || proposed.Catalog == nil ||
		authoritative.Catalog.CatalogDigest != proposed.Catalog.CatalogDigest {
		return nil, errPortalServingSelection
	}
	for _, marker := range []func(string) (bool, error){
		supervisor.ReadManagedSessionMarker, supervisor.ReadNativeTeamMarker,
		supervisor.ReadNativeTeamFallbackMarker, supervisor.ReadNativeTeamGoalsMarker, supervisor.ReadNativeDirectMarker,
	} {
		before, beforeErr := marker(original)
		after, afterErr := marker(app)
		if beforeErr != nil || afterErr != nil || before && !after {
			return nil, errPortalServingSelection
		}
	}
	native, err := snajpagentReadNative(app)
	if err != nil {
		return nil, err
	}
	if selection.pairedReader != "" && (native == selection.pairedReader || native == selection.writer) {
		return nil, errPortalServingSelection
	}
	selection.newWriter = native
	servingDir := filepath.Join(paths.UserStateRoot, "portal-serving")
	intake := filepath.Join(servingDir, fmt.Sprintf("%s-%x", authority.WorkspaceName, sha256.Sum256([]byte(app))))
	servingLock := filepath.Join(servingDir, authority.WorkspaceName+".lock")
	ready := strings.Join([]string{authority.WorkspaceName, authority.WorkspaceRoot, original, app, ""}, "\n")
	return &portalweb.SnajpagentPairedWriter{PackageRoot: app, Check: check, Fresh: func(ctx context.Context) (func(), error) {
		return lockPairedWriterIntake(servingLock, intake, ready, func() error { return check(ctx) })
	}, CheckFileContinuity: func(ctx context.Context) error {
		if err := check(ctx); err != nil {
			return err
		}
		if supported, err := supervisor.ReadNativeFileContinuityMarker(app); err != nil || !supported {
			return errPortalServingSelection
		}
		return ctx.Err()
	}}, nil
}

func lockPairedWriterIntake(lockPath, intake, expected string, checkPair func() error) (release func(), err error) {
	lock, err := openPairedWriterIntakeFile(lockPath)
	if err != nil {
		return nil, errPortalServingSelection
	}
	defer func() {
		if release == nil {
			lock.Close()
		}
	}()
	if unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB) != nil {
		return nil, errPortalServingSelection
	}
	// An interrupted installer can leave a listening portal and release the
	// lock before verifying its readiness. Retained work uses Check directly.
	if _, err := os.Lstat(intake + ".closed"); !errors.Is(err, os.ErrNotExist) {
		return nil, errPortalServingSelection
	}
	ready, err := openPairedWriterIntakeFile(intake + ".ready")
	if err != nil {
		return nil, errPortalServingSelection
	}
	defer ready.Close()
	data, err := io.ReadAll(io.LimitReader(ready, int64(len(expected)+1)))
	if err != nil || string(data) != expected {
		return nil, errPortalServingSelection
	}
	if err := checkPair(); err != nil {
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func openPairedWriterIntakeFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errPortalServingSelection
	}
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Uid != uint32(os.Geteuid()) || info.Mode&0777 != 0600 {
		_ = unix.Close(fd)
		return nil, errPortalServingSelection
	}
	return os.NewFile(uintptr(fd), path), nil
}

func checkPortalServingSelection(profilePath string, profile communicationProfileIdentity, runtime, unitLink, unit string) error {
	selected, err := filepath.EvalSymlinks(profilePath)
	current, profileErr := readCommunicationProfileIdentity(profilePath)
	link, linkErr := os.Readlink(unitLink)
	if err != nil || profileErr != nil || current != profile || selected != runtime || linkErr != nil || link != unit {
		return errPortalServingSelection
	}
	return nil
}
