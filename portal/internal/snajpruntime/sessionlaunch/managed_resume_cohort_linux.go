//go:build linux

package sessionlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// ManagedResumeCohort freezes the exact archived roster and every member's
// replacement request before any host starts. Order matches the binding suffix.
type ManagedResumeCohort struct {
	BindingSHA256 string                    `json:"binding_sha256"`
	RosterSHA256  string                    `json:"roster_sha256"`
	Members       []ManagedResumeMemberSpec `json:"members"`
}

type ManagedResumeMemberSpec struct {
	Request    supervisor.WorkerRequest   `json:"request"`
	FirstInput sessionview.Receipt        `json:"first_input"`
	Startup    *sessionview.StartupAnchor `json:"startup,omitempty"`
}

type ManagedResumeMemberProgress struct {
	Worker supervisor.WorkerRequestRef `json:"worker"`
	Ready  *supervisor.WorkerReceipt   `json:"ready,omitempty"`
}

// ManagedResumeMemberCustody has both the immutable admission (including the
// original owner and cut) and the current invocation's fresh Ready proof.
type ManagedResumeMemberCustody struct {
	Spec   ManagedResumeMemberSpec
	Worker supervisor.WorkerRequestRef
	Ready  supervisor.WorkerReceipt
}

// ManagedResumeTeamAdmission is supplied by the owning lifecycle command,
// which retains the transition and exact runtime and roster exclusion.
type ManagedResumeTeamAdmission struct {
	Binding        TeamBindingRead
	Check          func(context.Context, ManagedResumeSpec) error
	ReleaseStopped func(context.Context, ManagedResumeMemberSpec) error
	VerifyReady    func(context.Context, ManagedResumeMemberCustody) error
}

type memberResumeWorker interface {
	StageMember(supervisor.Observation, supervisor.WorkerRequest) (supervisor.WorkerRequestRef, error)
	ExchangeMember(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32,
		supervisor.WorkerOperation, supervisor.WorkerRequestRef, ...ownerlaunch.Owner) (supervisor.WorkerWireReply, error)
}

func (c *Controller) teamResumeConfigured() bool {
	_, ok := c.Worker.(memberResumeWorker)
	gate := c.ResumeTeam
	return ok && gate != nil && gate.Binding != nil && gate.Check != nil && gate.ReleaseStopped != nil && gate.VerifyReady != nil
}

func (r ManagedResumeSpec) verifyCohortBinding(binding session.BackendBinding) error {
	cohort := r.Cohort
	if cohort == nil {
		if len(binding.Conversations) != 1 {
			return ErrConflict
		}
		return nil
	}
	encoded, err := json.Marshal(binding)
	digest := sha256.Sum256(encoded)
	if err != nil || len(binding.Conversations) != len(cohort.Members)+1 ||
		hex.EncodeToString(digest[:]) != cohort.BindingSHA256 {
		return ErrConflict
	}
	for i, m := range cohort.Members {
		worker, slot := m.Request, binding.Conversations[i+1]
		if slot.Address != worker.Member || slot.Incarnation != worker.MemberIncarnation ||
			slot.State != "ready" || slot.NativeID != worker.ManagedResume.Owner.SessionID {
			return ErrConflict
		}
	}
	return nil
}

func (r ManagedResumeRecord) validateMembers() error {
	cohort := r.Request.Cohort
	if cohort == nil {
		if len(r.Members) != 0 {
			return ErrConflict
		}
		return nil
	}
	if !hex64.MatchString(cohort.RosterSHA256) || !hex64.MatchString(cohort.BindingSHA256) || len(cohort.Members) == 0 ||
		r.Request.Update != nil && (len(cohort.Members) < 5 || len(cohort.Members) > MaxRoomPeers || !r.Request.Spec.Worker.FixedPrimarySelection) ||
		len(r.Members) > len(cohort.Members) || (r.Phase != LeadProved && r.Phase != Ready && len(r.Members) != 0) {
		return ErrConflict
	}
	lead := r.Request.Spec.Worker.ManagedResume
	members, adds := map[string]bool{}, map[string]bool{}
	requests := map[string]bool{r.Request.Spec.Worker.ID: true}
	sessions := map[string]bool{lead.Owner.SessionID: true}
	instances := map[string]bool{lead.Owner.InstanceID: true}
	if r.Owner != nil {
		instances[r.Owner.InstanceID] = true
	}
	for i, m := range cohort.Members {
		w, prior := m.Request, m.Request.ManagedResume
		if _, err := supervisor.MemberStageRef(lead.Predecessor.Host, w); err != nil ||
			w.Action != supervisor.WorkerResume || prior.Predecessor.Host != lead.Predecessor.Host ||
			prior.RecoveryOperation != lead.RecoveryOperation ||
			prior.UpdateOperationID != lead.UpdateOperationID ||
			w.WorkingDirectory != r.Request.Spec.Worker.WorkingDirectory ||
			members[w.Member] || adds[w.AddID] || requests[w.ID] || sessions[w.SessionID] || instances[prior.Owner.InstanceID] {
			return ErrConflict
		}
		if r.Request.Update != nil && m.Startup == nil || !m.matchesOrigin(lead.Cut) {
			return ErrConflict
		}
		members[w.Member], adds[w.AddID], requests[w.ID], sessions[w.SessionID], instances[prior.Owner.InstanceID] = true, true, true, true, true
		if i >= len(r.Members) {
			continue
		}
		progress := r.Members[i]
		ref, err := supervisor.MemberStageRef(*r.Supervisor, w)
		if err != nil || ref != progress.Worker {
			return ErrConflict
		}
		if progress.Ready == nil {
			if i != len(r.Members)-1 || r.Phase == Ready {
				return ErrConflict
			}
			continue
		}
		if !m.matchesReady(*r.Supervisor, *progress.Ready) || instances[progress.Ready.Owner.InstanceID] {
			return ErrConflict
		}
		instances[progress.Ready.Owner.InstanceID] = true
	}
	return nil
}

func (m ManagedResumeMemberSpec) matchesOrigin(leadCut string) bool {
	resumeCut := m.Request.ManagedResume.Cut
	if m.Startup != nil {
		return m.FirstInput == (sessionview.Receipt{}) &&
			m.Request.IRCStartupPeer && m.Request.HostContextSHA256 == m.Startup.ContextSHA256 &&
			matchesStartupCut(resumeCut, leadCut, *m.Startup)
	}
	cut := strings.Split(resumeCut, ":")
	return !m.Request.IRCStartupPeer && len(cut) == 11 && inputMatches(m.FirstInput, cut[10]) &&
		strconv.FormatUint(m.FirstInput.Sequence, 10) == cut[9]
}

func matchesStartupCut(cut, leadCut string, startup sessionview.StartupAnchor) bool {
	enrolled := ownerlaunch.ResumeCutHasAuthRevision(leadCut)
	if !startup.Valid() || !ownerlaunch.MatchesNativeTeamResumeCut(cut, startup.ContextSHA256, true, enrolled) {
		return false
	}
	fields := strings.Split(cut, ":")
	// Each transfer's lead cut binds the shared authorization revision.
	return strconv.FormatUint(startup.End, 10) == fields[10] && startup.SHA256 == fields[11] &&
		(!enrolled || fields[13] == leadCut[strings.LastIndexByte(leadCut, ':')+1:])
}

func (m ManagedResumeMemberSpec) matchesReady(host supervisor.Observation, result supervisor.WorkerReceipt) bool {
	prior := m.Request.ManagedResume.Owner
	return result.State == supervisor.WorkerReady && result.RequestID == m.Request.ID && result.PreviousOwner == prior &&
		ownerMatches(result.Owner, host) && result.Owner.SessionID == prior.SessionID && result.Owner.InstanceID != prior.InstanceID
}

func (c *Controller) continueResumeMembers(ctx context.Context, record *continuation, binding session.BackendBinding) error {
	gate := c.ResumeTeam
	peer := c.Worker.(memberResumeWorker)
	request := record.Resume.Request
	check := func(ctx context.Context) error {
		current, err := c.managedResumeBinding(ctx, record, true)
		if err != nil || request.verifyCohortBinding(current) != nil || c.admission(ctx, record.Spec) != nil {
			return ErrHeld
		}
		return ctx.Err()
	}
	if request.verifyCohortBinding(binding) != nil || check(ctx) != nil {
		return ErrHeld
	}
	for i, member := range request.Cohort.Members {
		resume := record.Resume
		op := supervisor.WorkerWireInspect
		if i == len(resume.Members) {
			if check(ctx) != nil {
				return ErrHeld
			}
			if request.Cold != nil {
				if err := checkColdMemberIssueTime(ctx); err != nil {
					return err
				}
			}
			expected, err := supervisor.MemberStageRef(*resume.Supervisor, member.Request)
			if err != nil {
				return err
			}
			worker, err := peer.StageMember(*resume.Supervisor, member.Request)
			if err != nil || worker != expected {
				return ErrHeld
			}
			if request.Cold != nil {
				// A slow stage can consume the allowance. Its immutable bytes
				// can be reopened by the same attempt if no issue was saved.
				if err := checkColdMemberIssueTime(ctx); err != nil {
					return err
				}
			}
			if err := c.checkpointMember(record, i, ManagedResumeMemberProgress{Worker: worker}); err != nil {
				return err
			}
			if check(ctx) != nil || gate.ReleaseStopped(ctx, member) != nil {
				return ErrHeld
			}
			op = supervisor.WorkerWireResume
			resume = record.Resume
		}
		progress := resume.Members[i]
		if check(ctx) != nil {
			return ErrHeld
		}
		reply, err := peer.ExchangeMember(ctx, *resume.Running, *resume.Supervisor, request.Spec.WorkspaceUID,
			op, progress.Worker, member.Request.ManagedResume.Owner)
		if err != nil {
			return err
		}
		expected := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion, Operation: op,
			Host: resume.Supervisor.WorkerHost(), Worker: progress.Worker}
		if reply.Request != expected || reply.Outcome != supervisor.WorkerFound || reply.Receipt == nil ||
			!member.matchesReady(*resume.Supervisor, *reply.Receipt) || progress.Ready != nil && *progress.Ready != *reply.Receipt ||
			gate.VerifyReady(ctx, ManagedResumeMemberCustody{Spec: member, Worker: progress.Worker, Ready: *reply.Receipt}) != nil || check(ctx) != nil {
			return ErrHeld
		}
		if progress.Ready == nil {
			progress.Ready = reply.Receipt
			if err := c.checkpointMember(record, i, progress); err != nil {
				return err
			}
		}
	}
	for i, m := range record.Resume.Members {
		if gate.VerifyReady(ctx, ManagedResumeMemberCustody{Spec: request.Cohort.Members[i], Worker: m.Worker, Ready: *m.Ready}) != nil {
			return ErrHeld
		}
	}
	if check(ctx) != nil {
		return ErrHeld
	}
	return c.checkpoint(record, func(next *continuation) {
		resume := *next.Resume
		resume.Phase = Ready
		next.Resume = &resume
	})
}

func checkColdMemberIssueTime(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const localMargin = 5 * time.Second // checkpoint, admission rechecks and stopped-pin release
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < supervisor.WorkerWireLaunchWait+localMargin {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *Controller) checkpointMember(record *continuation, index int, progress ManagedResumeMemberProgress) error {
	return c.checkpoint(record, func(next *continuation) {
		resume := *next.Resume
		resume.Members = append([]ManagedResumeMemberProgress(nil), resume.Members...)
		if index == len(resume.Members) {
			resume.Members = append(resume.Members, progress)
		} else {
			resume.Members[index] = progress
		}
		next.Resume = &resume
	})
}
