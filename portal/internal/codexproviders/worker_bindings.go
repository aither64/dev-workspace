package codexproviders

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
)

// WorkerSelection retains the complete original identity, including incarnation.
// An address reused by a replacement worker must never acquire this selection.
type WorkerSelection struct {
	Key      BindingKey `json:"key"`
	Provider string     `json:"provider"`
}

type AutomaticGuard struct {
	TransitionID string `json:"transitionId"`
	FailedTurnID string `json:"failedTurnId"`
	ProofDigest  string `json:"proofDigest"`
	RetryEpoch   uint64 `json:"retryEpoch"`
}

func (r RequestReceipt) MarshalJSON() ([]byte, error) {
	type wire RequestReceipt
	if r.Worker == nil {
		return json.Marshal(wire(r))
	}
	return json.Marshal(struct {
		wire
		ExpectedRevision uint64 `json:"expectedRevision"`
	}{wire(r), r.ExpectedRevision})
}

func WorkerSelectionID(key BindingKey) string {
	data, _ := json.Marshal(key)
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func IsForkStrategy(strategy string) bool { return strategy == "fork-v1" || strategy == "fork-v2" }
func forkFormat(strategy string) int {
	if strategy == "fork-v2" {
		return 2
	}
	return 1
}

func validateWorkerIntent(o Operation, root string) error {
	if o.Worker == nil {
		if o.ExpectedRevision != 0 || o.Model != "" || o.ReasoningEffort != "" || o.SourceModel != "" || o.SourceReasoningEffort != "" || o.Automatic != nil {
			return errors.New("worker intent has no original worker")
		}
		return nil
	}
	if !validBindingKey(*o.Worker) || o.Worker.Workspace != root || o.Worker.Slug != o.Session || !threadIdentity(o.SourceModel) || !threadIdentity(o.SourceReasoningEffort) || o.Model != "" && !threadIdentity(o.Model) || o.ReasoningEffort != "" && !threadIdentity(o.ReasoningEffort) {
		return errors.New("invalid worker settings intent")
	}
	if g := o.Automatic; g != nil {
		if g.TransitionID != o.ID || !threadIdentity(g.FailedTurnID) || !digestID.MatchString(g.ProofDigest) || g.RetryEpoch == 0 || o.Model == "" || o.ReasoningEffort != o.SourceReasoningEffort {
			return errors.New("invalid automatic provider guard")
		}
	}
	return nil
}

func (s State) WorkerOverride(key BindingKey) (string, bool) {
	selection, ok := s.Workers[WorkerSelectionID(key)]
	return selection.Provider, ok && selection.Key == key
}

func (s State) WorkerProvider(key BindingKey) string {
	if provider, ok := s.WorkerOverride(key); ok {
		return provider
	}
	return s.Provider(key.Slug, key.RootThreadID)
}

func validateWorkerSelections(s State, catalog Catalog) error {
	if s.Schema != 4 {
		if s.Workers != nil {
			return errors.New("legacy state has worker selections")
		}
		return nil
	}
	if s.Workers == nil || len(s.Workers) > 65536 {
		return errors.New("invalid worker selection map")
	}
	for id, w := range s.Workers {
		if !validBindingKey(w.Key) || w.Key.Workspace != s.Root || id != WorkerSelectionID(w.Key) {
			return errors.New("worker selection identity changed")
		}
		if _, _, exists, err := s.binding(w.Key); err != nil || !exists {
			return errors.New("worker selection binding missing")
		}
		if _, err := catalog.Find(w.Provider); err != nil {
			return err
		}
	}
	return nil
}

// prepareWorkerBindingCommit extends the existing sealed commit, with evidence
// only for actual forks. Complete origins are reserved before this boundary.
func (s State) prepareWorkerBindingCommit(commit BindingCommit, catalog Catalog) (State, error) {
	fail := func() (State, error) { return State{}, errors.New("worker binding commit preconditions changed") }
	if ValidateBindings(s, catalog) != nil || s.Schema != 4 || commit.ExpectedRevision != s.BindingRevision || s.BindingRevision == math.MaxUint64 || len(commit.Participants) == 0 || len(commit.Participants) != len(commit.Updates) {
		return fail()
	}
	sel := commit.Selection
	if _, err := catalog.Find(sel.Provider); err != nil {
		return fail()
	}
	switch sel.Scope {
	case "worker":
		if sel.Worker == nil || sel.Session != sel.Worker.Slug || len(commit.Participants) != 1 || commit.Participants[0].Key != *sel.Worker || sel.Inherit && sel.Provider != s.Provider(sel.Worker.Slug, sel.Worker.RootThreadID) {
			return fail()
		}
	case "session":
		if sel.Worker != nil || !ValidID(sel.Session) || sel.Inherit && sel.Provider != s.Active {
			return fail()
		}
	case "workspace":
		if sel.Worker != nil || sel.Session != "" || sel.Inherit {
			return fail()
		}
	default:
		return fail()
	}
	current := map[BindingKey]ResolvedBinding{}
	updates := map[BindingKey]BindingUpdate{}
	for _, p := range commit.Participants {
		if _, exists := current[p.Key]; exists {
			return fail()
		}
		r, err := s.ResolveCurrent(p)
		if err != nil || sel.Scope != "workspace" && p.Key.Slug != sel.Session {
			return fail()
		}
		if sel.Scope == "workspace" {
			if explicit, ok := s.Sessions[p.Key.Slug]; ok && explicit.RootThreadID == p.Key.RootThreadID {
				return fail()
			}
			if _, ok := s.WorkerOverride(p.Key); ok {
				return fail()
			}
		}
		current[p.Key] = r
	}
	changed := 0
	for _, u := range commit.Updates {
		r, ok := current[u.Key]
		if !ok || updates[u.Key].ThreadID != "" || !threadIdentity(u.ThreadID) || u.Provider != sel.Provider || u.ThreadID == r.ThreadID && u.Provider != r.Provider {
			return fail()
		}
		if u.ThreadID != r.ThreadID {
			changed++
		}
		updates[u.Key] = u
	}
	data, err := json.Marshal(s)
	if err != nil {
		return fail()
	}
	var candidate State
	if json.Unmarshal(data, &candidate) != nil {
		return fail()
	}
	if s.Receipts != nil && candidate.Receipts == nil {
		candidate.Receipts = map[string]RequestReceipt{}
	}
	if s.Sessions != nil && candidate.Sessions == nil {
		candidate.Sessions = map[string]Selection{}
	}
	switch sel.Scope {
	case "worker":
		id := WorkerSelectionID(*sel.Worker)
		if sel.Inherit {
			delete(candidate.Workers, id)
		} else {
			candidate.Workers[id] = WorkerSelection{*sel.Worker, sel.Provider}
		}
	case "session":
		if sel.Inherit {
			delete(candidate.Sessions, sel.Session)
		} else {
			if candidate.Sessions == nil {
				candidate.Sessions = map[string]Selection{}
			}
			candidate.Sessions[sel.Session] = Selection{Provider: sel.Provider, RootThreadID: commit.Participants[0].Key.RootThreadID}
		}
		for id, w := range candidate.Workers {
			if w.Key.Slug == sel.Session && w.Key.RootThreadID == commit.Participants[0].Key.RootThreadID {
				delete(candidate.Workers, id)
			}
		}
	case "workspace":
		candidate.Active = sel.Provider
	}
	candidate.BindingRevision++
	for _, p := range commit.Participants {
		b := candidate.Bindings[p.Key.Slug]
		b.Revision = candidate.BindingRevision
		candidate.Bindings[p.Key.Slug] = b
	}
	if changed == 0 {
		if len(commit.Evidence) != 0 {
			var declaration struct {
				OperationID string `json:"operationId"`
			}
			if json.Unmarshal(commit.Evidence, &declaration) != nil {
				return fail()
			}
			sum := sha256.Sum256(commit.Evidence)
			e, err := candidate.decodeEvidence(commit.Evidence, declaration.OperationID, hex.EncodeToString(sum[:]))
			if err != nil || e.Schema != 2 || len(e.Participants) != 0 || e.PreviousBindingRevision != s.BindingRevision || e.CommittedBindingRevision != candidate.BindingRevision {
				return fail()
			}
		}
	} else {
		var declaration struct {
			OperationID string `json:"operationId"`
		}
		if json.Unmarshal(commit.Evidence, &declaration) != nil {
			return fail()
		}
		sum := sha256.Sum256(commit.Evidence)
		digest := hex.EncodeToString(sum[:])
		e, err := candidate.decodeEvidence(commit.Evidence, declaration.OperationID, digest)
		if err != nil || e.PreviousBindingRevision != s.BindingRevision || len(e.Participants) != changed {
			return fail()
		}
		seen := map[BindingKey]bool{}
		for _, p := range e.Participants {
			r, ok := current[p.Key]
			u := updates[p.Key]
			prior := s.Bindings[p.Key.Slug].Conversations[p.Key.OriginalThreadID]
			if !ok || seen[p.Key] || u.ThreadID == r.ThreadID || p.OldThreadID != r.ThreadID || p.NewThreadID != u.ThreadID || p.OldProvider != r.Provider || p.NewProvider != u.Provider || p.PreviousOperationID != prior.OperationID || p.PreviousEvidenceDigest != prior.EvidenceDigest {
				return fail()
			}
			seen[p.Key] = true
			b := candidate.Bindings[p.Key.Slug]
			b.Conversations[p.Key.OriginalThreadID] = ConversationBinding{p.Key.Member, u.ThreadID, u.Provider, e.OperationID, digest}
			candidate.Bindings[p.Key.Slug] = b
		}
	}
	if ValidateBindings(candidate, catalog) != nil {
		return fail()
	}
	return candidate, nil
}
