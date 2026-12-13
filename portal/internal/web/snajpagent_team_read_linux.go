//go:build linux

package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const snajpagentTeamReadTimeout = 8 * time.Second

func (s *Server) publishSnajpagentTeamJSON(ctx context.Context, w http.ResponseWriter, value any, rechecks ...func(context.Context) error) {
	transport := newSnajpagentHistoryTransport(w)
	if transport == nil || transport.boundJSON(ctx) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if len(rechecks) != 0 {
		transport.checkPublication = rechecks[0]
	}
	defer transport.abortUnfinished()
	s.writeJSON(transport, http.StatusOK, value)
	transport.finish()
}

func (s *Server) snajpagentTeamMemberScope(roster *teamruntime.SnajpagentRoster, member teamruntime.SnajpagentRosterMember, generation string) string {
	if member.Ready == nil || roster == nil || generation == "" {
		return ""
	}
	key := s.snajpagentHistory.key
	mac := hmac.New(sha256.New, key[:])
	for _, field := range []string{"team-member-v1", roster.Workspace, roster.Slug,
		roster.RootCreationID, strconv.FormatUint(roster.Revision, 10), member.AddID, member.Incarnation,
		member.Ready.SessionID, member.Ready.InstanceID, generation} {
		_, _ = mac.Write([]byte(field + "\x00"))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) snajpagentTeamThreadAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) bool {
	if !s.retainedSnajpagentTeam(summary.Slug) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	params, queryErr := url.ParseQuery(r.URL.RawQuery)
	address, cursors := params["member"], params["cursor"]
	if queryErr != nil || !s.snajpagentHistoryIngress(r) || r.URL.RawPath != "" || r.URL.ForceQuery ||
		len(address) != 1 || address[0] == "" || len(cursors) > 1 || len(params) > 2 || (len(params) == 2 && len(cursors) == 0) {
		http.NotFound(w, r)
		return true
	}
	var cursor backend.HistoryCursor
	if len(cursors) == 1 {
		cursor = backend.HistoryCursor(cursors[0])
	}
	ctx, cancel := context.WithTimeout(r.Context(), snajpagentTeamReadTimeout)
	defer cancel()
	config := s.snajpagentTeamRequestConfig(r, summary.Slug)
	op, err := OpenSnajpagentTeamScope(ctx, config, false, false, "", nil)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer op.Close(ctx)
	member, exists := op.member(address[0])
	authority := r.Header.Values(snajpagentConversationScopeHeader)
	if !exists || member.Ready == nil || len(authority) != 1 || authority[0] != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID) {
		http.NotFound(w, r)
		return true
	}
	proof, err := op.VerifyReadyMember(ctx, address[0], s.config.SnajpagentNew.HostHelper)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	identity := proof.Caller.Identity
	identity.ScopeKey = authority[0]
	ref := agentbackend.ConversationRef{Session: proof.Caller.Session, Backend: snajpagentNewBackend,
		Member: proof.Caller.Member, Incarnation: proof.Caller.Incarnation, NativeID: proof.Worker.Owner.SessionID}
	pool := history.NewHelperPool()
	defer pool.Close()
	turns := s.snajpagentLiveActivity()
	pinned, err := s.snajpagentHistory.services.protected.open(ctx, pool, snajpagentProtectedSourceRequest{
		dotdir: identity.Directory, executable: filepath.Join(config.PackageRoot, "bin", "snajpagent"),
		owner: proof.Worker.Owner, cgroup: op.Custody.Supervisor.ControlGroup, ref: ref,
		policyRevision: "protected-team-member-v1", initialID: proof.FirstInput.RequestID, initialSequence: proof.FirstInput.Sequence,
		paging: true, turns: turns,
	})
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer pinned.close()
	reader, err := history.NewReader(history.View{Identity: identity, Conversation: ref, Status: "unknown", Watermark: pinned.bound}, pinned.source, s.snajpagentHistory.key)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	page, err := reader.ReadPage(ctx, identity, cursor)
	if err != nil || op.Check(ctx) != nil || pinned.recheck(ctx) != nil {
		http.NotFound(w, r)
		return true
	}
	page.ThreadID = identity.ScopeKey
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"member": address[0], "transcript": page}, func(ctx context.Context) error {
		return errors.Join(op.Check(ctx), pinned.recheck(ctx))
	})
	return true
}

func (s *Server) retainedSnajpagentTeam(slug string) bool {
	binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(slug)
	return err == nil && binding.Backend == snajpagentNewBackend
}

// Roster polling publishes retained membership only. Exact selected-member
// history or activity needs its separate owner and conversation admission.
func (s *Server) snajpagentTeamStatsAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) bool {
	if !s.retainedSnajpagentTeam(summary.Slug) {
		return false
	}
	params, queryErr := url.ParseQuery(r.URL.RawQuery)
	address := params["member"]
	if queryErr != nil || !s.snajpagentHistoryIngress(r) || r.URL.RawPath != "" || r.URL.ForceQuery ||
		(r.URL.RawQuery != "" && (len(params) != 1 || len(address) != 1 || address[0] == "")) {
		http.NotFound(w, r)
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), snajpagentTeamReadTimeout)
	defer cancel()
	op, err := OpenSnajpagentTeamScope(ctx, s.snajpagentTeamRequestConfig(r, summary.Slug), false, false, "", nil)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer op.Close(ctx)
	w.Header().Set("Cache-Control", "no-store")
	if len(address) == 1 {
		s.snajpagentMemberActivity(ctx, w, r, op, address[0])
		return true
	}
	result := []teamActivity{{Address: "lead", Role: "lead", State: "ready"}}
	if op.Roster != nil {
		for _, member := range op.Roster.Members {
			result = append(result, snajpagentTeamActivityRow(member))
		}
	}
	if op.Check(ctx) != nil {
		http.NotFound(w, r)
		return true
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": result}, op.Check)
	return true
}

func snajpagentTeamActivityRow(member teamruntime.SnajpagentRosterMember) teamActivity {
	state := "creating"
	if member.Ready != nil {
		state = "ready"
	}
	return teamActivity{Address: member.Selection.Address, Role: member.Selection.Role,
		Access: member.Selection.Access, State: state}
}

func (s *Server) snajpagentMemberActivity(ctx context.Context, w http.ResponseWriter, r *http.Request,
	op *SnajpagentTeamScope, address string,
) {
	member, exists := op.member(address)
	scopes := r.Header.Values(snajpagentConversationScopeHeader)
	if !exists || !s.snajpagentLiveActivity() || member.Ready == nil || len(scopes) != 1 ||
		scopes[0] != s.snajpagentTeamMemberScope(op.Roster, member, op.Custody.Owner.InstanceID) {
		http.NotFound(w, r)
		return
	}
	row := snajpagentTeamActivityRow(member)
	unavailable := func() {
		if op.Check(ctx) != nil {
			http.NotFound(w, r)
			return
		}
		row.Error = "Activity unavailable"
		s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": []teamActivity{row}}, op.Check)
	}
	sample, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	proof, err := op.VerifyReadyMember(sample, address, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		unavailable()
		return
	}
	dotdir, owner := proof.Caller.Identity.Directory, proof.Worker.Owner
	executable := filepath.Join(op.config.PackageRoot, "bin", "snajpagent")
	group := op.Custody.Supervisor.ControlGroup
	client, peer, err := ownerlaunch.ConnectView(sample, dotdir, executable, owner, group)
	if err != nil {
		unavailable()
		return
	}
	defer client.Close()
	snapshot, attached, err := readSnajpagentMemberActivity(sample, client, peer, dotdir, executable, owner, group, scopes[0])
	if err != nil {
		unavailable()
		return
	}
	recheck := func(ctx context.Context) error { return errors.Join(op.Check(ctx), peer(ctx)) }
	if recheck(sample) != nil {
		unavailable()
		return
	}
	row.Snapshot = &snapshot
	if attached != "" {
		w.Header().Set(snajpagentControllerAttachedHeader, attached)
	}
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": []teamActivity{row}}, recheck)
}

func readSnajpagentMemberActivity(ctx context.Context, client *sessionview.Client, peer func(context.Context) error,
	dotdir, executable string, owner ownerlaunch.Owner, group, scope string,
) (backend.ActivitySnapshot, string, error) {
	state, err := client.NextState(ctx)
	snapshot, proved := snajpagentActivitySnapshot(state, client.Identity(), scope)
	if err != nil || !proved || peer == nil || client.Identity() != (sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) {
		return backend.ActivitySnapshot{}, "", sessionview.ErrIdentity
	}
	return snapshot, sampleSnajpagentController(ctx, dotdir, executable, owner, group), nil
}

// The protected lead already holds registered transition, runtime and Team
// read admission. Build this panel under that same custody through flush.
func (s *Server) setSnajpagentTeamPage(ctx context.Context, r *http.Request, data *pageData, lead *snajpagentHistoryLead) {
	if !s.snajpagentTeamPackageAvailable() || s.checkSnajpagentTeamOperator(ctx, r) != nil ||
		s.config.SnajpagentNew.CheckTeam(ctx) != nil {
		return
	}
	scope := lead.audience.receipt
	teams, err := teamruntime.NewStore(scope.UserStateRoot, scope.Workspace)
	if err != nil {
		return
	}
	roster, err := teams.LoadSnajpagent(scope.Slug)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	writable := s.snajpagentGatewayTurns() == GatewayTurnsWrite && s.requireProviderAdmission(scope.Slug) == nil
	view := &teamManagementView{CanAdd: writable, Rows: []teamMemberView{{Address: "lead", Role: "lead", State: "ready", StateLabel: "ready",
		Model: lead.selection.Model, Effort: lead.selection.Effort}}}
	for _, member := range roster.Members {
		selection := member.Selection
		row := teamMemberView{Address: selection.Address, Role: selection.Role, State: "creating", StateLabel: "Awaiting first assignment",
			Model: selection.Model, Effort: selection.Effort, Access: selection.Access}
		if member.Ready != nil {
			row.State, row.StateLabel = "ready", "ready"
			row.Scope = s.snajpagentTeamMemberScope(&roster, member, lead.custody.Owner.InstanceID)
			row.ProtectedHistory = true
		}
		view.Rows = append(view.Rows, row)
	}
	if roster.IRC != nil && roster.IRC.State != "revoked" {
		data.TeamIRCMember, data.TeamIRCGeneration = roster.IRC.Member, roster.IRC.Generation
	}
	data.TeamView, data.ProtectedTeam, data.TeamExecutionAccess = view, true, "full_access"
	data.TeamRoles = teamRoles(s.directTeamPresets())
	data.TeamOperatorScope = SnajpagentTeamScopeKey(lead.binding)
}
