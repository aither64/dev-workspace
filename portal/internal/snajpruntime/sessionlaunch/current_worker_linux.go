package sessionlaunch

import (
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// MatchesLeadWorkerInspect compares one live supervisor response to the
// current custody the caller already opened. Resume custody must come from
// the published replacement reader before calling this function.
func MatchesLeadWorkerInspect(lead LeadCustody, ready supervisor.Observation, reply supervisor.WorkerWireReply) bool {
	worker, descriptor := lead.Spec.Worker, lead.Spec.Descriptor
	previous := ownerlaunch.Owner{}
	switch worker.Action {
	case supervisor.WorkerStart:
		if !worker.ManagedResume.IsZero() || descriptor.ReplacesRequestID != "" ||
			worker.SessionID != "" || worker.PreviousRequestID != "" {
			return false
		}
	case supervisor.WorkerResume:
		resume := worker.ManagedResume
		if resume.IsZero() || descriptor.ReplacesRequestID == "" ||
			descriptor.ReplacesRequestID != resume.Predecessor.Host.Descriptor.RequestID ||
			worker.PreviousRequestID != resume.Predecessor.Worker.RequestID ||
			worker.SessionID != resume.Owner.SessionID || worker.SessionID != lead.Owner.SessionID ||
			lead.Owner.InstanceID == resume.Owner.InstanceID || !ownerlaunch.ValidResumeCut(resume.Cut) {
			return false
		}
		previous = resume.Owner
	default:
		return false
	}
	expected := supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
		Operation: supervisor.WorkerWireInspect, Host: ready.WorkerHost(), Worker: lead.Worker}
	receipt := reply.Receipt
	return ready == lead.Supervisor && lead.Worker.RequestID == worker.ID &&
		reply.Request == expected && reply.Outcome == supervisor.WorkerFound && receipt != nil &&
		receipt.State == supervisor.WorkerReady && receipt.RequestID == lead.Worker.RequestID &&
		receipt.Owner == lead.Owner && receipt.PreviousOwner == previous
}
