//go:build linux

package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

type workerServer struct {
	scope  WorkerScope
	launch func(context.Context, WorkerScope, WorkerRequest) (WorkerReceipt, error)
	// Frozen at supervisor startup from the admitted writer package.
	fullEnvironment []string
	// The installed supervisor has no member admission reader. A reader must
	// recheck the original lead and the exact reserved Add and assignment.
	admitMember func(context.Context, Observation, WorkerWireRequest, WorkerRequest) error
	// Odd while a mutation owns the shared worker writer. Passive inspection
	// never takes this slot or the durable member lock.
	mutation atomic.Uint64
	// Only the original invocation can witness a synced managed lead Ready.
	managedReady atomic.Pointer[workerOutcomeWitness]
	// Each admitted member has one synced terminal result for this invocation.
	memberOutcomes sync.Map // string (member address) -> workerOutcomeWitness
	team           *TeamAuthority
	teamContext    context.Context
	ircWriters     map[string]*ircWriter // writer mutation slot
	ircPair        *ircPair
	ircRoom        *ircRoom
	ircReleased    ircReleaseWitness
	ircActivation  string
	contacts       map[string]*contactConnection // writer mutation slot
}

type workerOutcomeWitness struct {
	ref      WorkerRequestRef
	receipt  WorkerReceipt
	channels writerProof
}

func (s *workerServer) handle(ctx context.Context, wire WorkerWireRequest) WorkerWireReply {
	reply := WorkerWireReply{Request: wire, Outcome: WorkerRejected}
	if wire.Host != s.scope.Host.WorkerHost() {
		return reply
	}
	member := wire.Version == MemberWorkerWireVersion
	if member && ((s.admitMember == nil && s.team == nil) || s.scope.AuthDirectory == "" ||
		s.scope.Executable != filepath.Join(s.scope.Host.Descriptor.AppStorePath, "bin", "snajpagent")) {
		return reply
	}
	request, err := readStagedWorker(s.scope, wire)
	if err != nil {
		return reply
	}
	if (member || request.ManagedNewV1 != "") && !s.scope.permitsLaunchMode(request) ||
		member && request.Action == WorkerResume && s.team == nil {
		return reply
	}
	if wire.Operation == WorkerWireInspect {
		reply.Receipt, reply.Outcome = s.inspect(ctx, wire, request)
		return reply
	}
	if !s.scope.permitsLaunchMode(request) ||
		(wire.Operation == WorkerWireStart && request.Action != WorkerStart) ||
		(wire.Operation == WorkerWireResume && request.Action != WorkerResume) {
		return reply
	}

	generation := s.mutation.Load()
	if generation%2 != 0 || !s.mutation.CompareAndSwap(generation, generation+1) {
		reply.Outcome = WorkerHeld
		return reply
	}
	defer s.mutation.Add(1)
	var memberProof MemberLaunchAdmission
	if member {
		memberProof, err = s.checkMember(ctx, wire, request)
		if err != nil {
			return reply
		}
	} else if s.team != nil && s.team.ResumeReleasedLead != nil {
		memberProof, err = s.team.ResumeReleasedLead(ctx, s.scope.Host, request)
		if err != nil || memberProof.ReleasedRecoveryPredecessor == "" || memberProof.Check == nil || memberProof.Release == nil {
			if memberProof.Release != nil {
				memberProof.Release()
			}
			return reply
		}
	}
	if memberProof.Release != nil {
		defer memberProof.Release()
	}
	if member || request.ManagedNewV1 != "" {
		// Only a live Add with a witnessed, ownerless refusal can reissue
		// the same Start. Unknown and Pending remain Inspect-only.
		prior, outcome := s.lookup(request)
		if member && memberProof.RoomAddition && outcome == WorkerFound && prior != nil &&
			request.IRCStartupPeer && request.Action == WorkerStart && *prior == (WorkerReceipt{RequestID: request.ID, State: WorkerRefused}) {
			value, _ := s.memberOutcomes.Load(request.Member)
			if witness, ok := value.(workerOutcomeWitness); ok && witness.ref == wire.Worker && witness.receipt == *prior {
				memberProof.retryRefused = true
				goto launch
			}
		}
		if !request.ManagedResume.IsZero() && outcome == WorkerHeld {
			// The retained predecessor has the old invocation binding. Only
			// launchWorker may reopen and replace that exact record under the
			// member lock; malformed and ambiguous records still hold there.
			goto launch
		}
		switch outcome {
		case WorkerMissing:
			if member {
				if _, witnessed := s.memberOutcomes.Load(request.Member); witnessed {
					reply.Outcome = WorkerHeld
					return reply
				}
			}
		case WorkerConflict:
			reply.Outcome = WorkerConflict
			return reply
		default:
			reply.Outcome = WorkerHeld
			return reply
		}
	}

launch:
	// The supervisor owns an admitted attempt after the complete frame. A
	// client disconnect only loses the reply; the first attempt still records
	// its outcome. Supervisor cancellation retains the usual unknown fence.
	receipt, started, err := s.launchRequest(ctx, request, memberProof)
	defer started.close()
	switch {
	case err == nil:
		reply.Receipt, reply.Outcome = &receipt, WorkerFound
	case errors.Is(err, ErrWorkerHeld):
		reply.Outcome = WorkerHeld
		if receipt.RequestID == request.ID {
			reply.Receipt = &receipt
		}
	case errors.Is(err, ErrWorkerConflict):
		reply.Outcome = WorkerConflict
	}
	witness := workerOutcomeWitness{ref: wire.Worker, receipt: receipt}
	memberResume := member && request.Action == WorkerResume
	if reply.Outcome == WorkerFound && receipt.State == WorkerReady {
		if memberResume && !reply.validForPrevious(request.ManagedResume.Owner) {
			return WorkerWireReply{Request: wire, Outcome: WorkerHeld}
		}
		requireChannels := request.requiresStartIRCProof() || request.Action == WorkerResume && (memberResume || request.IRCControl)
		witness, err = s.retainWriterChannels(ctx, witness, request, &started, requireChannels)
		if err != nil {
			return WorkerWireReply{Request: wire, Outcome: WorkerHeld}
		}
		if !member && request.ManagedNewV1 != "" {
			// A recovered Ready requires this invocation's synced record and
			// any fresh channels named by the replacement request.
			s.managedReady.Store(&witness)
		}
	}
	if member && reply.Receipt != nil && reply.validForPrevious(request.ManagedResume.Owner) &&
		(reply.Outcome == WorkerFound && receipt.State == WorkerReady ||
			reply.Outcome == WorkerHeld && receipt.State == WorkerRefused) {
		// In either case launch synced the terminal record before returning.
		s.memberOutcomes.Store(request.Member, witness)
	}
	return reply
}

// A controlled Fork must prove IRC custody independently of the startup report.
func (r WorkerRequest) requiresStartIRCProof() bool {
	return r.HostContextSHA256 != "" || r.IRCControl && !r.ForkRole.IsZero()
}

func (s *workerServer) inspect(ctx context.Context, wire WorkerWireRequest, request WorkerRequest) (*WorkerReceipt, WorkerOutcome) {
	generation := s.mutation.Load()
	if generation%2 != 0 {
		return nil, WorkerHeld
	}
	if wire.Version == MemberWorkerWireVersion {
		proof, err := s.checkMember(ctx, wire, request)
		if err != nil {
			return nil, WorkerRejected
		}
		if proof.Release != nil {
			defer proof.Release()
		}
	}
	receipt, outcome := s.lookup(request)
	if wire.Version == WorkerWireVersion && request.ManagedNewV1 != "" && receipt != nil && receipt.State == WorkerReady {
		witness := s.managedReady.Load()
		if witness == nil || witness.ref != wire.Worker || witness.receipt != *receipt ||
			(request.requiresStartIRCProof() || request.Action == WorkerResume) && !witness.channels.prove(request) {
			return nil, WorkerHeld
		}
	}
	if wire.Version == MemberWorkerWireVersion && receipt != nil && (receipt.State == WorkerReady || receipt.State == WorkerRefused) {
		value, _ := s.memberOutcomes.Load(request.Member)
		witness, ok := value.(workerOutcomeWitness)
		if !ok || witness.ref != wire.Worker || witness.receipt != *receipt {
			return nil, WorkerHeld
		}
		if receipt.State == WorkerReady && (request.HostContextSHA256 != "" || request.Action == WorkerResume) && !witness.channels.prove(request) {
			return nil, WorkerHeld
		}
	}
	if s.mutation.Load() != generation {
		// Publication of the observed receipt may overlap a directory sync.
		return nil, WorkerHeld
	}
	return receipt, outcome
}

func (s *workerServer) lookup(request WorkerRequest) (*WorkerReceipt, WorkerOutcome) {
	attempt, err := inspectWorkerAttempt(s.scopeForRequest(request), request.Member)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, WorkerMissing
	case err != nil:
		return nil, WorkerHeld
	case attempt.Request != request:
		return nil, WorkerConflict
	default:
		receipt := attempt.receipt()
		return &receipt, WorkerFound
	}
}

// Inspect must compare the same frozen launch environment as the writer.
func (s *workerServer) scopeForRequest(request WorkerRequest) WorkerScope {
	scope := s.scope
	if s.fullEnvironment != nil && request.IRCControl && (request.HostContextSHA256 != "" || request.HostToolSHA256 != "") {
		scope.Environment = s.fullEnvironment
	}
	return scope
}

// The fixed host bootstrap supplies the tool search path and host CA paths.
// Keep its systemd invocation and credential snapshot out of the child env.
func workerEnvironment(app string) []string {
	env := []string{"LANG=C.UTF-8", "LC_ALL=C.UTF-8"}
	path, pathSet := os.LookupEnv("PATH")
	if home := os.Getenv("HOME"); app != "" && validPath(home) {
		bin := filepath.Join(app, "share", "dev-workspace", "session-tools")
		if path != "" {
			bin += string(os.PathListSeparator) + path
		}
		path, pathSet = bin, true
		env = append(env, "DEV_WORKSPACE_HOST_HOME="+home)
	}
	if pathSet {
		env = append(env, "PATH="+path)
	}
	for _, key := range []string{"NIX_SSL_CERT_FILE", "SSL_CERT_FILE", "LOCALE_ARCHIVE", "TMPDIR", "USER", "LOGNAME"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
