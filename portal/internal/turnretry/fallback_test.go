package turnretry

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/providerfallback"
)

func fallbackFixture(t *testing.T, effort, code string) (State, FallbackPlan, Observation, Decision) {
	t.Helper()
	s := New(fixtureScope())
	s.Boundary = "tracking-incarnation"
	s.Enroll(Observation{})
	p := proof("failed")
	p.Options.ReasoningEffort = effort
	p.Digest, _ = p.Hash()
	if err := s.RetainProof(p); err != nil {
		t.Fatal(err)
	}
	key := codexproviders.BindingKey{Workspace: s.Scope.Workspace, Slug: s.Scope.Slug, Incarnation: hash("tmux"), RootThreadID: s.Scope.Root, Member: "lead", OriginalThreadID: s.Scope.Thread}
	plan := FallbackPlan{Key: key, Revision: 7, Selection: providerfallback.Selection{PolicyDigest: hash("policy"), RuleID: "blue", Target: providerfallback.Target{Provider: "openai", Model: "gpt-daybreak-blue-latest"}, ReasoningEffort: effort, Continue: true}}
	return s, plan, Observation{"failed", "failed", code}, Decision{Revision: "session-policy", Capacity: true, Cybersecurity: true}
}

func destinationProof(s State, source State) (Binding, Snapshot) {
	f := source.Fallback
	b := Binding{Epoch: s.Epoch, SocketIdentity: "generation", Provider: f.Selection.Target.Provider, CommonInstructions: "unchanged"}
	b.Digest, _ = b.Hash()
	p := proof(f.Failure.Turn)
	p.ID = "fallback-proof:" + f.ID
	p.Origin = "provider-fallback"
	p.Provider = b.Provider
	p.BindingDigest = b.Digest
	p.SocketIdentity = b.SocketIdentity
	p.CommonInstructions = b.CommonInstructions
	p.Options.Model, p.Options.ReasoningEffort = f.Selection.Target.Model, f.Selection.ReasoningEffort
	p.Digest, _ = p.Hash()
	return b, p
}

func TestFallbackDurableHandoffAndUncertainContinuation(t *testing.T) {
	for _, effort := range []string{"low", "high", "xhigh"} {
		t.Run(effort, func(t *testing.T) {
			ctx := context.Background()
			now := time.Unix(1000, 0)
			s, plan, o, decision := fallbackFixture(t, effort, "cyberPolicy")
			s.Cyber = []Charge{{ID: "10000000-0000-4000-8000-000000000001", AtMS: now.UnixMilli(), Accepted: true}}
			if err := s.PrepareFallback(plan, o, now, decision); err != nil {
				t.Fatal(err)
			}
			guard := s.FallbackGuard()
			id, continuation, deadline := s.Fallback.ID, s.Fallback.ContinuationID, s.DeadlineMS
			store := Store{Root: t.TempDir(), Workspace: s.Scope.Workspace}
			tx, err := store.Lock(ctx, s.Scope)
			if err != nil {
				t.Fatal(err)
			}
			s.evidence = tx.State.evidence
			tx.State = s
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
			tx.Close()
			loaded, err := store.Load(s.Scope)
			if err != nil || loaded.ValidateFallbackSource(guard) != nil {
				t.Fatal("prepare/restart", err)
			}
			if err := loaded.PrepareFallback(plan, o, now.Add(time.Hour), decision); err == nil {
				t.Fatal("repeat charged another transition")
			}
			dstScope := s.Scope
			dstScope.Thread = "committed-child"
			dst := New(dstScope)
			binding, proof := destinationProof(dst, loaded)
			if err := dst.AdoptFallback(loaded, binding, proof); err == nil {
				t.Fatal("destination admitted before source release")
			}
			tx, _ = store.Lock(ctx, s.Scope)
			if err := tx.State.ReleaseFallback(dstScope, hash("sealed-evidence")); err != nil {
				t.Fatal(err)
			}
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
			tx.Close()
			loaded, err = store.Load(s.Scope)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.ValidateFallbackSource(guard) == nil || loaded.Pending != nil {
				t.Fatal("released source could execute")
			}
			tx, err = store.Lock(ctx, dstScope)
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.State.AdoptFallback(loaded, binding, proof); err != nil {
				t.Fatal(err)
			}
			if err := tx.Save(); err != nil {
				t.Fatal(err)
			}
			tx.Close()
			dst, err = store.Load(dstScope)
			if err != nil {
				t.Fatal(err)
			}
			if dst.Fallback.ID != id || dst.Fallback.SourceProof != nil || dst.Pending.ID != continuation || dst.Pending.Snapshot.Options.ReasoningEffort != effort || dst.Chain != loaded.Chain || dst.DeadlineMS != deadline || dst.Transitions != 1 || !reflect.DeepEqual(dst.Cyber, loaded.Cyber) {
				t.Fatalf("handoff changed lineage/settings/charge: %+v", dst)
			}
			before := dst.Pending.Action
			if err := dst.AdoptFallback(loaded, binding, proof); err != nil || dst.Pending.Action != before {
				t.Fatal("repeated handoff changed tuple", err)
			}
			b := &fakeBackend{o: o, boundary: s.Boundary, never: true, unknown: true}
			controller := Controller{Store: store, Backend: b, Policy: decision, Clock: func() time.Time { return now }}
			if err := controller.Step(ctx, dstScope); err == nil {
				t.Fatal("lost acknowledgement hidden")
			}
			dst, _ = store.Load(dstScope)
			if !dst.Uncertain() || dst.Pending.ID != continuation || b.sends != 1 {
				t.Fatal("uncertain identity lost")
			}
			if err := controller.Step(ctx, dstScope); err == nil || b.sends != 1 {
				t.Fatal("unknown resubmitted")
			}
			b.accepted = "continued"
			b.unknown = false
			if err := controller.Step(ctx, dstScope); err != nil {
				t.Fatal(err)
			}
			dst, _ = store.Load(dstScope)
			if dst.Pending.ID != continuation || dst.Pending.ResultTurn != "continued" || b.sends != 1 || dst.Transitions != 1 {
				t.Fatal("recovered receipt changed lineage")
			}
		})
	}
}

func TestFallbackSourceFences(t *testing.T) {
	for _, change := range []string{"stop", "settings", "wrong-transition", "wrong-turn", "wrong-proof", "wrong-epoch", "pending"} {
		t.Run(change, func(t *testing.T) {
			s, plan, o, d := fallbackFixture(t, "high", "cyberPolicy")
			if err := s.PrepareFallback(plan, o, time.Unix(1000, 0), d); err != nil {
				t.Fatal(err)
			}
			guard := s.FallbackGuard()
			switch change {
			case "stop":
				Stop(&s)
			case "settings":
				s.InvalidateSettings(o.Turn)
			case "wrong-transition":
				guard.TransitionID = "10000000-0000-4000-8000-000000000001"
			case "wrong-turn":
				guard.FailedTurnID = "newer"
			case "wrong-proof":
				guard.ProofDigest = hash("different")
			case "wrong-epoch":
				guard.RetryEpoch++
			case "pending":
				s.Pending = &Pending{ID: s.Fallback.ContinuationID, Failure: o.Turn}
			}
			if s.ValidateFallbackSource(guard) == nil {
				t.Fatal("source fence bypassed")
			}
		})
	}
	for _, code := range []string{"cyberPolicy", "usageLimitExceeded"} {
		s, plan, o, d := fallbackFixture(t, "xhigh", code)
		d.Capacity, d.Cybersecurity = false, false
		if s.PrepareFallback(plan, o, time.Unix(1000, 0), d) == nil {
			t.Fatal("disabled policy admitted", code)
		}
	}
}

func TestFallbackKnownChildRecoveryRetainsStopAndEpochFences(t *testing.T) {
	s, plan, o, d := fallbackFixture(t, "high", "cyberPolicy")
	if err := s.PrepareFallback(plan, o, time.Unix(1000, 0), d); err != nil {
		t.Fatal(err)
	}
	guard := s.FallbackGuard()
	Stop(&s)
	if s.ValidateFallbackSource(guard) == nil || s.ValidateFallbackRecovery(guard) != nil || !s.Cancelled || s.Phase != "cancelled" || s.DeadlineMS != 0 {
		t.Fatal("known-child recovery cleared Stop or permitted new source intent")
	}
	s.Epoch++
	if s.ValidateFallbackRecovery(guard) == nil {
		t.Fatal("settings epoch change acquired recovery authority")
	}
	s.Epoch--
	s.Pending = &Pending{ID: s.Fallback.ContinuationID, Failure: o.Turn}
	if s.ValidateFallbackRecovery(guard) == nil {
		t.Fatal("pending submission acquired recovery authority")
	}
}

type fallbackPlannerFunc func(context.Context, Scope, *State, Observation) (*FallbackPlan, error)

func (f fallbackPlannerFunc) PlanFallback(ctx context.Context, scope Scope, s *State, o Observation) (*FallbackPlan, error) {
	return f(ctx, scope, s, o)
}

func TestFallbackPrecedesRetryAndUsageHasNoSameRouteRetry(t *testing.T) {
	for _, code := range []string{"cyberPolicy", "usageLimitExceeded"} {
		t.Run(code, func(t *testing.T) {
			c, b, now := controllerFixture(t)
			scope := fixtureScope()
			b.boundary = "tracking-incarnation"
			_, plan, _, _ := fallbackFixture(t, "high", code)
			calls := 0
			c.Fallback = fallbackPlannerFunc(func(context.Context, Scope, *State, Observation) (*FallbackPlan, error) { calls++; return &plan, nil })
			if err := c.Step(context.Background(), scope); err != nil {
				t.Fatal(err)
			}
			b.o = Observation{"failed", "failed", code}
			if err := c.Step(context.Background(), scope); err != nil {
				t.Fatal(err)
			}
			s, err := c.Store.Load(scope)
			if err != nil || s.Phase != "fallback" || s.Fallback == nil || s.Transitions != 1 || b.sends != 0 || calls != 1 {
				t.Fatalf("fallback admission %+v %v", s, err)
			}
			id := s.Fallback.ID
			*now = now.Add(time.Hour)
			if err := c.Step(context.Background(), scope); err != nil {
				t.Fatal(err)
			}
			s, _ = c.Store.Load(scope)
			if s.Fallback.ID != id || b.sends != 0 || calls != 1 {
				t.Fatal("duplicate switched or sent")
			}
		})
	}
	c, b, _ := controllerFixture(t)
	c.Fallback = fallbackPlannerFunc(func(context.Context, Scope, *State, Observation) (*FallbackPlan, error) { return nil, nil })
	c.Step(context.Background(), fixtureScope())
	b.o = Observation{"failed", "failed", "usageLimitExceeded"}
	if err := c.Step(context.Background(), fixtureScope()); err != nil {
		t.Fatal(err)
	}
	s, _ := c.Store.Load(fixtureScope())
	if b.sends != 0 || s.Pending != nil || s.Handled != "failed" {
		t.Fatal("usage became same-route retry")
	}
	c, b, _ = controllerFixture(t)
	c.Fallback = fallbackPlannerFunc(func(context.Context, Scope, *State, Observation) (*FallbackPlan, error) {
		return nil, errors.New("unavailable target")
	})
	c.Step(context.Background(), fixtureScope())
	b.o = Observation{"failed", "failed", "cyberPolicy"}
	if c.Step(context.Background(), fixtureScope()) == nil {
		t.Fatal("target unavailable hidden")
	}
	s, _ = c.Store.Load(fixtureScope())
	if s.Phase != "blocked" || s.Reason != "fallback_target_unavailable" || b.sends != 0 || s.Fallback != nil {
		t.Fatal("unavailable target had effects")
	}
}
