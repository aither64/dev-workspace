package sessionlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// ResumeArchiveReader opens the given exact terminal record and verifies its
// operation, digest and scope under the caller's lifecycle or reader exclusion.
type ResumeArchiveReader func(context.Context, ManagedResumeLink) (ManagedResumeArchive, error)

type ManagedResumeArchive ManagedResumeCutProof

// ManagedResumeCutProof binds the ready roster and exact journal cuts used to
// transfer writer custody. The source loader proves the kind of predecessor.
type ManagedResumeCutProof struct {
	BindingRevision uint64
	BindingSHA256   string
	OriginSequence  uint64
	OriginOperation string
	Lead            SealedResumeWriter
	Members         []SealedResumeWriter
	Completed       *ManagedResumeRecord
}

type SealedResumeWriter struct {
	Worker      supervisor.ManagedResumePredecessor
	Journal     ownerlaunch.StoppedJournalSnapshot
	ReadySHA256 string
}

// WriterContinuity is separate from the retained bytes hashed for Ready.
// The caller supplies the authenticated current pin or exact terminal seal.
type WriterContinuity struct {
	Owner      ownerlaunch.Owner
	FirstInput sessionview.Receipt
	Startup    *sessionview.StartupAnchor
	FirstOwner ownerlaunch.Owner
	ForkOrigin ForkWriterOrigin
	Incoming   *ownerlaunch.StoppedJournalSnapshot
	Intervals  []WriterInterval
}

type WriterInterval struct {
	Owner            ownerlaunch.Owner
	Worker           supervisor.WorkerRequestRef
	ControlGroup     string
	Supervisor       supervisor.Observation
	FromRevision     uint64
	Binding          session.BackendBinding
	Incoming         *ownerlaunch.StoppedJournalSnapshot
	Outgoing         *ownerlaunch.StoppedJournalSnapshot
	RecoveryBoundary *sessionview.DirectWatermark

	// An approved update keeps the predecessor's seal unchanged. Only its
	// incoming identity in the next interval uses the successor executable.
	incomingExecutable string
}

// Contains reports whether a sequence belongs to this issuer. Only a live
// interval uses the supplied through bound from the caller's authenticated pin.
func (i WriterInterval) Contains(sequence, through uint64) bool {
	if i.Incoming != nil && sequence <= i.Incoming.Sequence ||
		i.RecoveryBoundary != nil && sequence <= i.RecoveryBoundary.Sequence {
		return false
	}
	if i.Outgoing != nil {
		through = i.Outgoing.Sequence
	}
	return sequence != 0 && sequence <= through
}

func (p WriterContinuity) Issuer(owner ownerlaunch.Owner) (WriterInterval, bool) {
	for _, interval := range p.Intervals {
		if interval.Owner == owner {
			return interval, true
		}
	}
	return WriterInterval{}, false
}

func (p WriterContinuity) ClaimedBy(sessionID, instanceID string) (WriterInterval, bool) {
	for _, interval := range p.Intervals {
		if interval.Owner.SessionID == sessionID && interval.Owner.InstanceID == instanceID {
			return interval, true
		}
	}
	return WriterInterval{}, false
}

// ContainsFrontier allows the incoming cut as the observation for a fresh
// action. Its effect still has to fall strictly after that cut.
func (i WriterInterval) ContainsFrontier(bound sessionview.DirectWatermark) bool {
	proposed := ownerlaunch.JournalSnapshot{Sequence: bound.Sequence, End: bound.End, SHA256: bound.SHA256}
	return (i.Incoming == nil || advancesJournal(i.Incoming.JournalSnapshot, proposed)) &&
		(i.RecoveryBoundary == nil || advancesJournal(recoveryJournalCoordinate(*i.RecoveryBoundary), proposed)) &&
		(i.Outgoing == nil || advancesJournal(proposed, i.Outgoing.JournalSnapshot))
}

// Through verifies the current authenticated bound against the incoming cut.
// The caller retains pin authority and verifies the journal chain where needed.
func (p WriterContinuity) Through(pin ownerlaunch.JournalSnapshot) bool {
	if p.Owner != pin.Owner || len(p.Intervals) == 0 || p.Intervals[len(p.Intervals)-1].Owner != pin.Owner {
		return false
	}
	last := p.Intervals[len(p.Intervals)-1]
	if last.RecoveryBoundary != nil && !advancesJournal(recoveryJournalCoordinate(*last.RecoveryBoundary), pin) {
		return false
	}
	if outgoing := last.Outgoing; outgoing != nil {
		return outgoing.JournalSnapshot == pin
	}
	if p.Incoming == nil {
		if p.ForkOrigin != (ForkWriterOrigin{}) {
			return pin.Sequence >= 2 && pin.Owner.SessionID == p.ForkOrigin.Child &&
				(p.Startup == nil || p.Startup.Matches(sessionview.DirectWatermark{Sequence: pin.Sequence, End: pin.End, SHA256: pin.SHA256}))
		}
		if p.Startup != nil {
			return p.Startup.Matches(sessionview.DirectWatermark{Sequence: pin.Sequence, End: pin.End, SHA256: pin.SHA256})
		}
		return pin.Sequence >= p.FirstInput.Sequence
	}
	incoming := p.Intervals[len(p.Intervals)-1].incomingJournal()
	return sameJournal(incoming, pin) && advancesJournal(incoming, pin)
}

func (p WriterContinuity) Seal(final ownerlaunch.StoppedJournalSnapshot) (WriterContinuity, error) {
	if !p.Through(final.JournalSnapshot) || final.Lock.Inode == 0 || p.Incoming != nil && final.Lock != p.Incoming.Lock {
		return WriterContinuity{}, ErrConflict
	}
	p.Intervals = append([]WriterInterval(nil), p.Intervals...)
	p.Intervals[len(p.Intervals)-1].Outgoing = &final
	return p, nil
}

func (i WriterInterval) incomingJournal() ownerlaunch.JournalSnapshot {
	journal := i.Incoming.JournalSnapshot
	if i.incomingExecutable != "" {
		journal.Executable = i.incomingExecutable
	}
	return journal
}

func (s managedResumeSource) incomingExecutable(successor supervisor.Observation) string {
	if s.update != nil {
		return filepath.Join(successor.Descriptor.AppStorePath, "bin", "snajpagent")
	}
	return ""
}

func sameJournal(a, b ownerlaunch.JournalSnapshot) bool {
	return a.Owner.SessionID == b.Owner.SessionID && a.Dotdir == b.Dotdir && a.Executable == b.Executable &&
		a.Directory == b.Directory && a.Journal == b.Journal
}

func advancesJournal(a, b ownerlaunch.JournalSnapshot) bool {
	return a.Sequence < b.Sequence && a.End < b.End ||
		a.Sequence == b.Sequence && a.End == b.End && a.SHA256 == b.SHA256
}

func managedCut(projection supervisor.ManagedResumeProjection, spec Spec, originSequence uint64, originOperation string,
	startup *sessionview.StartupAnchor, leadCut string,
) (ownerlaunch.StoppedJournalSnapshot, error) {
	if startup != nil {
		if originSequence != 0 || originOperation != "" || !matchesStartupCut(projection.Cut, leadCut, *startup) {
			return ownerlaunch.StoppedJournalSnapshot{}, ErrConflict
		}
	} else if !ownerlaunch.ValidResumeCut(projection.Cut) {
		return ownerlaunch.StoppedJournalSnapshot{}, ErrConflict
	}
	fields := strings.Split(projection.Cut, ":")
	seq := func(i int) uint64 {
		n, _ := strconv.ParseUint(fields[i], 10, 64)
		return n
	}
	prior := projection.Predecessor.Worker
	if startup == nil && (seq(9) != originSequence || fields[10] != originOperation || fields[9] == "peer") {
		return ownerlaunch.StoppedJournalSnapshot{}, ErrConflict
	}
	return ownerlaunch.StoppedJournalSnapshot{
		JournalSnapshot: ownerlaunch.JournalSnapshot{
			Owner:      projection.Owner,
			Dotdir:     filepath.Join(spec.InstanceDirectory, "members", prior.Member, "dotdir"),
			Executable: filepath.Join(projection.Predecessor.Host.Descriptor.AppStorePath, "bin", "snajpagent"),
			Directory:  ownerlaunch.JournalFileID{Device: seq(0), Inode: seq(1)},
			Journal:    ownerlaunch.JournalFileID{Device: seq(4), Inode: seq(5)},
			Sequence:   seq(6), End: seq(7), SHA256: fields[8],
		},
		Lock: ownerlaunch.JournalFileID{Device: seq(2), Inode: seq(3)},
	}, nil
}

func completeBindingPrefix(binding session.BackendBinding, members int) (session.BackendBinding, error) {
	if len(binding.Conversations) <= members || binding.Revision < 3+uint64(members)*2 {
		return session.BackendBinding{}, ErrConflict
	}
	prefix := binding
	prefix.Revision, prefix.Conversations = 3+uint64(members)*2, binding.Conversations[:members+1]
	for _, row := range prefix.Conversations {
		if row.State != "ready" {
			return session.BackendBinding{}, ErrConflict
		}
	}
	return prefix, nil
}

func digestValue(value any) string {
	body, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func (r ManagedResumeRecord) Complete() bool {
	return r.Phase == LeadProved && r.Request.Cohort == nil || r.Phase == Ready && r.Request.Cohort != nil
}

func (r ManagedResumeRecord) memberCount() int {
	if r.Request.Cohort == nil {
		return 0
	}
	return len(r.Request.Cohort.Members)
}

func (r ManagedResumeRecord) custody(previous LeadCustody, binding session.BackendBinding) LeadCustody {
	proof := LeadCustody{Spec: r.Request.Spec, Phase: previous.Phase, Binding: binding,
		Host: *r.Host, Running: *r.Running, Supervisor: *r.Supervisor, Worker: *r.Worker, Owner: *r.Owner,
		Input: previous.Input, forkOrigin: previous.forkOrigin, originalApp: previous.originalApp, adoptedUpdate: previous.adoptedUpdate}
	if proof.originalApp == "" && previous.Spec.Descriptor.AppStorePath != r.Request.Spec.Descriptor.AppStorePath {
		proof.originalApp = previous.Spec.Descriptor.AppStorePath
	}
	for i, m := range r.Members {
		proof.Members = append(proof.Members, ManagedResumeMemberCustody{Spec: r.Request.Cohort.Members[i], Worker: m.Worker, Ready: *m.Ready})
	}
	return proof
}

type resumeTransfer struct {
	Resume *ManagedResumeRecord
	Source managedResumeSource
}

// resolveResumeChain opens each explicit source link once, then checks its
// transfer against the creation and ordered, fully published prefixes.
func (c *Controller) resolveResumeChain(ctx context.Context, original continuation, binding session.BackendBinding,
	last *ManagedResumeRecord,
) (LeadCustody, WriterContinuity, []resumeTransfer, error) {
	var zero LeadCustody
	var empty WriterContinuity
	lead := original.custodyWithBinding(binding)
	writer := WriterContinuity{Owner: lead.Owner, FirstOwner: lead.Owner, FirstInput: lead.Input,
		Intervals: []WriterInterval{{Owner: lead.Owner, Worker: lead.Worker, ControlGroup: lead.Supervisor.ControlGroup, Supervisor: lead.Supervisor, FromRevision: 3, Binding: binding}}}
	var originSequence uint64
	var originOperation string
	if original.Phase == ForkProved || last != nil {
		var err error
		originSequence, originOperation, err = lead.Origin()
		if err != nil {
			return zero, empty, nil, err
		}
		if original.Phase == ForkProved {
			writer.ForkOrigin = lead.forkOrigin
		}
	}
	if last == nil {
		return lead, writer, nil, nil
	}

	var reverse []resumeTransfer
	seen := make(map[string]bool)
	for arm := last; arm != nil; {
		if err := ctx.Err(); err != nil {
			return zero, empty, nil, err
		}
		if !arm.Complete() || arm.validate(original) != nil {
			return zero, empty, nil, ErrHeld
		}
		var key string
		switch {
		case arm.Request.Archive != nil:
			key = "archive:" + arm.Request.Archive.ArchiveOperation
		case arm.Request.Cold != nil:
			key = "cold:" + arm.Request.Cold.OperationID
		case arm.Request.Recovery != nil:
			key = "recovery:" + arm.Request.Recovery.OperationID
		case arm.Request.Update != nil:
			key = "update:" + arm.Request.Update.OperationID
		}
		if key != "" && seen[key] {
			return zero, empty, nil, ErrHeld
		}
		seen[key] = true
		source, err := c.loadResumeSource(ctx, arm.Request.Archive, arm.Request.Cold, arm.Request.Update, arm.Request.Recovery)
		if err != nil {
			return zero, empty, nil, err
		}
		reverse = append(reverse, resumeTransfer{Resume: arm, Source: source})
		arm = source.completed()
	}
	transfers := make([]resumeTransfer, 0, len(reverse))
	owners := map[string]bool{lead.Owner.InstanceID: true}
	for i := len(reverse) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return zero, empty, nil, err
		}
		step := reverse[i]
		r := step.Resume
		prefix, err := completeBindingPrefix(binding, r.memberCount())
		if err != nil {
			return zero, empty, nil, err
		}
		if len(lead.Members) > r.memberCount() || owners[r.Owner.InstanceID] {
			return zero, empty, nil, ErrConflict
		}
		lead.Binding = prefix
		if checkResumeRequest(r.Request, original.Spec, lead, step.Source) != nil || !step.Source.matchesPredecessor(lead) ||
			!step.Source.matchesSuccessor(r.Running) {
			return zero, empty, nil, ErrConflict
		}
		for j, previous := range lead.Members {
			next := r.Request.Cohort.Members[j]
			prior := next.Request.ManagedResume
			if prior.Predecessor.Worker != previous.Worker || prior.Owner != previous.Ready.Owner ||
				next.FirstInput != previous.Spec.FirstInput || !reflect.DeepEqual(next.Startup, previous.Spec.Startup) {
				return zero, empty, nil, ErrConflict
			}
		}
		projection := r.Request.Spec.Worker.ManagedResume
		cut, err := managedCut(projection, original.Spec, originSequence, originOperation, nil, "")
		if err != nil {
			return zero, empty, nil, ErrConflict
		}
		if step.Source.recovery != nil && c.VerifyRecovery != nil {
			if err := c.VerifyRecovery(ctx, *step.Source.recovery, *r); err != nil {
				return zero, empty, nil, err
			}
		}
		current := &writer.Intervals[len(writer.Intervals)-1]
		if current.Incoming != nil && (!sameJournal(current.incomingJournal(), cut.JournalSnapshot) ||
			current.Incoming.Lock != cut.Lock || !advancesJournal(current.Incoming.JournalSnapshot, cut.JournalSnapshot)) {
			return zero, empty, nil, ErrConflict
		}
		current.Binding, current.Outgoing = prefix, &cut
		lead = r.custody(lead, prefix)
		if update := step.Source.update; update != nil {
			lead.adoptedUpdate = UpdateLaunchPackages{Link: *r.Request.Update, SourceApp: update.SourceApp, TargetApp: update.TargetApp}
		}
		owners[lead.Owner.InstanceID] = true
		incoming, err := step.incoming(cut)
		if err != nil {
			return zero, empty, nil, err
		}
		writer.Owner, writer.Incoming = lead.Owner, &incoming
		writer.Intervals = append(writer.Intervals, WriterInterval{Owner: lead.Owner, Worker: lead.Worker,
			ControlGroup: lead.Supervisor.ControlGroup, Supervisor: lead.Supervisor, FromRevision: prefix.Revision, Binding: prefix, Incoming: &incoming,
			incomingExecutable: step.Source.incomingExecutable(lead.Supervisor)})
		transfers = append(transfers, step)
	}
	lead.Binding = binding
	writer.Intervals[len(writer.Intervals)-1].Binding = binding
	return lead, writer, transfers, nil
}

func (a ManagedResumeCutProof) matches(request ManagedResumeSpec, binding session.BackendBinding, cut ownerlaunch.StoppedJournalSnapshot,
	sequence uint64, operation string,
) bool {
	lead := request.Spec.Worker.ManagedResume
	if a.BindingRevision != binding.Revision || a.BindingSHA256 != digestValue(binding) ||
		a.OriginSequence != sequence || a.OriginOperation != operation ||
		a.Lead != (SealedResumeWriter{Worker: lead.Predecessor, Journal: cut, ReadySHA256: lead.ReadySHA256}) {
		return false
	}
	if request.Cohort == nil {
		return len(a.Members) == 0
	}
	if len(request.Cohort.Members) != len(a.Members) {
		return false
	}
	for i, m := range request.Cohort.Members {
		prior := m.Request.ManagedResume
		cut, err := managedCut(prior, request.Spec, m.FirstInput.Sequence, m.FirstInput.RequestID, m.Startup, lead.Cut)
		if err != nil || a.Members[i] != (SealedResumeWriter{Worker: prior.Predecessor, Journal: cut, ReadySHA256: prior.ReadySHA256}) {
			return false
		}
	}
	return true
}

// ReadWriterContinuity reopens the original continuation under an already
// admitted read. Exact current custody is compared before returning evidence.
func (c *Controller) ReadWriterContinuity(ctx context.Context, current LeadCustody, archive *ManagedResumeArchive) (WriterContinuity, error) {
	return c.readWriterContinuity(ctx, current, archive, nil)
}

func (c *Controller) readWriterContinuity(ctx context.Context, current LeadCustody, archive *ManagedResumeArchive,
	boundaries *recoveryWriterBoundaries,
) (WriterContinuity, error) {
	r, err := c.loadOriginalForCustody(current)
	if err != nil {
		return WriterContinuity{}, err
	}
	last := r.Resume
	if archive != nil {
		last = archive.Completed
	}
	lead, proof, transfers, err := c.resolveResumeChain(ctx, *r, current.Binding, last)
	if err != nil || !reflect.DeepEqual(lead, current) || boundaries == nil && recoveryInResumeChain(transfers) {
		return WriterContinuity{}, ErrHeld
	}
	if boundaries != nil {
		if err := boundaries.bind(&proof); err != nil {
			return WriterContinuity{}, err
		}
	}
	if archive != nil {
		return proof.Seal(archive.Lead.Journal)
	}
	return proof, nil
}

type RecoveryLaunchPackages struct {
	Link                 ManagedRecoveryResumeLink
	SourceApp, TargetApp string
}

// ReadRecoveryLaunchPackages verifies the ownership chain for a package
// selector. Its result has no transcript or action authority.
func (c *Controller) ReadRecoveryLaunchPackages(ctx context.Context, current LeadCustody, archive *ManagedResumeArchive,
) (string, []RecoveryLaunchPackages, error) {
	r, err := c.loadOriginalForCustody(current)
	if err != nil {
		return "", nil, err
	}
	last := r.Resume
	if archive != nil {
		last = archive.Completed
	}
	lead, interval, transfers, err := c.resolveResumeChain(ctx, *r, current.Binding, last)
	if err != nil || !reflect.DeepEqual(lead, current) || archive != nil && !ManagedResumeCutProof(*archive).matchesLead(lead, interval) {
		return "", nil, ErrHeld
	}
	var recovered []RecoveryLaunchPackages
	for _, step := range transfers {
		if step.Source.recovery == nil {
			continue
		}
		if c.VerifyRecovery == nil || step.Resume.Request.Recovery == nil {
			return "", nil, ErrHeld
		}
		source := step.Source.recovery
		recovered = append(recovered, RecoveryLaunchPackages{
			Link: *step.Resume.Request.Recovery, SourceApp: source.SourceApp, TargetApp: source.TargetApp,
		})
	}
	return r.Spec.Descriptor.AppStorePath, recovered, ctx.Err()
}

func (c *Controller) loadOriginalForCustody(current LeadCustody) (*continuation, error) {
	path, err := c.continuationPathForSlug(current.Spec.Descriptor.Slug)
	if err != nil {
		return nil, err
	}
	if c.retiredContinuation != "" {
		path = c.retiredContinuation
	}
	r, err := readContinuation(path)
	if err != nil {
		return nil, err
	}
	if r.Spec.creationRef().Session != current.Spec.creationRef().Session ||
		r.Spec.ReceiptID != current.Spec.ReceiptID || r.Spec.validate(c.Bindings.Workspace) != nil ||
		r.validate(r.Spec) != nil || r.Phase != InputProved && r.Phase != ForkProved {
		return nil, ErrConflict
	}
	return r, nil
}

// ArchivedLead selects an exact archive predecessor even if its replacement
// continuation has already been accepted or partially issued.
func (c *Controller) ArchivedLead(ctx context.Context, original LeadCustody, archive ManagedResumeArchive) (LeadCustody, error) {
	r, err := c.loadOriginalForCustody(original)
	if err != nil || !reflect.DeepEqual(r.custodyWithBinding(original.Binding), original) {
		return LeadCustody{}, ErrHeld
	}
	lead, proof, _, err := c.resolveResumeChain(ctx, *r, original.Binding, archive.Completed)
	if err != nil {
		return LeadCustody{}, ErrHeld
	}
	if !ManagedResumeCutProof(archive).matchesLead(lead, proof) {
		return LeadCustody{}, ErrHeld
	}
	return lead, nil
}

func (a ManagedResumeCutProof) matchesLead(lead LeadCustody, proof WriterContinuity) bool {
	sequence, operation, err := lead.Origin()
	return err == nil && a.OriginSequence == sequence && a.OriginOperation == operation &&
		a.BindingRevision == lead.Binding.Revision && a.BindingSHA256 == digestValue(lead.Binding) &&
		a.Lead.ReadySHA256 == digestValue(lead) && a.Lead.Worker.Host == lead.Supervisor &&
		a.Lead.Worker.Worker == lead.Worker && proof.Through(a.Lead.Journal.JournalSnapshot)
}

// CompletedResume returns the whole arm for a new terminal archive. Partial
// cohort publication never qualifies. The caller retains destination EX.
func (c *Controller) CompletedResume(ctx context.Context, current LeadCustody) (*ManagedResumeRecord, error) {
	r, err := c.loadOriginalForCustody(current)
	if err != nil {
		return nil, err
	}
	lead, _, _, err := c.resolveResumeChain(ctx, *r, current.Binding, r.Resume)
	if err != nil || !reflect.DeepEqual(lead, current) {
		return nil, ErrHeld
	}
	return r.Resume, nil
}

func (c *Controller) OriginalInputOwner(current LeadCustody) (ownerlaunch.Owner, error) {
	r, err := c.loadOriginalForCustody(current)
	if err != nil || r.Input == nil || *r.Input != current.Input {
		return ownerlaunch.Owner{}, ErrHeld
	}
	return *r.Owner, nil
}

// ReadMemberWriterContinuity joins each transfer to the member's original
// accepted assignment and the exact Ready of its current invocation.
// ReadMemberWriterContinuity uses the admitted original and current Ready
// evidence. A whole-session Fork also needs the exact role ref from the
// accepted receipt and original worker stage, together with the peer Startup.
func (c *Controller) ReadMemberWriterContinuity(ctx context.Context, lead LeadCustody, archive *ManagedResumeArchive,
	firstRef supervisor.WorkerRequestRef, first, current supervisor.WorkerReceipt, currentRef supervisor.WorkerRequestRef,
	input sessionview.Receipt, readyRevision uint64, digest func(supervisor.WorkerRequestRef, supervisor.WorkerReceipt) string,
	startup *sessionview.StartupAnchor, forkRoles ...ownerlaunch.ForkRoleRef,
) (WriterContinuity, error) {
	return c.readMemberWriterContinuity(ctx, lead, archive, nil, firstRef, first, current, currentRef, input, readyRevision, digest, startup, forkRoles...)
}

func (c *Controller) readMemberWriterContinuity(ctx context.Context, lead LeadCustody, archive *ManagedResumeArchive,
	boundaries *recoveryWriterBoundaries, firstRef supervisor.WorkerRequestRef, first, current supervisor.WorkerReceipt,
	currentRef supervisor.WorkerRequestRef, input sessionview.Receipt, readyRevision uint64,
	digest func(supervisor.WorkerRequestRef, supervisor.WorkerReceipt) string, startup *sessionview.StartupAnchor,
	forkRoles ...ownerlaunch.ForkRoleRef,
) (WriterContinuity, error) {
	var zero WriterContinuity
	record, err := c.loadOriginalForCustody(lead)
	if err != nil || digest == nil || startup == nil && !inputMatches(input, input.RequestID) ||
		startup != nil && (!startup.Valid() || input != (sessionview.Receipt{})) ||
		first.PreviousOwner != (ownerlaunch.Owner{}) || first.State != supervisor.WorkerReady ||
		first.RequestID != firstRef.RequestID {
		return zero, ErrHeld
	}
	var fork ForkWriterOrigin
	if record.Spec.isWholeTeamFork() {
		if len(forkRoles) != 1 || startup == nil {
			return zero, ErrHeld
		}
		role, root := forkRoles[0], record.Spec.Worker.ForkRole
		bound := slices.Contains(lead.Binding.Conversations, session.BackendConversation{
			Address: firstRef.Member, Incarnation: firstRef.MemberIncarnation, NativeID: first.Owner.SessionID, State: "ready",
		})
		if !bound || !role.Valid() || role.Address != firstRef.Member || role.Address == "lead" || role.Operation != root.Operation ||
			role.Child != first.Owner.SessionID || role.Child == root.Child || role.Source == root.Source {
			return zero, ErrConflict
		}
		fork = ForkWriterOrigin{Child: role.Child, Operation: role.Operation, SeedSHA256: role.SHA256, Role: role}
	} else if len(forkRoles) != 0 {
		return zero, ErrConflict
	}
	last := record.Resume
	if archive != nil {
		last = archive.Completed
	}
	got, _, transfers, err := c.resolveResumeChain(ctx, *record, lead.Binding, last)
	if err != nil || !reflect.DeepEqual(got, lead) || boundaries == nil && recoveryInResumeChain(transfers) {
		return zero, ErrConflict
	}
	proof := WriterContinuity{FirstOwner: first.Owner, FirstInput: input, Startup: startup, ForkOrigin: fork}
	interval := WriterInterval{}
	ready, ref := first, firstRef
	host := *record.Supervisor
	fromRevision := readyRevision
	seenOwners := map[string]bool{first.Owner.InstanceID: true}
	for _, step := range transfers {
		r := step.Resume
		prefix, err := completeBindingPrefix(lead.Binding, r.memberCount())
		if err != nil {
			return zero, err
		}
		if r.Request.Cohort != nil {
			for i, m := range r.Request.Cohort.Members {
				if m.Request.Member != firstRef.Member {
					continue
				}
				prior, next := m.Request.ManagedResume, r.Members[i]
				cut, err := managedCut(prior, lead.Spec, input.Sequence, input.RequestID, startup, r.Request.Spec.Worker.ManagedResume.Cut)
				if err != nil || m.FirstInput != input || !reflect.DeepEqual(m.Startup, startup) || m.Request.AddID != firstRef.AddID ||
					m.Request.MemberIncarnation != firstRef.MemberIncarnation || prior.Predecessor.Worker != ref ||
					prior.Owner != ready.Owner || prior.Predecessor.Host != host || ready.Owner.BootID != host.BootID ||
					prior.ReadySHA256 != digest(ref, ready) || readyRevision > prefix.Revision ||
					seenOwners[next.Ready.Owner.InstanceID] || interval.Incoming != nil &&
					(!sameJournal(interval.incomingJournal(), cut.JournalSnapshot) || interval.Incoming.Lock != cut.Lock ||
						!advancesJournal(interval.Incoming.JournalSnapshot, cut.JournalSnapshot)) {
					return zero, ErrConflict
				}
				interval.Owner, interval.Worker = ready.Owner, ref
				interval.ControlGroup, interval.Supervisor = host.ControlGroup, host
				interval.FromRevision, interval.Binding, interval.Outgoing = fromRevision, prefix, &cut
				proof.Intervals = append(proof.Intervals, interval)
				incoming, err := step.incoming(cut)
				if err != nil {
					return zero, err
				}
				interval = WriterInterval{Incoming: &incoming, incomingExecutable: step.Source.incomingExecutable(*r.Supervisor)}
				fromRevision = prefix.Revision
				ready, ref = *next.Ready, next.Worker
				seenOwners[ready.Owner.InstanceID] = true
				break
			}
		}
		host = *r.Supervisor
	}
	if ready != current || ref != currentRef || ready.Owner.BootID != host.BootID ||
		len(proof.Intervals) == 0 && len(transfers) > 0 && readyRevision <= 3+uint64(transfers[len(transfers)-1].Resume.memberCount())*2 {
		return zero, ErrConflict
	}
	proof.Owner, proof.Incoming = ready.Owner, interval.Incoming
	interval.Owner, interval.Worker = ready.Owner, ref
	interval.ControlGroup, interval.Supervisor = host.ControlGroup, host
	interval.FromRevision, interval.Binding = fromRevision, lead.Binding
	proof.Intervals = append(proof.Intervals, interval)
	if boundaries != nil {
		if err := boundaries.bind(&proof); err != nil {
			return zero, err
		}
	}
	if archive != nil {
		for _, member := range archive.Members {
			if member.Worker.Worker == ref && member.Worker.Host == host && member.ReadySHA256 == digest(ref, ready) {
				return proof.Seal(member.Journal)
			}
		}
		return zero, ErrHeld
	}
	return proof, nil
}

// Earlier readers cannot bridge a recovery boundary. The recovery interval
// has a separate owner, boundary, scope and negotiated reader.
func recoveryInResumeChain(transfers []resumeTransfer) bool {
	return slices.ContainsFunc(transfers, func(step resumeTransfer) bool { return step.Resume.Request.Recovery != nil })
}

// FromRemoval proves the original continuation held by one already admitted
// terminal removal selector. It never consults a later binding at the slug.
func (c Controller) FromRemoval(ctx context.Context, path string, accepted CreationRef,
	binding session.BackendBinding, verify TeamBindingRead,
) (Controller, LeadCustody, error) {
	root := userstate.WorkspaceDirectory(c.Bindings.Root, "removed", c.Bindings.Workspace)
	directory := filepath.Dir(path)
	if ctx.Err() != nil || filepath.Base(path) != "continuation.json" || filepath.Base(directory) != "snajpagent-selectors" ||
		filepath.Dir(filepath.Dir(directory)) != root || filepath.Clean(path) != path {
		return Controller{}, LeadCustody{}, ErrConflict
	}
	r, err := readContinuation(path)
	if err != nil || r.Spec.creationRef() != accepted || r.Spec.validate(c.Bindings.Workspace) != nil ||
		(r.Phase != InputProved && r.Phase != ForkProved) || r.validate(r.Spec) != nil {
		return Controller{}, LeadCustody{}, ErrConflict
	}
	if verify != nil {
		if err := r.verifyTeamBinding(ctx, binding, verify); err != nil {
			return Controller{}, LeadCustody{}, err
		}
	} else if !reflect.DeepEqual(binding, readyBinding(r.Spec, *r.Owner)) {
		return Controller{}, LeadCustody{}, ErrConflict
	}
	c.retiredContinuation = path
	return c, r.custodyWithBinding(binding), ctx.Err()
}
