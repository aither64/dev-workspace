//go:build linux

package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

const snajpagentTeamReadTimeout = 8 * time.Second

func (s *Server) publishSnajpagentTeamJSON(ctx context.Context, w http.ResponseWriter, value any) {
	transport := newSnajpagentHistoryTransport(w)
	if transport == nil || transport.boundJSON(ctx) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	s.writeJSON(transport, http.StatusOK, value)
	transport.finish()
}

func (s *Server) snajpagentTeamMemberScope(roster *teamruntime.SnajpagentRoster, member teamruntime.SnajpagentRosterMember) string {
	if member.Ready == nil || roster == nil {
		return ""
	}
	key := s.snajpagentHistory.key
	mac := hmac.New(sha256.New, key[:])
	for _, field := range []string{"team-member-v1", roster.Workspace, roster.Slug,
		roster.RootCreationID, strconv.FormatUint(roster.Revision, 10), member.AddID, member.Incarnation,
		member.Ready.SessionID, member.Ready.InstanceID} {
		_, _ = mac.Write([]byte(field + "\x00"))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) snajpagentTeamThreadAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) bool {
	if !s.retainedSnajpagentTeam(summary.Slug) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	params := r.URL.Query()
	address, cursors := params["member"], params["cursor"]
	if !s.snajpagentHistoryIngress(r) || r.URL.RawPath != "" || r.URL.ForceQuery ||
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
	if !exists || member.Ready == nil || len(authority) != 1 || authority[0] != s.snajpagentTeamMemberScope(op.Roster, member) {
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
	pinned, err := s.snajpagentHistory.services.protected.open(ctx, pool, snajpagentProtectedSourceRequest{
		dotdir: identity.Directory, executable: filepath.Join(config.PackageRoot, "bin", "snajpagent"),
		owner: proof.Worker.Owner, cgroup: op.Custody.Supervisor.ControlGroup, ref: ref,
		policyRevision: "protected-team-member-v1", initialID: proof.FirstInput.RequestID, initialSequence: proof.FirstInput.Sequence,
		paging: true,
	})
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer pinned.close()
	reader, err := history.NewReader(history.View{Identity: identity, Conversation: ref, Status: "idle", Watermark: pinned.bound}, pinned.source, s.snajpagentHistory.key)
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
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"member": address[0], "transcript": page})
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
	if !s.snajpagentWebIngress(r) {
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
	result := []teamActivity{{Address: "lead", State: "ready"}}
	if op.Roster != nil {
		for _, member := range op.Roster.Members {
			state := "creating"
			if member.Ready != nil {
				state = "ready"
			}
			result = append(result, teamActivity{Address: member.Selection.Address, State: state})
		}
	}
	if op.Check(ctx) != nil {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	s.publishSnajpagentTeamJSON(ctx, w, map[string]any{"members": result})
	return true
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
	view := &teamManagementView{CanAdd: writable, Rows: []teamMemberView{{Address: "lead", State: "ready", StateLabel: "ready",
		Model: lead.selection.Model, Effort: lead.selection.Effort}}}
	for _, member := range roster.Members {
		selection := member.Selection
		row := teamMemberView{Address: selection.Address, State: "creating", StateLabel: "Awaiting first assignment",
			Model: selection.Model, Effort: selection.Effort, Access: selection.Access}
		if member.Ready != nil {
			row.State, row.StateLabel = "ready", "ready"
			row.Scope = s.snajpagentTeamMemberScope(&roster, member)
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
