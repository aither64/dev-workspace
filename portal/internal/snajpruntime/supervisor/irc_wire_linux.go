//go:build linux

package supervisor

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

type IRCWireRequest struct {
	Version    int           `json:"version"`
	Operation  string        `json:"operation"`
	Host       WorkerHostRef `json:"host"`
	Member     string        `json:"member"`
	Generation string        `json:"generation"`
}

func (r IRCWireRequest) valid() bool {
	if !r.Host.valid() || !(idPattern.MatchString(r.Generation) || invocationPattern.MatchString(r.Generation)) {
		return false
	}
	switch r.Version {
	case 1:
		return r.Member != "lead" && memberName.MatchString(r.Member) &&
			(r.Operation == "irc-activate" || r.Operation == "irc-release")
	case 2:
		switch r.Operation {
		case IRCRoomAttach:
			return r.Member != "lead" && memberName.MatchString(r.Member)
		case IRCRoomRun, IRCRoomStatus, IRCRoomOperator, IRCRoomRelease:
			return r.Member == ""
		}
	}
	return false
}

func (r IRCWireRequest) Encode() ([]byte, error) {
	if !r.valid() {
		return nil, ErrIdentity
	}
	return workerJSON(r, WorkerWireLimit)
}

type IRCWireReply struct {
	Request IRCWireRequest `json:"request"`
	Outcome string         `json:"outcome"`
}

func DecodeIRCReply(input []byte, request IRCWireRequest) (IRCWireReply, error) {
	var out IRCWireReply
	if !request.valid() || decodeWorkerJSON(input, WorkerWireLimit, &out) != nil || out.Request != request {
		return IRCWireReply{}, ErrIdentity
	}
	want := map[string]string{
		"irc-activate": "attached", "irc-release": "released",
		IRCRoomAttach: "attached", IRCRoomRun: "running", IRCRoomStatus: "running", IRCRoomOperator: "running", IRCRoomRelease: "released",
	}
	if out.Outcome != "held" && out.Outcome != want[request.Operation] {
		return IRCWireReply{}, ErrIdentity
	}
	return out, nil
}

type IRCCohort struct {
	LeadRef, MemberRef WorkerRequestRef
	Lead, Member       WorkerReceipt
}

type ircReleaseWitness struct {
	request  IRCWireRequest
	endpoint string
}

// IRCGrant must hold the current roster, independently verify both Ready
// proofs and the operator grant, and run issue once under the same policy
// lock. Checks run for each effect, outside bounded acknowledgment waits.
type IRCGrant func(ctx context.Context, host Observation, wire IRCWireRequest, cohort IRCCohort, issue func(endpoint string) error) error

func (s *workerServer) handleIRC(ctx context.Context, request IRCWireRequest) IRCWireReply {
	if request.Version == 2 {
		return s.handleIRCRoom(ctx, request)
	}
	reply := IRCWireReply{Request: request, Outcome: "held"}
	if request.Host != s.scope.Host.WorkerHost() || s.team == nil || s.team.GrantIRC == nil || s.team.WatchIRC == nil || s.team.FenceLostIRC == nil {
		return reply
	}
	generation := s.mutation.Load()
	if generation%2 != 0 || !s.mutation.CompareAndSwap(generation, generation+1) {
		return reply
	}
	defer s.mutation.Add(1)
	lead := s.managedReady.Load()
	value, _ := s.memberOutcomes.Load(request.Member)
	member, exists := value.(workerOutcomeWitness)
	if lead == nil || !exists || lead.receipt.State != WorkerReady || member.receipt.State != WorkerReady {
		return reply
	}
	cohort := IRCCohort{LeadRef: lead.ref, MemberRef: member.ref, Lead: lead.receipt, Member: member.receipt}
	host, client := s.ircWriters["lead"], s.ircWriters[request.Member]
	if host == nil || client == nil || host.version == 2 || client.version == 2 || host.owner != cohort.Lead.Owner || client.owner != cohort.Member.Owner {
		return reply
	}
	grant := func(ctx context.Context, issue func(string) error) error {
		return s.team.GrantIRC(ctx, s.scope.Host, request, cohort, issue)
	}
	if request.Operation == "irc-release" {
		pair := s.ircPair
		authorized := false
		if err := grant(ctx, func(endpoint string) error {
			if (pair != nil && endpoint != pair.endpoint) ||
				(pair == nil && (s.ircReleased.request != request || endpoint != s.ircReleased.endpoint)) {
				return ErrIdentity
			}
			authorized = true
			return nil
		}); err != nil || !authorized {
			return reply
		}
		if pair == nil {
			reply.Outcome = "released"
			return reply
		}
		if pair.grant != request.Generation || pair.writers != [2]*ircWriter{host, client} {
			return reply
		}
		if err := pair.release(ctx); err != nil {
			return reply
		}
		s.ircPair = nil
		s.ircReleased = ircReleaseWitness{request: request, endpoint: pair.endpoint}
		reply.Outcome = "released"
		return reply
	}
	var endpoint string
	if err := grant(ctx, func(value string) error { endpoint = value; return nil }); err != nil || endpoint == "" {
		return reply
	}
	if s.ircPair != nil {
		if !s.ircPair.streamsCut() && s.ircPair.grant == request.Generation && s.ircPair.endpoint == endpoint && s.ircPair.writers == [2]*ircWriter{host, client} {
			reply.Outcome = "attached"
		}
		return reply
	}
	if s.ircReleased.request.Generation == request.Generation || s.ircActivation == request.Generation {
		return reply
	}
	s.ircActivation = request.Generation
	watch, stopWatch := context.WithCancel(s.teamContext)
	streams := make(chan *ircPair, 1)
	watchResult := make(chan error, 1)
	armed := make(chan func() error, 1)
	var forceFence atomic.Bool
	go func() {
		err := s.team.WatchIRC(watch, s.scope.Host, request, func(drain func() error) { armed <- drain })
		lost := watch.Err() == nil || forceFence.Load()
		watchResult <- err
		stopWatch()
		pair := <-streams
		// Cut the live streams before waiting for any policy or custody
		// locks. The handshake keeps its descriptors until mutation ends.
		if pair != nil {
			pair.cutStreams()
		}
		if !lost {
			return
		}
		fence, cancel := context.WithTimeout(s.teamContext, ircControlWait)
		fenceErr := s.team.FenceLostIRC(fence, s.scope.Host, request)
		cancel()
		if pair != nil && fenceErr == nil {
			s.retireLostIRC(pair, request)
		}
	}()
	defer close(streams)
	var drain func() error
	select {
	case drain = <-armed:
	case <-watch.Done():
		return reply
	case <-ctx.Done():
		forceFence.Store(true)
		stopWatch()
		return reply
	}
	handshake, cancel := context.WithCancel(ctx)
	stopHandshake := context.AfterFunc(watch, cancel)
	defer stopHandshake()
	defer cancel()
	check := func(ctx context.Context, effect func() error) error {
		return grant(ctx, func(current string) error {
			if current != endpoint {
				return ErrIdentity
			}
			for _, witness := range []workerOutcomeWitness{*lead, member} {
				dotdir := filepath.Join(s.scope.InstanceDirectory, "members", witness.ref.Member, "dotdir")
				view, peer, err := ownerlaunch.ConnectView(ctx, dotdir, s.scope.Executable, witness.receipt.Owner, s.scope.Host.ControlGroup)
				if err != nil {
					return err
				}
				state, stateErr := view.NextState(ctx)
				err = errors.Join(stateErr, peer(ctx), view.Close())
				if err != nil {
					return err
				}
				if !view.SupportsPrivateIRC() || state.Active {
					return ErrIdentity
				}
			}
			if drain == nil || drain() != nil || watch.Err() != nil {
				return ErrIdentity
			}
			return effect()
		})
	}
	pair, err := activateIRCPair(handshake, host, client, endpoint, check, func(pair *ircPair) { streams <- pair }, nil, false)
	if err != nil {
		forceFence.Store(true)
		stopWatch()
		return reply
	}
	pair.grant, pair.endpoint = request.Generation, endpoint
	pair.stopWatch = stopWatch
	s.ircPair = pair
	select {
	case <-watchResult:
		return reply
	default:
	}
	reply.Outcome = "attached"
	return reply
}

func (s *workerServer) retireLostIRC(pair *ircPair, request IRCWireRequest) {
	// Native I/O is already fenced. Serialize exact release with the
	// original supervisor's mutation slot, including a concurrent disable.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		generation := s.mutation.Load()
		if generation%2 == 0 && s.mutation.CompareAndSwap(generation, generation+1) {
			defer s.mutation.Add(1)
			if s.ircPair != pair {
				return
			}
			if err := pair.release(s.teamContext); err == nil {
				s.ircPair = nil
				request.Operation = "irc-release"
				s.ircReleased = ircReleaseWitness{request: request, endpoint: pair.endpoint}
			}
			return
		}
		select {
		case <-s.teamContext.Done():
			return
		case <-ticker.C:
		}
	}
}
