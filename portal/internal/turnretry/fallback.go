package turnretry

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/providerfallback"
)

// Fallback is an intent in the existing retry ledger, not a second execution
// queue. Source and destination records have fixed identities. SourceProof is
// retained only in the source namespace; it never becomes a destination proof.
type Fallback struct {
	Version               int                        `json:"version"`
	Direction             string                     `json:"direction"`
	Phase                 string                     `json:"phase"`
	ID                    string                     `json:"id"`
	ContinuationID        string                     `json:"continuationId"`
	Key                   codexproviders.BindingKey  `json:"key"`
	Source                Scope                      `json:"source"`
	Destination           *Scope                     `json:"destination,omitempty"`
	Revision              uint64                     `json:"revision"`
	SessionPolicyRevision string                     `json:"sessionPolicyRevision"`
	Failure               Observation                `json:"failure"`
	Selection             providerfallback.Selection `json:"selection"`
	SourceProof           *Snapshot                  `json:"sourceProof,omitempty"`
	ProofDigest           string                     `json:"proofDigest"`
	SourceEpoch           uint64                     `json:"sourceEpoch"`
	DeadlineMS            int64                      `json:"deadlineMs"`
	EvidenceDigest        string                     `json:"evidenceDigest,omitempty"`
}

type FallbackPlan struct {
	Key       codexproviders.BindingKey
	Revision  uint64
	Selection providerfallback.Selection
}

func (s *State) providerFallbackDependent() bool {
	if s.Fallback != nil || s.Transitions != 0 || s.Pending != nil && s.Pending.Snapshot.Origin == "provider-fallback" {
		return true
	}
	for _, proof := range s.Snapshots {
		if proof.Origin == "provider-fallback" {
			return true
		}
	}
	return false
}

// FallbackPlanner runs inside ordinary admission, before same-route retry.
// It must validate the exact configured destination and captured effort before
// returning a plan. Provider switching is executed only after Step releases its
// admission/runtime locks, using the durable intent and existing host transaction.
type FallbackPlanner interface {
	PlanFallback(context.Context, Scope, *State, Observation) (*FallbackPlan, error)
}

func (d Decision) FallbackEligible(s *State, o Observation) bool {
	category := providerfallback.CodexCategory(o.Status, o.Code)
	if category == "" || s.Cancelled && s.Handled == o.Turn {
		return false
	}
	class := "cybersecurity"
	baseline := d.CybersecurityBaseline
	if category == providerfallback.UsageExhausted {
		class, baseline = "capacity", d.CapacityBaseline
	}
	if !d.Enabled(class) || o.Turn == baseline.Turn && !baseline.Active {
		return false
	}
	for _, v := range d.Suppressed {
		if o.Turn == v.Chain || o.Turn == v.Result || s.Chain == v.Chain {
			return false
		}
	}
	return true
}

func (s *State) PrepareFallback(plan FallbackPlan, o Observation, now time.Time, decision Decision) error {
	if s.Uncertain() || s.Pending != nil && s.Pending.ResultTurn == "" || s.Fallback != nil && s.Fallback.Direction == "source" || s.Transitions != 0 || !decision.FallbackEligible(s, o) || o.Turn == s.Handled || o.Turn == s.Baseline && !s.BaselineActive {
		return errors.New("fallback source is not eligible")
	}
	proof := s.Proof(o.Turn)
	if proof == nil || !proof.Proven || proof.Options.ReasoningEffort == "" || proof.Options.ReasoningEffort != plan.Selection.ReasoningEffort || plan.Selection.PolicyDigest == "" || plan.Key.Workspace != s.Scope.Workspace || plan.Key.Slug != s.Scope.Slug || plan.Key.RootThreadID != s.Scope.Root || plan.Key.Incarnation == "" {
		return ErrMissingProof
	}
	id, err := NewID()
	if err != nil {
		return err
	}
	continuation, err := NewID()
	if err != nil {
		return err
	}
	clock := s.Now(now)
	continuing := s.Pending != nil && s.Pending.ResultTurn == o.Turn && !s.Cancelled
	if !continuing {
		s.Chain, s.Attempt, s.Capacity = o.Turn, 0, 0
	}
	deadline := s.DeadlineMS
	if deadline == 0 {
		deadline = clock
	}
	s.Fallback = &Fallback{Version: 1, Direction: "source", Phase: "prepared", ID: id, ContinuationID: continuation, Key: plan.Key, Source: s.Scope, Revision: plan.Revision, SessionPolicyRevision: decision.Revision, Failure: o, Selection: plan.Selection, SourceProof: proof, ProofDigest: proof.Digest, SourceEpoch: s.Epoch, DeadlineMS: deadline}
	s.Handled, s.Pending, s.Transitions, s.Cancelled = o.Turn, nil, 1, false
	s.Class = "cybersecurity"
	if providerfallback.CodexCategory(o.Status, o.Code) == providerfallback.UsageExhausted {
		s.Class = "capacity"
	}
	s.Phase, s.Reason, s.DeadlineMS = "fallback", "fallback_prepared", deadline
	return nil
}

func (s *State) FallbackGuard() codexproviders.AutomaticGuard {
	if s.Fallback == nil {
		return codexproviders.AutomaticGuard{}
	}
	f := s.Fallback
	return codexproviders.AutomaticGuard{TransitionID: f.ID, FailedTurnID: f.Failure.Turn, ProofDigest: f.ProofDigest, RetryEpoch: f.SourceEpoch}
}

func (s *State) ValidateFallbackSource(guard codexproviders.AutomaticGuard) error {
	f := s.Fallback
	if f == nil || f.Direction != "source" || (f.Phase != "prepared" && f.Phase != "switching") || s.Cancelled || s.Pending != nil || s.Uncertain() || s.Phase != "fallback" || s.Transitions != 1 || s.FallbackGuard() != guard || s.Epoch != f.SourceEpoch || f.Source != s.Scope || f.SourceProof == nil || f.SourceProof.Digest != f.ProofDigest || f.SourceProof.Epoch != s.Epoch || s.Handled != f.Failure.Turn {
		return errors.New("automatic provider source changed")
	}
	return nil
}

// ValidateFallbackRecovery is receipt-only authority for a provider owner that
// has already proved this journal's exact known child. Stop may not orphan an
// accepted native effect. Epoch changes, replacement intent and every Pending
// remain fences; this predicate cannot authorize a new fork or continuation.
func (s *State) ValidateFallbackRecovery(guard codexproviders.AutomaticGuard) error {
	if s.Fallback == nil {
		return errors.New("fallback recovery source is unavailable")
	}
	copy := *s
	copy.Cancelled, copy.Phase, copy.DeadlineMS = false, "fallback", s.Fallback.DeadlineMS
	return copy.ValidateFallbackSource(guard)
}

// ReleaseFallback is saved before any destination record can become eligible.
// Repeating it with the same exact committed destination is harmless. An
// uncertain save must be reread before attempting the destination admission.
func (s *State) ReleaseFallback(destination Scope, evidence string) error {
	f := s.Fallback
	if f == nil || f.Direction != "source" || s.Cancelled || s.Pending != nil || !validDigest(evidence) || destination.Workspace != s.Scope.Workspace || destination.Slug != s.Scope.Slug || destination.Root != s.Scope.Root || destination.Socket != s.Scope.Socket || destination.Thread == s.Scope.Thread {
		return errors.New("fallback destination is unavailable")
	}
	if f.Destination != nil && (*f.Destination != destination || f.EvidenceDigest != evidence) {
		return errors.New("fallback destination changed")
	}
	f.Destination, f.EvidenceDigest, f.Phase = &destination, evidence, "released"
	s.Phase, s.Reason = "fallback", "fallback_handoff"
	return nil
}

// AdoptFallback requires a fresh destination binding/proof supplied by the
// adapter under full destination admission. No source receipt/proof is copied.
func (s *State) AdoptFallback(source State, binding Binding, proof Snapshot) error {
	f := source.Fallback
	if f == nil || f.Direction != "source" || f.Phase != "released" || f.Destination == nil || *f.Destination != s.Scope || source.Cancelled || source.Pending != nil || source.Transitions != 1 {
		return errors.New("fallback handoff is incomplete")
	}
	if s.Fallback != nil {
		if s.Fallback.ID == f.ID && s.Fallback.Direction == "destination" && s.Fallback.Source == source.Scope {
			return nil
		}
		return errors.New("destination has another fallback identity")
	}
	if s.Uncertain() {
		return errors.New("destination submission requires reconciliation")
	}
	if s.Pending != nil || s.Chain != "" || s.ManagedTurn != nil || len(s.Snapshots) != 0 || s.Cancelled || s.Boundary != "" && s.Boundary != source.Boundary || binding.Epoch != s.Epoch || proof.Epoch != s.Epoch || proof.Turn != f.Failure.Turn || !proof.Proven || proof.Provider != f.Selection.Target.Provider || proof.Options.Model != f.Selection.Target.Model || proof.Options.ReasoningEffort != f.Selection.ReasoningEffort || proof.BindingDigest != binding.Digest || proof.Origin != "provider-fallback" {
		return errors.New("destination admission changed")
	}
	if err := s.RetainProof(proof); err != nil {
		return err
	}
	copy := *f
	copy.Direction, copy.Phase, copy.SourceProof = "destination", "admitted", nil
	s.Fallback, s.Transitions, s.Boundary, s.Binding = &copy, 1, source.Boundary, &binding
	s.Enrolled, s.Baseline, s.BaselineActive, s.Handled = true, f.Failure.Turn, false, f.Failure.Turn
	s.Chain, s.Class, s.Attempt, s.Capacity, s.ClockMS = source.Chain, source.Class, source.Attempt, source.Capacity, source.ClockMS
	s.Cyber = append([]Charge{}, source.Cyber...)
	s.DeadlineMS = f.DeadlineMS
	s.Phase, s.Reason = "blocked", "fallback_continuation_held"
	if f.Selection.Continue {
		s.Pending = &Pending{ID: f.ContinuationID, Failure: f.Failure.Turn, Snapshot: proof, Action: "provider-fallback:" + f.ID + ":" + f.EvidenceDigest + ":" + proof.Digest + ":" + f.ContinuationID}
		s.Phase, s.Reason = "scheduled", ""
	}
	return nil
}

func (s *State) validateFallback() error {
	if s.Transitions > 1 || s.Transitions != 0 && s.Fallback == nil {
		return errors.New("fallback transition budget is invalid")
	}
	f := s.Fallback
	if f == nil {
		return nil
	}
	if s.Schema != Schema {
		return errors.New("fallback requires indexed retry evidence")
	}
	if !f.Selection.Valid() || f.Key.Workspace != s.Scope.Workspace || f.Key.Slug != s.Scope.Slug || f.Key.RootThreadID != s.Scope.Root || !validDigest(f.Key.Incarnation) || !codexproviders.ValidID(f.Key.Member) || f.Key.OriginalThreadID == "" {
		return errors.New("fallback selection or original worker is invalid")
	}
	if f.Version != 1 || !oneOf(f.Direction, "source", "destination") || !oneOf(f.Phase, "prepared", "switching", "released", "admitted") || !attemptIDPattern.MatchString(f.ID) || !attemptIDPattern.MatchString(f.ContinuationID) || !validDigest(f.ProofDigest) || !validDigest(f.Selection.PolicyDigest) || f.SourceEpoch == 0 || f.Failure.Turn == "" || providerfallback.CodexCategory(f.Failure.Status, f.Failure.Code) == "" || s.Transitions != 1 || f.DeadlineMS <= 0 || f.Selection.ReasoningEffort == "" || f.Selection.Target.Provider == "" || f.Selection.Target.Model == "" || f.Source.Workspace != s.Scope.Workspace || f.Source.Slug != s.Scope.Slug || f.Source.Root != s.Scope.Root || f.Source.Socket != s.Scope.Socket || f.Key.Incarnation == "" {
		return errors.New("fallback intent is invalid")
	}
	if f.Direction == "source" {
		if f.Source != s.Scope || s.Pending != nil || f.SourceProof == nil || !f.SourceProof.Proven || f.SourceProof.Version != 1 || f.SourceProof.Epoch != f.SourceEpoch || f.SourceProof.Epoch > s.Epoch || f.SourceProof.Digest != f.ProofDigest || f.SourceProof.Turn != f.Failure.Turn {
			return errors.New("fallback source proof is invalid")
		}
		digest, err := f.SourceProof.Hash()
		if err != nil || digest != f.ProofDigest {
			return ErrMissingProof
		}
	} else if f.SourceProof != nil || f.Destination == nil || *f.Destination != s.Scope || f.Phase != "admitted" {
		return errors.New("fallback destination proof is invalid")
	}
	if (f.Phase == "released" || f.Direction == "destination") && (f.Destination == nil || !validDigest(f.EvidenceDigest)) {
		return errors.New("fallback lineage is incomplete")
	}
	if f.SourceProof != nil && !reflect.DeepEqual(f.SourceProof.Options.ReasoningEffort, f.Selection.ReasoningEffort) {
		return ErrMissingProof
	}
	return nil
}
