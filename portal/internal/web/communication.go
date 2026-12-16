package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

// Only activity comes from the observer. Delivery and recovery remain with the
// operational client and its existing provider, workspace and receipt policy.
type communicationClient struct {
	communication.NativeClient
	activity *activityMonitor
}

func (c communicationClient) ReadActivity(ctx context.Context, thread string) (codex.ActivitySnapshot, error) {
	var snapshot codex.ActivitySnapshot
	var err error
	if c.activity != nil {
		snapshot, err = c.activity.readFreshActivity(ctx, thread)
	} else {
		snapshot, err = c.NativeClient.ReadActivity(ctx, thread)
	}
	if err != nil {
		return codex.ActivitySnapshot{}, err
	}
	if snapshot.Stale || snapshot.ThreadID != thread {
		return codex.ActivitySnapshot{}, errors.New("recipient activity is stale or belongs to another thread")
	}
	return snapshot, nil
}

func (c communicationClient) SendAttemptedWithOptionsResumable(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	// Prefer the managed client's provider-lineage proof to its embedded SDK
	// method, which only knows one native thread's receipt namespace.
	if proof, ok := c.NativeClient.(interface {
		SendAttemptedWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (bool, error)
	}); ok {
		return proof.SendAttemptedWithOptions(ctx, thread, text, id, action, options)
	}
	proof, ok := c.NativeClient.(communication.NativeOriginalProof)
	if !ok {
		return false, errors.New("original submission proof unavailable")
	}
	return proof.SendAttemptedWithOptionsResumable(ctx, thread, text, id, action, options)
}

func (c communicationClient) IsPreparedSendWithOptions(thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	proof, ok := c.NativeClient.(communication.NativeOriginalProof)
	if !ok {
		return false, errors.New("original submission proof unavailable")
	}
	return proof.IsPreparedSendWithOptions(thread, text, id, action, options)
}

func (s *Server) communicationService(invocation ...*piPackageInvocation) (communication.Service, error) {
	client, ok := s.config.Codex.(communication.NativeClient)
	if s.config.UserStateRoot == "" || !ok && (s.config.PiCreation == nil || s.config.PiCreation.Runtime == nil) &&
		!s.snajpagentTeamPackageAvailable() {
		return communication.Service{}, errors.New("session communication is unavailable")
	}
	service, err := (communication.Native{Workspace: s.config.Workspace, StateRoot: s.config.UserStateRoot, AuthorityDir: s.config.AuthorityDir, Socket: s.config.CodexSocket, Client: communicationClient{NativeClient: client, activity: s.activity}, Admission: func(id communication.Identity) error { return s.requireProviderAdmission(id.Slug) }}).Service()
	if err == nil {
		if !ok {
			service.Transport = nil
		}
		service.ResolveEndpoint = func(slug string) (communication.EndpointRecord, error) {
			return communication.EndpointFor(s.config.Workspace, s.config.UserStateRoot, slug, false)
		}
		pi := communicationPiTransport{s}
		service.Pi = pi
		service.AuthorizeEndpoint = func(ctx context.Context, e communication.EndpointRecord) error {
			if e.Pi == nil {
				return nil
			}
			_, err := pi.current(ctx, e)
			return err
		}
		s.bindSnajpagentCommunication(&service)
	}
	if err == nil && len(invocation) == 1 && invocation[0] != nil {
		if invocation[0].file != nil {
			// Establish storage compatibility before Service.Run/Dispatch take
			// sorted runtime locks, then recheck only at Schema2Write.
			if err := invocation[0].recheck(); err != nil {
				return communication.Service{}, err
			}
		}
		service.Store.Schema2Write = invocation[0].withWrite
		s.borrowSnajpagentCommunicationLocks(&service, invocation[0])
	}
	return service, err
}

func (s *Server) communicationAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary, invocation ...*piPackageInvocation) {
	service, err := s.communicationService(invocation...)
	if err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	caller, err := communication.EndpointFor(s.config.Workspace, s.config.UserStateRoot, summary.Slug, r.Method == http.MethodGet)
	if err != nil {
		s.writeError(w, r, http.StatusConflict, err.Error())
		return
	}
	if caller.Snajpagent != nil {
		if service.Snajpagent == nil || s.checkSnajpagentTeamOperator(r.Context(), r) != nil {
			http.NotFound(w, r)
			return
		}

	}
	// The operator CLI carries native caller metadata separately from the stable
	// grant scope. Recheck it inside the service's sorted session locks too.
	callers := r.Header.Values("X-Workspace-Codex-Caller")
	if len(callers) > 1 || len(callers) == 1 && (callers[0] == "" || caller.Codex == nil) {
		s.writeError(w, r, http.StatusConflict, "Invalid communication caller.")
		return
	}
	if len(callers) == 1 {
		native := communication.Native{Workspace: s.config.Workspace, StateRoot: s.config.UserStateRoot}
		if err := native.RequireCurrentCaller(*caller.Codex, callers[0]); err != nil {
			s.writeError(w, r, http.StatusConflict, err.Error())
			return
		}
		previous := service.AuthorizeEndpoint
		service.AuthorizeEndpoint = func(ctx context.Context, endpoint communication.EndpointRecord) error {
			if endpoint.Slug() == caller.Slug() {
				if err := native.RequireCurrentCaller(*endpoint.Codex, callers[0]); err != nil {
					return err
				}
			}
			return previous(ctx, endpoint)
		}
	}
	if r.Method == http.MethodGet {
		if err := s.checkCommunicationSource(r, caller, false); err != nil {
			s.writeError(w, r, http.StatusConflict, err.Error())
			return
		}
		candidates, err := s.communicationCandidates(r, caller, service.Snajpagent != nil)
		if err != nil {
			s.writeError(w, r, http.StatusServiceUnavailable, "Sessions could not be listed.")
			return
		}
		if caller.Snajpagent != nil {
			release, err := s.holdSnajpagentCommunicationRead(r.Context(), caller)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			defer release()
			defer func() { _ = http.NewResponseController(w).Flush() }()
		}
		view, err := service.ReadEndpoint(r.Context(), caller)
		if err != nil {
			s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
			return
		}
		type presentedGrant struct {
			communication.PiGrantRecord
			DisconnectPending bool `json:"disconnectPending,omitempty"`
		}
		grants := make([]presentedGrant, 0, len(view.Grants))
		for _, grant := range view.Grants {
			grants = append(grants, presentedGrant{grant, grant.DisconnectPending()})
		}
		type presentedMessage struct {
			communication.PiMessageRecord
			HTML string `json:"html"`
		}
		messages := make([]presentedMessage, 0, len(view.Messages))
		for _, message := range view.Messages {
			messages = append(messages, presentedMessage{PiMessageRecord: message, HTML: string(s.renderTextMarkdown(message.Text))})
		}
		generation := ""
		if caller.Pi != nil {
			authority, err := session.LoadPiRuntimeAuthority(s.config.AuthorityDir, caller.Slug(), s.config.Workspace)
			if err != nil {
				s.writeError(w, r, http.StatusConflict, err.Error())
				return
			}
			generation = authority.Generation
		}
		s.writeJSON(w, http.StatusOK, map[string]any{"grants": grants, "messages": messages, "candidates": candidates, "generation": generation})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		s.writeError(w, r, http.StatusMethodNotAllowed, "Unsupported communication operation.")
		return
	}
	var request communication.Request
	if !s.decodeJSON(w, r, &request) {
		return
	}
	if receipt, ok := s.currentCreation(summary.Slug); ok && receipt.blocksSession() {
		s.writeError(w, r, http.StatusConflict, "Session initialization has not finished.")
		return
	}
	if request.Action == "allow" && strings.TrimSpace(request.Approval) == "" {
		request.Approval = "User approved this pair in the portal from " + summary.Slug
	}
	// Repeat exact source headers after sorted pair-lock acquisition.
	originalAuthorize := service.AuthorizeEndpoint
	service.AuthorizeEndpoint = func(ctx context.Context, e communication.EndpointRecord) error {
		if e.Slug() == caller.Slug() {
			if err := s.checkCommunicationSource(r, e, true); err != nil {
				return err
			}
		}
		if originalAuthorize != nil {
			return originalAuthorize(ctx, e)
		}
		return nil
	}
	if err := s.checkCommunicationSource(r, caller, true); err != nil {
		s.writeError(w, r, http.StatusConflict, err.Error())
		return
	}
	if caller.Snajpagent != nil && (request.Action == "list" || request.Action == "history") {
		release, err := s.holdSnajpagentCommunicationRead(r.Context(), caller)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer release()
		defer func() { _ = http.NewResponseController(w).Flush() }()
	}
	view, err := service.RunEndpoint(r.Context(), caller, request)
	if err != nil {
		s.writeError(w, r, http.StatusConflict, err.Error())
		return
	}
	// RunEndpoint has durably saved the request and released its pair locks.
	if request.Action == "send" || request.Action == "reply" {
		for _, message := range view.Messages {
			if message.ID == request.MessageID && message.From.Snajpagent == nil && message.To.Snajpagent == nil {
				s.wakeCommunication()
				break
			}
		}
	}
	if request.Action == "list" {
		view.Messages = nil
	}
	if request.MessageID != "" {
		messages := view.Messages[:0]
		for _, message := range view.Messages {
			if message.ID == request.MessageID {
				messages = append(messages, message)
			}
		}
		view.Messages = messages
	}
	if len(view.Messages) > 10 {
		view.Messages = view.Messages[len(view.Messages)-10:]
	}
	s.writeJSON(w, http.StatusOK, view)
}

// Managed peers receive the same current admission as an endpoint read.
// Check peers before holding the caller's runtime and Team guards.
func (s *Server) communicationCandidates(r *http.Request, caller communication.EndpointRecord, managed bool) ([]string, error) {
	ordinary, native, err := session.Discover(s.config.Workspace)
	if err != nil {
		return nil, err
	}
	candidates := []string{}
	if caller.Snajpagent == nil {
		for _, other := range ordinary {
			if other.Slug != caller.Slug() && !other.Archived && other.Creation.State != "creating" {
				if peer, err := communication.EndpointFor(s.config.Workspace, s.config.UserStateRoot, other.Slug, false); err == nil && peer.Snajpagent == nil {
					candidates = append(candidates, other.Slug)
				}
			}
		}
		return candidates, nil
	}
	if !managed || s.checkSnajpagentTeamOperator(r.Context(), r) != nil {
		return candidates, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
	defer cancel()
	if s.checkSnajpagentCommunicationCandidate(ctx, caller) != nil {
		return candidates, nil
	}
	for _, slug := range native {
		if ctx.Err() != nil {
			break
		}
		if slug == caller.Slug() {
			continue
		}
		peer, err := communication.EndpointFor(s.config.Workspace, s.config.UserStateRoot, slug, false)
		if err == nil && peer.Snajpagent != nil && s.checkSnajpagentCommunicationCandidate(ctx, peer) == nil {
			candidates = append(candidates, slug)
		}
	}
	return candidates, r.Context().Err()
}

func (s *Server) startCommunication() {
	service, err := s.communicationService()
	if err != nil {
		return
	}
	s.operationWG.Add(1)
	go func() {
		defer s.operationWG.Done()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		s.runCommunicationWorker(service, ticker.C, s.dispatchCommunication)
	}()
}

func (s *Server) wakeCommunication() {
	select {
	case s.communicationWake <- struct{}{}:
	default:
	}
}

func (s *Server) runCommunicationWorker(service communication.Service, ticks <-chan time.Time, dispatch func(context.Context, string) error) {
	next := 0
	var lastError string
	for {
		select {
		case <-s.operationContext.Done():
			return
		case <-s.communicationWake:
		case <-ticks:
		}
		ctx, cancel := context.WithTimeout(s.operationContext, 20*time.Second)
		err := runCommunicationPass(ctx, service, &next, dispatch)
		if err != nil && err.Error() != lastError {
			s.config.Logger.Printf("session communication: %v", err)
			lastError = err.Error()
		} else if err == nil {
			lastError = ""
		}
		cancel()
	}
}

func (s *Server) dispatchCommunication(ctx context.Context, id string) error {
	return s.withCurrentGenerationInvocation(func(invocation *piPackageInvocation) error {
		admitted, err := s.communicationService(invocation)
		if err != nil {
			return err
		}
		return admitted.Dispatch(ctx, id)
	})
}

func runCommunicationPass(ctx context.Context, service communication.Service, next *int, dispatch func(context.Context, string) error) error {
	ids, err := service.PendingEndpointIDs(ctx)
	if err != nil {
		return err
	}
	for count := 0; count < len(ids) && count < 16; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := ids[*next%len(ids)]
		*next++
		if err := dispatch(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// The header proves the selected CLI/browser source scope, not native origin.
// Native MCP root proof remains with its caller and is retained by the Codex
// ObservationIdentity through any forwarding/pair-lock wait.
func (s *Server) checkCommunicationSource(r *http.Request, e communication.EndpointRecord, required bool) error {
	values := r.Header.Values("X-Workspace-Conversation-Scope")
	generations := r.Header.Values("X-Workspace-Pi-Generation")
	if e.Snajpagent != nil {
		if s.checkSnajpagentTeamOperator(r.Context(), r) != nil || len(generations) != 0 || len(values) != 1 || values[0] != PiConversationScope(e.Conversation()) {
			return piruntime.ErrScope
		}
		return nil
	}
	if e.Pi == nil {
		if len(generations) != 0 || len(values) > 1 || required && len(values) != 1 {
			return piruntime.ErrScope
		}
		if len(values) == 1 && (e.Codex == nil || values[0] != e.Codex.Incarnation) {
			return piruntime.ErrScope
		}
		return nil
	}
	if len(values) != 1 || values[0] != PiConversationScope(e.Conversation()) || len(generations) > 1 || required && len(generations) != 1 {
		return piruntime.ErrScope
	}
	binding, err := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).Load(e.Slug())
	if err != nil {
		return err
	}
	authority, err := session.LoadPiRuntimeAuthority(s.config.AuthorityDir, e.Slug(), s.config.Workspace)
	if err != nil || authority.State != "ready" || authority.ValidateBinding(binding) != nil {
		return piruntime.ErrScope
	}
	lead, err := binding.Resolve("lead")
	if err != nil || lead != e.Conversation() {
		return piruntime.ErrScope
	}
	if len(generations) == 1 && generations[0] != authority.Generation {
		return piruntime.ErrScope
	}
	return nil
}
