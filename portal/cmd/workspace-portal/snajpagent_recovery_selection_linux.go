package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

// selectInstalledSnajpagentRecovery is shared by the held driver and the
// actual target supervisor. Only the exact stopped-bound measured plan can
// associate a viewer with an installed recovery-only owner.
func selectInstalledSnajpagentRecovery(ctx context.Context, authority snajpagentNewAuthority, paths snajpagentTeamPaths,
	options serveOptions, borrow *snajpagentRecoveryBorrow, executable string,
) (*portalServingSelection, error) {
	if borrow == nil || borrow.checkHandoff() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	scope := portalweb.SnajpagentReceiptScope{
		WorkspaceName: authority.WorkspaceName, Workspace: authority.WorkspaceRoot, UserStateRoot: paths.UserStateRoot, Slug: borrow.slug,
	}
	plan, err := portalweb.ReadSnajpagentRecoveryInstalledPlan(borrow.attempt, scope, borrow.pins.stopped)
	if err != nil || executable != filepath.Join(plan.Pair.ViewerApp, "bin", "workspace-portal") ||
		borrow.stopped.SourceApp != plan.Pair.SourceApp || borrow.stopped.TargetApp != plan.Pair.TargetApp {
		return nil, sessionlaunch.ErrHeld
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil || resolved != executable || checkPortalServingReader(executable, authority.HostHelper) != nil {
		return nil, sessionlaunch.ErrHeld
	}
	own, err := os.Executable()
	if err != nil {
		return nil, err
	}
	var selected *portalServingSelection
	if own == executable {
		selected, err = readPortalServingPair(options, false)
	} else if own == filepath.Join(plan.Pair.TargetApp, "bin", "workspace-portal") {
		selected, err = readRecoverySupervisorViewer(options, plan.Pair)
	} else {
		return nil, sessionlaunch.ErrHeld
	}
	if err != nil || selected == nil || !selected.freshManagedNew || selected.useOwnWriter ||
		selected.executable != executable || selected.recoveryPackage != plan.Pair.TargetApp || selected.updateHost != plan.Pair.UpdateHost {
		return nil, sessionlaunch.ErrHeld
	}
	if plan.PlanSHA256 == "" {
		options.servingLinksHome = authority.OwnerHome
		if err := bindPortalServingLinks(options, selected); err != nil {
			return nil, err
		}
		checkServing := selected.check
		selected.check = func() error {
			if err := checkServing(); err != nil {
				return err
			}
			data, err := readSnajpagentAuthorityFile(snajpagentNewAuthorityPath, 0)
			if err != nil {
				return err
			}
			return checkSnajpagentRecoveryOriginalAuthority(data, plan.NewAuthoritySHA256, authority)
		}
	} else if err := bindInstalledSnajpagentStockSelection(ctx, authority, paths, options, selected, scope,
		borrow.reservation.Attempt, own == executable, plan.Mask); err != nil {
		return nil, err
	}
	if err := checkInstalledSnajpagentRecoveryPair(ctx, authority, paths, options, selected, scope, plan.Pair); err != nil {
		return nil, err
	}
	if _, err := checkInstalledSnajpagentRecoveryPolicy(authority, selected, plan.Pair.SourceApp, plan.Pair.TargetApp); err != nil {
		return nil, err
	}
	return selected, nil
}

func checkSnajpagentRecoveryOriginalAuthority(data []byte, digest string, want snajpagentNewAuthority) error {
	if !snajpagentArchiveID.MatchString(digest) || snajpagentRecoverySHA(data) != digest {
		return sessionlaunch.ErrHeld
	}
	current, err := decodeSnajpagentNewAuthority(data)
	if err != nil || current != want {
		return sessionlaunch.ErrHeld
	}
	return nil
}

func bindInstalledSnajpagentStockSelection(ctx context.Context, authority snajpagentNewAuthority, paths snajpagentTeamPaths,
	options serveOptions, selected *portalServingSelection, scope portalweb.SnajpagentReceiptScope, attempt string,
	isViewer bool, mask portalweb.SnajpagentRecoveryStockMask,
) error {
	profile, err := readCommunicationProfileIdentity(paths.HostProfile)
	if err != nil {
		return err
	}
	unit := "workspace-portal@" + scope.WorkspaceName + ".service"
	link := filepath.Join(authority.OwnerHome, ".config", "systemd", "user", unit)
	prior := filepath.Join(selected.packageRoot, "share", "dev-workspace", "portal-serving", unit)
	if mask.PriorAlias != prior {
		return sessionlaunch.ErrHeld
	}
	selected.check = func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
		defer cancel()
		cli, err := os.Readlink(filepath.Join(authority.OwnerHome, "bin", "dev-session"))
		if err != nil || cli != filepath.Join(selected.packageRoot, "bin", "dev-session") {
			return sessionlaunch.ErrHeld
		}
		if err := checkPortalServingSelection(paths.HostProfile, profile, options.packageRoot, link, prior); err == nil {
			// Restored links can serve the target only through ordinary
			// terminal verification. The command itself needs the held mask.
			if isViewer {
				return sessionlaunch.ErrHeld
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(attempt), "released.json")); err != nil {
				return sessionlaunch.ErrHeld
			}
			return nil
		}
		template := filepath.Join(filepath.Dir(link), "workspace-portal@.service")
		templateTarget, templateErr := filepath.EvalSymlinks(template)
		if templateErr != nil || templateTarget != filepath.Join(options.packageRoot, "share", "systemd", "user", "workspace-portal@.service") {
			return sessionlaunch.ErrHeld
		}
		currentProfile, err := readCommunicationProfileIdentity(paths.HostProfile)
		runtime, runtimeErr := filepath.EvalSymlinks(paths.HostProfile)
		if err != nil || runtimeErr != nil || currentProfile != profile || runtime != options.packageRoot {
			return sessionlaunch.ErrHeld
		}
		return checkInstalledStockRecoveryMask(ctx, scope, attempt, link, mask)
	}
	return nil
}

func checkInstalledStockRecoveryMask(ctx context.Context, scope portalweb.SnajpagentReceiptScope, attempt, link string,
	mask portalweb.SnajpagentRecoveryStockMask,
) error {
	checkLink := func() bool {
		target, err := os.Readlink(link)
		var pin unix.Stat_t
		return err == nil && target == "/dev/null" && unix.Lstat(link, &pin) == nil &&
			pin.Mode&unix.S_IFMT == unix.S_IFLNK && pin.Uid == uint32(os.Geteuid()) &&
			pin.Dev == mask.Device && pin.Ino == mask.Inode
	}
	if !checkLink() {
		return sessionlaunch.ErrHeld
	}
	script := filepath.Join(attempt, "stock-owner-guard.sh")
	fd, err := unix.Open(script, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return sessionlaunch.ErrHeld
	}
	file := os.NewFile(uintptr(fd), script)
	defer file.Close()
	const limit = 128 << 10
	var before, after, named unix.Stat_t
	if unix.Fstat(fd, &before) != nil || before.Mode != unix.S_IFREG|0444 || before.Uid != 0 ||
		before.Nlink != 1 || before.Size <= 0 || before.Size > limit {
		return sessionlaunch.ErrHeld
	}
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(body)) != before.Size || snajpagentRecoverySHA(body) != mask.OwnerGuardSHA256 ||
		unix.Fstat(fd, &after) != nil || unix.Lstat(script, &named) != nil ||
		after.Ctim != before.Ctim || named.Ctim != before.Ctim ||
		named.Dev != before.Dev || named.Ino != before.Ino || named.Nlink != 1 {
		return sessionlaunch.ErrHeld
	}
	// Reuse the renderer's root-owned read-only guard. No inherited
	// descriptors enter the existing property checks.
	command := exec.CommandContext(ctx, "/run/current-system/sw/bin/bash", "-eu", "-o", "pipefail")
	command.Dir, command.Stdin = scope.Workspace, bytes.NewReader(body)
	if err := command.Run(); err != nil || !checkLink() {
		return sessionlaunch.ErrHeld
	}
	return ctx.Err()
}

// The target supervisor has its own build-time passive reader settings.
// Validate the measured viewer's strict immutable declarations and native
// role links directly. No viewer CLI, browser, or passive reader runs here.
func readRecoverySupervisorViewer(options serveOptions, pair portalweb.SnajpagentRecoveryInstalledPair) (*portalServingSelection, error) {
	read := func(root string) ([]byte, error) {
		return readSnajpagentAuthorityFile(filepath.Join(root, "share", "dev-workspace", "portal-serving.json"), 0)
	}
	return projectRecoverySupervisorViewer(options, pair, read, snajpagentReadNative, snajpagentDirectWriterDigest)
}

func projectRecoverySupervisorViewer(options serveOptions, pair portalweb.SnajpagentRecoveryInstalledPair,
	read func(string) ([]byte, error), readNative func(string) (string, error), digest func(string) string,
) (*portalServingSelection, error) {
	raw, err := read(pair.ViewerApp)
	if err != nil {
		return nil, err
	}
	decl, err := decodePortalServingDeclaration(raw, options, false)
	if err != nil || decl.PairedPackage == "" || decl.PrimaryPackage == "" || decl.UseOwnWriter || !decl.FreshManagedNew ||
		decl.RecoveryPackage != pair.TargetApp || decl.UpdateHost != pair.UpdateHost ||
		pair.ViewerApp == options.packageRoot || decl.PairedPackage == pair.ViewerApp || decl.PairedPackage == pair.TargetApp {
		return nil, sessionlaunch.ErrHeld
	}
	raw, err = read(decl.PairedPackage)
	if err != nil {
		return nil, err
	}
	incumbent, err := decodePortalServingDeclaration(raw, options, false)
	if err != nil || incumbent.PairedPackage != "" || incumbent.UseOwnWriter {
		return nil, sessionlaunch.ErrHeld
	}
	seenRoots := []string{pair.ViewerApp, options.packageRoot, pair.TargetApp, decl.PairedPackage}
	owners, err := readPortalServingPredecessors(decl, decl.PrimaryPackage, 5, seenRoots, options, read)
	if err != nil || len(owners) < 4 {
		return nil, sessionlaunch.ErrHeld
	}
	roleCount := len(owners)
	selected := &portalServingSelection{executable: filepath.Join(pair.ViewerApp, "bin", "workspace-portal"),
		packageRoot: decl.PairedPackage, declaredPrimary: decl.PrimaryPackage, reader: decl.Reader, freshManagedNew: true,
		recoveryPackage: decl.RecoveryPackage, updateHost: decl.UpdateHost,
		savedN: owners[roleCount-3].root, savedPrimary: owners[roleCount-2].root, previousPrimary: owners[roleCount-1].root}
	if roleCount == 5 {
		selected.savedR = owners[1].root
	}
	seenWriters := make(map[string]bool)
	for _, role := range []struct {
		root string
		path *string
	}{
		{options.packageRoot, &selected.writer},
		{pair.TargetApp, &selected.recoveryWriter},
		{decl.PairedPackage, &selected.pairedWriter},
		{decl.PrimaryPackage, &selected.primaryWriter},
		{selected.savedR, &selected.savedRWriter},
		{selected.savedN, &selected.savedNWriter},
		{selected.savedPrimary, &selected.savedPrimaryWriter},
		{selected.previousPrimary, &selected.previousPrimaryWriter},
	} {
		if role.root == "" {
			continue
		}
		writer, err := readNative(role.root)
		if err != nil || writer == "" || seenWriters[writer] {
			return nil, sessionlaunch.ErrHeld
		}
		seenWriters[writer] = true
		*role.path = writer
	}
	// The held policy independently verifies H, D and the actual source.
	// On the combined chain also refuse a shifted ordinary predecessor.
	if selected.savedR != "" &&
		(digest(selected.savedRWriter) != rebasedWriterSHA256 || digest(selected.savedNWriter) != originalNWriterSHA256) {
		return nil, sessionlaunch.ErrHeld
	}
	return selected, nil
}

func checkInstalledSnajpagentRecoveryPair(ctx context.Context, authority snajpagentNewAuthority, paths snajpagentTeamPaths,
	options serveOptions, selected *portalServingSelection, scope portalweb.SnajpagentReceiptScope,
	pair portalweb.SnajpagentRecoveryInstalledPair,
) error {
	if selected == nil || selected.executable != filepath.Join(pair.ViewerApp, "bin", "workspace-portal") ||
		selected.updateHost != pair.UpdateHost {
		return sessionlaunch.ErrHeld
	}
	if err := checkInstalledSnajpagentRecovery(ctx, authority, paths, options, selected, scope); err != nil {
		return err
	}
	return checkSnajpagentRecoveredCommandPackages(ctx, selected, options, authority, pair.SourceApp, pair.TargetApp)
}
