package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

var errSnajpagentArchive = errors.New("snajpagent archive preparation unavailable")
var snajpagentArchiveID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type snajpagentArchiveOptions struct {
	workspace, workspaceName, registry, stateRoot, packageRoot string
	hostProfile, transitionLock, authorityDir, slug, operation string
	kind, archivedFrom, reviveContinuation, revivePreparation  string
	profileIdentity                                            communicationProfileIdentity
	hasProfileIdentity                                         bool
	transitionFD, creationFD, runtimeFD                        int
	worktree, continuation                                     bool
}

type snajpagentArchiveRecord = portalweb.SnajpagentArchiveRecord

type snajpagentArchiveCommandScope struct {
	ctx                           context.Context
	cancel                        context.CancelFunc
	started                       time.Time
	options                       snajpagentArchiveOptions
	transition, creation, runtime *os.File
	config                        portalweb.Config
	gateway                       string
	archiveVerifier               string
	archiveFinalizedAt            string
	archivePrivacyPending         bool
	shutdownPair                  *snajpagentArchivePair
	shutdownErr                   error
	check                         func(context.Context) error
	readArchivedNative            func(string) (string, error)
}

func parseSnajpagentArchive(args []string) (snajpagentArchiveOptions, error) {
	return parseSnajpagentRuntimeLocks(args, false)
}

func parseSnajpagentRuntimeLocks(args []string, worktree bool) (snajpagentArchiveOptions, error) {
	options := snajpagentArchiveOptions{worktree: worktree}
	var transitionFD, creationFD, runtimeFD, profileToken string
	fields := map[string]*string{
		"--workspace": &options.workspace, "--workspace-name": &options.workspaceName,
		"--registry": &options.registry, "--state-root": &options.stateRoot,
		"--package-root": &options.packageRoot, "--host-profile": &options.hostProfile,
		"--transition-lock": &options.transitionLock, "--authority-dir": &options.authorityDir,
		"--slug":          &options.slug,
		"--transition-fd": &transitionFD, "--runtime-fd": &runtimeFD,
	}
	if !worktree {
		fields["--operation-id"] = &options.operation
		fields["--creation-fd"] = &creationFD
	}
	if len(args) == 2*len(fields)+2 {
		fields["--expected-profile-identity"] = &profileToken
	}
	if len(args) != 2*len(fields) {
		return options, errSnajpagentArchive
	}
	for i := 0; i < len(args); i += 2 {
		field := fields[args[i]]
		if field == nil || *field != "" || args[i+1] == "" {
			return options, errSnajpagentArchive
		}
		*field = args[i+1]
	}
	for _, path := range []string{options.workspace, options.registry, options.stateRoot, options.packageRoot,
		options.hostProfile, options.transitionLock, options.authorityDir} {
		if path == "/" || !canonicalAbsolutePath(path) || len(path) > 4096 || !utf8.ValidString(path) ||
			strings.ContainsFunc(path, unicode.IsControl) {
			return options, errSnajpagentArchive
		}
	}
	if !workspaceNamePattern.MatchString(options.workspaceName) || !session.ValidSlug(options.slug) ||
		!worktree && !snajpagentArchiveID.MatchString(options.operation) ||
		options.transitionLock != filepath.Join(options.stateRoot, "transition.lock") {
		return options, errSnajpagentArchive
	}
	var err error
	if profileToken != "" {
		options.profileIdentity, err = decodeCommunicationProfileIdentity(profileToken)
		if err != nil {
			return options, errSnajpagentArchive
		}
		options.hasProfileIdentity = true
	}
	if options.transitionFD, err = strconv.Atoi(transitionFD); err != nil || options.transitionFD < 3 {
		return options, errSnajpagentArchive
	}
	if options.creationFD, err = strconv.Atoi(creationFD); !worktree && (err != nil || options.creationFD < 3) {
		return options, errSnajpagentArchive
	}
	if options.runtimeFD, err = strconv.Atoi(runtimeFD); err != nil || options.runtimeFD < 3 ||
		options.transitionFD == options.creationFD || options.transitionFD == options.runtimeFD || options.creationFD == options.runtimeFD {
		return options, errSnajpagentArchive
	}
	return options, nil
}

func handleSnajpagentArchivePreflight(args []string) error {
	options, err := parseSnajpagentArchive(args)
	if err != nil {
		return err
	}
	options.kind = "archive"
	return writeSnajpagentShutdownSample(options)
}

func writeSnajpagentShutdownSample(options snajpagentArchiveOptions) error {
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return err
	}
	defer scope.close()
	if options.archivedFrom != "" {
		record, err := portalweb.ProveSnajpagentArchivedStopped(scope.ctx, scope.preflightOptions(nil))
		if err != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		return json.NewEncoder(os.Stdout).Encode(record)
	}
	binding, err := (session.BackendBindingStore{Root: options.stateRoot, Workspace: options.workspace}).LoadRetained(options.slug)
	if err != nil {
		return errSnajpagentArchive
	}
	if binding.Revision > 3 {
		scope.extendArchiveSampleDeadline(binding)
		record, err := portalweb.SampleSnajpagentArchiveCohort(scope.ctx, scope.preflightOptions(nil))
		if err != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		return json.NewEncoder(os.Stdout).Encode(record)
	}
	var completed *sessionlaunch.ManagedResumeRecord
	preflight := scope.preflightOptions(nil)
	preflight.CompletedResume = &completed
	sample, err := portalweb.PreflightSnajpagentArchive(scope.ctx, preflight)
	if err != nil {
		return err
	}
	if err := scope.check(scope.ctx); err != nil {
		return err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return errSnajpagentArchive
	}
	schema := 1
	if sample.CommunicationSHA256 != "" {
		schema = 2
	}
	if sample.ComposerSHA256 != "" {
		schema = 3
	}
	if completed != nil {
		schema = 5
	}
	record := snajpagentArchiveRecord{Schema: schema, Phase: "sampled", OperationID: options.operation, Sample: sample, CompletedResume: completed,
		Request: sessionview.PrepareShutdownRequest{
			Owner:     sessionview.Identity{SessionID: sample.Owner.SessionID, InstanceID: sample.Owner.InstanceID},
			RequestID: fmt.Sprintf("%x", id[:]),
			Watermark: sessionview.DirectWatermark{Sequence: sample.Journal.Sequence, End: sample.Journal.End,
				SHA256: sample.Journal.SHA256},
		},
	}
	if err := json.NewEncoder(os.Stdout).Encode(record); err != nil {
		return errSnajpagentArchive
	}
	return nil
}

func snajpagentArchiveServeOptions(options snajpagentArchiveOptions) serveOptions {
	serve := serveOptions{workspace: options.workspace, workspaceName: options.workspaceName,
		userStateRoot: options.stateRoot, packageRoot: options.packageRoot, registrationMarker: options.registry,
		hostProfile: options.hostProfile, transitionLock: options.transitionLock, authorityDir: options.authorityDir,
		pairedCommand: !options.worktree}
	if options.worktree {
		// Native tools keep their session HOME. Only installed pair link
		// lookup uses the owner home already selected by the public CLI.
		serve.servingLinksHome = os.Getenv("DEV_WORKSPACE_HOST_HOME")
	}
	return serve
}

func openSnajpagentArchiveCommand(options snajpagentArchiveOptions) (*snajpagentArchiveCommandScope, error) {
	started := time.Now()
	transition := os.NewFile(uintptr(options.transitionFD), "snajpagent archive transition")
	var creation *os.File
	if !options.worktree {
		creation = os.NewFile(uintptr(options.creationFD), "snajpagent archive creation")
	}
	runtime := os.NewFile(uintptr(options.runtimeFD), "snajpagent archive runtime")
	if transition == nil || !options.worktree && creation == nil || runtime == nil {
		return nil, errSnajpagentArchive
	}
	fail := func() (*snajpagentArchiveCommandScope, error) {
		transition.Close()
		if creation != nil {
			creation.Close()
		}
		runtime.Close()
		return nil, errSnajpagentArchive
	}
	lockFDs := []int{options.transitionFD, options.runtimeFD}
	lockPaths := []string{options.transitionLock, filepath.Join(options.authorityDir, options.slug+".lock")}
	lockModes := []string{"shared", "exclusive"}
	if !options.worktree {
		lockFDs = append(lockFDs, options.creationFD)
		lockPaths = append(lockPaths, filepath.Join(options.authorityDir, options.slug+".creation.lock"))
		lockModes = append(lockModes, "exclusive")
	}
	for _, fd := range lockFDs {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			return fail()
		}
	}
	checkLocks := func() bool {
		for i, fd := range lockFDs {
			if !snajpagentArchiveLock(fd, lockPaths[i], lockModes[i]) {
				return false
			}
		}
		return true
	}
	if !checkLocks() {
		return fail()
	}
	executable, err := os.Executable()
	if err != nil {
		return fail()
	}
	profileIdentity, err := readCommunicationProfileIdentity(options.hostProfile)
	selected, selectErr := filepath.EvalSymlinks(options.hostProfile)
	if err != nil || selectErr != nil || selected != options.packageRoot ||
		options.hasProfileIdentity && profileIdentity != options.profileIdentity {
		return fail()
	}
	serve := snajpagentArchiveServeOptions(options)
	selection, err := selectSnajpagentLifecycleCommand(serve, executable)
	if err != nil || selection != nil && !options.hasProfileIdentity {
		return fail()
	}
	// Inspect the exact pair while holding the inherited locks. Selection
	// is read-only. Reconciliation still waits for installed admission.
	var pair *snajpagentArchivePair
	var pairErr error
	var record *snajpagentArchiveRecord
	if options.continuation {
		pair, pairErr = loadSnajpagentShutdownPair(options)
		if pair != nil {
			record = &pair.sidecar.record
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), started.Add(snajpagentArchiveBudget(options, record)))
	registration := workspaceRegistrationCheck(options.registry)
	check := func(ctx context.Context) error {
		identity, err := readCommunicationProfileIdentity(options.hostProfile)
		current, currentErr := filepath.EvalSymlinks(options.hostProfile)
		if ctx.Err() != nil || !checkLocks() || err != nil || identity != profileIdentity ||
			currentErr != nil || current != options.packageRoot || selection != nil && selection.check() != nil ||
			registration(ctx, options.workspaceName, options.workspace) != nil ||
			maintenance.RequireAdmission(options.stateRoot, options.hostProfile, options.workspace) != nil {
			return errSnajpagentArchive
		}
		return nil
	}
	if selection != nil && check(ctx) != nil {
		cancel()
		return fail()
	}
	load := loadAttachSnajpagentNewCold
	if options.worktree {
		serve.snajpagentReadAudience = registration
		load = loadServeSnajpagentNewCold
	}
	services, cold, err := load(ctx, serve, registration, registration)
	if err != nil || services == nil || services.CheckAuthority == nil || cold == nil || cold(ctx, transition) != nil {
		cancel()
		return fail()
	}
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || authority.Schema != snajpagentGatewayTurnsSchema || authority.WorkspaceName != options.workspaceName ||
		authority.WorkspaceRoot != options.workspace {
		cancel()
		return fail()
	}
	archivedFrom := options.archivedFrom
	if options.kind == "revive" {
		archivedFrom = options.operation
	}
	if options.kind == "archive" && options.continuation && archivedFrom == "" && errors.Is(pairErr, os.ErrNotExist) {
		// With the journal gone, a completed sidecar selects only the
		// passive terminal proof. The command still compares both records.
		if _, err := readSnajpagentCompletedArchiveSidecar(options); err != nil {
			cancel()
			return fail()
		}
		archivedFrom = options.operation
	}
	route := portalweb.SnajpagentLifecyclePackageRoute{
		ArchivedFrom: archivedFrom, ReviveContinuation: options.reviveContinuation,
		RevivePreparation:     options.revivePreparation,
		RequireOrdinaryWriter: options.kind == "archive" && archivedFrom == "" || options.kind == "revive",
	}
	if pairErr == nil && pair != nil && options.kind == "archive" && options.continuation && !options.worktree && archivedFrom == "" &&
		pair.journal.record.Phase == "drained" && reflect.DeepEqual(pair.journal.record, pair.sidecar.record) {
		route.DrainedArchive = &pair.journal.record
		route.ArchiveFinalizedAt, _ = pair.journal.value["finalized_at"].(string)
		route.AllowPendingArchivePrivacy = pair.allowsPendingArchivePrivacy(options)
	}
	app, err := resolveSnajpagentLifecyclePackage(ctx, selection, serve, authority, options.slug, route, check, services)
	if err != nil {
		cancel()
		return fail()
	}
	if selection != nil {
		baseCheck := services.CheckAuthority
		services.CheckAuthority = func(ctx context.Context) error {
			return errors.Join(check(ctx), baseCheck(ctx))
		}
	}
	services.NixStore = authority.NixStore
	services.AuthDirectory = snajpagentNewAuthDirectory(authority)
	services.GatewayProvider = authority.GatewayProvider
	if options.kind == "revive" || !options.worktree && options.archivedFrom == "" {
		menu, err := resolveSnajpagentSelectionMenu(authority)
		if err != nil && options.kind == "revive" {
			cancel()
			return fail()
		}
		// Live Archive holds selectable workers without a proved menu.
		// Fixed workers can still be sampled using their retained launch.
		services.SelectionMenu = menu
		baseCheck := services.CheckAuthority
		checkMenu := func(ctx context.Context) error {
			if err := baseCheck(ctx); err != nil {
				return err
			}
			current, err := resolveSnajpagentSelectionMenu(authority)
			if err != nil || !reflect.DeepEqual(current, menu) {
				return errSnajpagentArchive
			}
			return ctx.Err()
		}
		if menu != nil {
			services.CheckProviderMenu = checkMenu
		}
		if options.kind == "revive" {
			services.CheckAuthority = checkMenu
			if menu != nil {
				writer := serve
				writer.packageRoot = app
				services.OpenSubscriptionEnrollment = bindSnajpagentEnrollmentPin(writer, services, registration, verifySnajpagentEnrollmentPair)
				services.CheckSubscriptionEnrollment = sampleSnajpagentEnrollment(services.OpenSubscriptionEnrollment)
			}
		}
	}
	configureSnajpagentDirect(services, app, authority)
	services.CheckHistoryPair = services.CheckAuthority
	paths, pathErr := readSnajpagentTeamPaths(authority.HostHelper)
	if pathErr == nil && paths.Registry == options.registry && paths.UserStateRoot == options.stateRoot &&
		paths.HostProfile == options.hostProfile && paths.AuthorityDir == options.authorityDir {
		if options.kind == "archive" || options.kind == "revive" {
			services.CheckTeam = newSnajpagentArchiveTeamCheck(check, func(ctx context.Context) error {
				return paths.checkCurrent(ctx, options.packageRoot, authority, "")
			}, func() error {
				_, err := loadSnajpagentTeamCatalog(app)
				return err
			})
		} else {
			services.CheckTeam = func(ctx context.Context) error {
				return errors.Join(check(ctx), paths.check(ctx, options.packageRoot, authority, ""))
			}
		}
		checkNativeTeam := func(ctx context.Context) error {
			if services.CheckTeam(ctx) != nil {
				return errSnajpagentArchive
			}
			if supported, err := supervisor.ReadNativeTeamMarker(app); err != nil || !supported {
				return errSnajpagentArchive
			}
			return ctx.Err()
		}
		services.CheckNativeTeam = checkNativeTeam
		services.CheckNativeTeamFallback = func(ctx context.Context) error {
			if err := checkNativeTeam(ctx); err != nil {
				return err
			}
			if supported, err := supervisor.ReadNativeTeamFallbackMarker(app); err != nil || !supported {
				return errSnajpagentArchive
			}
			return ctx.Err()
		}
		if services.ManagedSessionV1 {
			services.CheckNativeTeamGoals = newSnajpagentNativeTeamGoalsCheck(app, func(ctx context.Context) error {
				if err := services.CheckAuthority(ctx); err != nil {
					return err
				}
				return checkNativeTeam(ctx)
			})
		}
	}
	config := portalweb.Config{CheckSnajpagentColdAdmission: cold, Workspace: options.workspace, WorkspaceName: options.workspaceName,
		UserStateRoot: options.stateRoot, PackageRoot: app, AuthorityDir: options.authorityDir,
		TransitionLock: options.transitionLock, SnajpagentNew: services}
	readArchivedNative := func(app string) (string, error) {
		pair, err := readSnajpagentRecoveryPackage(app, authority)
		if err != nil || pair.managedSessionV1 != services.ManagedSessionV1 {
			return "", errSnajpagentArchive
		}
		return pair.native, nil
	}
	// Only the paired passive verifier is qualified to read these writers
	// under a live lock. The selected writer still owns Prepare and Stop.
	var verifier string
	if (options.kind == "archive" || archivedFrom != "") && selection != nil && portalServingUpdateRoomVerifier != "" &&
		(slices.Contains(selection.updateSources, app) || selection.isUpdateApp(app) || app == selection.primaryPackage()) {
		verifier = portalServingUpdateRoomVerifier
		digest := portalServingUpdateRoomVerifierSHA256
		if !snajpagentStoreProgram(verifier, "snajpagent") || !validSnajpagentUpdateVerifierDigest(digest) ||
			checkPortalServingReader(verifier, selection.updateWriter) != nil || snajpagentDirectWriterDigest(verifier) != digest {
			cancel()
			return fail()
		}
	}
	return &snajpagentArchiveCommandScope{archiveVerifier: verifier, ctx: ctx, cancel: cancel, started: started, options: options,
		transition: transition, creation: creation, runtime: runtime, config: config,
		gateway: authority.GatewayProvider, check: check, readArchivedNative: readArchivedNative, shutdownPair: pair, shutdownErr: pairErr}, nil
}

// Archive and Revive hold a single selected store root for the life of the command.
// Each use still checks current authority before using its catalog qualification.
func newSnajpagentArchiveTeamCheck(check, checkCurrent func(context.Context) error, qualify func() error) func(context.Context) error {
	qualifyOnce := sync.OnceValue(qualify)
	return func(ctx context.Context) error {
		if err := errors.Join(check(ctx), checkCurrent(ctx)); err != nil {
			return err
		}
		return errors.Join(qualifyOnce(), ctx.Err())
	}
}

func (s *snajpagentArchiveCommandScope) close() {
	s.cancel()
	s.transition.Close()
	if s.creation != nil {
		s.creation.Close()
	}
	s.runtime.Close()
}

const (
	snajpagentLifecycleMinWriters       = 6
	snajpagentLifecycleMaxWriters       = 10
	snajpagentFullStoppedProofPerWriter = 10 * time.Second
)

// snajpagentFullLifecycleBudgetBinding sizes command deadlines from a validated
// retained binding. The lifecycle operation still checks the exact cohort.
func snajpagentFullLifecycleBudgetBinding(binding session.BackendBinding) bool {
	writers := len(binding.Conversations)
	if writers < snajpagentLifecycleMinWriters || writers > snajpagentLifecycleMaxWriters ||
		binding.Backend != "snajpagent" || binding.State != "ready" ||
		binding.Revision != uint64(2*writers+1) || binding.Conversations[0].Address != "lead" {
		return false
	}
	for _, conversation := range binding.Conversations {
		if conversation.State != "ready" {
			return false
		}
	}
	return true
}

func (s *snajpagentArchiveCommandScope) extendArchiveSampleDeadline(binding session.BackendBinding) {
	options := s.options
	if options.kind != "archive" || options.continuation || options.worktree || options.archivedFrom != "" ||
		!snajpagentFullLifecycleBudgetBinding(binding) {
		return
	}
	s.extendDeadline(45 * time.Second)
}

func (s *snajpagentArchiveCommandScope) extendDeadline(budget time.Duration) {
	if s.ctx.Err() != nil {
		return
	}
	// The larger allowance still starts at command entry.
	s.cancel()
	s.ctx, s.cancel = context.WithDeadline(context.Background(), s.started.Add(budget))
}

// record is the validated shutdown pair's sidecar record or the separately
// validated completed Archive sidecar record.
func snajpagentArchiveBudget(options snajpagentArchiveOptions, record *snajpagentArchiveRecord) time.Duration {
	if options.continuation && !options.worktree && options.archivedFrom == "" &&
		(options.kind == "archive" || options.kind == "delete") && record != nil {
		var fullWriters time.Duration
		if cohort := record.Cohort; options.kind == "archive" && cohort != nil && cohort.RoomIRC != nil {
			writers := len(cohort.Members) + 1
			if writers >= snajpagentLifecycleMinWriters && writers <= snajpagentLifecycleMaxWriters {
				fullWriters = time.Duration(writers)
			}
		}
		if fullWriters != 0 && record.Phase == "rejected" && record.NeedsArchiveVerifier() {
			return fullWriters * 30 * time.Second
		}
		switch record.Phase {
		case "sampled", "quiescing", "bound", "prepared", "draining":
			if fullWriters != 0 {
				return fullWriters * 30 * time.Second
			}
			return 90 * time.Second
		case "drained":
			if fullWriters != 0 {
				return fullWriters * snajpagentFullStoppedProofPerWriter
			}
		}
	}
	return 30 * time.Second
}

func (s *snajpagentArchiveCommandScope) preflight(record *snajpagentArchiveRecord) (portalweb.SnajpagentArchiveSample, error) {
	options := s.preflightOptions(nil)
	options.ExpectedRecord = record
	current, err := portalweb.PreflightSnajpagentArchive(s.ctx, options)
	if err != nil || s.check(s.ctx) != nil {
		return portalweb.SnajpagentArchiveSample{}, errSnajpagentArchive
	}
	return current, nil
}

func (s *snajpagentArchiveCommandScope) quiesceCommunication(record snajpagentArchiveRecord) error {
	options := s.preflightOptions(nil)
	options.ExpectedRecord = &record
	options.CommunicationExpected = &record.Sample
	current, err := portalweb.PreflightSnajpagentArchive(s.ctx, options)
	if err != nil || current != record.Sample || s.check(s.ctx) != nil {
		return errSnajpagentArchive
	}
	return nil
}

func (s *snajpagentArchiveCommandScope) recoverDrain(record snajpagentArchiveRecord) error {
	options := s.preflightOptions(&record.Sample)
	options.ExpectedRecord = &record
	err := portalweb.RecoverSnajpagentArchiveDrain(s.ctx, options, record.Sample)
	if err != nil || s.check(s.ctx) != nil {
		return errSnajpagentArchive
	}
	return nil
}

func (s *snajpagentArchiveCommandScope) preflightOptions(drain *portalweb.SnajpagentArchiveSample) portalweb.SnajpagentArchivePreflightOptions {
	return portalweb.SnajpagentArchivePreflightOptions{
		Config: s.config, Slug: s.options.slug, OperationID: s.options.operation,
		Transition: s.transition, Creation: s.creation, Runtime: s.runtime,
		GatewayProvider: s.gateway, DrainSample: drain, Check: s.check,
		Operation: s.options.kind, ArchivedFrom: s.options.archivedFrom,
		InProgressFinalizedAt: s.archiveFinalizedAt, AllowPendingPrivacy: s.archivePrivacyPending,
		ReadArchivedNative: s.readArchivedNative, ArchiveVerifier: s.archiveVerifier,
	}
}

func snajpagentArchiveLock(fd int, path, mode string) bool {
	var named, held unix.Stat_t
	if unix.Lstat(path, &named) != nil || unix.Fstat(fd, &held) != nil ||
		named.Mode&unix.S_IFMT != unix.S_IFREG || held.Mode&unix.S_IFMT != unix.S_IFREG ||
		named.Dev != held.Dev || named.Ino != held.Ino || held.Uid != uint32(os.Geteuid()) || held.Mode&0o777 != 0o600 ||
		!retainedInventoryHasLock(fd, mode) {
		return false
	}
	return true
}
