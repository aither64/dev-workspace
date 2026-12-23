package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/recoveryfinish"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

func checkInstalledSnajpagentRecovery(ctx context.Context, authority snajpagentNewAuthority,
	paths snajpagentTeamPaths, options serveOptions, selected *portalServingSelection, scope portalweb.SnajpagentReceiptScope,
) error {
	current, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || current != authority || authority.Schema != snajpagentGatewayTurnsSchema || authority.OwnerUID != os.Geteuid() ||
		scope.Workspace != authority.WorkspaceRoot || scope.WorkspaceName != authority.WorkspaceName || scope.UserStateRoot != paths.UserStateRoot ||
		options.workspace != scope.Workspace || options.workspaceName != scope.WorkspaceName || options.hostProfile != paths.HostProfile ||
		selected == nil || selected.check == nil || selected.recoveryPackage == "" || selected.recoveryWriter == "" || selected.check() != nil {
		return sessionlaunch.ErrHeld
	}
	currentPaths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil || currentPaths != paths {
		return sessionlaunch.ErrHeld
	}
	if err := workspaceRegistrationCheck(paths.Registry)(ctx, scope.WorkspaceName, scope.Workspace); err != nil {
		return err
	}
	return maintenance.RequireAdmission(paths.UserStateRoot, paths.HostProfile, scope.Workspace)
}

// openInstalledSnajpagentRecoveryFinish runs inside an ordinary retained
// caller's exact custody and permission recheck. The terminal loader fixes
// the byte identities for Verify, which alone checks the complete handback.
func openInstalledSnajpagentRecoveryFinish(ctx context.Context, authority snajpagentNewAuthority, paths snajpagentTeamPaths,
	options serveOptions, selected *portalServingSelection, scope portalweb.SnajpagentReceiptScope, link sessionlaunch.ManagedRecoveryResumeLink,
) (portalweb.SnajpagentRecoveryFinishAuthority, error) {
	var zero portalweb.SnajpagentRecoveryFinishAuthority
	check := func(ctx context.Context) error {
		return checkInstalledSnajpagentRecovery(ctx, authority, paths, options, selected, scope)
	}
	if !link.Valid() || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	original, err := portalweb.ReadSnajpagentRecoveryFinishInputs(ctx, scope, link, check)
	if err != nil || checkSnajpagentRecoveredCommandPackages(ctx, selected, options, authority, original.SourceApp, original.TargetApp) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	folder := filepath.Join(userstate.WorkspaceDirectory(paths.UserStateRoot, "snajpagent", scope.Workspace), "recovery", link.OperationID)
	dir, err := snajpagentRecoveryDirectory(unix.AT_FDCWD, folder)
	if err != nil {
		return zero, err
	}
	defer dir.Close()
	binding, err := recoveryfinish.LoadTerminalBinding(ctx, dir, link, original.ReceiptSHA256)
	if err != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	return portalweb.SnajpagentRecoveryFinishAuthority{Binding: binding, OriginalSeats: original.OriginalSeats, Check: check}, nil
}

// openInstalledSnajpagentRecoveryContinue is called with the same four
// descriptions that the command owns until its verification readback.
func openInstalledSnajpagentRecoveryContinue(ctx context.Context, authority snajpagentNewAuthority,
	paths snajpagentTeamPaths, options serveOptions, selected *portalServingSelection, borrow *snajpagentRecoveryBorrow,
	assistance *hostcontroller.RecoveryAssistance,
) (portalweb.SnajpagentRecoveryContinueRun, error) {
	var zero portalweb.SnajpagentRecoveryContinueRun
	if borrow == nil || borrow.attempt == nil || selected == nil || authority.GatewayTurns != "write" || !authority.GoalPolicy || borrow.pins.inspectIssued != (assistance == nil) {
		return zero, sessionlaunch.ErrHeld
	}
	scope := portalweb.SnajpagentReceiptScope{
		WorkspaceName: authority.WorkspaceName, Workspace: authority.WorkspaceRoot, UserStateRoot: paths.UserStateRoot, Slug: borrow.slug,
	}
	stopped := borrow.stopped
	plan, err := portalweb.ReadSnajpagentRecoveryInstalledPlan(borrow.attempt, scope, borrow.pins.stopped)
	if err != nil || plan.Pair.SourceApp != stopped.SourceApp || plan.Pair.TargetApp != stopped.TargetApp ||
		filepath.Join(plan.Pair.ViewerApp, "bin", "workspace-portal") != selected.executable || plan.Pair.UpdateHost != selected.updateHost {
		return zero, sessionlaunch.ErrHeld
	}
	check := func(ctx context.Context) error {
		if err := borrow.check(ctx); err != nil {
			return err
		}
		if err := checkInstalledSnajpagentRecovery(ctx, authority, paths, options, selected, scope); err != nil {
			return err
		}
		return checkSnajpagentRecoveredCommandPackages(ctx, selected, options, authority, stopped.SourceApp, stopped.TargetApp)
	}
	if err := check(ctx); err != nil {
		return zero, err
	}
	marker, err := checkInstalledSnajpagentRecoveryPolicy(authority, selected, stopped.SourceApp, stopped.TargetApp)
	if err != nil {
		return zero, err
	}
	reader, err := selected.openRecoveryIntervalReader(ctx, stopped.TargetApp, selected.recoveryWriter)
	if err != nil || reader != marker.Reader {
		return zero, sessionlaunch.ErrHeld
	}
	host, err := openInstalledSnajpagentRecoveryHost(authority, selected.updateHost, check, assistance, borrow.pins.inspectIssued)
	if err != nil {
		return zero, err
	}
	catalog, err := loadSnajpagentTeamCatalog(stopped.TargetApp)
	if err != nil || !catalog.FullExecutionAccess() {
		return zero, sessionlaunch.ErrHeld
	}
	config := portalweb.SnajpagentTeamConfig{
		Scope: scope, PackageRoot: stopped.TargetApp, HostStateRoot: authority.StateRoot, AuthorityDir: paths.AuthorityDir,
		Catalog: catalog, RoomRecoveryAuthDirectory: snajpagentNewAuthDirectory(authority), CheckGoalPolicy: check,
		CheckDirectProviderMenu: bindSnajpagentDirectMenu(authority, newSnajpagentNativeDirectCheck(stopped.TargetApp, check)),
		CheckRoomRecoveryPackage: func(ctx context.Context, app string) (bool, error) {
			if app != stopped.TargetApp {
				return false, sessionlaunch.ErrHeld
			}
			return portalweb.CheckSnajpagentRoomRecoveryPackage(ctx, app, check)
		},
	}
	return portalweb.OpenSnajpagentRecoveryContinue(ctx, portalweb.SnajpagentRecoveryContinueInputs{
		Config: config, Attempt: borrow.attempt, Borrowed: borrow.files, Host: host,
		Operation: stopped.Operation, OperationID: borrow.pins.operation, TargetSHA256: stopped.TargetSHA256,
		StoppedSHA256: borrow.pins.stopped, ReservationSHA256: borrow.pins.reservation, HolderSHA256: borrow.pins.holder,
		BorrowGeneration: borrow.generation, SourceApp: stopped.SourceApp, TargetApp: stopped.TargetApp,
		Predecessor: stopped.Predecessor, Check: check, HeldIntervalReader: reader, InspectIssued: borrow.pins.inspectIssued,
		BindObservation: func(ctx context.Context, observed supervisor.Observation) error {
			_, err := borrow.bindObservation(ctx, observed)
			return err
		},
	})
}

type snajpagentRecoveryPair struct {
	Schema  int      `json:"schema"`
	Sources []string `json:"sources"`
	Reader  string   `json:"reader"`
}

// readSnajpagentRecoveryPair only reads the recovery owner's marker. The
// supported graceful Update marker has independent qualification.
func readSnajpagentRecoveryPair(app string) (snajpagentRecoveryPair, error) {
	var zero snajpagentRecoveryPair
	if !snajpagentNewStorePath.MatchString(app) {
		return zero, sessionlaunch.ErrHeld
	}
	dir := filepath.Join(app, "share", "dev-workspace")
	path := filepath.Join(dir, "snajpagent-recovery-pair.json")
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0444 || info.Size() > 4096 {
		return zero, sessionlaunch.ErrHeld
	}
	if _, err := os.Lstat(filepath.Join(dir, "snajpagent-update.json")); !os.IsNotExist(err) {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err := readSnajpagentAuthorityFile(path, 0)
	var marker snajpagentRecoveryPair
	if err != nil || decodeSnajpagentInstalledObject(raw, &marker, "schema", "sources", "reader") != nil ||
		marker.Schema != 2 || !snajpagentStoreProgram(marker.Reader, "snajpagent") {
		return zero, sessionlaunch.ErrHeld
	}
	return marker, nil
}

// The held viewer and target supervisor use the same ordered source policy.
// The stopped receipt still binds one actual predecessor for this attempt.
func checkInstalledSnajpagentRecoveryPolicy(authority snajpagentNewAuthority, selected *portalServingSelection,
	source, target string,
) (snajpagentRecoveryPair, error) {
	helper := selected.updateHost
	if !snajpagentStoreProgram(helper, "workspace-snajpagent-update-host") || helper == authority.HostHelper ||
		target != selected.recoveryPackage {
		return snajpagentRecoveryPair{}, sessionlaunch.ErrHeld
	}
	if err := checkPortalServingReader(helper, authority.HostHelper); err != nil {
		return snajpagentRecoveryPair{}, err
	}
	marker, err := readSnajpagentRecoveryPair(target)
	if err != nil {
		return snajpagentRecoveryPair{}, err
	}
	sources, err := checkSnajpagentRecoverySources(selected, source, target, marker)
	if err != nil {
		return snajpagentRecoveryPair{}, err
	}
	for _, writer := range []struct{ root, path, digest string }{
		{sources[0], selected.savedPrimaryWriter, originalHWriterSHA256},
		{sources[1], selected.previousPrimaryWriter, originalDWriterSHA256},
		{target, selected.recoveryWriter, ""},
	} {
		native, err := snajpagentReadNative(writer.root)
		if err != nil || native != writer.path || checkPortalServingReader(marker.Reader, native) != nil ||
			writer.digest != "" && snajpagentDirectWriterDigest(native) != writer.digest {
			return snajpagentRecoveryPair{}, sessionlaunch.ErrHeld
		}
	}
	policyPath := filepath.Join(filepath.Dir(filepath.Dir(helper)), "share", "dev-workspace", "snajpagent-update-policy.json")
	policy, err := readSnajpagentAuthorityFile(policyPath, 0)
	if err != nil {
		return snajpagentRecoveryPair{}, sessionlaunch.ErrHeld
	}
	if err := checkSnajpagentHostUpdatePolicy(policy, authority, target, sources); err != nil {
		return snajpagentRecoveryPair{}, err
	}
	return marker, nil
}

func checkSnajpagentRecoverySources(selected *portalServingSelection, source, target string, marker snajpagentRecoveryPair) ([]string, error) {
	sources := []string{selected.savedPrimary, selected.previousPrimary}
	readerRoot := filepath.Dir(filepath.Dir(marker.Reader))
	if !snajpagentNewStorePath.MatchString(sources[0]) || !snajpagentNewStorePath.MatchString(sources[1]) ||
		sources[0] == sources[1] || slices.Contains(sources, target) || slices.Contains(sources, readerRoot) || readerRoot == target ||
		!slices.Equal(marker.Sources, sources) || !slices.Contains(sources, source) {
		return nil, sessionlaunch.ErrHeld
	}
	return sources, nil
}

// Keep incumbent inspection and Stop on the original controller and bind
// only the StartUpdate program already checked by the held selector.
func openInstalledSnajpagentRecoveryHost(authority snajpagentNewAuthority, helper string,
	check func(context.Context) error, assistance *hostcontroller.RecoveryAssistance, inspectIssued bool,
) (*hostcontroller.Controller, error) {
	host, err := hostcontroller.New(authority.StateRoot, authority.HostHelper)
	if err != nil {
		return nil, err
	}
	host, err = host.WithStartAdmission(check)
	if err != nil {
		return nil, err
	}
	if inspectIssued {
		return host, nil
	}
	return host.WithAssistedRecoveryHelper(helper, assistance)
}

func checkSnajpagentHostUpdatePolicy(data []byte, authority snajpagentNewAuthority, target string, sources []string) error {
	var config struct {
		UID       int             `json:"owner_uid"`
		StateRoot string          `json:"state_root"`
		HostState string          `json:"host_state"`
		Systemctl string          `json:"systemctl"`
		Timeout   string          `json:"timeout"`
		Policy    json.RawMessage `json:"update_policy"`
	}
	var policy struct {
		Schema    int      `json:"schema"`
		Workspace string   `json:"workspace"`
		Incumbent string   `json:"incumbent_helper"`
		Target    string   `json:"target"`
		Sources   []string `json:"sources"`
	}
	if decodeSnajpagentInstalledObject(data, &config, "owner_uid", "state_root", "host_state", "systemctl", "timeout", "update_policy") != nil ||
		config.UID != authority.OwnerUID || config.StateRoot != authority.StateRoot ||
		config.HostState != "/var/lib/dev-workspaces/snajpagent-runtime-host" ||
		!snajpagentStoreProgram(config.Systemctl, "systemctl") || !snajpagentStoreProgram(config.Timeout, "timeout") ||
		decodeSnajpagentInstalledObject(config.Policy, &policy, "schema", "workspace", "incumbent_helper", "target", "sources") != nil ||
		policy.Schema != 1 || policy.Workspace != authority.WorkspaceRoot || policy.Incumbent != authority.HostHelper ||
		policy.Target != target || !slices.Equal(policy.Sources, sources) {
		return errPortalServingSelection
	}
	return nil
}
