package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

type goalPolicyRequest struct {
	Enabled         *bool `json:"enabled"`
	ExpectedEnabled *bool `json:"expectedEnabled"`
	ExpectedPending *bool `json:"expectedPending"`
	Refresh         bool  `json:"refresh,omitempty"`
}

var errGoalPolicyChanged = errors.New("automatic goal preference changed")

func decodeGoalPolicyChange(payload []byte) (goalPolicyRequest, error) {
	var change goalPolicyRequest
	d := json.NewDecoder(bytes.NewReader(payload))
	d.DisallowUnknownFields()
	var fields struct {
		Refresh json.RawMessage `json:"refresh"`
	}
	_ = json.Unmarshal(payload, &fields)
	refresh := bytes.TrimSpace(fields.Refresh)
	if len(refresh) != 0 && !bytes.Equal(refresh, []byte("true")) && !bytes.Equal(refresh, []byte("false")) ||
		d.Decode(&change) != nil || d.Decode(new(any)) != io.EOF || change.Enabled == nil ||
		change.ExpectedEnabled == nil || change.ExpectedPending == nil {
		return goalPolicyRequest{}, userstate.ErrGoalPolicyUnavailable
	}
	return change, nil
}

func (s *Server) currentGoalPolicy(summary *session.Summary) (userstate.GoalPolicy, error) {
	if summary.Archived || s.requireCodexSessionBackend(summary.Slug) != nil {
		return userstate.GoalPolicy{}, userstate.ErrGoalPolicyUnavailable
	}
	thread := summary.Codex.ThreadID
	if summary.Codex.BindingSchema >= 3 {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return userstate.GoalPolicy{}, err
		}
		current, err := store.ResolveHistoryConversation(summary.Slug, summary.Codex.ThreadID, "lead", summary.Codex.ThreadID)
		if err != nil {
			return userstate.GoalPolicy{}, err
		}
		thread = current.ThreadID
	}
	scope, err := workspacecodex.GoalPolicyScope(s.config.Workspace, summary.Slug, summary.Codex.ThreadID, thread, s.config.UserStateRoot)
	if err != nil {
		return userstate.GoalPolicy{}, err
	}
	return (userstate.GoalPolicyStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).Load(scope)
}

func (s *Server) goalPolicyAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.RawQuery != "" {
		s.writeJSON(w, 400, map[string]string{"error": "automatic goal settings do not accept query parameters"})
		return
	}
	if r.Method == http.MethodPost {
		if !s.validMutation(r) {
			s.writeJSON(w, 403, map[string]string{"error": "request origin is invalid"})
			return
		}
		payload, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if readErr != nil || rejectDuplicateCreationJSONKeys(payload) != nil {
			s.writeJSON(w, 400, map[string]string{"error": "invalid automatic goal setting"})
			return
		}
		change, decodeErr := decodeGoalPolicyChange(payload)
		if decodeErr != nil {
			s.writeJSON(w, 400, map[string]string{"error": "the automatic goal setting and its expected state are required"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		err := s.reconcileCurrentLeadInstructions(ctx, summary.Slug, summary.Codex.ThreadID, func() {}, &change)
		if err != nil {
			status, code := http.StatusConflict, "goal_policy_pending"
			if errors.Is(err, errGoalPolicyChanged) {
				code = "goal_policy_conflict"
			}
			body := map[string]any{"code": code, "error": "The automatic goal setting has not taken effect. Stop active work if needed, refresh the setting, then retry the same choice."}
			if current, readErr := s.currentGoalPolicy(summary); readErr == nil {
				body["enabled"], body["pending"] = current.Enabled, current.Pending
			}
			s.writeJSON(w, status, body)
			return
		}
	}
	p, err := s.currentGoalPolicy(summary)
	if err != nil {
		s.writeJSON(w, 503, map[string]string{"code": "goal_policy_unavailable", "error": "Automatic goal settings are unavailable."})
		return
	}
	s.writeJSON(w, 200, map[string]bool{"enabled": p.Enabled, "pending": p.Pending})
}

// applyGoalPolicyChange runs inside the existing current-lead-only runtime EX
// transaction. It checkpoints only this setting and never owns a goal journal.
func (s *Server) applyGoalPolicyChange(ctx context.Context, current codexproviders.ResolvedBinding, base codex.ThreadPolicy, change *goalPolicyRequest) error {
	if change == nil || change.Enabled == nil || change.ExpectedEnabled == nil || change.ExpectedPending == nil {
		return userstate.ErrGoalPolicyUnavailable
	}
	client, ok := s.config.Codex.(interface {
		ReconcileCurrentLeadGoalPolicy(context.Context, codexproviders.ResolvedBinding, string, codex.ThreadPolicy) error
	})
	if !ok {
		return userstate.ErrGoalPolicyUnavailable
	}
	scope, err := workspacecodex.GoalPolicyScope(s.config.Workspace, current.Key.Slug, current.Key.RootThreadID, current.ThreadID, s.config.UserStateRoot)
	if err != nil {
		return err
	}
	store := userstate.GoalPolicyStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}
	p, err := store.Load(scope)
	if err != nil {
		return err
	}
	if p.Enabled != *change.ExpectedEnabled || p.Pending != *change.ExpectedPending || p.Pending && p.Enabled != *change.Enabled {
		return errGoalPolicyChanged
	}
	if change.Refresh && p.Enabled != *change.Enabled {
		return errGoalPolicyChanged
	}
	if !change.Refresh && !p.Pending && p.Enabled == *change.Enabled {
		return nil
	}
	p.Schema, p.Enabled, p.Pending = 1, *change.Enabled, true
	if err := store.Save(p); err != nil {
		return err
	}
	if p.Enabled {
		if err := agentteams.RequireAutomaticGoalRegistration(s.config.RegistrationMarker, s.config.UserStateRoot, s.config.WorkspaceName, s.config.Workspace, s.config.HostProfile); err != nil {
			return err
		}
	}
	if err := client.ReconcileCurrentLeadGoalPolicy(ctx, current, s.config.PackageRoot, base); err != nil {
		return err
	}
	again, err := store.Load(scope)
	if err != nil || again != p {
		return userstate.ErrGoalPolicyUnavailable
	}
	afterScope, err := workspacecodex.GoalPolicyScope(s.config.Workspace, current.Key.Slug, current.Key.RootThreadID, current.ThreadID, s.config.UserStateRoot)
	if err != nil || afterScope != scope {
		return userstate.ErrGoalPolicyUnavailable
	}
	p.Pending = false
	return store.Save(p)
}

// Destination capability is independent of the selected source/member. Actual
// activation additionally requires the existing native registration cutover.
func (s *Server) codexAutomaticGoalsSupported() bool {
	data, err := os.ReadFile(filepath.Join(s.config.PackageRoot, "share/workspace-portal/runtime-contract.json"))
	if err != nil {
		return false
	}
	supported, err := session.DecodeCodexAutomaticGoals(data)
	return err == nil && supported
}
