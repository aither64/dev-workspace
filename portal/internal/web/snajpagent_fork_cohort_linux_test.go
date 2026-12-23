//go:build linux

package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

func TestSnajpagentWholeForkFullProviderPolicyObservesOncePerPass(t *testing.T) {
	s, _, receipt, spec := snajpagentCompositionFixture(t)
	receipt.Schema = snajpagentWholeForkReceiptSchema
	receipt.Request.Kind = "fork"
	receipt.Request.WholeFork = wholeForkReceiptFixture(t, true).Request.WholeFork
	receipt.Request.HostProvider = "fixture-gateway"
	preset := managedFullTeamFixture(5) // lead and seven peers
	for i := range preset.Members {
		preset.Members[i].Effort = receipt.Request.Effort
	}
	var err error
	receipt.Request.Team, err = freezeSnajpagentNewTeam(preset, nil)
	if err != nil {
		t.Fatal(err)
	}
	installed, _, ini := installedWorkerFixture(t, s, receipt.Request)
	s.config.SnajpagentNew = installed
	receipt.Snajpagent.ConfigDigest = planDigest(string(ini))

	op, host := newForkFullProofFixture(t, s, receipt, spec, preset)
	var policyDeadline time.Time
	pass := func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("provider check ran without its request deadline")
		}
		if policyDeadline.IsZero() {
			policyDeadline = deadline
		} else if deadline != policyDeadline {
			t.Fatal("a fresh cohort pass reset the provider deadline")
		}
		observation, err := observeSnajpagentForkFull(ctx, host, op.Custody)
		if err != nil {
			return err
		}
		if err := observation.verifyRoom(ctx, op.Custody, op.Roster); err != nil {
			return err
		}
		for _, member := range op.Roster.Members {
			if _, err := observation.verifyMember(ctx, op, member.Selection.Address); err != nil {
				return err
			}
		}
		return nil
	}
	started := time.Now()
	if _, err := s.authorizeInstalledSnajpagentProvider(t.Context(), receipt, pass); err != nil {
		t.Fatal(err)
	}
	if policyDeadline.Sub(started) < 60*time.Second || time.Until(policyDeadline) > 60*time.Second {
		t.Fatal("Whole Full provider work did not get its 60-second phase")
	}
	if host.inspects != 3 || host.rooms != 3 || host.members != 3*len(preset.Members) {
		t.Fatalf("three policy passes used %d host Inspect, %d Room Status and %d member Inspect calls", host.inspects, host.rooms, host.members)
	}
	// The next pass must obtain a fresh observation. A valid lead and Room
	// cannot substitute for a crossed member receipt in that pass.
	host.changed = preset.Members[len(preset.Members)-1].Address
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	policyDeadline, _ = ctx.Deadline()
	if _, err := s.authorizeInstalledSnajpagentProvider(ctx, receipt, pass); !errors.Is(err, teamruntime.ErrSnajpagentTeamHeld) {
		t.Fatalf("crossed peer passed destination policy: %v", err)
	}
	if host.inspects != 4 || host.rooms != 4 || host.members != 4*len(preset.Members) {
		t.Fatalf("drift pass used %d host Inspect, %d Room Status and %d member Inspect calls", host.inspects, host.rooms, host.members)
	}
}

func newForkFullProofFixture(t *testing.T, s *Server, receipt snajpagentCreationReceipt, spec sessionlaunch.Spec,
	preset teamruntime.Preset,
) (*SnajpagentTeamScope, *forkFullProofHost) {
	t.Helper()
	ctx := t.Context()
	host := &forkFullProofHost{snajpagentCompositionPeer: newSnajpagentCompositionPeer(),
		proofs: make(map[supervisor.WorkerRequestRef]supervisor.WorkerReceipt)}
	ref := compositionHostRequest(spec.Descriptor)
	host.current, _ = host.snajpagentCompositionPeer.Inspect(ctx, ref)
	ready, _ := host.ObserveReady(ctx, spec.Descriptor, host.current, "", spec.WorkspaceUID)
	lead := sessionlaunch.LeadCustody{Spec: spec, Host: ref, Running: host.current, Supervisor: ready, Owner: host.owner,
		Binding: session.BackendBinding{Workspace: s.config.Workspace, Slug: spec.Descriptor.Slug, Backend: snajpagentNewBackend,
			SessionIncarnation: receipt.Snajpagent.SessionIncarnation, CreationReceiptID: receipt.ReceiptID},
		Worker: supervisor.WorkerRequestRef{RequestID: spec.Worker.ID, Member: "lead"}}
	authority := t.TempDir()
	if err := os.Chmod(authority, 0700); err != nil {
		t.Fatal(err)
	}
	lock, err := session.LockRuntimeExclusive(authority, lead.Binding.Slug)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	runtime, err := lock.DuplicateForChild()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	state := t.TempDir()
	transition, err := os.OpenFile(filepath.Join(state, "transition.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transition.Close() })
	store, err := inputdelivery.CreateManaged(ctx, state, lead.Binding.Workspace, func(_ context.Context, run func() error) error { return run() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	op := &SnajpagentTeamScope{Custody: lead, store: store, transition: transition, runtime: runtime,
		config: SnajpagentTeamConfig{Scope: SnajpagentReceiptScope{Workspace: lead.Binding.Workspace, UserStateRoot: state, Slug: lead.Binding.Slug},
			AuthorityDir: authority, PackageRoot: spec.Descriptor.AppStorePath, Check: func(ctx context.Context, _ *os.File, _ bool) error { return ctx.Err() }},
		Roster: &teamruntime.SnajpagentRoster{Revision: 14, RoomIRC: &teamruntime.SnajpagentIRCRoom{
			State: "enabled", RosterRevision: 14, SupervisorSHA256: inputdelivery.Digest(ready.WorkerHost()), Generation: strings.Repeat("a", 32)}}}
	save := func(prior *inputdelivery.ManagedAttempt, next inputdelivery.ManagedAttempt) {
		t.Helper()
		if ok, err := store.CAS(ctx, prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return ctx.Err() }); err != nil || !ok {
			t.Fatalf("publish peer proof: %v", err)
		}
	}
	for i, selection := range preset.Members {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		anchor := &sessionview.StartupAnchor{Sequence: 1, End: 128, SHA256: strings.Repeat("b", 64), ContextSHA256: strings.Repeat("c", 64)}
		owner := host.owner
		owner.SessionID, owner.InstanceID, owner.PID = fmt.Sprintf("%032x", i+16), fmt.Sprintf("%032x", i+32), owner.PID+int32(i+1)
		member := teamruntime.SnajpagentRosterMember{Selection: selection, AddID: id, Incarnation: fmt.Sprintf("%064x", i+1),
			PriorBindingRevision: uint64(3 + 2*i), PackageRoot: spec.Descriptor.AppStorePath, HostContextSHA256: anchor.ContextSHA256,
			Ready: &teamruntime.SnajpagentRosterReady{SessionID: owner.SessionID, InstanceID: owner.InstanceID, Startup: anchor}}
		worker := supervisor.WorkerRequestRef{RequestID: id, AddID: id, Member: selection.Address, MemberIncarnation: member.Incarnation, Digest: strings.Repeat("d", 64)}
		proof := supervisor.WorkerReceipt{RequestID: id, State: supervisor.WorkerReady, Owner: owner}
		original, err := teamruntime.NewSnajpagentPeerStartup(op.leadCaller(), ready, member, worker)
		if err != nil {
			t.Fatal(err)
		}
		save(nil, original)
		issued := original
		issued.WorkerIssued = true
		save(&original, issued)
		proved, err := teamruntime.ObserveSnajpagentPeerStartup(issued, proof, *anchor)
		if err != nil {
			t.Fatal(err)
		}
		save(&issued, proved)
		published := proved
		published.ReadyPublished = true
		save(&proved, published)
		op.Roster.Members = append(op.Roster.Members, member)
		host.proofs[worker] = proof
	}
	return op, host
}

type forkFullProofHost struct {
	*snajpagentCompositionPeer
	current                  hostcontroller.HostObservation
	inspects, rooms, members int
	proofs                   map[supervisor.WorkerRequestRef]supervisor.WorkerReceipt
	changed                  string
}

func (h *forkFullProofHost) Inspect(ctx context.Context, ref hostcontroller.RequestRef) (hostcontroller.HostObservation, error) {
	h.inspects++
	return h.snajpagentCompositionPeer.Inspect(ctx, ref)
}

func (h *forkFullProofHost) ExchangeIRC(_ context.Context, fresh hostcontroller.HostObservation, ready supervisor.Observation,
	_ uint32, req supervisor.IRCWireRequest,
) (supervisor.IRCWireReply, error) {
	h.rooms++
	if fresh != h.current || req.Host != ready.WorkerHost() || req.Operation != supervisor.IRCRoomStatus {
		return supervisor.IRCWireReply{}, hostcontroller.ErrIdentity
	}
	return supervisor.IRCWireReply{Outcome: "running"}, nil
}

func (h *forkFullProofHost) ExchangeMember(_ context.Context, fresh hostcontroller.HostObservation, _ supervisor.Observation,
	_ uint32, op supervisor.WorkerOperation, ref supervisor.WorkerRequestRef, _ ...ownerlaunch.Owner,
) (supervisor.WorkerWireReply, error) {
	h.members++
	proof, found := h.proofs[ref]
	if !found || fresh != h.current || op != supervisor.WorkerWireInspect {
		return supervisor.WorkerWireReply{}, hostcontroller.ErrIdentity
	}
	if ref.Member == h.changed {
		proof.Owner.StartTicks++
	}
	return supervisor.WorkerWireReply{Outcome: supervisor.WorkerFound, Receipt: &proof}, nil
}
