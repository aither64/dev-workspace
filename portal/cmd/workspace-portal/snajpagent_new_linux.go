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
	Schema          int    `json:"schema"`
	WorkspaceName   string `json:"workspace_name"`
	WorkspaceRoot   string `json:"workspace_root"`
	GatewayProvider string `json:"gateway_provider"`
	OwnerUID        int    `json:"owner_uid"`
	OwnerHome       string `json:"owner_home"`
	StateRoot       string `json:"state_root"`
	HostHelper      string `json:"host_helper"`
	NixStore        string `json:"nix_store"`
	GatewayTextV1   bool   `json:"gateway_text_v1,omitempty"`
	GatewayTurns    string `json:"gateway_turns,omitempty"`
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
	load            func() (snajpagentNewAuthority, error)
	verifyPackage   func(serveOptions, snajpagentNewAuthority) error
	verifyPair      func(serveOptions, snajpagentNewAuthority) (string, error)
	checkAbsent     func(context.Context, portalweb.SnajpagentInventoryScope, func(context.Context) error) error
	openProvisioned func(context.Context, string, inputdelivery.ManagedProvisionScope, inputdelivery.Gate) (*inputdelivery.ManagedStore, error)
}

type snajpagentColdDecision struct {
	state             snajpagentColdState
	authority         snajpagentNewAuthority
	services          snajpagentColdServices
	compositionFailed bool
	pairedNative      string
	options           serveOptions
	ordinary          workspaceRegistrationReader
	paired            workspaceRegistrationReader
	dependencies      snajpagentColdDependencies
}

func defaultSnajpagentColdDependencies() snajpagentColdDependencies {
	return snajpagentColdDependencies{
		load: loadInstalledSnajpagentNewAuthority, verifyPackage: verifySnajpagentNewPackage,
		verifyPair:      verifySnajpagentGatewayTurnsPackage,
		checkAbsent:     portalweb.CheckSnajpagentManagedDeliveryAbsent,
		openProvisioned: inputdelivery.OpenProvisionedManaged,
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

func prepareSnajpagentCold(ctx context.Context, options serveOptions, ordinary, paired workspaceRegistrationReader,
	dependencies snajpagentColdDependencies) (*portalweb.SnajpagentNewServices, func(context.Context, *os.File) error, error) {
	decision := &snajpagentColdDecision{state: snajpagentColdUncertain, options: options,
		ordinary: ordinary, paired: paired, dependencies: dependencies}
	check := func(ctx context.Context, transition *os.File) error { return decision.check(ctx, transition) }
	if dependencies.load == nil || dependencies.verifyPackage == nil || dependencies.verifyPair == nil || dependencies.checkAbsent == nil {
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
	if authority.WorkspaceName != options.workspaceName || authority.WorkspaceRoot != options.workspace {
		decision.state = snajpagentColdUnrelated
		return nil, check, nil
	}
	if authority.Schema == snajpagentGatewayTurnsSchema {
		decision.state = snajpagentColdPaired
		decision.pairedNative, err = decision.qualifyPaired(ctx, authority, nil, "")
		decision.compositionFailed = err != nil
		if err != nil {
			return nil, check, err
		}
		// The pair is fully qualified for the cold check, but no service is
		// enabled until the protected New and Send joins are composed.
		return nil, check, errSnajpagentNewAuthority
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
	services, err := composeServeSnajpagentNew(ctx, options, ordinary, load, dependencies.verifyPackage)
	decision.services = snajpagentColdService(services)
	decision.compositionFailed = err != nil
	if services != nil {
		services.CheckSubscriptionEnrollment = bindSnajpagentEnrollment(options, services, ordinary, verifySnajpagentEnrollmentPair)
	}
	return services, check, err
}

func (decision *snajpagentColdDecision) check(ctx context.Context, transition *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if decision.state == snajpagentColdUncertain || !validSnajpagentColdTransition(decision.options, transition) {
		return errSnajpagentNewAuthority
	}
	if decision.state == snajpagentColdPaired {
		if decision.compositionFailed || decision.pairedNative == "" {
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
			inputdelivery.ManagedProvisionScope{WorkspaceName: decision.options.workspaceName, Workspace: decision.options.workspace}, gate)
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
		// Qualification and the empty-store open are only a cold proof. Keep
		// service and attach held until their protected joins are installed.
		return errSnajpagentNewAuthority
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
		return decision.qualifyPaired(ctx, current, transition, decision.pairedNative)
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
	transition *os.File, expectedNative string) (string, error) {
	options := decision.options
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if authority.Schema != snajpagentGatewayTurnsSchema ||
		authority.WorkspaceName != options.workspaceName || authority.WorkspaceRoot != options.workspace ||
		authority.OwnerUID != os.Getuid() || authority.OwnerUID != os.Geteuid() || decision.paired == nil ||
		!canonicalAbsolutePath(options.authorityDir) || options.authorityDir == "/" ||
		!canonicalAbsolutePath(options.userStateRoot) || options.userStateRoot == "/" ||
		options.transitionLock != filepath.Join(options.userStateRoot, "transition.lock") ||
		(transition != nil && !validSnajpagentColdTransition(options, transition)) ||
		decision.paired(ctx, options.workspaceName, options.workspace) != nil {
		return "", errSnajpagentNewAuthority
	}
	native, err := decision.dependencies.verifyPair(options, authority)
	if err != nil || native == "" || expectedNative != "" && native != expectedNative {
		return "", errSnajpagentNewAuthority
	}
	return native, nil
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
	if transition == nil || options.transitionLock == "" {
		return false
	}
	var path, held unix.Stat_t
	return unix.Lstat(options.transitionLock, &path) == nil && unix.Fstat(int(transition.Fd()), &held) == nil &&
		path.Mode&unix.S_IFMT == unix.S_IFREG && held.Mode&unix.S_IFMT == unix.S_IFREG &&
		path.Dev == held.Dev && path.Ino == held.Ino && held.Uid == uint32(os.Geteuid()) &&
		held.Mode&0777 == 0600 && hasSnajpagentAttachSharedLock(int(transition.Fd()))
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
	digest := sha256.Sum256([]byte(authority.WorkspaceRoot))
	key := fmt.Sprintf("%s-%x", filepath.Base(authority.WorkspaceRoot), digest[:8])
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
		AuthDirectory:   filepath.Join(authority.OwnerHome, ".local/state/dev-workspaces/snajpagent", key, "dotdir/auth"),
		GatewayProvider: authority.GatewayProvider, CheckAuthority: checkAuthority,
	}, authority.GatewayTextV1, nil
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
	if !snajpagentNewStorePath.MatchString(options.packageRoot) || !canonicalAbsolutePath(options.hostProfile) {
		return errSnajpagentNewAuthority
	}
	if info, err := os.Lstat(options.hostProfile); err != nil || info.Mode()&os.ModeSymlink == 0 {
		return errSnajpagentNewAuthority
	}
	for path, want := range map[string]string{
		options.hostProfile: options.packageRoot, options.workspace: options.workspace, options.packageRoot: options.packageRoot,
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
