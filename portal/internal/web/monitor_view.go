package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type monitorViewNotice struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type monitorViewSnapshot struct {
	Availability string                  `json:"availability"`
	Observation  string                  `json:"observation"`
	ObservedAt   time.Time               `json:"observedAt"`
	Notice       *monitorViewNotice      `json:"notice,omitempty"`
	Items        []monitoroperation.View `json:"items"`
}

func (s *Server) monitorViewAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Monitor viewing is read-only."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	result := monitorViewSnapshot{Availability: "unavailable", ObservedAt: time.Now().UTC(), Items: []monitoroperation.View{}}
	unavailable := func() {
		result.Items = []monitoroperation.View{}
		result.Notice = &monitorViewNotice{Code: "monitor_read_unavailable", Message: "Monitor information is unavailable. Reload the session or try again."}
		s.writeJSON(w, http.StatusOK, result)
	}
	// An observation is mandatory: a reused slug cannot inherit retained records.
	expected := r.Header.Values("X-Session-Observation")
	if len(expected) != 1 || expected[0] == "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Session identity changed. Reload the session."})
		return
	}
	identity, err := monitorViewIdentity(summary)
	if err != nil || identity != expected[0] {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Session identity changed. Reload the session."})
		return
	}
	result.Observation = identity
	kind, binding, err := s.workflowPageBackend(summary)
	if errors.Is(err, agentbackend.ErrUnsupportedBinding) {
		result.Availability = "unsupported"
		result.Notice = &monitorViewNotice{Code: "monitor_read_unsupported", Message: "Monitor viewing is not supported."}
		s.writeJSON(w, http.StatusOK, result)
		return
	}
	if err != nil {
		unavailable()
		return
	}
	store, err := monitoroperation.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		unavailable()
		return
	}
	reader := monitoroperation.ViewReader{Store: store, OwnsPoll: s.ownsMonitorViewPoll}
	if kind == agentbackend.Pi {
		err = s.readPiMonitorView(r, *binding, reader, &result)
	} else if kind == agentbackend.Codex {
		owner := monitoroperation.Owner{Slug: summary.Slug, RootThreadID: summary.Codex.ThreadID, Incarnation: identity, Socket: summary.Codex.SocketPath}
		current := s.monitorViewCurrentOwner(summary)
		reader.Native, _ = s.config.Codex.(monitoroperation.ViewNativeReader)
		result.Items, err = reader.Read(ctx, monitoroperation.ViewScope{Owner: owner, Current: current}, result.ObservedAt)
		// Current execution proof can change while cold utility probes are pending.
		after := s.monitorViewCurrentOwner(summary)
		recheckMonitorViewItems(result.Items, current, after)
	} else {
		result.Availability = "unsupported"
		result.Notice = &monitorViewNotice{Code: "monitor_read_unsupported", Message: "Monitor viewing is not supported."}
		s.writeJSON(w, http.StatusOK, result)
		return
	}
	if err != nil {
		unavailable()
		return
	}
	// Recheck retained identity and backend after every snapshot/probe, without
	// normalizing interactivity, loading a worker or reconciling delivery state.
	fresh, err := session.Find(s.config.Workspace, summary.Slug)
	if err != nil {
		unavailable()
		return
	}
	finalIdentity, err := monitorViewIdentity(fresh)
	finalKind, finalBinding, backendErr := s.workflowPageBackend(fresh)
	if err != nil || finalIdentity != identity || backendErr != nil || finalKind != kind || kind == agentbackend.Pi && (finalBinding == nil || finalBinding.SessionIncarnation != binding.SessionIncarnation || finalBinding.Revision != binding.Revision) {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Session identity changed. Reload the session."})
		return
	}
	result.Availability = "available"
	result.ObservedAt = time.Now().UTC()
	s.writeJSON(w, http.StatusOK, result)
}

func recheckMonitorViewItems(items []monitoroperation.View, before, after *monitoroperation.Owner) {
	identityCurrent := before != nil && after != nil && monitoroperation.SameLeadOwner(*before, *after)
	for i := range items {
		v := &items[i]
		if !identityCurrent {
			v.Recipient.Current, v.Effective = false, false
			v.Health.State, v.Health.Reason = "held", "The saved recipient is not currently active."
		} else if v.ExecutionOwner == "native" && (before.SocketEpoch != after.SocketEpoch || before.Provider != after.Provider) {
			// A changed launch epoch/provider invalidates native execution proof,
			// while the exact saved recipient can remain current. Direct CI uses
			// current admission and its independent source/poll evidence instead.
			v.Effective = false
			v.Health.State, v.Health.Reason = "unknown", "Live utility activity is unavailable."
		}
	}
}

func (s *Server) ownsMonitorViewPoll(id string, receipt monitoroperation.PollReceipt) bool {
	// Only an already initialized observer can prove an in-flight poll. Reading
	// this view must never initialize ciController or manufacture ownership.
	return s.monitorCI != nil && receipt.OwnerEpoch == s.monitorCIEpoch && s.monitorCI.OwnsPoll(id, receipt)
}

func monitorViewIdentity(summary *session.Summary) (string, error) {
	return session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
}

func (s *Server) monitorViewCurrentOwner(summary *session.Summary) *monitoroperation.Owner {
	if summary.Archived || summary.Terminal || s.requireMaintenanceAdmission() != nil || s.requireProviderAdmission(summary.Slug) != nil {
		return nil
	}
	native := monitoroperation.NativeAuthority{Workspace: s.config.Workspace, StateRoot: s.config.UserStateRoot, AuthorityDir: s.config.AuthorityDir, Socket: s.config.CodexSocket}
	owner, err := native.Resolve(summary.Slug)
	if err != nil || owner.Socket != s.config.CodexSocket {
		return nil
	}
	if owner.RuntimeSchema != 3 {
		// ReadState can synthesize the catalog's initial selection on absence.
		// Missing proof leaves native health unknown, not recipient identity.
		// Ordinary admission above still rejects malformed/conflicting state.
		if path, err := codexproviders.StatePath(s.config.UserStateRoot, s.config.WorkspaceName); err == nil {
			if _, err := os.Lstat(path); err == nil {
				_, state, err := s.providerState()
				if err != nil || state.BlocksSession(owner.Slug, owner.RootThreadID) {
					return nil
				}
				owner.Provider = state.Provider(owner.Slug, owner.RootThreadID)
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
	}
	// Passive recovery evidence proves execution is admitted; do not call an
	// activation, delivery Ready/Observe, activity backfill or a mutation gate.
	recovery, err := (session.RecoveryStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).Load(summary.Slug)
	if err != nil || recovery.ThreadID != owner.RootThreadID || recovery.SocketPath != owner.Socket || !recovery.Active(owner.LeadTarget(), owner.SocketEpoch) {
		return nil
	}
	return &owner
}

func (s *Server) readPiMonitorView(r *http.Request, binding session.BackendBinding, reader monitoroperation.ViewReader, result *monitorViewSnapshot) error {
	scoped, err := scopedPiConversationRequest(r, false)
	if err != nil {
		return err
	}
	ref := agentbackend.SessionRef{Workspace: binding.Workspace, Slug: binding.Slug, Incarnation: binding.SessionIncarnation}
	return s.withPiSessionRead(scoped.Context(), ref, func(current piSessionAdmission) error {
		if generation, _ := scoped.Context().Value(piExpectedGenerationKey{}).(string); generation == "" || generation != current.Authority.Generation {
			return agentbackend.ErrStaleExecution
		}
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return err
		}
		roster, err := store.LoadPi(binding.Slug)
		if errors.Is(err, os.ErrNotExist) {
			if _, err = derivedPiSolo(current); err != nil {
				return err
			}
		} else if err != nil || roster.Scope().Ref() != ref {
			return agentbackend.ErrBindingConflict
		}
		admitted := false
		for _, saved := range current.Binding.Conversations {
			candidate, err := current.Binding.Resolve(saved.Address)
			if err == nil && (candidate.Member == "lead" || s.piCurrentMemberActive(&roster, candidate.Member)) && checkExpectedPiScope(scoped.Context(), candidate) == nil {
				admitted = true
				break
			}
		}
		if !admitted {
			return agentbackend.ErrBindingConflict
		}
		lead, err := current.Binding.Resolve("lead")
		if err != nil {
			return err
		}
		piSession := monitoroperation.PiSessionRecord{Workspace: ref.Workspace, Slug: ref.Slug, Incarnation: ref.Incarnation}
		piLead := monitoroperation.PiConversationRecord{Session: piSession, Backend: string(lead.Backend), Member: lead.Member, Incarnation: lead.Incarnation, NativeID: lead.NativeID}
		result.Items, err = reader.Read(scoped.Context(), monitoroperation.ViewScope{PiSession: &piSession, PiLead: &piLead}, result.ObservedAt)
		if err != nil {
			return err
		}
		// The admission holds runtime/package ownership; repeat current generation
		// proof before releasing it. This is a passive existing runtime read.
		after, err := s.piSessionAdmissionLockedContext(scoped.Context(), ref)
		if err != nil || after.Authority.Generation != current.Authority.Generation || after.Binding.Revision != current.Binding.Revision {
			return agentbackend.ErrStaleExecution
		}
		return nil
	})
}
