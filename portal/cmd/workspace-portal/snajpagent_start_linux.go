//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

const snajpagentStartTimeout = 5 * time.Minute
const snajpagentStartPollInterval = time.Second

var (
	errSnajpagentStartInvocation = errors.New("invalid private managed start invocation")
	errSnajpagentStartInput      = errors.New("invalid private managed start request")
	errSnajpagentStartPeer       = errors.New("selected managed portal is unavailable")
	snajpagentStartTeam          = regexp.MustCompile(`^delegated(_[0-9]+)?$`)
	snajpagentStartReceipt       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type snajpagentStartOptions struct {
	install  serveOptions
	registry string
	profile  communicationProfileIdentity
}

type snajpagentStartInput struct {
	RequestID string `json:"requestId"`
	Slug      string `json:"slug"`
	Goal      string `json:"goal"`
	Team      string `json:"team,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	Daybreak  bool   `json:"daybreak"`
	Sensitive bool   `json:"sensitive"`
}

type snajpagentStartResult struct {
	State        string `json:"state"`
	RequestID    string `json:"requestId"`
	ReceiptID    string `json:"receiptId"`
	Attempt      int    `json:"attempt"`
	Slug         string `json:"slug"`
	CanonicalURL string `json:"canonicalUrl"`
	URL          string `json:"url"`
	Code         string `json:"code,omitempty"`
}

func parseSnajpagentStartOptions(args []string) (snajpagentStartOptions, error) {
	var o snajpagentStartOptions
	var identity string
	fields := map[string]*string{
		"--workspace": &o.install.workspace, "--workspace-name": &o.install.workspaceName,
		"--workspace-registry": &o.registry, "--authority-dir": &o.install.authorityDir,
		"--user-state-root": &o.install.userStateRoot, "--package-root": &o.install.packageRoot,
		"--host-profile": &o.install.hostProfile, "--transition-lock": &o.install.transitionLock,
		"--expected-profile-identity": &identity, "--portal-socket": &o.install.unixSocket,
		"--portal-origin": &o.install.baseURL,
	}
	if len(args) != 2*len(fields) {
		return o, errSnajpagentStartInvocation
	}
	for i := 0; i < len(args); i += 2 {
		field := fields[args[i]]
		if field == nil || *field != "" || args[i+1] == "" {
			return o, errSnajpagentStartInvocation
		}
		*field = args[i+1]
	}
	for _, path := range []string{o.install.workspace, o.registry, o.install.authorityDir, o.install.userStateRoot,
		o.install.packageRoot, o.install.hostProfile, o.install.transitionLock, o.install.unixSocket} {
		if len(path) > 4096 || path == "/" || !canonicalAbsolutePath(path) ||
			!utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return o, errSnajpagentStartInvocation
		}
	}
	host, https := strings.CutPrefix(o.install.baseURL, "https://")
	if !https || !validWorkspaceHostname(host) || !workspaceNamePattern.MatchString(o.install.workspaceName) ||
		!snajpagentNewStorePath.MatchString(o.install.packageRoot) {
		return o, errSnajpagentStartInvocation
	}
	var err error
	o.profile, err = decodeCommunicationProfileIdentity(identity)
	if err != nil {
		return o, errSnajpagentStartInvocation
	}
	o.install.pairedCommand = true
	return o, nil
}

func readSnajpagentStartInput(stdin io.Reader) (snajpagentStartInput, error) {
	var input snajpagentStartInput
	data, err := io.ReadAll(io.LimitReader(stdin, session.MaxJSONRequestBodyBytes+1))
	if err != nil || session.DecodePiCreationJSON(data, &input, session.MaxJSONRequestBodyBytes) != nil {
		return snajpagentStartInput{}, errSnajpagentStartInput
	}
	id, err := uuid.Parse(input.RequestID)
	if err != nil || id.String() != input.RequestID || id.Version() != 4 || id.Variant() != uuid.RFC4122 ||
		len(input.Slug) <= 11 || input.Slug[10] != '-' || !session.ValidSlug(input.Slug[11:]) || len(input.Slug[11:]) > 48 ||
		(input.Model == "") != (input.Effort == "") ||
		len(input.Model) > 255 || len(input.Effort) > 63 ||
		strings.ContainsFunc(input.Model+input.Effort, unicode.IsControl) {
		return snajpagentStartInput{}, errSnajpagentStartInput
	}
	if date, err := time.Parse(time.DateOnly, input.Slug[:10]); err != nil || date.Format(time.DateOnly) != input.Slug[:10] {
		return snajpagentStartInput{}, errSnajpagentStartInput
	}
	text := strings.TrimSpace(input.Goal)
	if text == "" || strings.HasPrefix(text, "/") || len(input.Goal) > session.MaxMessageBytes || strings.ContainsRune(input.Goal, 0) {
		return snajpagentStartInput{}, errSnajpagentStartInput
	}
	return input, nil
}

func handleSnajpagentStart(args []string) error {
	o, err := parseSnajpagentStartOptions(args)
	if err != nil {
		return err
	}
	input, err := readSnajpagentStartInput(os.Stdin)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, snajpagentStartTimeout)
	defer cancel()

	result := snajpagentStartResult{State: "refused", Code: "portal_unavailable", RequestID: input.RequestID,
		URL: "/creations/" + input.RequestID + "/"}
	client, cleanup, form, err := openSnajpagentStart(ctx, o, input)
	if err == nil {
		defer cleanup()
		result = submitSnajpagentStart(ctx, client, o.install.baseURL, input, form, snajpagentStartPollInterval)
	} else if errors.Is(err, errSnajpagentStartInput) {
		result.Code = "invalid_selection"
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

func openSnajpagentStart(ctx context.Context, o snajpagentStartOptions, input snajpagentStartInput) (*http.Client, func(), url.Values, error) {
	var form url.Values
	client, cleanup, err := openSelectedSnajpagentPortal(ctx, o, func(selection *portalServingSelection) error {
		authority, err := loadInstalledSnajpagentNewAuthority()
		if err != nil || authority.OwnerUID != os.Geteuid() || authority.WorkspaceName != o.install.workspaceName ||
			authority.WorkspaceRoot != o.install.workspace || authority.GatewayTurns != string(portalweb.GatewayTurnsWrite) {
			return errSnajpagentStartPeer
		}
		installed, err := agentteams.LoadInstalled(o.install.packageRoot)
		if err != nil || !installed.Managed || installed.Catalog == nil {
			return errSnajpagentStartPeer
		}
		provider := input.Provider
		if provider == "" {
			provider = authority.GatewayProvider
		}
		if provider != authority.GatewayProvider && provider != "openai" || input.Daybreak && provider != "openai" {
			return errSnajpagentStartInput
		}
		var menu *providerconfig.LaunchMenu
		if provider == "openai" {
			var menus snajpagentCompanionMenus
			menus, err = loadSnajpagentCompanionMenus(authority)
			menu = menus.Direct
		} else {
			menu, err = resolveSnajpagentSelectionMenu(authority)
		}
		if err != nil || menu == nil {
			return errSnajpagentStartPeer
		}
		var daybreakPreset string
		if input.Daybreak {
			policy, err := teamruntime.LoadDaybreakStartingPolicy(selection.primaryPackage())
			if err == nil && policy.Schema != 3 {
				policy, err = teamruntime.LoadDaybreakStartingPolicy(o.install.packageRoot)
			}
			daybreakPreset = policy.DirectPreset()
			if err == nil && teamruntime.IsBluePreset(daybreakPreset) {
				menu, err = loadSnajpagentDirectRoleMenu(authority)
			}
			if err != nil || daybreakPreset != "" && !teamruntime.ValidDirectPreset(daybreakPreset) {
				return errSnajpagentStartPeer
			}
		}
		if menus, e := loadSnajpagentModels(authority); e == nil {
			if provider == authority.GatewayProvider {
				companion, e := loadSnajpagentCompanionMenus(authority)
				if e != nil || companion.Gateway == nil {
					return errSnajpagentStartPeer
				}
				menu = companion.Gateway
			}
			menu = providerconfig.WithModels(menu, menus[0])
			if menu == nil {
				return errSnajpagentStartPeer
			}
		}
		form, err = snajpagentStartForm(input, *installed.Catalog, provider, menu, daybreakPreset)
		return err
	})
	return client, cleanup, form, err
}

func openSelectedSnajpagentPortal(ctx context.Context, o snajpagentStartOptions, prepare func(*portalServingSelection) error) (*http.Client, func(), error) {
	install := o.install
	group, err := processCgroup(os.Getpid())
	if err != nil || !canonicalAbsolutePath(group) || isManagedOperatorPeerGroup(group) {
		return nil, nil, errSnajpagentStartPeer
	}
	instance := workspaceRuntimeInstance(install.workspaceName)
	if instance == "" || install.unixSocket != filepath.Join(instance, "portal.sock") ||
		install.authorityDir != filepath.Join(instance, "authority") ||
		install.transitionLock != filepath.Join(install.userStateRoot, "transition.lock") {
		return nil, nil, errSnajpagentStartPeer
	}
	register := workspaceRegistrationCheckMatching(o.registry, func(binding workspaceBinding) bool {
		return install.baseURL == "https://"+binding.Hostname &&
			privateWorkspaceRuntimeDirectory(instance) && privateWorkspaceRuntimeDirectory(install.authorityDir)
	})
	withAdmission := func(ctx context.Context, use func() error) error {
		lock, err := openPairedWriterIntakeFile(install.transitionLock)
		if err != nil {
			return errSnajpagentStartPeer
		}
		defer lock.Close()
		if unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB) != nil {
			return errSnajpagentStartPeer
		}
		invocation := communicationAdmission{
			options: communicationAdmissionOptions{packageRoot: install.packageRoot, profile: install.hostProfile, lockPath: install.transitionLock},
			fd:      int(lock.Fd()), profile: o.profile, executable: filepath.Join(install.packageRoot, "bin/workspace-portal"),
		}
		if invocation.recheckParentInvocation() != nil || register(ctx, install.workspaceName, install.workspace) != nil {
			return errSnajpagentStartPeer
		}
		return use()
	}

	var selection *portalServingSelection
	err = withAdmission(ctx, func() error {
		var err error
		selection, err = openFreshPortalServingSelection(install)
		if err != nil || !selection.hasSeparatePrimary() {
			return errSnajpagentStartPeer
		}
		if prepare != nil {
			return prepare(selection)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	// The admission lock is local to each dial. Discovery and receipt
	// polling run without the client's transition lock.
	client, closeClient, err := privateWorkspacePortalClient(install.unixSocket, func(ctx context.Context) (net.Conn, error) {
		var conn net.Conn
		err := withAdmission(ctx, func() error {
			if selection.check() != nil {
				return errSnajpagentStartPeer
			}
			var err error
			conn, err = dialSelectedPortal(ctx, install.unixSocket, install.workspaceName, selection)
			return err
		})
		return conn, err
	})
	if err != nil {
		return nil, nil, err
	}
	return client, closeClient, nil
}

func dialSelectedPortal(ctx context.Context, socket, name string, selection *portalServingSelection) (net.Conn, error) {
	allow := portalOperatorPolicy(selection.executable, selection.executable, "", uint32(os.Geteuid()))
	if allow == nil {
		return nil, errSnajpagentStartPeer
	}
	return dialSnajpagentStartPortal(ctx, socket, func(peer operatorPeer) bool {
		return installedPortalGroup(peer.cgroup, name) && allow(peer) && selection.check() == nil
	})
}

func dialSnajpagentStartPortal(ctx context.Context, socket string, allow func(operatorPeer) bool) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, errSnajpagentStartPeer
	}
	if operatorConnectionProof(conn, allow) == nil || ctx.Err() != nil {
		conn.Close()
		return nil, errSnajpagentStartPeer
	}
	return conn, nil
}

func snajpagentStartForm(input snajpagentStartInput, catalog agentteams.Catalog, provider string,
	menu *providerconfig.LaunchMenu, daybreakPreset string,
) (url.Values, error) {
	team := input.Team
	if team == "" {
		team = catalog.DefaultTeam
	}
	if team != "solo" && !snajpagentStartTeam.MatchString(team) {
		return nil, errSnajpagentStartInput
	}
	preset, err := teamruntime.FindCatalogPreset(catalog, team)
	if err != nil {
		return nil, errSnajpagentStartInput
	}
	model, effort := preset.LeadModel, preset.LeadEffort
	if team == "solo" && daybreakPreset == "" {
		model, effort = menu.Initial.Model.ID, menu.Initial.Model.Effort
	}
	if daybreakPreset != "" {
		projected, err := teamruntime.ProjectDaybreakPreset(preset, daybreakPreset)
		if err != nil {
			return nil, errSnajpagentStartInput
		}
		model = projected.LeadModel
	}
	if input.Model != "" {
		model, effort = input.Model, input.Effort
	}
	if menu.FallbackOriginalEffort {
		candidate := *menu
		candidate.Initial.Model = providerconfig.Model{ID: model, Effort: effort}
		if candidate.Validate() != nil {
			return nil, errSnajpagentStartInput
		}
	}
	if !slices.ContainsFunc(menu.Profiles, func(profile providerconfig.LaunchProfile) bool {
		return profile.HostProvider == provider && slices.ContainsFunc(profile.Models, func(row providerconfig.LaunchModel) bool {
			return row.ID == model && slices.Contains(row.Efforts, effort)
		})
	}) {
		return nil, errSnajpagentStartInput
	}
	form := url.Values{
		"backend": {"snajpagent"}, "clientRequestId": {input.RequestID}, "goal": {input.Goal},
		"name": {input.Slug[11:]}, "creation_date": {input.Slug[:10]}, "uploadScope": {""},
		"provider": {provider}, "model": {model}, "effort": {effort},
		"browserNotificationsEnabled": {"true"}, "automaticGoals": {"false"},
	}
	if team != "solo" {
		form.Set("team", team)
		form.Set("catalogDigest", preset.CatalogDigest)
	}
	if input.Daybreak {
		form.Set("daybreak", "true")
		if daybreakPreset != "" {
			form.Set("daybreakPreset", daybreakPreset)
		}
	}
	if input.Sensitive {
		form.Set("sensitive", "true")
	}
	return form, nil
}

func submitSnajpagentStart(ctx context.Context, client *http.Client, origin string, input snajpagentStartInput,
	form url.Values, interval time.Duration,
) snajpagentStartResult {
	result := snajpagentStartResult{State: "unconfirmed", RequestID: input.RequestID, URL: "/creations/" + input.RequestID + "/"}
	// Use a private socket with the canonical HTTPS origin on the wire.
	endpoint := "http://" + strings.TrimPrefix(origin, "https://")
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		result.State, result.Code = "refused", "invalid_request"
		return result
	}
	post.GetBody = nil
	post.Header.Set("Accept", "application/json")
	post.Header.Set("Origin", origin)
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, code, err := readSnajpagentStartStatus(client, post)
	if errors.Is(err, errSnajpagentStartPeer) || code == http.StatusBadRequest || code == http.StatusNotFound ||
		(code == http.StatusConflict && status.RequestID == result.RequestID &&
			(status.Code == "preparation_provider_rejected" || status.Code == "preparation_daybreak_rejected")) {
		result.State, result.Code = "refused", "request_refused"
		return result
	}
	if err != nil || code != http.StatusAccepted || !status.matches(result) ||
		status.State != "running" || status.Slug != "" || status.CanonicalURL != "" {
		return result
	}
	result.ReceiptID, result.Attempt = status.ReceiptID, status.Attempt
	recheckedRoomStartup := false
	for ctx.Err() == nil {
		poll, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/api/session-creations/"+input.RequestID, nil)
		if err != nil {
			return result
		}
		poll.Header.Set("Accept", "application/json")
		poll.Header.Set("Origin", origin)
		poll.Header.Set("X-Workspace-Preparation-Receipt", result.ReceiptID)
		status, code, err := readSnajpagentStartStatus(client, poll)
		if err == nil && code == http.StatusOK && status.matches(result) {
			switch status.State {
			case "ready":
				if status.Slug == input.Slug && status.CanonicalURL == "/"+input.Slug+"/" {
					result.State, result.Slug, result.CanonicalURL = "ready", status.Slug, status.CanonicalURL
				}
				return result
			case "paused":
				if status.Slug != "" || status.CanonicalURL != "" {
					return result
				}
				// Confirm a retryable Room startup once on the same receipt.
				// A persistent pause still belongs to the existing recovery path.
				if recheckedRoomStartup || !status.CanRetry || status.Phase != "initializing" || status.Detail != "room-startup" {
					result.State = "paused"
					return result
				}
				recheckedRoomStartup = true
			case "running":
				if status.Slug != "" || status.CanonicalURL != "" {
					return result
				}
			default:
				return result
			}
		} else if code != http.StatusServiceUnavailable {
			return result
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result
		case <-timer.C:
		}
	}
	return result
}

type snajpagentStartStatus struct {
	snajpagentStartResult
	Backend            string `json:"backend"`
	PreparationAttempt int    `json:"preparationAttempt"`
	Phase              string `json:"phase,omitempty"`
	Detail             string `json:"detail,omitempty"`
	CanRetry           bool   `json:"canRetry,omitempty"`
}

func (status snajpagentStartStatus) matches(result snajpagentStartResult) bool {
	return status.Backend == "snajpagent" && status.RequestID == result.RequestID && status.URL == result.URL &&
		snajpagentStartReceipt.MatchString(status.ReceiptID) && status.Attempt == 1 && status.PreparationAttempt == status.Attempt &&
		(result.ReceiptID == "" || status.ReceiptID == result.ReceiptID && status.Attempt == result.Attempt)
}

func readSnajpagentStartStatus(client *http.Client, request *http.Request) (snajpagentStartStatus, int, error) {
	var status snajpagentStartStatus
	response, err := client.Do(request)
	if err != nil {
		return status, 0, err
	}
	defer response.Body.Close()
	code := response.StatusCode
	if code != http.StatusAccepted && code != http.StatusOK && code != http.StatusConflict {
		return status, code, nil
	}
	const limit = 16 * 1024
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	var fields map[string]json.RawMessage
	if err != nil || session.DecodePiCreationJSON(data, &fields, limit) != nil || json.Unmarshal(data, &status) != nil {
		return snajpagentStartStatus{}, code, errors.New("invalid managed creation status")
	}
	return status, code, nil
}
