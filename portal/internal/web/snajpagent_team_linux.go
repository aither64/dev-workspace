//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const (
	snajpagentTeamNativeIRCRequired = "team_native_irc_required"
	snajpagentTeamNativeIRCGuidance = "This Full team uses native IRC. To assign work, mention the member’s @nick in #team."
)

var errSnajpagentTeamNativeIRCRequired = errors.New(snajpagentTeamNativeIRCGuidance)

func snajpagentTeamIRCConfig(original []byte, incarnation string) []byte {
	return fmt.Appendf(slices.Clone(original), "\n[irc]\nroom_name = #team\nmodel_nick = agent_%s\noperator_nick = operator_%s\n",
		incarnation[:16], incarnation[:16])
}

func prepareSnajpagentTeamIRCConfig(config providerconfig.Config, incarnation string, fixedGateway bool) ([]byte, error) {
	if fixedGateway {
		ini, err := providerconfig.PrepareFixedGateway(config)
		if err != nil {
			return nil, err
		}
		return snajpagentTeamIRCConfig(ini, incarnation), nil
	}
	prepared, err := providerconfig.Prepare(config)
	if err != nil {
		return nil, err
	}
	return snajpagentTeamIRCConfig(prepared.INI, incarnation), nil
}

// Match the worker's own commitment, including its IRC identities. The old
// rendering remains valid only for a receipt or roster row that committed it.
func acceptedSnajpagentTeamIRCConfig(config providerconfig.Config, incarnation, digest string) ([]byte, error) {
	for _, fixedGateway := range []bool{true, false} {
		ini, err := prepareSnajpagentTeamIRCConfig(config, incarnation, fixedGateway)
		if err == nil && planDigest(string(ini)) == digest {
			return ini, nil
		}
	}
	return nil, sessionlaunch.ErrConflict
}

func (s *Server) snajpagentTeamPackageAvailable() bool {
	installed, teams := s.config.SnajpagentNew, s.installedTeams
	return installed != nil && installed.ManagedSessionV1 && installed.CheckTeam != nil && teams != nil && teams.Managed && teams.Catalog.FullExecutionAccess()
}

func (s *Server) snajpagentTeamConfig(slug string) SnajpagentTeamConfig {
	installed, teams := s.config.SnajpagentNew, s.installedTeams
	if !s.snajpagentTeamPackageAvailable() ||
		s.snajpagentHistoryIssuer() == nil {
		return SnajpagentTeamConfig{}
	}
	return SnajpagentTeamConfig{Scope: s.snajpagentHistoryScope(slug), PackageRoot: s.config.PackageRoot,
		HostStateRoot: installed.HostStateRoot, AuthorityDir: s.config.AuthorityDir, Catalog: teams.Catalog,
		CheckDirectProviderMenu:   installed.checkDirectProvider,
		CheckWriterPackage:        s.requireSnajpagentWriter,
		CheckGoalPolicy:           installed.CheckGoalPolicy,
		RoomRecoveryAuthDirectory: installed.AuthDirectory,
		CheckRoomRecoveryPackage: func(ctx context.Context, app string) (bool, error) {
			return CheckSnajpagentRoomRecoveryPackage(ctx, app, func(ctx context.Context) error {
				if installed.CheckTeam == nil || installed.CheckAuthority == nil {
					return teamruntime.ErrSnajpagentTeamHeld
				}
				return errors.Join(s.requireSnajpagentWriter(ctx, app), installed.CheckAuthority(ctx), installed.CheckTeam(ctx))
			})
		},
		Check: func(ctx context.Context, transition *os.File, write bool) error {
			if err := s.checkSnajpagentHistoryAuthority(ctx, transition, false); err != nil {
				return err
			}
			if err := installed.CheckTeam(ctx); err != nil {
				return err
			}
			if write {
				if installed.GatewayTurns != GatewayTurnsWrite {
					return teamruntime.ErrSnajpagentTeamPolicy
				}
				return s.requireSnajpagentTeamAdmission(slug)
			}
			return ctx.Err()
		},
	}
}

func (s *Server) checkSnajpagentTeamOperator(ctx context.Context, r *http.Request) error {
	installed := s.config.SnajpagentNew
	if installed == nil || installed.CheckOperator == nil {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return installed.CheckOperator(r.Context())
}

func (s *Server) snajpagentTeamRequestConfig(r *http.Request, slug string) SnajpagentTeamConfig {
	config := s.snajpagentTeamConfig(slug)
	if check := config.Check; check != nil {
		config.Check = func(ctx context.Context, transition *os.File, write bool) error {
			return errors.Join(s.checkSnajpagentTeamOperator(ctx, r), check(ctx, transition, write))
		}
	}
	return config
}

// These retained reads may qualify a released recovery. Team delivery and
// ordinary writes still use snajpagentTeamRequestConfig.
func (s *Server) snajpagentTeamRetainedReadConfig(r *http.Request, slug string) SnajpagentTeamConfig {
	return s.snajpagentTeamRequestConfig(r, slug).withReleasedRecovery(s.config.SnajpagentNew)
}

func (config SnajpagentTeamConfig) withReleasedRecovery(installed *SnajpagentNewServices) SnajpagentTeamConfig {
	if installed != nil && installed.CheckRecoveryCommandPackage != nil {
		config.CheckReleasedRecovery = installed.CheckReleasedRecovery
		config.CheckRecoveryCommandPackage = installed.CheckRecoveryCommandPackage
		config.RecoveryWriterBoundaries = installed.RecoveryWriterBoundaries
	}
	return config
}

func (s *Server) snajpagentTeamAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) bool {
	binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(summary.Slug)
	if err != nil || binding.Backend != snajpagentNewBackend {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	if !s.snajpagentWebIngress(r) || (r.Method != http.MethodGet && r.Method != http.MethodPost) {
		http.NotFound(w, r)
		return true
	}
	expected := SnajpagentTeamScopeKey(binding)
	values := r.Header.Values(SnajpagentTeamScopeHeader)
	if expected == "" || len(values) != 1 || values[0] != expected {
		http.NotFound(w, r)
		return true
	}
	var request teamRequestBody
	if r.Method == http.MethodPost && !s.decodeJSON(w, r, &request) {
		return true
	}
	configure := r.Method == http.MethodPost && request.Action == "configure"
	if !configure && (request.MemberScope != "" || request.SettingsRevision != "") {
		http.NotFound(w, r)
		return true
	}
	peer := managedTeamRosterPeer(r.Context())
	managed := peer != nil && (r.Method == http.MethodGet || configure)
	var config SnajpagentTeamConfig
	if managed {
		origins := r.Header.Values("Origin")
		if r.URL.EscapedPath() != "/api/sessions/"+summary.Slug+"/team" || len(origins) != 1 ||
			origins[0] != s.config.BaseURL || !snajpagentPrivateHTTP1(r) ||
			(!configure && !s.snajpagentHistoryIngress(r)) || len(r.TransferEncoding) != 0 {
			http.NotFound(w, r)
			return true
		}
		config = s.snajpagentTeamConfig(summary.Slug)
		config.requireSavedFullRoster = true
	} else if verify := teamConfigureOperator(r.Context()); verify != nil && configure {
		config = s.snajpagentTeamConfig(summary.Slug)
		if check := config.Check; check != nil {
			config.Check = func(ctx context.Context, transition *os.File, write bool) error {
				return errors.Join(verify(ctx), check(ctx, transition, write))
			}
		}
	} else {
		config = s.snajpagentTeamRequestConfig(r, summary.Slug)
	}
	if check := config.Check; check != nil {
		config.Check = func(ctx context.Context, transition *os.File, write bool) error {
			current, err := (session.BackendBindingStore{Root: config.Scope.UserStateRoot, Workspace: config.Scope.Workspace}).LoadRetained(config.Scope.Slug)
			if err != nil || SnajpagentTeamScopeKey(current) != expected {
				return teamruntime.ErrSnajpagentTeamHeld
			}
			return check(ctx, transition, write)
		}
	}
	handle, validStep := snajpagentTeamReadStep(r, request)
	if !validStep {
		http.NotFound(w, r)
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if managed || configure {
		s.serveManagedSnajpagentRoster(ctx, w, config, peer, request)
		return true
	}
	if request.IRC != nil {
		if generation := snajpagentLiveRoomRecoveryGeneration(request, handle); generation != "" {
			config.liveRoomGeneration = generation
			config.liveRoomRecovery = s.config.SnajpagentNew
		}
		if err := s.snajpagentIRCAction(ctx, w, config, request, handle); err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
		}
		return true
	}
	if request.Action == "irc-enable" || request.Action == "irc-disable" {
		if err := s.setSnajpagentIRC(ctx, w, config, request); err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
		}
		return true
	}
	if request.ConfirmIRC {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported team operation"})
		return true
	}
	exclusive := r.Method == http.MethodPost && request.Action == "add"
	addID := ""
	var assignment *teamruntime.SnajpagentTeamAssignment
	if exclusive {
		addID = request.MessageID
	} else if request.Action == "assign" {
		assignment = &teamruntime.SnajpagentTeamAssignment{MessageID: request.MessageID, To: request.To, Text: request.Message}
	}
	operation, err := OpenSnajpagentTeamScope(ctx, config, r.Method == http.MethodPost, exclusive, addID, assignment)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
		return true
	}
	defer operation.Close(ctx)
	if exclusive && operation.Custody.Spec.Worker.HostContextSHA256 != "" {
		if err := s.addRoomPeer(ctx, operation, request); err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Could not confirm the new member’s connection to the team room."})
		} else {
			s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		}
		return true
	}
	if r.Method == http.MethodPost {
		switch request.Action {
		case "add":
			err = s.addSnajpagentTeamMember(ctx, operation, request)
		case "assign":
			err = s.assignSnajpagentTeamMember(ctx, operation, request)
		default:
			err = teamruntime.ErrSnajpagentTeamPolicy
		}
		if err != nil {
			if errors.Is(err, errSnajpagentTeamNativeIRCRequired) {
				// The paired CLI's original operator transport only reports
				// the HTTP status on failure. Reserve 422 for this refusal.
				s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
					"code": snajpagentTeamNativeIRCRequired, "error": snajpagentTeamNativeIRCGuidance,
				})
				return true
			}
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
			return true
		}
	}
	type memberView struct {
		teamruntime.Member
		Scope    string `json:"scope,omitempty"`
		Provider string `json:"provider,omitempty"`
	}
	view := struct {
		Members []memberView `json:"members"`
	}{Members: []memberView{}}
	if operation.Roster != nil {
		selections := s.teamWorkerSettings(ctx, operation)
		for i, member := range operation.Roster.Members {
			state := "creating"
			if member.Ready != nil {
				state = "ready"
			}
			selection := member.Selection
			settings := selections[i]
			view.Members = append(view.Members, memberView{Member: teamruntime.Member{Address: selection.Address, Index: member.Index,
				Role: selection.Role, Model: settings.Model, Effort: settings.Effort, Behavior: selection.Behavior,
				Purpose: selection.Purpose, Access: selection.Access, State: state, AddedAt: member.AddedAt},
				Scope: s.snajpagentTeamMemberScope(operation.Roster, member, operation.Custody.Owner.InstanceID), Provider: settings.Provider})
		}
	}
	if operation.Check(ctx) != nil {
		http.NotFound(w, r)
		return true
	}
	presets := s.directTeamPresets()
	payload := map[string]any{"roster": view, "presets": presets,
		"roleDefaults": s.roleDefaults(nil, teamRoles(presets)), "executionAccess": "full_access"}
	if r.Method == http.MethodPost && request.Action == "assign" {
		payload["outcome"] = "accepted"
	}
	s.publishSnajpagentTeamJSON(ctx, w, payload)
	return true
}

// Recovery may qualify only live automatic lead Room actions. The Team
// scope confirms this generation against the locked Room before custody read.
func snajpagentLiveRoomRecoveryGeneration(request teamRequestBody, handle string) string {
	if request.IRC == nil || request.IRC.Retained || request.Address != "lead" || handle != "" ||
		!snajpagentNativeID.MatchString(request.IRC.Generation) {
		return ""
	}
	switch request.Action {
	case "irc-status", "irc-read":
		if request.MessageID == "" {
			return request.IRC.Generation
		}
	case "irc-send", "irc-lookup":
		if snajpagentNativeID.MatchString(request.MessageID) {
			return request.IRC.Generation
		}
	}
	return ""
}

func snajpagentTeamReadStep(r *http.Request, request teamRequestBody) (string, bool) {
	handle, ok := conversation.ParseReadStep(r.Header)
	if !ok || handle == "" {
		return handle, ok
	}
	return handle, r.Method == http.MethodPost && r.URL.RawPath == "" && r.URL.RawQuery == "" &&
		!r.URL.ForceQuery && request.Action == "irc-read" && request.Address == "lead" && request.MessageID == "" &&
		request.IRC != nil && !request.IRC.Retained
}

func (s *Server) serveManagedSnajpagentRoster(ctx context.Context, w http.ResponseWriter, config SnajpagentTeamConfig, peer communicationLeadProof, request teamRequestBody) {
	held := func() {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
	}
	configure := request.Action == "configure"
	if configure && (!validTeamConfigure(request) || peer != nil && request.MemberScope != "") {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a team member, model and reasoning effort."})
		return
	}
	// Configure writes the native worker, never the roster. Inspect must
	// be able to acquire the same shared locks in the supervisor. Keep
	// write admission here and serialize selection with the worker's
	// controller and expected settings revision.
	operation, err := OpenSnajpagentTeamScope(ctx, config, configure, false, "", nil)
	if err != nil {
		held()
		return
	}
	defer operation.Close(ctx)
	check := operation.Check
	if peer != nil {
		lead := operation.Custody
		if lead.Spec.Worker.HostContextSHA256 == "" {
			held()
			return
		}
		group, err := verifySnajpagentHistoryOwner(ctx, s.snajpagentHistory.services.protected.host, lead)
		if err != nil {
			held()
			return
		}
		origin := CommunicationLeadOrigin{PID: int(lead.Owner.PID), StartTicks: lead.Owner.StartTicks,
			BootID: lead.Owner.BootID, Cgroup: group}
		check = func(ctx context.Context) error {
			if err := operation.Check(ctx); err != nil {
				return err
			}
			return peer(ctx, origin)
		}
	}
	if check(ctx) != nil {
		held()
		return
	}
	if configure {
		settings, err := s.configureTeamWorker(ctx, operation, request, check)
		if err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"address": request.Address, "settings": settings}, check)
		return
	}
	type memberView struct {
		Address string `json:"address"`
		Role    string `json:"role"`
		Purpose string `json:"purpose"`
		Access  string `json:"access"`
		State   string `json:"state"`
		teamWorkerSettings
	}
	members := make([]memberView, 0, len(operation.Roster.Members))
	selections := s.teamWorkerSettings(ctx, operation)
	for i, member := range operation.Roster.Members {
		selection := member.Selection
		members = append(members, memberView{
			Address: selection.Address, Role: selection.Role, Purpose: selection.Purpose,
			Access: selection.Access, State: "ready", teamWorkerSettings: selections[i],
		})
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"roster": map[string]any{"members": members}}, check)
}

func (s *Server) addSnajpagentTeamMember(ctx context.Context, op *SnajpagentTeamScope, request teamRequestBody) error {
	if op.Custody.Spec.Worker.HostContextSHA256 != "" || op.Custody.Spec.Worker.NativeDirect {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	if request.Preset != "" || request.Address != "" || request.To != "" || request.Message != "" ||
		(request.From != "" && request.From != "lead") || request.settingsNull || len(request.MessageID) != 36 ||
		!queueClientMessageIDPattern.MatchString(request.MessageID) || request.modelProvided != request.effortProvided {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	if op.Roster != nil && op.Roster.IRC != nil && op.Roster.IRC.State != "revoked" {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	catalog := op.config.Catalog
	resolved, err := teamruntime.ResolveRole(catalog, "", request.Role, true)
	if err != nil || resolved.Instructions == "" {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	model, effort := resolved.Model, resolved.Effort
	if request.modelProvided {
		if request.Model != model || (request.Effort != effort && !slices.Contains(resolved.AllowedEfforts, request.Effort)) {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		effort = request.Effort
	}
	selection := teamruntime.MemberSpec{Role: request.Role, Model: model, Effort: effort,
		Behavior: resolved.Behavior, Purpose: resolved.Purpose, Instructions: resolved.Instructions, Access: resolved.Access}
	if err := op.Check(ctx); err != nil {
		return err
	}
	host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	if _, err := verifySnajpagentHistoryOwner(ctx, host, op.Custody); err != nil {
		return err
	}
	leadDir := filepath.Join(op.Custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	client, checkPeer, err := ownerlaunch.ConnectView(ctx, leadDir, executable, op.Custody.Owner, op.Custody.Supervisor.ControlGroup)
	if err != nil {
		return err
	}
	defer client.Close()
	configRequest := snajpagentNewRequest{HostProvider: s.config.SnajpagentNew.GatewayProvider, Profile: providerconfig.Gateway, Model: model, Effort: effort}
	provider, err := s.installedSnajpagentSelection(configRequest)
	if err != nil || checkInstalledSnajpagentEnrollment(ctx, provider, s.config.SnajpagentNew) != nil {
		return teamruntime.ErrSnajpagentTeamHeld
	}
	if err := s.readSnajpagentNewModelMembership(ctx, configRequest); err != nil {
		return err
	}
	_, toolDigest, err := supervisor.MemberReportTool(selection.Instructions)
	if err != nil {
		return err
	}
	next := teamruntime.NewSnajpagentRoster(op.Original)
	previous := op.Roster
	var index uint64
	verify := func(ctx context.Context, _ teamruntime.SnajpagentRosterMember) error {
		return errors.Join(op.Check(ctx), checkPeer(ctx))
	}
	admit := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if ref != next.Scope() || receipt != next.RootCreationID {
			return teamruntime.ErrSnajpagentTeamPolicy
		}
		_, err := op.admit(ctx, op.config.Scope)
		return err
	}
	if previous != nil {
		next = *previous
		for _, member := range previous.Members {
			if member.AddID == request.MessageID {
				selection.Address = member.Selection.Address
				if member.Selection != selection ||
					member.ToolPolicyDigest != toolDigest || member.CatalogDigest != catalog.CatalogDigest ||
					member.PackageRoot != op.config.PackageRoot {
					return teamruntime.ErrSnajpagentTeamConflict
				}
				if _, err := acceptedSnajpagentTeamIRCConfig(provider, member.Incarnation, member.ConfigDigest); err != nil {
					return teamruntime.ErrSnajpagentTeamConflict
				}
				if previous.VerifyBinding(op.Original, op.Custody.Binding) == nil {
					return verify(ctx, member)
				}
				prior, ok := previous.BeforeLastAdd(request.MessageID)
				if !ok {
					return teamruntime.ErrSnajpagentTeamConflict
				}
				return op.teams.CompleteSnajpagentRoster(ctx, op.bindings, op.Original, prior, next, admit, verify)
			}
			if member.Selection.Role == selection.Role {
				index = max(index, member.Index+1)
			}
		}
		if previous.VerifyBinding(op.Original, op.Custody.Binding) != nil {
			return teamruntime.ErrSnajpagentTeamHeld
		}
	}
	team, found := catalog.Team(resolved.Source)
	if !found || len(next.Members)+1 >= team.MaxOpenAgents {
		return teamruntime.ErrSnajpagentTeamPolicy
	}
	selection.Address = request.Role + strconv.FormatUint(index, 10)
	grant := inputdelivery.Digest([]any{next.Scope(), next.RootCreationID, request.MessageID, selection,
		next.Revision, op.Custody.Binding.Revision, catalog.CatalogDigest, op.config.PackageRoot})
	member := teamruntime.SnajpagentRosterMember{Selection: selection, Index: index, AddID: request.MessageID,
		Incarnation: inputdelivery.Digest([]string{"snajpagent-member-v1", grant}), AddedAt: time.Now().UTC(),
		PriorRosterRevision: next.Revision, PriorBindingRevision: op.Custody.Binding.Revision, GrantDigest: grant,
		CatalogDigest: catalog.CatalogDigest, PackageRoot: op.config.PackageRoot, ExecutionAccess: "full_access",
		ToolPolicyDigest: toolDigest}
	lead := op.Custody.Spec.Worker
	ini, err := prepareSnajpagentTeamIRCConfig(provider, member.Incarnation, lead.IRCControl && !lead.AllowPrimarySelection)
	if err != nil {
		return err
	}
	member.ConfigDigest = planDigest(string(ini))
	next.Revision++
	next.Members = append(slices.Clone(next.Members), member)
	if err := op.teams.CompleteSnajpagentRoster(ctx, op.bindings, op.Original, previous, next, admit, verify); err != nil {
		return err
	}
	op.Roster = &next
	return nil
}
