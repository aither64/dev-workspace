package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

const (
	snajpagentNewAuthorityPath   = "/etc/dev-workspaces/snajpagent-new.json"
	snajpagentGatewayTurnsSchema = 3
)

var snajpagentNewStorePath = regexp.MustCompile(`^/nix/store/[a-z0-9]{32}-[^/]+$`)
var errSnajpagentNewAuthority = errors.New("invalid installed snajpagent New authority")

type snajpagentNewAuthority struct {
	Schema             int                     `json:"schema"`
	WorkspaceName      string                  `json:"workspace_name"`
	WorkspaceRoot      string                  `json:"workspace_root"`
	GatewayProvider    string                  `json:"gateway_provider"`
	OwnerUID           int                     `json:"owner_uid"`
	OwnerHome          string                  `json:"owner_home"`
	StateRoot          string                  `json:"state_root"`
	HostHelper         string                  `json:"host_helper"`
	NixStore           string                  `json:"nix_store"`
	GatewayTextV1      bool                    `json:"gateway_text_v1,omitempty"`
	GatewayTurns       string                  `json:"gateway_turns,omitempty"`
	ForkTransfer       bool                    `json:"fork_transfer,omitempty"`
	PlanSame           bool                    `json:"plan_same,omitempty"`
	PlanTransfer       bool                    `json:"plan_transfer,omitempty"`
	AttachmentUpload   bool                    `json:"attachment_upload,omitempty"`
	AttachmentRecovery bool                    `json:"attachment_recovery,omitempty"`
	AttachmentDownload bool                    `json:"attachment_download,omitempty"`
	GoalField          bool                    `json:"goal_field,omitempty"`
	GoalWrite          bool                    `json:"goal_write,omitempty"`
	GoalPolicy         bool                    `json:"goal_policy,omitempty"`
	SelectionMenu      snajpagentSelectionMenu `json:"selection_menu,omitempty"`
}

type snajpagentColdState uint8

const (
	snajpagentColdUncertain snajpagentColdState = iota
	snajpagentColdAbsent
	snajpagentColdUnrelated
	snajpagentColdLegacy
	snajpagentColdPaired
)

type snajpagentColdServices struct {
	Present, HistoryPair, GatewayTextV1                bool
	HostStateRoot, HostHelper, NixStore, AuthDirectory string
	GatewayProvider                                    string
}

type snajpagentColdDependencies struct {
	load               func() (snajpagentNewAuthority, error)
	verifyPackage      func(serveOptions, snajpagentNewAuthority) error
	verifyPair         func(serveOptions, snajpagentNewAuthority) (string, error)
	readManagedSession func(string) (bool, error)
	checkAbsent        func(context.Context, portalweb.SnajpagentInventoryScope, func(context.Context) error) error
	openProvisioned    func(context.Context, string, inputdelivery.ManagedProvisionScope, inputdelivery.Gate) (*inputdelivery.ManagedStore, error)
}

type snajpagentPairedPackage struct {
	native           string
	managedSessionV1 bool
}

type snajpagentColdDecision struct {
	state             snajpagentColdState
	authority         snajpagentNewAuthority
	services          snajpagentColdServices
	compositionFailed bool
	packagePair       snajpagentPairedPackage
	options           serveOptions
	ordinary          workspaceRegistrationReader
	paired            workspaceRegistrationReader
	dependencies      snajpagentColdDependencies
}

func defaultSnajpagentColdDependencies() snajpagentColdDependencies {
	return snajpagentColdDependencies{
		load: loadInstalledSnajpagentNewAuthority, verifyPackage: verifySnajpagentNewPackage,
		verifyPair:         verifySnajpagentGatewayTurnsPackage,
		readManagedSession: supervisor.ReadManagedSessionMarker,
		checkAbsent:        portalweb.CheckSnajpagentManagedDeliveryAbsent,
		openProvisioned:    inputdelivery.OpenProvisionedManaged,
	}
}

func snajpagentColdService(services *portalweb.SnajpagentNewServices) snajpagentColdServices {
	if services == nil {
		return snajpagentColdServices{}
	}
	return snajpagentColdServices{
		Present: true, HistoryPair: services.CheckHistoryPair != nil, GatewayTextV1: services.GatewayTextV1,
		HostStateRoot: services.HostStateRoot, HostHelper: services.HostHelper, NixStore: services.NixStore,
		AuthDirectory: services.AuthDirectory, GatewayProvider: services.GatewayProvider,
	}
}

func loadInstalledSnajpagentNewAuthority() (snajpagentNewAuthority, error) {
	data, err := readSnajpagentAuthorityFile(snajpagentNewAuthorityPath, 0)
	if err != nil {
		return snajpagentNewAuthority{}, err
	}
	return decodeSnajpagentNewAuthority(data)
}

// loadServeSnajpagentNewCold freezes the installed selection before Web takes
// its startup locks. The returned check compares that exact decision under the
// transition and creation-writer guards before recovery reads any state.
func loadServeSnajpagentNewCold(ctx context.Context, options serveOptions,
	ordinary, paired workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	return prepareSnajpagentCold(ctx, options, ordinary, paired, defaultSnajpagentColdDependencies())
}

func loadAttachSnajpagentNewCold(ctx context.Context, options serveOptions,
	ordinary, paired workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	decision := newSnajpagentColdDecision(options, ordinary, paired, defaultSnajpagentColdDependencies())
	return decision.prepareWith(ctx, func(ctx context.Context) (*portalweb.SnajpagentNewServices, error) {
		return decision.composePairedCLI(ctx, ordinary)
	})
}

func prepareSnajpagentCold(ctx context.Context, options serveOptions, ordinary, paired workspaceRegistrationReader,
	dependencies snajpagentColdDependencies) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	decision := newSnajpagentColdDecision(options, ordinary, paired, dependencies)
	return decision.prepare(ctx)
}

func newSnajpagentColdDecision(options serveOptions, ordinary, paired workspaceRegistrationReader,
	dependencies snajpagentColdDependencies) *snajpagentColdDecision {
	return &snajpagentColdDecision{state: snajpagentColdUncertain, options: options,
		ordinary: ordinary, paired: paired, dependencies: dependencies}
}

func (decision *snajpagentColdDecision) prepare(ctx context.Context) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	return decision.prepareWith(ctx, decision.composePaired)
}

func (decision *snajpagentColdDecision) prepareWith(ctx context.Context,
	composePaired func(context.Context) (*portalweb.SnajpagentNewServices, error)) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	check := func(ctx context.Context, transition *os.File) error { return decision.check(ctx, transition) }
	dependencies := decision.dependencies
	if dependencies.load == nil || dependencies.verifyPackage == nil || dependencies.verifyPair == nil ||
		dependencies.checkAbsent == nil || composePaired == nil {
		return nil, check, errSnajpagentNewAuthority
	}
	authority, err := dependencies.load()
	if errors.Is(err, os.ErrNotExist) {
		decision.state = snajpagentColdAbsent
		return nil, check, nil
	}
	if err != nil {
		return nil, check, err
	}
	decision.authority = authority
	if authority.WorkspaceName != decision.options.workspaceName || authority.WorkspaceRoot != decision.options.workspace {
		decision.state = snajpagentColdUnrelated
		return nil, check, nil
	}
	if authority.Schema == snajpagentGatewayTurnsSchema {
		decision.state = snajpagentColdPaired
		decision.packagePair, err = decision.qualifyPaired(ctx, authority, nil)
		decision.compositionFailed = err != nil
		if err != nil {
			return nil, check, err
		}
		services, err := composePaired(ctx)
		decision.services = snajpagentColdService(services)
		decision.compositionFailed = err != nil
		return services, check, err
	}
	decision.state = snajpagentColdLegacy
	used := false
	load := func() (snajpagentNewAuthority, error) {
		if !used {
			used = true
			return authority, nil
		}
		return dependencies.load()
	}
	services, err := composeServeSnajpagentNew(ctx, decision.options, decision.ordinary, load, dependencies.verifyPackage)
	decision.services = snajpagentColdService(services)
	decision.compositionFailed = err != nil
	if services != nil {
		services.OpenSubscriptionEnrollment = bindSnajpagentEnrollmentPin(decision.options, services, decision.ordinary, verifySnajpagentEnrollmentPair)
		services.CheckSubscriptionEnrollment = sampleSnajpagentEnrollment(services.OpenSubscriptionEnrollment)
	}
	return services, check, err
}

// composePaired returns the frozen schema-3 service candidate after preliminary
// package qualification. It deliberately does not consume the later cold-store
// admission: the startup owner must still run decision.check under its locks.
func (decision *snajpagentColdDecision) composePaired(ctx context.Context) (*portalweb.SnajpagentNewServices, error) {
	services, authority, err := decision.composePairedWith(ctx, decision.options.snajpagentReadAudience)
	if err != nil {
		return nil, err
	}
	services.NixStore = authority.NixStore
	services.AuthDirectory = snajpagentNewAuthDirectory(authority)
	services.GatewayProvider = authority.GatewayProvider
	baseCheck := services.CheckAuthority
	services.CheckHistoryPair = baseCheck
	services.CheckStopRecovery = baseCheck
	if services.GatewayTurns == portalweb.GatewayTurnsWrite {
		services.CheckStop = baseCheck
	}
	if !services.ManagedSessionV1 {
		return services, nil
	}
	if selection := decision.options.serving; selection != nil && selection.recoveryPackage != "" {
		pair, verify, err := composeSnajpagentCommandRecovery(decision.options, authority, selection, baseCheck)
		if err != nil {
			return nil, err
		}
		services.CheckReleasedRecovery = verify
		services.CheckRecoveryCommandPackage = pair.checkPackage
		services.RecoveryWriterBoundaries = pair.writerBoundaries
		services.OpenRecoveryHistory = portalweb.NewSnajpagentReleasedRecoveryHistory(services.RecoveryWriterBoundaries)
		services.OpenRecoveryIntervalReader = func(ctx context.Context, app, writer string) (string, error) {
			reader, err := selection.openRecoveryIntervalReader(ctx, app, writer)
			if err != nil {
				return "", err
			}
			marker, err := readSnajpagentRecoveryPair(app)
			if err != nil || marker.Reader != reader {
				return "", errPortalServingSelection
			}
			return reader, ctx.Err()
		}
		if portalServingRecoveryDurableSend == "1" && selection.savedR != "" && services.GatewayTurns == portalweb.GatewayTurnsWrite {
			services.CheckRecoveredDurableSend = pair.checkDurableSend
		}
		services.RecoveredAttachCLI = filepath.Join(filepath.Dir(selection.executable), "dev-session")
	}
	menu, err := resolveSnajpagentSelectionMenu(authority)
	if err != nil {
		return nil, err
	}
	services.SelectionMenu = menu
	if menu != nil {
		services.CheckProviderMenu = func(ctx context.Context) error {
			if err := baseCheck(ctx); err != nil {
				return err
			}
			current, err := resolveSnajpagentSelectionMenu(authority)
			if err != nil || !reflect.DeepEqual(current, menu) {
				return errSnajpagentNewAuthority
			}
			return ctx.Err()
		}
	}
	paths, teamErr := readSnajpagentTeamPaths(authority.HostHelper)
	if teamErr == nil && paths.Registry == os.Getenv("DEV_WORKSPACES_CONFIG") &&
		paths.UserStateRoot == decision.options.userStateRoot && paths.HostProfile == decision.options.hostProfile &&
		paths.AuthorityDir == decision.options.authorityDir && decision.options.transitionLock == filepath.Join(paths.UserStateRoot, "transition.lock") &&
		paths.verifyPackage(decision.options.packageRoot, authority, decision.packagePair.native) == nil {
		app, native := decision.options.packageRoot, decision.packagePair.native
		// Stopped Team History rechecks authority at every writer pin. Qualify
		// the immutable catalog and its role files once for this composition,
		// so those checks do not scale catalog reads with the writer count.
		services.CheckTeam = newSnajpagentArchiveTeamCheck(
			func(ctx context.Context) error { return services.CheckAuthority(ctx) },
			func(ctx context.Context) error { return paths.checkCurrent(ctx, app, authority, native) },
			func() error {
				_, err := loadSnajpagentTeamCatalog(app)
				return err
			},
		)
		if supported, err := supervisor.ReadNativeTeamMarker(app); err == nil && supported {
			services.CheckNativeTeam = func(ctx context.Context) error {
				if err := services.CheckTeam(ctx); err != nil {
					return err
				}
				native, err := snajpagentReadNative(app)
				if err != nil || native != decision.packagePair.native {
					return errSnajpagentNewAuthority
				}
				if supported, err := supervisor.ReadNativeTeamMarker(app); err != nil || !supported {
					return errSnajpagentNewAuthority
				}
				return ctx.Err()
			}
			services.CheckNativeTeamGoals = newSnajpagentNativeTeamGoalsCheck(app, services.CheckNativeTeam)
			if supported, err := supervisor.ReadNativeTeamFallbackMarker(app); err == nil && supported {
				services.CheckNativeTeamFallback = func(ctx context.Context) error {
					if err := services.CheckNativeTeam(ctx); err != nil {
						return err
					}
					if supported, err := supervisor.ReadNativeTeamFallbackMarker(app); err != nil || !supported {
						return errSnajpagentNewAuthority
					}
					return ctx.Err()
				}
			}
		}
	}
	if menu != nil && len(menu.Profiles) == 2 {
		services.OpenSubscriptionEnrollment = bindSnajpagentEnrollmentPin(
			decision.options, services, decision.ordinary, verifySnajpagentEnrollmentPair)
		services.CheckSubscriptionEnrollment = sampleSnajpagentEnrollment(services.OpenSubscriptionEnrollment)
	}
	configureSnajpagentDirect(services, decision.options.packageRoot, authority)
	if authority.ForkTransfer && services.GatewayTurns == portalweb.GatewayTurnsWrite {
		services.CheckForkTransfer = baseCheck
	}
	if authority.AttachmentUpload && services.GatewayTurns == portalweb.GatewayTurnsWrite {
		services.CheckAttachmentUpload = baseCheck
	}
	if authority.AttachmentRecovery {
		services.CheckAttachmentRecovery = baseCheck
	}
	if authority.AttachmentDownload {
		services.CheckAttachmentDownload = baseCheck
	}
	if authority.GoalField {
		services.CheckGoalField = baseCheck
	}
	if services.GatewayTurns == portalweb.GatewayTurnsWrite {
		if authority.PlanSame {
			services.CheckPlanSame = baseCheck
		}
		if authority.PlanTransfer {
			services.CheckPlanTransfer = baseCheck
		}
		if authority.GoalWrite {
			services.CheckGoalWrite = baseCheck
		}
		if authority.GoalPolicy {
			services.CheckGoalPolicy = baseCheck
		}
	}
	return services, nil
}

func newSnajpagentNativeTeamGoalsCheck(app string, checkNativeTeam func(context.Context) error) func(context.Context) error {
	if supported, err := supervisor.ReadNativeTeamGoalsMarker(app); err != nil || !supported {
		return nil
	}
	return func(ctx context.Context) error {
		if err := checkNativeTeam(ctx); err != nil {
			return err
		}
		if supported, err := supervisor.ReadNativeTeamGoalsMarker(app); err != nil || !supported {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
}

// composePairedCLI returns the independently qualified command candidate. The
// caller supplies its exact registration reader and receives no Web audience.
func (decision *snajpagentColdDecision) composePairedCLI(ctx context.Context,
	registration workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, error) {
	services, _, err := decision.composePairedWith(ctx, registration)
	return services, err
}

func (decision *snajpagentColdDecision) composePairedWith(ctx context.Context,
	registration workspaceRegistrationReader) (*portalweb.SnajpagentNewServices, snajpagentNewAuthority, error) {
	if err := ctx.Err(); err != nil {
		return nil, snajpagentNewAuthority{}, err
	}
	if registration == nil || decision.state != snajpagentColdPaired || decision.compositionFailed || decision.packagePair.native == "" ||
		decision.dependencies.load == nil || decision.dependencies.verifyPair == nil {
		return nil, snajpagentNewAuthority{}, errSnajpagentNewAuthority
	}
	frozen := *decision
	frozen.paired = registration
	check := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := frozen.dependencies.load()
		if err != nil {
			return snajpagentColdError(ctx, err)
		}
		if current != frozen.authority {
			return errSnajpagentNewAuthority
		}
		pair, err := frozen.qualifyPaired(ctx, current, nil)
		if err != nil {
			return snajpagentColdError(ctx, err)
		}
		if pair != frozen.packagePair {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
	if err := check(ctx); err != nil {
		return nil, snajpagentNewAuthority{}, err
	}
	mode := portalweb.GatewayTurnsMode(frozen.authority.GatewayTurns)
	if mode != portalweb.GatewayTurnsRead && mode != portalweb.GatewayTurnsWrite {
		return nil, snajpagentNewAuthority{}, errSnajpagentNewAuthority
	}
	return &portalweb.SnajpagentNewServices{
		HostStateRoot: frozen.authority.StateRoot, HostHelper: frozen.authority.HostHelper,
		CheckAuthority: check, GatewayTurns: mode, ManagedSessionV1: frozen.packagePair.managedSessionV1,
	}, frozen.authority, nil
}

func (decision *snajpagentColdDecision) check(ctx context.Context, transition *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if decision.state == snajpagentColdUncertain || !validSnajpagentColdTransition(decision.options, transition) {
		return errSnajpagentNewAuthority
	}
	if decision.state == snajpagentColdPaired {
		if decision.compositionFailed || decision.packagePair.native == "" {
			return errSnajpagentNewAuthority
		}
		if _, err := decision.recheck(ctx, transition, true); err != nil {
			return err
		}
		// The caller owns the exact transition OFD for this synchronous cut.
		// Keep authority checks outside callbacks that transfer or release
		// SQLite ownership so withdrawal cannot strand the connection.
		gate := func(_ context.Context, run func() error) error { return run() }
		openProvisioned := decision.dependencies.openProvisioned
		if openProvisioned == nil {
			openProvisioned = inputdelivery.OpenProvisionedManaged
		}
		store, err := openProvisioned(ctx, decision.options.userStateRoot,
			inputdelivery.ManagedProvisionScope{
				WorkspaceName: decision.options.workspaceName,
				Workspace:     decision.options.workspace,
				StoreVersion:  inputdelivery.ManagedStoreVersion(decision.packagePair.managedSessionV1),
			}, gate)
		if err != nil {
			return snajpagentColdError(ctx, err)
		}
		var postOpenErr, closeErr error
		func() {
			defer func() { closeErr = store.Close(context.WithoutCancel(ctx)) }()
			_, postOpenErr = decision.recheck(ctx, transition, true)
		}()
		_, finalErr := decision.recheck(ctx, transition, true)
		if err := ctx.Err(); err != nil {
			return err
		}
		if postOpenErr != nil || closeErr != nil || finalErr != nil {
			return errSnajpagentNewAuthority
		}
		// The installed Web caller now owns the paired service operations and
		// their independent read/action rechecks. This cold cut admits startup
		// only after the provisioned store was closed and the frozen pair was
		// revalidated on both sides of that close.
		return nil
	}
	if _, err := decision.recheck(ctx, transition, true); err != nil {
		return err
	}
	scope := portalweb.SnajpagentInventoryScope{WorkspaceName: decision.options.workspaceName,
		Workspace: decision.options.workspace, UserStateRoot: decision.options.userStateRoot}
	admit := func(ctx context.Context) error {
		_, err := decision.recheck(ctx, transition, false)
		return err
	}
	if err := decision.dependencies.checkAbsent(ctx, scope, admit); err != nil {
		return errSnajpagentNewAuthority
	}
	return nil
}

func (decision *snajpagentColdDecision) recheck(ctx context.Context, transition *os.File, full bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !validSnajpagentColdTransition(decision.options, transition) {
		return "", errSnajpagentNewAuthority
	}
	current, err := decision.dependencies.load()
	if decision.state == snajpagentColdAbsent {
		if errors.Is(err, os.ErrNotExist) {
			return "", ctx.Err()
		}
		return "", errSnajpagentNewAuthority
	}
	if err != nil || current != decision.authority {
		return "", errSnajpagentNewAuthority
	}
	if decision.state == snajpagentColdUnrelated {
		if current.WorkspaceName == decision.options.workspaceName && current.WorkspaceRoot == decision.options.workspace {
			return "", errSnajpagentNewAuthority
		}
		return "", nil
	}
	if decision.state == snajpagentColdPaired {
		pair, err := decision.qualifyPaired(ctx, current, transition)
		if err != nil || pair != decision.packagePair {
			return "", snajpagentColdError(ctx, err)
		}
		return pair.native, nil
	}
	if decision.ordinary == nil || decision.ordinary(ctx, decision.options.workspaceName, decision.options.workspace) != nil {
		return "", errSnajpagentNewAuthority
	}
	if !full || decision.compositionFailed {
		return "", nil
	}
	used := false
	load := func() (snajpagentNewAuthority, error) {
		if !used {
			used = true
			return current, nil
		}
		return decision.dependencies.load()
	}
	services, err := composeServeSnajpagentNew(ctx, decision.options, decision.ordinary, load, decision.dependencies.verifyPackage)
	if err != nil || snajpagentColdService(services) != decision.services {
		return "", errSnajpagentNewAuthority
	}
	return "", nil
}

func (decision *snajpagentColdDecision) qualifyPaired(ctx context.Context, authority snajpagentNewAuthority,
	transition *os.File) (snajpagentPairedPackage, error) {
	options := decision.options
	if err := ctx.Err(); err != nil {
		return snajpagentPairedPackage{}, err
	}
	if authority.Schema != snajpagentGatewayTurnsSchema ||
		authority.WorkspaceName != options.workspaceName || authority.WorkspaceRoot != options.workspace ||
		authority.OwnerUID != os.Getuid() || authority.OwnerUID != os.Geteuid() || decision.paired == nil ||
		!canonicalAbsolutePath(options.authorityDir) || options.authorityDir == "/" ||
		!canonicalAbsolutePath(options.userStateRoot) || options.userStateRoot == "/" ||
		options.transitionLock != filepath.Join(options.userStateRoot, "transition.lock") ||
		(transition != nil && !validSnajpagentColdTransition(options, transition)) ||
		decision.paired(ctx, options.workspaceName, options.workspace) != nil {
		return snajpagentPairedPackage{}, errSnajpagentNewAuthority
	}
	native, err := decision.dependencies.verifyPair(options, authority)
	if err != nil || native == "" {
		return snajpagentPairedPackage{}, errSnajpagentNewAuthority
	}
	read := decision.dependencies.readManagedSession
	if read == nil {
		read = supervisor.ReadManagedSessionMarker
	}
	managed, err := read(options.packageRoot)
	if err != nil {
		return snajpagentPairedPackage{}, errSnajpagentNewAuthority
	}
	return snajpagentPairedPackage{native: native, managedSessionV1: managed}, nil
}

func snajpagentColdError(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errSnajpagentNewAuthority
}

func validSnajpagentColdTransition(options serveOptions, transition *os.File) bool {
	return validSnajpagentColdTransitionFile(options, transition) && hasSnajpagentAttachSharedLock(int(transition.Fd()))
}

func validSnajpagentColdTransitionFile(options serveOptions, transition *os.File) bool {
	if transition == nil || options.transitionLock == "" {
		return false
	}
	var path, held unix.Stat_t
	return unix.Lstat(options.transitionLock, &path) == nil && unix.Fstat(int(transition.Fd()), &held) == nil &&
		path.Mode&unix.S_IFMT == unix.S_IFREG && held.Mode&unix.S_IFMT == unix.S_IFREG &&
		path.Dev == held.Dev && path.Ino == held.Ino && held.Uid == uint32(os.Geteuid()) &&
		held.Mode&0777 == 0600
}

func composeServeSnajpagentNew(ctx context.Context, options serveOptions, checkRegistration workspaceRegistrationReader,
	load func() (snajpagentNewAuthority, error), verifyPackage func(serveOptions, snajpagentNewAuthority) error) (*portalweb.SnajpagentNewServices, error) {
	services, gatewayTextV1, err := composeSnajpagentNew(ctx, options, checkRegistration, load, verifyPackage)
	if services == nil || options.snajpagentReadAudience == nil {
		return services, err
	}
	native, err := snajpagentReadNative(options.packageRoot)
	if err == nil {
		services.GatewayTextV1 = gatewayTextV1
		checkAuthority := services.CheckAuthority
		services.CheckHistoryPair = func(ctx context.Context) error {
			if err := checkAuthority(ctx); err != nil {
				return err
			}
			current, err := snajpagentReadNative(options.packageRoot)
			if err != nil || current != native {
				return errSnajpagentNewAuthority
			}
			return ctx.Err()
		}
	}
	return services, nil
}

func composeSnajpagentNew(ctx context.Context, options serveOptions, checkRegistration func(context.Context, string, string) error,
	load func() (snajpagentNewAuthority, error), verifyPackage func(serveOptions, snajpagentNewAuthority) error) (*portalweb.SnajpagentNewServices, bool, error) {
	authority, err := load()
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if authority.WorkspaceName != options.workspaceName || authority.WorkspaceRoot != options.workspace {
		return nil, false, nil
	}
	// Paired gateway turns require installed qualification and cold store admission.
	if authority.Schema == snajpagentGatewayTurnsSchema {
		return nil, false, errSnajpagentNewAuthority
	}
	if checkRegistration == nil || !canonicalAbsolutePath(options.transitionLock) ||
		!canonicalAbsolutePath(options.authorityDir) || !canonicalAbsolutePath(options.userStateRoot) ||
		authority.OwnerUID != os.Getuid() || authority.OwnerUID != os.Geteuid() {
		return nil, false, errSnajpagentNewAuthority
	}
	if err := verifyPackage(options, authority); err != nil {
		return nil, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	checkAuthority := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := load()
		if err != nil || current != authority {
			return errSnajpagentNewAuthority
		}
		return verifyPackage(options, current)
	}
	return &portalweb.SnajpagentNewServices{
		HostStateRoot: authority.StateRoot, HostHelper: authority.HostHelper, NixStore: authority.NixStore,
		AuthDirectory:   snajpagentNewAuthDirectory(authority),
		GatewayProvider: authority.GatewayProvider, CheckAuthority: checkAuthority,
	}, authority.GatewayTextV1, nil
}

func snajpagentNewAuthDirectory(authority snajpagentNewAuthority) string {
	digest := sha256.Sum256([]byte(authority.WorkspaceRoot))
	key := fmt.Sprintf("%s-%x", filepath.Base(authority.WorkspaceRoot), digest[:8])
	return filepath.Join(authority.OwnerHome, ".local/state/dev-workspaces/snajpagent", key, "dotdir/auth")
}

// snajpagentReadNative returns the exact native executable from the qualified
// same-app marker. Both app and native paths must belong to immutable outputs.
func snajpagentReadNative(app string) (string, error) {
	if !snajpagentNewStorePath.MatchString(app) {
		return "", errSnajpagentNewAuthority
	}
	native, err := os.Readlink(filepath.Join(app, "bin", "snajpagent"))
	if err != nil || !snajpagentStoreProgram(native, "snajpagent") {
		return "", errSnajpagentNewAuthority
	}
	for _, directory := range []string{
		app, filepath.Join(app, "bin"), filepath.Join(app, "share"), filepath.Join(app, "share", "dev-workspace"),
		filepath.Dir(filepath.Dir(native)), filepath.Dir(native),
	} {
		var info unix.Stat_t
		if unix.Lstat(directory, &info) != nil || info.Uid != 0 ||
			info.Mode&unix.S_IFMT != unix.S_IFDIR || info.Mode&0o222 != 0 {
			return "", errSnajpagentNewAuthority
		}
	}
	var info unix.Stat_t
	if unix.Lstat(native, &info) != nil || info.Uid != 0 || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Mode&0o222 != 0 || info.Mode&0o111 == 0 {
		return "", errSnajpagentNewAuthority
	}
	if marked, err := supervisor.ReadManagedNewMarker(app); err != nil || !marked {
		return "", errSnajpagentNewAuthority
	}
	return native, nil
}

func decodeSnajpagentNewAuthority(data []byte) (snajpagentNewAuthority, error) {
	var authority snajpagentNewAuthority
	if err := decodeSnajpagentInstalledValue(data, &authority); err != nil {
		return authority, err
	}
	fields := []string{"schema", "workspace_name", "workspace_root", "gateway_provider", "owner_uid",
		"owner_home", "state_root", "host_helper", "nix_store"}
	switch authority.Schema {
	case 1:
	case 2:
		if !authority.GatewayTextV1 {
			return authority, errSnajpagentNewAuthority
		}
		fields = append(fields, "gateway_text_v1")
	case snajpagentGatewayTurnsSchema:
		if authority.GatewayTurns != "read" && authority.GatewayTurns != "write" {
			return authority, errSnajpagentNewAuthority
		}
		fields = append(fields, "gateway_turns")
		if authority.ForkTransfer {
			fields = append(fields, "fork_transfer")
		}
		if authority.PlanSame || authority.PlanTransfer {
			if authority.GatewayTurns != "write" {
				return authority, errSnajpagentNewAuthority
			}
			if authority.PlanSame {
				fields = append(fields, "plan_same")
			}
			if authority.PlanTransfer {
				fields = append(fields, "plan_transfer")
			}
		}
		if authority.AttachmentUpload {
			if authority.GatewayTurns != "write" {
				return authority, errSnajpagentNewAuthority
			}
			fields = append(fields, "attachment_upload")
		}
		if authority.AttachmentRecovery {
			fields = append(fields, "attachment_recovery")
		}
		if authority.AttachmentDownload {
			fields = append(fields, "attachment_download")
		}
		if authority.GoalField {
			fields = append(fields, "goal_field")
		}
		if authority.GoalWrite || authority.GoalPolicy {
			if authority.GatewayTurns != "write" {
				return authority, errSnajpagentNewAuthority
			}
			if authority.GoalWrite {
				fields = append(fields, "goal_write")
			}
			if authority.GoalPolicy {
				fields = append(fields, "goal_policy")
			}
		}
		if authority.SelectionMenu != "" {
			fields = append(fields, "selection_menu")
		}
	default:
		return authority, errSnajpagentNewAuthority
	}
	if err := requireSnajpagentInstalledFields(data, fields); err != nil {
		return authority, err
	}
	if authority.OwnerUID <= 0 ||
		!workspaceNamePattern.MatchString(authority.WorkspaceName) ||
		!codexproviders.ValidID(authority.GatewayProvider) || authority.GatewayProvider == "openai" ||
		!snajpagentStoreProgram(authority.HostHelper, "workspace-snajpagent-host") ||
		!snajpagentStoreProgram(authority.NixStore, "nix-store") {
		return authority, errSnajpagentNewAuthority
	}
	for _, path := range []string{authority.WorkspaceRoot, authority.OwnerHome, authority.StateRoot} {
		if !canonicalAbsolutePath(path) || path == "/" || strings.ContainsAny(path, "\x00\r\n") {
			return authority, errSnajpagentNewAuthority
		}
	}
	return authority, nil
}

func verifySnajpagentNewPackage(options serveOptions, authority snajpagentNewAuthority) error {
	if !canonicalAbsolutePath(options.hostProfile) {
		return errSnajpagentNewAuthority
	}
	if info, err := os.Lstat(options.hostProfile); err != nil || info.Mode()&os.ModeSymlink == 0 {
		return errSnajpagentNewAuthority
	}
	if real, err := filepath.EvalSymlinks(options.hostProfile); err != nil || real != options.packageRoot {
		return errSnajpagentNewAuthority
	}
	return verifySnajpagentNewPackageFiles(options, authority)
}

func verifySnajpagentNewPackageFiles(options serveOptions, authority snajpagentNewAuthority) error {
	if !snajpagentNewStorePath.MatchString(options.packageRoot) {
		return errSnajpagentNewAuthority
	}
	for path, want := range map[string]string{
		options.workspace: options.workspace, options.packageRoot: options.packageRoot,
		authority.HostHelper: authority.HostHelper,
	} {
		if real, err := filepath.EvalSymlinks(path); err != nil || real != want {
			return errSnajpagentNewAuthority
		}
	}
	native, err := filepath.EvalSymlinks(filepath.Join(options.packageRoot, "bin", "snajpagent"))
	if err != nil || !snajpagentStoreProgram(native, "snajpagent") {
		return errSnajpagentNewAuthority
	}
	nix, err := filepath.EvalSymlinks(authority.NixStore)
	if err != nil {
		return errSnajpagentNewAuthority
	}
	if nix != authority.NixStore && nix != filepath.Join(filepath.Dir(authority.NixStore), "nix") &&
		!matchesWrappedSnajpagentNixStore(authority.NixStore, nix, os.Readlink, unix.Lstat) {
		return errSnajpagentNewAuthority
	}
	for _, path := range []string{native, authority.HostHelper, authority.NixStore} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return errSnajpagentNewAuthority
		}
	}
	data, err := readSnajpagentAuthorityFile(filepath.Join(options.packageRoot, "share/dev-workspace/snajpagent-runtime.json"), 0)
	if err != nil {
		return err
	}
	return decodeSnajpagentNewMarker(data)
}

// A selected Nix symlink output can export nix-store -> nix, with its nix
// pointing directly at another immutable output's bin/nix. Keep executing the
// selected nix-store path so the multicall binary sees its legacy argv[0].
func matchesWrappedSnajpagentNixStore(program, resolved string, readlink func(string) (string, error),
	lstat func(string, *unix.Stat_t) error) bool {
	bin, targetBin := filepath.Dir(program), filepath.Dir(resolved)
	if !snajpagentStoreProgram(program, "nix-store") || !snajpagentStoreProgram(resolved, "nix") || bin == targetBin {
		return false
	}
	alias, err := readlink(program)
	if err != nil || alias != "nix" {
		return false
	}
	target, err := readlink(filepath.Join(bin, "nix"))
	if err != nil || target != resolved {
		return false
	}
	for _, directory := range []string{filepath.Dir(bin), bin, filepath.Dir(targetBin), targetBin} {
		var info unix.Stat_t
		if lstat(directory, &info) != nil || info.Uid != 0 ||
			info.Mode&unix.S_IFMT != unix.S_IFDIR || info.Mode&0o222 != 0 {
			return false
		}
	}
	var info unix.Stat_t
	return lstat(resolved, &info) == nil && info.Uid == 0 &&
		info.Mode&unix.S_IFMT == unix.S_IFREG && info.Mode&0o222 == 0 && info.Mode&0o111 != 0
}

func decodeSnajpagentNewMarker(data []byte) error {
	var marker struct {
		Schema     int `json:"schema"`
		Host       int `json:"host_launcher_contract"`
		Launch     int `json:"launch_request_schema"`
		Supervisor int `json:"supervisor_protocol"`
	}
	if err := decodeSnajpagentInstalledObject(data, &marker, "schema", "host_launcher_contract", "launch_request_schema", "supervisor_protocol"); err != nil ||
		marker.Schema != 1 || marker.Host != 1 || marker.Launch != 1 || marker.Supervisor != 1 {
		return errSnajpagentNewAuthority
	}
	return nil
}

func snajpagentStoreProgram(path, name string) bool {
	bin := filepath.Dir(path)
	return canonicalAbsolutePath(path) && filepath.Base(path) == name && filepath.Base(bin) == "bin" &&
		snajpagentNewStorePath.MatchString(filepath.Dir(bin))
}

func readSnajpagentAuthorityFile(path string, uid uint32) ([]byte, error) {
	const maxBytes = 16 * 1024
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || info.Uid != uid || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Mode&0022 != 0 || info.Size > maxBytes {
		return nil, errSnajpagentNewAuthority
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return nil, errSnajpagentNewAuthority
	}
	return data, nil
}

func decodeSnajpagentInstalledObject(data []byte, result any, fields ...string) error {
	if err := decodeSnajpagentInstalledValue(data, result); err != nil {
		return err
	}
	return requireSnajpagentInstalledFields(data, fields)
}

func decodeSnajpagentInstalledValue(data []byte, result any) error {
	if !utf8.Valid(data) {
		return errSnajpagentNewAuthority
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return errSnajpagentNewAuthority
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errSnajpagentNewAuthority
	}
	return nil
}

func requireSnajpagentInstalledFields(data []byte, fields []string) error {
	keys := json.NewDecoder(bytes.NewReader(data))
	if token, err := keys.Token(); err != nil || token != json.Delim('{') {
		return errSnajpagentNewAuthority
	}
	seen := make(map[string]bool, len(fields))
	for keys.More() {
		token, err := keys.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] || !slices.Contains(fields, key) {
			return errSnajpagentNewAuthority
		}
		seen[key] = true
		var raw json.RawMessage
		if err := keys.Decode(&raw); err != nil || bytes.Equal(raw, []byte("null")) {
			return errSnajpagentNewAuthority
		}
	}
	if len(seen) != len(fields) {
		return errSnajpagentNewAuthority
	}
	return nil
}
