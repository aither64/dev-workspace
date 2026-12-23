package piruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
)

type conversationRequest struct {
	Handle                 agentbackend.ExecutionHandle
	Send                   backend.SendRequest
	Settings               EffectiveSettings
	CreationID, HistoryRef string
	Bootstrap              *SubmissionRef
	Origin                 *NativeOriginRef
	Before                 *int
}
type conversationRecord struct {
	Fork                     *ForkOrigin `json:",omitempty"`
	WorkerTopology           string      `json:",omitempty"`
	Schema                   int
	CreationID               string
	Instructions             string                       `json:",omitempty"`
	Conversation             agentbackend.ConversationRef `json:",omitzero"`
	HistoryRef               string                       `json:",omitempty"`
	HistoryFile, Generation  string
	HeldReason               string
	Settings                 EffectiveSettings
	PendingSettings          *EffectiveSettings
	Loaded, Persisted        bool
	WorkerPID                int
	WorkerStart              string
	InitialSettings          EffectiveSettings
	OwnerKind                string                    `json:",omitempty"`
	Utility                  *UtilityRef               `json:",omitempty"`
	ToolPolicy               *ToolPolicyState          `json:",omitempty"`
	PendingToolPolicy        *ToolPolicyTarget         `json:",omitempty"`
	SubscriptionRequirements []SubscriptionRequirement `json:",omitempty"`
	SubscriptionInitRefused  bool                      `json:",omitempty"`
}
type conversation struct {
	mu              sync.Mutex
	activeMu        sync.Mutex
	root            string
	record          conversationRecord
	worker          worker
	receipts        *receiptEngine
	activeRef       *receiptReference
	callbackUnknown bool
	hostTools       []string
	callbackCount   int
}

func validateInstructions(value string) error {
	if len(value) > 4096 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return ErrScope
	}
	return nil
}

// A present empty key is not legacy: old strict readers reject it too. Keep
// the canonical presence rule in the owning codec, before inventory projection.
func decodeInstructions(data []byte) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return ErrScope
	}
	if raw, exists := fields["Instructions"]; exists {
		var value string
		if json.Unmarshal(raw, &value) != nil || value == "" || validateInstructions(value) != nil {
			return ErrScope
		}
	}
	return nil
}

func (record *conversationRecord) UnmarshalJSON(data []byte) error {
	type plain conversationRecord
	var value plain
	if decodeInstructions(data) != nil || strictDecode(data, &value, recordLimit) != nil {
		return ErrScope
	}
	if value.WorkerTopology != "" && value.WorkerTopology != "shared-session-v1" {
		return ErrScope
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return ErrScope
	}
	if raw, ok := fields["WorkerTopology"]; ok && (string(raw) == "null" || value.WorkerTopology == "") {
		return ErrScope
	}
	if value.Instructions != "" && ((value.Schema != 2 && value.Schema != 3) || value.OwnerKind != "" || value.Utility != nil) {
		return ErrScope
	}
	if _, present := fields["SubscriptionRequirements"]; present && len(value.SubscriptionRequirements) == 0 {
		return ErrScope
	}
	if _, present := fields["SubscriptionInitRefused"]; present {
		if !value.SubscriptionInitRefused || value.Schema != 2 || value.Conversation.Member != "lead" ||
			value.Settings.Subscription == "" || value.Loaded || value.Persisted || value.PendingToolPolicy == nil ||
			value.ToolPolicy != nil || value.OwnerKind != "" || value.Utility != nil || value.Fork != nil {
			return ErrScope
		}
	}
	if raw, present := fields["Fork"]; present && (string(raw) == "null" || value.Fork == nil) {
		return ErrScope
	}
	if (value.Schema == 3) != (value.Fork != nil) {
		return ErrScope
	}
	if value.Fork != nil && validateForkOrigin(*value.Fork) != nil {
		return ErrScope
	}
	*record = conversationRecord(value)
	return nil
}

func (request *CreateRequest) UnmarshalJSON(data []byte) error {
	type plain CreateRequest
	var value plain
	if decodeInstructions(data) != nil || strictDecode(data, &value, recordLimit) != nil {
		return ErrScope
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return ErrScope
	}
	if _, present := fields["SubscriptionRequirements"]; present && len(value.SubscriptionRequirements) == 0 {
		return ErrScope
	}
	if _, present := fields["RetryQualification"]; present && (value.RetryQualification == nil ||
		!uuidPattern.MatchString(value.RetryQualification.NativeID) || !hexPattern.MatchString(value.RetryQualification.HistoryRef)) {
		return ErrScope
	}
	*request = CreateRequest(value)
	return nil
}

func validateSettings(settings EffectiveSettings) error {
	if !ValidSubscription(settings.Provider, settings.Subscription) {
		return ErrScope
	}
	switch settings.Thinking {
	case "off", "minimal", "low", "medium", "high", "xhigh", "max":
	default:
		return ErrScope
	}
	if settings.Provider == "" || settings.Model == "" || settings.Revision == 0 || settings.PolicyRevision == "" {
		return ErrScope
	}
	for _, value := range []string{settings.Provider, settings.AccountRef, settings.Model, settings.Thinking, settings.PolicyRevision} {
		if len(value) > 4096 || !validString(value) {
			return ErrScope
		}
	}
	return nil
}

func validateSubscriptionRequirements(member string, settings EffectiveSettings, requirements []SubscriptionRequirement) error {
	if len(requirements) == 0 {
		return nil
	}
	if member != "lead" || settings.Subscription == "" || len(requirements) > MaxSubscriptionRequirements {
		return ErrScope
	}
	seen := map[SubscriptionRequirement]bool{}
	for _, requirement := range requirements {
		target := settings
		target.Model, target.Thinking = requirement.Model, requirement.Thinking
		if seen[requirement] || validateSettings(target) != nil {
			return ErrScope
		}
		seen[requirement] = true
	}
	if !seen[SubscriptionRequirement{settings.Model, settings.Thinking}] {
		return ErrScope
	}
	return nil
}

func (s *supervisor) memberRoot(ref agentbackend.ConversationRef) (string, error) {
	if err := s.verifyHandle(agentbackend.ExecutionHandle{Conversation: ref, Generation: s.ref.Generation}); err != nil {
		return "", err
	}
	return filepath.Join(s.stateRoot, "members", ref.Member, ref.Incarnation), nil
}
func (c *conversation) save() error {
	return writePrivate(filepath.Join(c.root, "conversation.json"), c.record)
}
func (s *supervisor) member(ref agentbackend.ConversationRef) (*conversation, error) {
	root, err := s.memberRoot(ref)
	if err != nil {
		return nil, err
	}
	return s.ownedConversation(root, "retained", func(record conversationRecord) error {
		return validateConversationRecord(record, ref, root)
	})
}
func (s *supervisor) ownedConversation(root, ownerKind string, validate func(conversationRecord) error) (*conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.members[root]; c != nil {
		if err := validate(c.record); err != nil {
			return nil, err
		}
		return c, nil
	}
	var record conversationRecord
	if err := readPrivate(filepath.Join(root, "conversation.json"), &record); err != nil {
		return nil, err
	}
	if err := validate(record); err != nil {
		return nil, err
	}
	c := &conversation{root: root, record: record, receipts: &receiptEngine{root: filepath.Join(root, "submissions"), ownerKind: ownerKind}}
	s.members[root] = c
	return c, nil
}

func validateConversationRecord(record conversationRecord, ref agentbackend.ConversationRef, root string) error {
	if (record.Schema != 1 && record.Schema != 2 && record.Schema != 3) || record.OwnerKind != "" || record.Utility != nil || record.Conversation != ref || !creationPattern.MatchString(record.CreationID) || record.HistoryRef != historyReference(ref) || !hexPattern.MatchString(record.Generation) {
		return ErrConflict
	}
	if validateInstructions(record.Instructions) != nil || record.Instructions != "" && record.Schema != 2 && record.Schema != 3 {
		return ErrScope
	}
	if (record.Schema == 3) != (record.Fork != nil) {
		return ErrScope
	}
	if record.Fork != nil && (validateForkOrigin(*record.Fork) != nil || record.Fork.Source.Conversation.Session == ref.Session || record.Fork.Source.Conversation.Member != ref.Member || record.Fork.Source.Conversation.NativeID == ref.NativeID || record.InitialSettings != record.Fork.Snapshot.Settings || record.Instructions != record.Fork.Snapshot.Instructions) {
		return ErrScope
	}
	if err := validateRetainedToolPolicyRecord(record); err != nil {
		return err
	}
	if err := validateSettings(record.InitialSettings); err != nil {
		return err
	}
	if err := validateSettings(record.Settings); err != nil {
		return err
	}
	if record.Settings.Subscription != record.InitialSettings.Subscription || record.Settings.Subscription != "" &&
		(record.Settings.AccountRef != record.InitialSettings.AccountRef || record.Settings.Provider != record.InitialSettings.Provider) {
		return ErrScope
	}
	if err := validateSubscriptionRequirements(ref.Member, record.InitialSettings, record.SubscriptionRequirements); err != nil {
		return err
	}
	if record.HistoryFile != "" && (filepath.Dir(record.HistoryFile) != filepath.Join(root, "history") || !filepath.IsAbs(record.HistoryFile)) {
		return ErrScope
	}
	return nil
}

func (s *supervisor) create(ctx context.Context, request CreateRequest) (ConversationState, error) {
	if validateInstructions(request.Instructions) != nil || request.Instructions != "" && request.ToolPolicy == nil {
		return ConversationState{}, ErrScope
	}
	if request.Session != s.ref.Session || !memberPattern.MatchString(request.Member) || !hexPattern.MatchString(request.Incarnation) || !creationPattern.MatchString(request.CreationID) {
		return ConversationState{}, ErrScope
	}
	if !bindingAllowed(s.config.AccountBindings, request.Settings) || s.config.DirectSubscription != (request.Settings.Subscription != "") || request.Settings.Subscription != "" && (s.directModelsPath == "" || !ValidSubscriptionAccountProof(s.config.SubscriptionAccountProof)) {
		return ConversationState{}, ErrUnavailable
	}
	if err := validateSettings(request.Settings); err != nil {
		return ConversationState{}, err
	}
	if err := validateSubscriptionRequirements(request.Member, request.Settings, request.SubscriptionRequirements); err != nil {
		return ConversationState{}, err
	}
	if request.ToolPolicy != nil && (request.ToolPolicy.Revision != 1 || ValidateToolPolicy(*request.ToolPolicy) != nil) {
		return ConversationState{}, ErrScope
	}
	canRecordRefusal := request.Member == "lead" && request.Settings.Subscription != "" && request.ToolPolicy != nil &&
		hexPattern.MatchString(s.config.SubscriptionAccountProof)
	if request.RetryQualification != nil && !canRecordRefusal {
		return ConversationState{}, ErrScope
	}
	freshPolicy := false
	root := filepath.Join(s.stateRoot, "members", request.Member, request.Incarnation)
	s.mu.Lock()
	if err := s.workflowCheck(ctx); err != nil {
		s.mu.Unlock()
		return ConversationState{}, err
	}
	var record conversationRecord
	err := readPrivate(filepath.Join(root, "conversation.json"), &record)
	if err == nil {
		if err := validateConversationRecord(record, record.Conversation, root); err != nil {
			s.mu.Unlock()
			return ConversationState{}, err
		}
		if record.Fork != nil {
			s.mu.Unlock()
			return ConversationState{}, ErrConflict
		}
		if request.RetryQualification == nil {
			if err := validateInitialToolPolicyReplay(record.Schema, record.ToolPolicy, record.PendingToolPolicy, request.ToolPolicy); err != nil {
				s.mu.Unlock()
				return ConversationState{}, err
			}
		}
		if record.CreationID != request.CreationID || record.Conversation.Session != request.Session || record.Conversation.Member != request.Member || record.Conversation.Incarnation != request.Incarnation || record.InitialSettings != request.Settings || record.Instructions != request.Instructions || !slices.Equal(record.SubscriptionRequirements, request.SubscriptionRequirements) {
			s.mu.Unlock()
			return ConversationState{}, ErrConflict
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if request.RetryQualification != nil {
			s.mu.Unlock()
			return ConversationState{}, ErrHeld
		}
		ref := agentbackend.ConversationRef{Session: request.Session, Backend: agentbackend.Pi, Member: request.Member, Incarnation: request.Incarnation, NativeID: newUUID()}
		record = conversationRecord{Schema: 1, CreationID: request.CreationID, Instructions: request.Instructions, Conversation: ref, HistoryRef: historyReference(ref), Generation: s.ref.Generation, Settings: request.Settings, InitialSettings: request.Settings, SubscriptionRequirements: slices.Clone(request.SubscriptionRequirements)}
		if request.ToolPolicy != nil {
			target := *request.ToolPolicy
			record.Schema, record.PendingToolPolicy = 2, &target
			freshPolicy = true
		}
		if err = writePrivate(filepath.Join(root, "conversation.json"), record); err != nil {
			s.mu.Unlock()
			return ConversationState{}, err
		}
	} else {
		s.mu.Unlock()
		return ConversationState{}, err
	}
	s.mu.Unlock()
	c, err := s.member(record.Conversation)
	if err != nil {
		return ConversationState{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if proof := request.RetryQualification; proof != nil {
		if err := s.workflowCheck(ctx); err != nil {
			return ConversationState{}, err
		}
		if !c.record.SubscriptionInitRefused || c.record.Loaded || proof.NativeID != c.record.Conversation.NativeID ||
			proof.HistoryRef != c.record.HistoryRef || !s.emptySubscriptionInit(c, request.ToolPolicy) {
			return ConversationState{}, ErrHeld
		}
		c.record.SubscriptionInitRefused = false
		if err := c.save(); err != nil {
			return ConversationState{}, err
		}
		freshPolicy = true
	}
	state, err := s.loadOwnedPolicy(ctx, c, freshPolicy)
	if err != errWorkerSubscriptionInitRefused || !canRecordRefusal || !freshPolicy {
		return retainedState(c, state), err
	}
	if !c.record.Loaded || !s.emptySubscriptionInit(c, request.ToolPolicy) || s.workflowCheck(ctx) != nil {
		return ConversationState{}, ErrHeld
	}
	c.record.Loaded = false
	c.record.SubscriptionInitRefused = true
	if err := c.save(); err != nil {
		return ConversationState{}, err
	}
	return retainedState(c, ownedConversationState{Generation: s.ref.Generation, State: SubscriptionInitRefusedState, Settings: c.record.Settings}), ErrSubscriptionInitRefused
}

// Called with the conversation locked. Only the exact initial policy and an
// empty native mapping can qualify. No receipt or history is removed.
func (s *supervisor) emptySubscriptionInit(c *conversation, policy *ToolPolicyTarget) bool {
	record := c.record
	if record.Generation != s.ref.Generation || record.Fork != nil || record.Persisted || record.HistoryFile != "" ||
		record.HeldReason != "" || record.PendingSettings != nil || record.Settings != record.InitialSettings ||
		record.ToolPolicy != nil || record.PendingToolPolicy == nil || !sameToolPolicy(*record.PendingToolPolicy, *policy) ||
		record.WorkerPID != 0 || record.WorkerStart != "" || record.WorkerTopology != "" || c.worker != nil {
		return false
	}
	c.activeMu.Lock()
	active := c.activeRef != nil || c.callbackCount != 0 || c.callbackUnknown
	c.activeMu.Unlock()
	if active {
		return false
	}
	if _, err := os.Lstat(filepath.Join(c.root, "input-recoveries")); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	for _, directory := range []string{c.receipts.root, filepath.Join(c.root, "history")} {
		entries, err := os.ReadDir(directory)
		if err != nil || len(entries) != 0 {
			return false
		}
	}
	return true
}

func (s *supervisor) load(ctx context.Context, handle agentbackend.ExecutionHandle) (ConversationState, error) {
	return s.loadRetainedPolicy(ctx, handle, false)
}
func (s *supervisor) loadRetainedPolicy(ctx context.Context, handle agentbackend.ExecutionHandle, freshPolicy bool) (ConversationState, error) {
	c, err := s.member(handle.Conversation)
	if err != nil {
		return ConversationState{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := s.loadOwnedPolicy(ctx, c, freshPolicy)
	return retainedState(c, state), err
}
func (s *supervisor) loadOwned(ctx context.Context, c *conversation) (ownedConversationState, error) {
	return s.loadOwnedPolicy(ctx, c, false)
}
func (s *supervisor) loadOwnedPolicy(ctx context.Context, c *conversation, freshPolicy bool) (ownedConversationState, error) {
	if c.record.WorkerTopology != "" && s.metadata.Protocol != 2 {
		return ownedConversationState{}, ErrHeld
	}

	if err := s.workflowCheck(ctx); err != nil {
		return ownedConversationState{}, err
	}
	identity := c.identity(s.ref.Generation)
	subject := identity.subject()
	if !bindingAllowed(s.config.AccountBindings, c.record.Settings) || identity.OwnerKind != "utility" && s.config.DirectSubscription != (c.record.Settings.Subscription != "") {
		return ownedConversationState{}, ErrUnavailable
	}
	if c.record.HeldReason != "" || c.record.SubscriptionInitRefused {
		return ownedConversationState{}, ErrHeld
	}
	if c.record.PendingSettings != nil {
		return ownedConversationState{}, ErrHeld
	}
	policy := c.record.ToolPolicy
	if c.record.PendingToolPolicy != nil {
		if !freshPolicy || c.record.ToolPolicy != nil || (c.record.Fork == nil && c.record.PendingToolPolicy.Revision != 1) || c.record.Loaded || c.record.Persisted || c.worker != nil {
			return ownedConversationState{}, ErrHeld
		}
		policy = c.record.PendingToolPolicy
	}
	if c.worker != nil {
		if policy != nil {
			var proof ToolPolicyProof
			if err := c.worker.Call(ctx, "tool_policy_inspect", struct{}{}, &proof); err != nil || ValidateToolPolicyProof(proof, *policy, s.ref.Generation) != nil {
				return ownedConversationState{}, ErrHeld
			}
		}
		return s.observeState(ctx, c)
	}
	if err := verifyRecoveryLoad(c.root, c.record, s.ref); err != nil {
		return ownedConversationState{}, err
	}
	held, err := c.receipts.held()
	if err != nil || held {
		return ownedConversationState{}, ErrHeld
	}
	if c.record.Loaded {
		// A crashed loaded worker may have unobserved tools. Only a never-sent
		// empty mapping with a positively gone original group can be rebuilt.
		entries, readErr := os.ReadDir(c.receipts.root)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return ownedConversationState{}, readErr
		}
		if c.record.Persisted || len(entries) != 0 || c.record.WorkerPID <= 0 || !processGroupEmpty(c.record.WorkerPID) {
			return ownedConversationState{}, ErrHeld
		}
	}
	for _, name := range []string{"agent", "history", "submissions"} {
		if err := makePrivateDirectory(filepath.Join(c.root, name)); err != nil {
			return ownedConversationState{}, err
		}
	}
	cwd, err := sessionDirectory(s.ref.Session)
	if err != nil {
		return ownedConversationState{}, err
	}
	config := workerConfig{Instructions: c.record.Instructions, Generation: s.ref.Generation, ToolPolicy: policy, NativeID: identity.nativeID(), Cwd: cwd, AgentDir: filepath.Join(c.root, "agent"), HistoryDir: filepath.Join(c.root, "history"), AuthDirectory: s.config.AuthDirectory, PiPackage: s.metadata.PiPackage, Settings: c.record.Settings, AccountBindings: s.config.AccountBindings}
	config.ModelsPath = s.modelsPath
	if c.record.Settings.Subscription != "" {
		if !s.config.DirectSubscription || s.directModelsPath == "" || !ValidSubscriptionAccountProof(s.config.SubscriptionAccountProof) {
			return ownedConversationState{}, ErrUnavailable
		}
		config.ModelsPath = s.directModelsPath
		config.SubscriptionAccountProof = s.config.SubscriptionAccountProof
	}
	if !c.record.Persisted {
		config.SubscriptionRequirements = c.record.SubscriptionRequirements
	}
	c.hostTools = s.availableHostTools(subject.Kind, policy)
	config.HostTools = append([]string{}, c.hostTools...)
	config.CallbackSubject = &subject
	config.onHostCall = func(ctx context.Context, call nativeHostCall) (HostReply, error) {
		c.activeMu.Lock()
		c.callbackCount++
		c.activeMu.Unlock()
		s.workflowChanged()
		defer func() { c.activeMu.Lock(); c.callbackCount--; c.activeMu.Unlock(); s.workflowChanged() }()
		return s.ownedHostCall(ctx, c, identity, c.hostTools, call)
	}
	if c.record.Persisted {
		config.HistoryFile = c.record.HistoryFile
		if _, err := os.Stat(config.HistoryFile); err != nil {
			return ownedConversationState{}, ErrHeld
		}
	} else if c.record.Fork != nil {
		config.Fork = &c.record.Fork.Snapshot.Native
		entries, err := os.ReadDir(c.receipts.root)
		if err != nil || len(entries) != 0 {
			return ownedConversationState{}, ErrHeld
		}
	} else {
		entries, err := os.ReadDir(c.receipts.root)
		if err != nil || len(entries) != 0 {
			return ownedConversationState{}, ErrHeld
		}
		if c.record.HistoryFile != "" {
			if _, err := os.Stat(c.record.HistoryFile); !errors.Is(err, os.ErrNotExist) {
				return ownedConversationState{}, ErrHeld
			}
		}
		config.EmptyProven = true
	}
	c.record.Loaded = true
	c.record.Generation = s.ref.Generation
	c.record.WorkerPID = 0
	c.record.WorkerStart = ""
	if err := c.save(); err != nil {
		return ownedConversationState{}, err
	}
	if err := s.workflowCheck(ctx); err != nil {
		return ownedConversationState{}, err
	}
	var w worker
	if identity.OwnerKind == "utility" {
		if s.metadata.Protocol == 2 {
			w, err = s.startShared(ctx, identity, config, s.workflowChanged)
		} else {
			w, err = startOwnedWorker(ctx, s.metadata, identity, config, s.workflowChanged)
		}
	} else {
		w, err = s.start(ctx, s.metadata, agentbackend.ExecutionHandle{Conversation: identity.Conversation, Generation: identity.Generation}, config, s.workflowChanged)
	}
	if err != nil {
		return ownedConversationState{}, err
	}
	c.activeMu.Lock()
	c.worker = w
	c.activeMu.Unlock()
	previousPolicy, previousPending := c.record.ToolPolicy, c.record.PendingToolPolicy
	if policy != nil {
		var proof ToolPolicyProof
		if err := w.Call(ctx, "tool_policy_inspect", struct{}{}, &proof); err != nil || ValidateToolPolicyProof(proof, *policy, s.ref.Generation) != nil {
			c.record.HeldReason = "initial tool policy unresolved"
			_ = c.save()
			holdConversation(c)
			return ownedConversationState{}, ErrHeld
		}
		target := *policy
		c.record.ToolPolicy, c.record.PendingToolPolicy = &target, nil
	}
	c.record.WorkerPID, c.record.WorkerStart = w.PID()
	if endpoint, ok := w.(*workerProcess); ok && endpoint.host.shared {
		c.record.WorkerTopology = "shared-session-v1"
	}
	if err := c.save(); err != nil {
		c.record.ToolPolicy, c.record.PendingToolPolicy = previousPolicy, previousPending
		c.record.HeldReason = "worker setup durable completion unresolved"
		_ = w.Call(ctx, "hold", struct{}{}, nil)
		return ownedConversationState{}, err
	}
	return s.observeState(ctx, c)
}

func (s *supervisor) state(ctx context.Context, c *conversation) (ConversationState, error) {
	state, err := s.observeState(ctx, c)
	return retainedState(c, state), err
}

// Only fields consumed by conversation mapping/state, never a transcript proof.
type conversationMetadata struct {
	nativeID, historyFile, model, provider, thinking string
	persisted, busy, held                            bool
}

// Called after acknowledged input commit with c.mu held and the same worker.
// The supervisor's frozen package selects this path, never the installed portal.
// Full state/transcript consumers retain their snapshot/display validation.
func (s *supervisor) observeInputMetadata(ctx context.Context, c *conversation) (ownedConversationState, error) {
	supported, err := s.conversationIdentityContract(s.launch.AppStorePath)
	if err != nil {
		return ownedConversationState{}, err
	}
	if !supported {
		return s.observeState(ctx, c)
	}
	if c.worker == nil {
		return ownedConversationState{}, ErrUnavailable
	}
	var proof workerIdentityProof
	if err := c.worker.Call(ctx, "identity_v1", struct{}{}, &proof); err != nil {
		return ownedConversationState{}, err
	}
	if proof.Subscription != c.record.Settings.Subscription || proof.SubscriptionAccountProof != s.config.SubscriptionAccountProof {
		return ownedConversationState{}, ErrHeld
	}
	return s.applyObservedMetadata(c, conversationMetadata{proof.NativeID, proof.HistoryFile, proof.Model, proof.Provider, proof.Thinking, proof.Persisted, proof.Busy, proof.Held})
}

func (s *supervisor) observeState(ctx context.Context, c *conversation) (ownedConversationState, error) {
	if c.worker == nil {
		return ownedConversationState{}, ErrUnavailable
	}
	var snapshot workerSnapshot
	if err := c.worker.Call(ctx, "snapshot", struct{}{}, &snapshot); err != nil {
		return ownedConversationState{}, err
	}
	return s.applyObservedMetadata(c, conversationMetadata{snapshot.NativeID, snapshot.HistoryFile, snapshot.Model, snapshot.Provider, snapshot.Thinking, snapshot.Persisted, snapshot.Busy, snapshot.Held})
}

func (s *supervisor) applyObservedMetadata(c *conversation, metadata conversationMetadata) (ownedConversationState, error) {
	if metadata.nativeID != c.identity(s.ref.Generation).nativeID() || filepath.Dir(metadata.historyFile) != filepath.Join(c.root, "history") {
		return ownedConversationState{}, ErrScope
	}
	if metadata.model != c.record.Settings.Model || metadata.provider != c.record.Settings.Provider || c.record.Settings.Subscription != "" && metadata.thinking != c.record.Settings.Thinking {
		return ownedConversationState{}, ErrScope
	}
	c.record.Settings.Thinking = metadata.thinking
	c.record.HistoryFile = metadata.historyFile
	c.record.Persisted = metadata.persisted
	if err := c.save(); err != nil {
		return ownedConversationState{}, err
	}
	state := "idle"
	if metadata.busy {
		state = "busy"
	}
	held, err := c.receipts.held()
	if err != nil {
		return ownedConversationState{}, err
	}
	c.activeMu.Lock()
	callbacks := c.callbackCount
	callbackUnknown := c.callbackUnknown
	c.activeMu.Unlock()
	if callbacks > 0 {
		state = "busy"
	}
	if metadata.held || held || callbackUnknown || c.record.HeldReason != "" || c.record.PendingToolPolicy != nil || c.record.PendingSettings != nil {
		state = "held"
	}
	return ownedConversationState{Generation: s.ref.Generation, State: state, Persisted: c.record.Persisted, Settings: c.record.Settings}, nil
}

func (s *supervisor) snapshot(ctx context.Context, handle agentbackend.ExecutionHandle, before *int) (workerSnapshot, error) {
	c, err := s.member(handle.Conversation)
	if err != nil {
		return workerSnapshot{}, err
	}
	c.mu.Lock()
	w := c.worker
	hostHeld := c.record.HeldReason != "" || c.record.PendingSettings != nil || c.record.PendingToolPolicy != nil
	c.mu.Unlock()
	if w == nil {
		return workerSnapshot{}, ErrUnavailable
	}
	var snapshot workerSnapshot
	err = w.Call(ctx, "snapshot", struct {
		Before *int `json:"before,omitempty"`
	}{before}, &snapshot)
	c.activeMu.Lock()
	snapshot.Busy = snapshot.Busy || c.callbackCount > 0
	snapshot.Held = snapshot.Held || c.callbackUnknown || hostHeld
	c.activeMu.Unlock()
	return snapshot, err
}

func (s *supervisor) transcriptSnapshot(ctx context.Context, handle agentbackend.ExecutionHandle, before *int) (transcriptSnapshot, error) {
	snapshot, err := s.snapshot(ctx, handle, before)
	if err != nil {
		return transcriptSnapshot{}, err
	}
	c, err := s.member(handle.Conversation)
	if err != nil {
		return transcriptSnapshot{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	result := transcriptSnapshot{Snapshot: snapshot, AcceptedInputs: []acceptedInputWitness{}}
	records, err := os.ReadDir(c.receipts.root)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return transcriptSnapshot{}, err
	}
	for _, file := range records {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		record, err := c.receipts.loadOwned(strings.TrimSuffix(file.Name(), ".json"))
		if err != nil {
			return transcriptSnapshot{}, err
		}
		if record.Phase != "Accepted" {
			continue
		}
		if err := s.admitReceiptGeneration(record.Generation); err != nil {
			return transcriptSnapshot{}, err
		}
		ref := record.retained().Ref
		if ref.Conversation != handle.Conversation || ref.Action != "send" {
			return transcriptSnapshot{}, ErrScope
		}
		for _, raw := range snapshot.Entries {
			var entry nativeEntry
			if json.Unmarshal(raw, &entry) == nil && entry.Type == "message" && entry.Message.Role == "user" && entry.ID == record.Witness.EntryID {
				if record.Witness.EffectiveDigest != MessageDigest(messageText(entry.Message.Content)) {
					return transcriptSnapshot{}, ErrConflict
				}
				for _, prior := range result.AcceptedInputs {
					if prior.EntryID == entry.ID {
						return transcriptSnapshot{}, ErrConflict
					}
				}
				result.AcceptedInputs = append(result.AcceptedInputs, acceptedInputWitness{entry.ID, ref.OperationID, record.Witness.EffectiveDigest})
			}
		}
	}
	return result, nil
}

func (s *supervisor) send(ctx context.Context, handle agentbackend.ExecutionHandle, request backend.SendRequest) (SubmissionStatus, error) {
	if request.Delivery != "" || strings.HasPrefix(request.ActionContext, inputDeliveryPrefix) {
		return SubmissionStatus{}, ErrScope
	}
	c, err := s.member(handle.Conversation)
	if err != nil {
		return SubmissionStatus{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	input := SendInput{Message: request.Message, ActionContext: request.ActionContext, Retry: request.Retry}
	ref := SubmissionRef{Conversation: handle.Conversation, OperationID: request.ClientUserMessageID, Action: "send"}
	ref.Digest = SubmissionDigest(ref, input, c.record.Settings)
	status, err := s.sendOwned(ctx, c, receiptReference{retained: &ref}, input)
	return status.retained(), err
}
func (s *supervisor) sendOwned(ctx context.Context, c *conversation, ref receiptReference, input SendInput) (ownedReceipt, error) {
	if err := s.checkInputAdmission(ctx, c); err != nil {
		return ownedReceipt{}, err
	}
	w := c.worker
	status, err := c.receipts.sendOwned(ctx, ref, input, c.record.Settings, s.ref.Generation, func(ctx context.Context) (nativeResult, error) {
		if err := s.workflowCheck(ctx); err != nil {
			return nativeResult{}, err
		}
		c.activeMu.Lock()
		c.activeRef = &ref
		c.activeMu.Unlock()
		var result nativeResult
		err := w.Call(ctx, "send", map[string]string{"message": input.Message, "inputOperationID": ref.id()}, &result)
		return result, err
	}, func() {
		holdCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Call(holdCtx, "hold", struct{}{}, nil)
	})
	if status.Phase == "Accepted" {
		if _, saveErr := s.observeState(ctx, c); saveErr != nil {
			return status, saveErr
		}
	}
	return status, err
}

func (s *supervisor) lookup(ref SubmissionRef) (SubmissionStatus, error) {
	c, err := s.member(ref.Conversation)
	if err != nil {
		return SubmissionStatus{}, err
	}
	return c.receipts.lookup(ref)
}

func (s *supervisor) inspectOrigin(ctx context.Context, handle agentbackend.ExecutionHandle, origin NativeOriginRef) (NativeOriginObservation, error) {
	var result NativeOriginObservation
	if err := validateNativeOrigin(origin); err != nil {
		return result, err
	}
	c, err := s.member(handle.Conversation)
	if err != nil {
		return result, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.worker == nil || c.record.Generation != handle.Generation || !c.record.Persisted {
		return result, ErrUnavailable
	}
	var observed struct {
		RootEntryID string
		Arguments   json.RawMessage
	}
	if err := c.worker.Call(ctx, "inspect_origin", origin, &observed); err != nil {
		return result, err
	}
	token, err := LinearSelectionToken(CallbackSubject{Kind: "conversation", Conversation: &handle}, observed.RootEntryID)
	if err != nil || token != origin.SelectionToken || len(observed.Arguments) > callbackLimit || !json.Valid(observed.Arguments) {
		return result, ErrScope
	}
	result = NativeOriginObservation{Handle: handle, Origin: origin, Arguments: append(json.RawMessage(nil), observed.Arguments...)}
	return result, nil
}

func (s *supervisor) configure(ctx context.Context, handle agentbackend.ExecutionHandle, settings EffectiveSettings) (SettingsResult, error) {
	c, err := s.member(handle.Conversation)
	if err != nil {
		return SettingsResult{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	result := SettingsResult{Requested: settings, Effective: c.record.Settings, Outcome: "rejected"}
	if err := s.workflowCheck(ctx); err != nil {
		return result, err
	}
	if !bindingAllowed(s.config.AccountBindings, c.record.Settings) || !bindingAllowed(s.config.AccountBindings, settings) {
		return result, ErrUnavailable
	}
	if err := validateSettings(settings); err != nil {
		return result, err
	}
	if settings.Subscription != c.record.Settings.Subscription || settings.Subscription != "" &&
		(settings.Provider != c.record.Settings.Provider || settings.AccountRef != c.record.Settings.AccountRef) {
		return result, fmt.Errorf("Pi subscription mode is bound to the original provider and account: %w", ErrHeld)
	}
	if len(c.record.SubscriptionRequirements) != 0 && !c.record.Persisted && settings != c.record.Settings {
		return result, fmt.Errorf("Pi subscription settings are frozen until the original input is verified: %w", ErrHeld)
	}
	c.activeMu.Lock()
	callbacksHeld := c.callbackUnknown || c.callbackCount != 0
	c.activeMu.Unlock()
	held, err := c.receipts.held()
	if err != nil || held || callbacksHeld || c.record.HeldReason != "" || c.record.PendingSettings != nil || c.record.PendingToolPolicy != nil || c.worker == nil {
		return result, ErrHeld
	}

	if settings != c.record.Settings && (settings.Revision != c.record.Settings.Revision+1 || ((settings.Provider != c.record.Settings.Provider) != (settings.AccountRef != c.record.Settings.AccountRef))) {
		return result, nil
	}
	var snapshot workerSnapshot
	if err := c.worker.Call(ctx, "snapshot", struct{}{}, &snapshot); err != nil {
		return result, err
	}
	if snapshot.Model != c.record.Settings.Model || snapshot.Provider != c.record.Settings.Provider || snapshot.Thinking != c.record.Settings.Thinking {
		c.record.HeldReason = "native settings diverged"
		_ = c.save()
		_ = c.worker.Call(ctx, "hold", struct{}{}, nil)
		result.Outcome = "unknown"
		return result, ErrHeld
	}
	if settings == c.record.Settings {
		return SettingsResult{Requested: settings, Effective: settings, Outcome: "applied"}, nil
	}
	if snapshot.Busy || snapshot.Held {
		return result, nil
	}

	check := func() (bool, error) { return s.unexpectedChildrenFor(c.record.WorkerPID) }
	if s.childrenCheck != nil {
		check = s.childrenCheck
	}
	if unknown, err := check(); err != nil || unknown {
		c.record.HeldReason = "unsettled worker descendants before configure"
		_ = c.save()
		_ = c.worker.Call(ctx, "hold", struct{}{}, nil)
		return result, ErrHeld
	}
	if err := s.workflowCheck(ctx); err != nil {
		return result, err
	}
	c.record.PendingSettings = &settings
	if err := c.save(); err != nil {
		return result, err
	}
	result.Outcome = "unknown"
	if err := s.workflowCheck(ctx); err != nil {
		return result, err
	}
	if err := c.worker.Call(ctx, "configure", settings, &result); err != nil {
		holdConversation(c)
		return result, err
	}
	switch result.Outcome {
	case "applied":
		effectiveExpected := settings
		if settings.Subscription == "" {
			effectiveExpected.Thinking = result.Effective.Thinking
		}
		if result.Requested != settings || result.Effective != effectiveExpected || validateSettings(result.Effective) != nil {
			holdConversation(c)
			return SettingsResult{Requested: settings, Effective: c.record.Settings, Outcome: "unknown"}, ErrHeld
		}
		c.record.Settings = result.Effective
	case "rejected":
		if result.Requested != settings || result.Effective != c.record.Settings {
			holdConversation(c)
			return SettingsResult{Requested: settings, Effective: c.record.Settings, Outcome: "unknown"}, ErrHeld
		}
	default:
		holdConversation(c)
		return result, ErrHeld
	}
	c.record.PendingSettings = nil
	if err := c.save(); err != nil {
		holdConversation(c)
		return SettingsResult{Requested: settings, Effective: result.Effective, Outcome: "unknown"}, err
	}
	return result, nil
}

func (s *supervisor) abort(ctx context.Context, handle agentbackend.ExecutionHandle) (StopResult, error) {
	if err := s.workflowCheck(ctx); err != nil {
		return StopResult{}, err
	}
	c, err := s.member(handle.Conversation)
	if err != nil {
		return StopResult{}, err
	}
	// Do not wait on the send/configure lock: an uncertain pending witness must
	// be abortable even while its original request is still waiting.
	c.activeMu.Lock()
	w := c.worker
	c.activeMu.Unlock()
	if w == nil {
		return StopResult{Outcome: "unknown"}, ErrUnavailable
	}
	var result struct{ Idle, Held bool }
	if err := w.Call(ctx, "abort", struct{}{}, &result); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	return StopResult{Outcome: "requested", Reason: "native idle does not prove descendant tool quiescence"}, nil
}

func (s *supervisor) unload(ctx context.Context, handle agentbackend.ExecutionHandle) (StopResult, error) {
	c, err := s.member(handle.Conversation)
	if err != nil {
		return StopResult{}, err
	}
	return s.unloadOwned(ctx, c)
}
func (s *supervisor) unloadOwned(ctx context.Context, c *conversation) (StopResult, error) {
	if c.record.WorkerTopology == "shared-session-v1" {
		return s.unloadShared(ctx, c)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err := s.workflowCheck(ctx); err != nil {
		return StopResult{}, err
	}
	c.activeMu.Lock()
	callbacksHeld := c.callbackUnknown || c.callbackCount != 0
	c.activeMu.Unlock()
	held, err := c.receipts.held()
	if err != nil || held || callbacksHeld || c.record.HeldReason != "" || c.record.PendingToolPolicy != nil || c.record.PendingSettings != nil {
		return StopResult{Outcome: "unknown"}, ErrHeld
	}
	if c.worker == nil {
		if !c.record.Loaded {
			return StopResult{Outcome: "stopped", VerifiedExit: true}, nil
		}
		return StopResult{Outcome: "unknown"}, ErrHeld
	}
	var snapshot workerSnapshot
	if err := c.worker.Call(ctx, "snapshot", struct{}{}, &snapshot); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	if snapshot.Busy || snapshot.Held {
		return StopResult{Outcome: "rejected"}, ErrHeld
	}
	check := func() (bool, error) { return s.unexpectedChildrenFor(c.record.WorkerPID) }
	if s.childrenCheck != nil {
		check = s.childrenCheck
	}
	if unknown, err := check(); err != nil || unknown {
		c.record.HeldReason = "unattributed session descendant"
		_ = c.save()
		_ = c.worker.Call(ctx, "hold", struct{}{}, nil)
		return StopResult{Outcome: "unknown", Reason: "unattributed session descendant"}, ErrHeld
	}
	if _, err := s.observeState(ctx, c); err != nil {
		return StopResult{}, err
	}
	if err := c.worker.Call(ctx, "unload", struct{}{}, nil); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	if err := c.worker.Wait(ctx); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	pid, _ := c.worker.PID()
	if !processGroupEmpty(pid) {
		c.record.HeldReason = "worker group survivors"
		_ = c.save()
		return StopResult{Outcome: "unknown", Reason: c.record.HeldReason}, ErrHeld
	}
	if unknown, err := check(); err != nil || unknown {
		c.record.HeldReason = "unattributed session descendant after worker exit"
		_ = c.save()
		return StopResult{Outcome: "unknown", Reason: c.record.HeldReason}, ErrHeld
	}
	c.activeMu.Lock()
	c.worker = nil
	c.activeMu.Unlock()
	c.record.Loaded = false
	if err := c.save(); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	return StopResult{Outcome: "stopped", VerifiedExit: true}, nil
}

func (s *supervisor) verifyCreation(ctx context.Context, request conversationRequest) (CreationProof, error) {
	c, err := s.member(request.Handle.Conversation)
	if err != nil {
		return CreationProof{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.record.Fork != nil {
		return CreationProof{}, ErrScope
	}
	proof := CreationProof{Conversation: c.record.Conversation, Generation: s.ref.Generation, CreationID: c.record.CreationID, HistoryRef: c.record.HistoryRef}
	if request.CreationID != proof.CreationID || request.HistoryRef != proof.HistoryRef || c.worker == nil || c.record.Generation != request.Handle.Generation {
		return proof, ErrScope
	}
	if c.record.Settings.Subscription != "" {
		identity, err := s.identityProofLocked(ctx, c)
		if err != nil || identity.Held {
			return proof, ErrHeld
		}
		proof.InstructionsDigest = identity.InstructionsDigest
	} else if c.record.Instructions != "" {
		var snapshot workerSnapshot
		if err := c.worker.Call(ctx, "snapshot", struct{}{}, &snapshot); err != nil || snapshot.InstructionsDigest != instructionsDigest(c.record.Instructions) {
			return proof, ErrHeld
		}
		proof.InstructionsDigest = snapshot.InstructionsDigest
	}
	if request.Bootstrap == nil {
		entries, err := os.ReadDir(c.receipts.root)
		if err != nil || len(entries) != 0 || c.record.Persisted {
			return proof, ErrHeld
		}
		if _, err := os.Stat(c.record.HistoryFile); !errors.Is(err, os.ErrNotExist) {
			return proof, ErrHeld
		}
		return proof, nil
	}
	if request.Bootstrap.Conversation != proof.Conversation {
		return proof, ErrScope
	}
	status, err := c.receipts.lookup(*request.Bootstrap)
	if err != nil {
		return proof, err
	}
	if status.Phase != "Accepted" || status.Witness == nil {
		return proof, ErrHeld
	}
	var verified struct{ Verified bool }
	if err := c.worker.Call(ctx, "verify_history", struct {
		Witness *NativeWitness
		Message string
	}{status.Witness, status.Input.Message}, &verified); err != nil || !verified.Verified {
		return proof, ErrHeld
	}
	proof.Persisted = true
	proof.Bootstrap = &status
	return proof, nil
}

func holdConversation(c *conversation) {
	if c.worker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.worker.Call(ctx, "hold", struct{}{}, nil)
}

func validateUtilityRecord(record conversationRecord, ref UtilityRef, root string) error {
	if record.Instructions != "" {
		return ErrScope
	}
	if record.Fork != nil || record.Schema != 2 || record.OwnerKind != "utility" || record.Utility == nil || *record.Utility != ref || record.Conversation != (agentbackend.ConversationRef{}) || record.HistoryRef != "" || record.ToolPolicy != nil || record.PendingToolPolicy != nil || validateUtility(ref, true) != nil || !operationPattern.MatchString(record.CreationID) || !hexPattern.MatchString(record.Generation) {
		return ErrConflict
	}
	if validateSettings(record.Settings) != nil || validateSettings(record.InitialSettings) != nil {
		return ErrScope
	}
	if record.HistoryFile != "" && (filepath.Dir(record.HistoryFile) != filepath.Join(root, "history") || !filepath.IsAbs(record.HistoryFile)) {
		return ErrScope
	}
	return nil
}

func validateRetainedToolPolicyRecord(record conversationRecord) error {
	if record.Schema == 1 && (record.ToolPolicy != nil || record.PendingToolPolicy != nil) {
		return ErrConflict
	}
	for _, target := range []*ToolPolicyTarget{record.ToolPolicy, record.PendingToolPolicy} {
		if target != nil && ValidateToolPolicy(*target) != nil {
			return ErrConflict
		}
	}
	if record.PendingToolPolicy != nil {
		if record.ToolPolicy == nil {
			if record.Fork == nil && record.PendingToolPolicy.Revision != 1 {
				return ErrConflict
			}
		} else if record.ToolPolicy.Revision == MaxToolPolicyRevision || record.PendingToolPolicy.Revision != record.ToolPolicy.Revision+1 || !slices.Equal(record.ToolPolicy.RegisteredCeiling, record.PendingToolPolicy.RegisteredCeiling) {
			return ErrConflict
		}
	}
	return nil
}

func (s *supervisor) checkInputAdmission(ctx context.Context, c *conversation) error {
	if err := s.workflowCheck(ctx); err != nil {
		return err
	}
	if c.record.HeldReason != "" {
		return ErrHeld
	}
	c.activeMu.Lock()
	callbackUnknown := c.callbackUnknown
	c.activeMu.Unlock()
	if callbackUnknown {
		return ErrHeld
	}
	s.callbackMu.Lock()
	attachment := s.attachment
	toolsReady := len(c.hostTools) == 0
	if attachment != nil {
		toolsReady = true
		for _, name := range c.hostTools {
			if !slices.Contains(attachment.tools, name) {
				toolsReady = false
			}
		}
	}
	s.callbackMu.Unlock()
	if !toolsReady {
		return ErrUnavailable
	}
	if c.worker == nil || c.record.PendingSettings != nil || c.record.PendingToolPolicy != nil {
		return ErrUnavailable
	}
	if c.record.Settings.Subscription != "" {
		if !ValidSubscriptionAccountProof(s.config.SubscriptionAccountProof) {
			return ErrHeld
		}
		proof, err := s.identityProofLocked(ctx, c)
		if err != nil || proof.Held {
			return ErrHeld
		}
	}
	if c.record.ToolPolicy != nil {
		var proof ToolPolicyProof
		if err := c.worker.Call(ctx, "tool_policy_inspect", struct{}{}, &proof); err != nil || ValidateToolPolicyProof(proof, *c.record.ToolPolicy, s.ref.Generation) != nil {
			return ErrHeld
		}
	}
	return nil
}

// Caller holds the host fence and target.mu. Fork refuses busy siblings
// promptly; it neither aborts them nor waits while blocking their continuation.
func (s *supervisor) sharedQuiescentLocked(ctx context.Context, target *conversation, fork bool) error {
	s.mu.Lock()
	members := make([]*conversation, 0, len(s.members))
	for _, c := range s.members {
		members = append(members, c)
	}
	s.mu.Unlock()
	for _, c := range members {
		if c != target {
			if fork {
				if !c.mu.TryLock() {
					return ErrHeld
				}
			} else {
				c.mu.Lock()
			}
		}
		w := c.worker
		held, readErr := c.receipts.held()
		c.activeMu.Lock()
		callbacks := c.callbackUnknown || c.callbackCount != 0
		c.activeMu.Unlock()
		bad := readErr != nil || held || callbacks || c.record.HeldReason != "" || c.record.PendingSettings != nil || c.record.PendingToolPolicy != nil || c.record.Loaded && w == nil
		if w != nil {
			var snapshot workerSnapshot
			if e := w.Call(ctx, "snapshot", struct{}{}, &snapshot); e != nil || snapshot.Busy || snapshot.Held {
				bad = true
			}
			if fork {
				if snapshot.NativeID != c.identity(s.ref.Generation).nativeID() || snapshot.Model != c.record.Settings.Model || snapshot.Provider != c.record.Settings.Provider || snapshot.Thinking != c.record.Settings.Thinking || snapshot.InstructionsDigest != instructionsDigest(c.record.Instructions) {
					bad = true
				}
				var state struct {
					Idle bool `json:"idle"`
				}
				if e := w.Call(ctx, "fork_quiescent_v1", struct{}{}, &state); e != nil || !state.Idle {
					bad = true
				}
			}
		}
		if c != target {
			c.mu.Unlock()
		}
		if bad {
			return ErrHeld
		}
	}
	return nil
}

// Detach is member disposal, never physical-exit evidence. The short admission
// fence spans quiescence/disposal only; ordinary member calls hold no host mutex.
func (s *supervisor) unloadShared(ctx context.Context, target *conversation) (StopResult, error) {
	ctx, release, err := s.hostAdmission.detach(ctx)
	if err != nil {
		return StopResult{Outcome: "rejected"}, err
	}
	defer release()
	target.mu.Lock()
	defer target.mu.Unlock()
	if target.worker == nil {
		if !target.record.Loaded {
			return StopResult{Outcome: "detached", VerifiedDetach: true}, nil
		}
		return StopResult{Outcome: "unknown"}, ErrHeld
	}
	endpoint, ok := target.worker.(*workerProcess)
	if !ok || !endpoint.host.shared {
		return StopResult{}, ErrHeld
	}
	if err = s.workflowCheck(ctx); err != nil {
		return StopResult{}, err
	}
	if err := s.sharedQuiescentLocked(ctx, target, false); err != nil {
		return StopResult{Outcome: "rejected"}, err
	}
	check := func() (bool, error) { return s.unexpectedChildrenFor(target.record.WorkerPID) }
	if s.childrenCheck != nil {
		check = s.childrenCheck
	}
	if unknown, e := check(); e != nil || unknown {
		return StopResult{Outcome: "unknown"}, ErrHeld
	}
	if _, err = s.observeState(ctx, target); err != nil {
		return StopResult{}, err
	}
	if err = target.worker.Call(ctx, "unload", struct{}{}, nil); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	endpoint.host.mu.Lock()
	last := len(endpoint.host.endpoints) == 0
	endpoint.host.mu.Unlock()
	if last {
		if err = target.worker.Wait(ctx); err != nil {
			return StopResult{Outcome: "unknown"}, err
		}
		pid, _ := target.worker.PID()
		if !processGroupEmpty(pid) {
			return StopResult{Outcome: "unknown"}, ErrHeld
		}
	}
	if unknown, e := check(); e != nil || unknown {
		target.record.HeldReason = "shared detach descendant proof unavailable"
		_ = target.save()
		return StopResult{Outcome: "unknown"}, ErrHeld
	}
	target.activeMu.Lock()
	target.worker = nil
	target.activeMu.Unlock()
	target.record.Loaded = false
	if err = target.save(); err != nil {
		return StopResult{Outcome: "unknown"}, err
	}
	if last {
		return StopResult{Outcome: "stopped", VerifiedExit: true}, nil
	}
	return StopResult{Outcome: "detached", VerifiedDetach: true}, nil
}

// ReadMemberAdmission observes the original mapping/receipt only. It grants no
// current generation or readiness; publication must still VerifyCreation.
func (m *Manager) ReadMemberAdmission(ctx context.Context, ref agentbackend.ConversationRef, creationID, inputID string) (ConversationState, SubmissionStatus, error) {
	if err := ctx.Err(); err != nil {
		return ConversationState{}, SubmissionStatus{}, err
	}
	if ref.Backend != agentbackend.Pi || !memberPattern.MatchString(ref.Member) || !hexPattern.MatchString(ref.Incarnation) || !creationPattern.MatchString(creationID) || !operationPattern.MatchString(inputID) {
		return ConversationState{}, SubmissionStatus{}, ErrScope
	}
	directory, err := stateDirectory(m.config.UserStateRoot, ref.Session)
	if err != nil {
		return ConversationState{}, SubmissionStatus{}, err
	}
	root := filepath.Join(directory, "members", ref.Member, ref.Incarnation)
	var record conversationRecord
	if err = readPrivate(filepath.Join(root, "conversation.json"), &record); err != nil {
		return ConversationState{}, SubmissionStatus{}, err
	}
	actual := record.Conversation
	if actual.Session != ref.Session || actual.Backend != ref.Backend || actual.Member != ref.Member || actual.Incarnation != ref.Incarnation || ref.NativeID != "" && ref.NativeID != actual.NativeID || record.CreationID != creationID {
		return ConversationState{}, SubmissionStatus{}, ErrScope
	}
	if err = validateConversationRecord(record, actual, root); err != nil {
		return ConversationState{}, SubmissionStatus{}, err
	}
	if err = validateHandle(agentbackend.ExecutionHandle{Conversation: actual, Generation: record.Generation}); err != nil {
		return ConversationState{}, SubmissionStatus{}, err
	}
	state := ConversationState{Conversation: actual, Generation: record.Generation, State: "retained", HistoryRef: record.HistoryRef, Persisted: record.Persisted, Settings: record.Settings}
	receipt, err := (&receiptEngine{root: filepath.Join(root, "submissions")}).load(inputID)
	if err != nil {
		return state, SubmissionStatus{}, err
	}
	if receipt.Ref.Conversation != actual || receipt.Ref.OperationID != inputID || receipt.Ref.Action != "send" {
		return state, SubmissionStatus{}, ErrScope
	}
	if receipt.Phase == "prepared" || receipt.Phase == "dispatching" {
		receipt.Phase = "Unknown"
	}
	return state, receipt, ctx.Err()
}
