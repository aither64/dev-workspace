//go:build linux

package supervisor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
)

const (
	WorkerWireVersion       = 1
	MemberWorkerWireVersion = 2
	WorkerWireLimit         = 4096
	WorkerWireLaunchWait    = 18 * time.Second
)

type WorkerOperation string

const (
	WorkerWireStart   WorkerOperation = "worker-start"
	WorkerWireResume  WorkerOperation = "worker-resume"
	WorkerWireInspect WorkerOperation = "worker-inspect"
)

// WorkerHostRef binds a worker exchange to one verified supervisor process
// and the exact host launch descriptor loaded at startup.
type WorkerHostRef struct {
	InstanceID   string `json:"instance_id"`
	RequestID    string `json:"request_id"`
	Digest       string `json:"digest"`
	BootID       string `json:"boot_id"`
	InvocationID string `json:"invocation_id"`
	PID          int    `json:"pid"`
	PIDStart     string `json:"pid_start"`
}

func (o Observation) WorkerHost() WorkerHostRef {
	return WorkerHostRef{InstanceID: o.Descriptor.InstanceID, RequestID: o.Descriptor.RequestID, Digest: o.Digest,
		BootID: o.BootID, InvocationID: o.InvocationID, PID: o.PID, PIDStart: o.PIDStart}
}

func (h WorkerHostRef) valid() bool {
	start, err := strconv.ParseUint(h.PIDStart, 10, 64)
	return idPattern.MatchString(h.InstanceID) && idPattern.MatchString(h.RequestID) && digestPattern.MatchString(h.Digest) &&
		idPattern.MatchString(h.BootID) && invocationPattern.MatchString(h.InvocationID) && strings.Trim(h.InvocationID, "0") != "" &&
		h.PID > 0 && err == nil && start > 0 && strconv.FormatUint(start, 10) == h.PIDStart
}

// WorkerRequestRef names one frozen worker request within an admitted host.
type WorkerRequestRef struct {
	Member            string `json:"member"`
	RequestID         string `json:"request_id"`
	Digest            string `json:"digest"`
	AddID             string `json:"add_id,omitempty"`
	MemberIncarnation string `json:"member_incarnation,omitempty"`
}

func (r WorkerRequestRef) valid(version int) bool {
	if !idPattern.MatchString(r.RequestID) || !digestPattern.MatchString(r.Digest) {
		return false
	}
	switch version {
	case WorkerWireVersion:
		return r.Member == "lead" && r.AddID == "" && r.MemberIncarnation == ""
	case MemberWorkerWireVersion:
		return reservedMember(r.Member, r.AddID, r.MemberIncarnation)
	default:
		return false
	}
}

func reservedMember(member, addID, incarnation string) bool {
	return member != "lead" && memberName.MatchString(member) &&
		idPattern.MatchString(addID) && digestPattern.MatchString(incarnation)
}

type WorkerWireRequest struct {
	Version   int              `json:"version"`
	Operation WorkerOperation  `json:"operation"`
	Host      WorkerHostRef    `json:"host"`
	Worker    WorkerRequestRef `json:"worker"`
}

func (r WorkerWireRequest) Encode(previous ...ownerlaunch.Owner) ([]byte, error) {
	if _, ok := r.expectedPrevious(previous); !r.valid() || !ok {
		return nil, ErrIdentity
	}
	return workerJSON(r, WorkerWireLimit)
}

func (r WorkerWireRequest) valid() bool {
	return r.Host.valid() && r.Worker.valid(r.Version) &&
		(r.Operation == WorkerWireStart || r.Operation == WorkerWireInspect || r.Operation == WorkerWireResume)
}

type WorkerOutcome string

const (
	WorkerFound    WorkerOutcome = "found"
	WorkerMissing  WorkerOutcome = "missing"
	WorkerHeld     WorkerOutcome = "held"
	WorkerConflict WorkerOutcome = "conflict"
	WorkerRejected WorkerOutcome = "rejected"
)

type WorkerWireReply struct {
	Request WorkerWireRequest `json:"request"`
	Outcome WorkerOutcome     `json:"outcome"`
	Receipt *WorkerReceipt    `json:"receipt,omitempty"`
}

// DecodeWorkerReply authenticates the binding of the returned receipt to the
// request. The caller separately authenticates the Unix peer on this exchange.
func DecodeWorkerReply(data []byte, request WorkerWireRequest, previous ...ownerlaunch.Owner) (WorkerWireReply, error) {
	var reply WorkerWireReply
	owner, ok := request.expectedPrevious(previous)
	if !ok || !request.valid() ||
		decodeWorkerJSON(data, WorkerWireLimit, &reply) != nil || reply.Request != request || !reply.validForPrevious(owner) {
		return WorkerWireReply{}, ErrIdentity
	}
	return reply, nil
}

// The previous owner is local to the caller's frozen stage and is never sent
// as authority over the wire. v2 Inspect can resolve either kind of launch.
func (request WorkerWireRequest) expectedPrevious(previous []ownerlaunch.Owner) (ownerlaunch.Owner, bool) {
	if len(previous) == 0 {
		return ownerlaunch.Owner{}, request.Version != MemberWorkerWireVersion || request.Operation != WorkerWireResume
	}
	if len(previous) != 1 || request.Version != MemberWorkerWireVersion || request.Operation == WorkerWireStart {
		return ownerlaunch.Owner{}, false
	}
	owner := previous[0]
	return owner, idPattern.MatchString(owner.BootID) && completeWorkerOwner(owner, owner.BootID)
}

func (r WorkerWireReply) validForPrevious(previous ownerlaunch.Owner) bool {
	if r.Receipt != nil {
		if r.Receipt.RequestID != r.Request.Worker.RequestID ||
			(r.Request.Version == MemberWorkerWireVersion && r.Receipt.PreviousOwner != previous) {
			return false
		}
		switch r.Receipt.State {
		case WorkerReady:
			if !completeWorkerOwner(r.Receipt.Owner, r.Request.Host.BootID) {
				return false
			}
			if previous != (ownerlaunch.Owner{}) &&
				(r.Receipt.Owner.SessionID != previous.SessionID || r.Receipt.Owner.InstanceID == previous.InstanceID) {
				return false
			}
		case WorkerPending, WorkerRefused, WorkerUnknown:
		default:
			return false
		}
	}
	switch r.Outcome {
	case WorkerFound:
		return r.Receipt != nil && (r.Request.Operation == WorkerWireInspect || r.Receipt.State == WorkerReady)
	case WorkerHeld:
		return true
	case WorkerMissing:
		return r.Receipt == nil && r.Request.Operation == WorkerWireInspect
	case WorkerConflict, WorkerRejected:
		return r.Receipt == nil
	default:
		return false
	}
}

func workerJSON(value any, limit int) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(data) >= limit {
		return nil, fmt.Errorf("%w: worker JSON exceeds its frame limit", ErrIdentity)
	}
	return append(data, '\n'), nil
}

// Canonical bytes reject duplicate or unknown keys, nulls and key aliases.
// Both trusted participants use the same encoder; no general JSON parser is
// needed for these immutable request records and single-line frames.
func decodeWorkerJSON(data []byte, limit int, value any) error {
	if len(data) > limit || json.Unmarshal(data, value) != nil {
		return ErrIdentity
	}
	exact, err := workerJSON(value, limit)
	if err != nil || !bytes.Equal(data, exact) {
		return ErrIdentity
	}
	return nil
}
