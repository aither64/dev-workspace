//go:build linux

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

// SnajpagentArchiveCohort freezes the ordered ready members in the same
// lifecycle record as the lead. Only an active or closing IRC grant needs a
// second, immutable idle cut. The sampled files and owner remain original.
type SnajpagentArchiveCohort struct {
	NativeTeamFallback bool                            `json:"native_team_fallback,omitempty"`
	NativeDirect       bool                            `json:"native_direct,omitempty"`
	PrimaryDaybreak    bool                            `json:"primary_daybreak,omitempty"`
	RosterSHA256       string                          `json:"roster_sha256"`
	AttemptsSHA256     string                          `json:"attempts_sha256"`
	IRC                *teamruntime.SnajpagentIRCGrant `json:"irc,omitempty"`
	RoomIRC            *teamruntime.SnajpagentIRCRoom  `json:"room_irc,omitempty"`
	Members            []SnajpagentArchiveMemberSeal   `json:"members"`
	Final              *SnajpagentArchiveCohortCut     `json:"final,omitempty"`
}

func (c SnajpagentArchiveCohort) providerIdentity() snajpagentCreationIdentity {
	return snajpagentCreationIdentity{
		NativeTeamFallback: c.NativeTeamFallback, NativeDirect: c.NativeDirect, PrimaryDaybreak: c.PrimaryDaybreak,
	}
}

type SnajpagentArchiveMemberSeal struct {
	ReadySHA256 string                              `json:"ready_sha256"`
	FirstInput  sessionview.Receipt                 `json:"first_input"`
	Startup     sessionview.StartupAnchor           `json:"startup,omitzero"`
	Worker      supervisor.ManagedResumePredecessor `json:"worker"`
	Sampled     ownerlaunch.StoppedJournalSnapshot  `json:"sampled"`
	Request     sessionview.PrepareShutdownRequest  `json:"prepare"`
	Receipt     *sessionview.PrepareShutdownReceipt `json:"receipt,omitempty"`
}

type SnajpagentArchiveCohortCut struct {
	RosterSHA256       string                               `json:"roster_sha256"`
	ReleasedGeneration string                               `json:"released_generation"`
	Lead               ownerlaunch.StoppedJournalSnapshot   `json:"lead"`
	Members            []ownerlaunch.StoppedJournalSnapshot `json:"members"`
}

// A legacy mixed Room can refuse the protected history projection after
// the native idle, owner and watermark checks. Keep the actual refusal.
// It never proves direct coverage or authorizes Resume.
func (r SnajpagentArchiveRecord) ProjectionRefusal(receipt *sessionview.PrepareShutdownReceipt) bool {
	return r.Cohort != nil && r.Cohort.RoomIRC != nil && r.authBound() && receipt != nil &&
		receipt.Status == sessionview.Rejected && receipt.ScopedFor(receipt.Request) &&
		receipt.Detail == "protected Team history is unavailable"
}

func (r SnajpagentArchiveRecord) NeedsArchiveVerifier() bool {
	if r.Cohort == nil {
		return false
	}
	needed := r.ProjectionRefusal(r.Receipt)
	if r.Receipt != nil && r.Receipt.Status == sessionview.Rejected && !needed {
		return false
	}
	for _, member := range r.Cohort.Members {
		if member.Receipt != nil && member.Receipt.Status == sessionview.Rejected {
			if !r.ProjectionRefusal(member.Receipt) {
				return false
			}
			needed = true
		}
	}
	return needed
}

func (r SnajpagentArchiveRecord) leadShutdownRecorded() bool {
	return r.Receipt != nil && r.Receipt.ScopedFor(r.Request) && (r.Receipt.Status == sessionview.Prepared || r.ProjectionRefusal(r.Receipt))
}

// ReleaseGeneration names the retained live transport that requires a final cut.
func (c SnajpagentArchiveCohort) ReleaseGeneration() string {
	if c.RoomIRC != nil && c.RoomIRC.State != "revoked" {
		return c.RoomIRC.Generation
	}
	if c.IRC != nil {
		return c.IRC.Generation
	}
	return ""
}

func (m SnajpagentArchiveMemberSeal) matchesOrigin(input sessionview.Receipt, startup *sessionview.StartupAnchor) bool {
	return m.FirstInput == input && (startup == nil && m.Startup == (sessionview.StartupAnchor{}) ||
		startup != nil && m.Startup == *startup)
}

func (m SnajpagentArchiveMemberSeal) matchesProof(proof sessionview.PrepareShutdownProof, authBound bool) bool {
	return (authBound || proof.DirectCovered) && (authBound && proof.DirectCovered) == (proof.AuthRevision != "") && proof.Startup == m.Startup &&
		proof.InitialSequence == m.FirstInput.Sequence && proof.InitialRequestID == m.FirstInput.RequestID
}

func (m SnajpagentArchiveMemberSeal) validOrigin(full bool) bool {
	if full {
		return m.FirstInput == (sessionview.Receipt{}) && m.Startup.Matches(archiveShutdownWatermark(m.Sampled))
	}
	return m.Startup == (sessionview.StartupAnchor{}) && m.FirstInput.Status == sessionview.Committed &&
		m.FirstInput.Event == "input_received" && m.FirstInput.Sequence > 0 && m.FirstInput.Sequence < m.Sampled.Sequence &&
		snajpagentNativeID.MatchString(m.FirstInput.RequestID)
}

func (r SnajpagentArchiveRecord) LeadCut() SnajpagentArchiveSample {
	sample := r.Sample
	if r.Cohort != nil && r.Cohort.Final != nil {
		sample.Journal = r.Cohort.Final.Lead
	}
	return sample
}

func (c SnajpagentArchiveCohort) memberCut(index int) ownerlaunch.StoppedJournalSnapshot {
	if c.Final != nil {
		return c.Final.Members[index]
	}
	return c.Members[index].Sampled
}

func archiveFinalJournalMatches(sampled, final ownerlaunch.StoppedJournalSnapshot) bool {
	if !messageDigestPattern.MatchString(sampled.SHA256) || !messageDigestPattern.MatchString(final.SHA256) ||
		sampled.Sequence == 0 || sampled.End == 0 || final.Sequence > math.MaxInt64 || final.End > math.MaxInt64 ||
		(final != sampled && (final.Sequence <= sampled.Sequence || final.End <= sampled.End)) {
		return false
	}
	final.Sequence, final.End, final.SHA256 = sampled.Sequence, sampled.End, sampled.SHA256
	return final == sampled
}

func (c SnajpagentArchiveCohort) valid(record SnajpagentArchiveRecord) bool {
	if !messageDigestPattern.MatchString(c.RosterSHA256) || !messageDigestPattern.MatchString(c.AttemptsSHA256) || len(c.Members) == 0 || record.Sample.Target.BindingRevision != 3+2*uint64(len(c.Members)) ||
		record.Sample.Owner.BootID != record.Sample.Worker.Host.BootID ||
		!snajpagentNativeID.MatchString(record.Sample.Owner.SessionID) || !snajpagentNativeID.MatchString(record.Sample.Owner.InstanceID) ||
		record.Sample.Owner.PID <= 0 || record.Sample.Owner.StartTicks == 0 || record.Request.Generation > math.MaxInt64 ||
		record.Sample.InitialSequence >= record.Sample.Journal.Sequence || record.Request.RequestID == record.Sample.InitialRequestID ||
		!archiveFinalJournalMatches(record.Sample.Journal, record.LeadCut().Journal) {
		return false
	}
	authBound := c.providerIdentity().authBound()
	if authBound && c.RoomIRC == nil || c.NativeDirect && c.NativeTeamFallback || c.PrimaryDaybreak && !c.NativeDirect {
		return false
	}
	if c.RoomIRC != nil && record.Receipt != nil && record.Receipt.Status == sessionview.Prepared {
		proof := record.Receipt.Proof
		if (authBound && proof.DirectCovered) != (proof.AuthRevision != "") {
			return false
		}
	}
	sampled := record.Phase == "sampled" || record.Phase == "quiescing"
	generation := c.ReleaseGeneration()
	if generation == "" && c.Final != nil || generation != "" && !sampled && c.Final == nil || record.Phase == "sampled" && c.Final != nil {
		return false
	}
	if c.IRC != nil && (c.IRC.State != "enabled" && c.IRC.State != "closing" || c.IRC.LeadSession != record.Sample.Owner.SessionID ||
		c.IRC.LeadInstance != record.Sample.Owner.InstanceID || c.IRC.RosterRevision != record.Sample.Target.BindingRevision-3 || !queueClientMessageIDPattern.MatchString(c.IRC.Generation) ||
		!strings.HasPrefix(c.IRC.Endpoint, "team/") || !snajpagentNativeID.MatchString(strings.TrimPrefix(c.IRC.Endpoint, "team/"))) {
		return false
	}
	if c.RoomIRC != nil && (c.IRC != nil || !c.matchesRoom(record)) {
		return false
	}
	if c.Final != nil && (!messageDigestPattern.MatchString(c.Final.RosterSHA256) || c.Final.RosterSHA256 == c.RosterSHA256 ||
		c.Final.ReleasedGeneration != generation || len(c.Final.Members) != len(c.Members) ||
		!archiveFinalJournalMatches(record.Sample.Journal, c.Final.Lead)) {
		return false
	}
	addresses, adds, incarnations := map[string]bool{}, map[string]bool{}, map[string]bool{record.Sample.LeadIncarnation: true}
	sessions := map[string]bool{record.Sample.Owner.SessionID: true}
	instances := map[string]bool{record.Sample.Owner.InstanceID: true}
	ids := map[string]bool{record.Request.RequestID: true, record.Sample.InitialRequestID: true}
	files := map[ownerlaunch.JournalFileID]bool{record.Sample.Journal.Directory: true, record.Sample.Journal.Journal: true, record.Sample.Journal.Lock: true}
	grantMatched := c.IRC == nil
	readyCount, refusalCount := 0, 0
	unfinished := !record.leadShutdownRecorded()
	for i, m := range c.Members {
		ref, owner := m.Worker.Worker, m.Sampled.Owner
		if !m.Worker.Valid() || ref.Member == "lead" || m.Worker.Host != record.Sample.Worker.Host || owner.BootID != m.Worker.Host.BootID ||
			!snajpagentNativeID.MatchString(owner.SessionID) || !snajpagentNativeID.MatchString(owner.InstanceID) || owner.PID <= 0 || owner.StartTicks == 0 ||
			addresses[ref.Member] || adds[ref.AddID] || incarnations[ref.MemberIncarnation] || sessions[owner.SessionID] || instances[owner.InstanceID] ||
			!messageDigestPattern.MatchString(m.ReadySHA256) || !m.validOrigin(c.RoomIRC != nil) ||
			m.Sampled.Dotdir != filepath.Join(filepath.Dir(record.Sample.Socket), "members", ref.Member, "dotdir") ||
			m.Sampled.Executable != record.Sample.Journal.Executable || m.Sampled.Directory.Inode == 0 || m.Sampled.Journal.Inode == 0 || m.Sampled.Lock.Inode == 0 ||
			m.Sampled.Directory == m.Sampled.Journal || m.Sampled.Directory == m.Sampled.Lock || m.Sampled.Journal == m.Sampled.Lock ||
			files[m.Sampled.Directory] || files[m.Sampled.Journal] || files[m.Sampled.Lock] ||
			!snajpagentArchiveRequestID.MatchString(m.Request.RequestID) || m.Request.RequestID == m.FirstInput.RequestID ||
			!archiveFinalJournalMatches(m.Sampled, c.memberCut(i)) || ids[m.Request.RequestID] || ids[m.FirstInput.RequestID] {
			return false
		}
		addresses[ref.Member], adds[ref.AddID], incarnations[ref.MemberIncarnation] = true, true, true
		sessions[owner.SessionID], instances[owner.InstanceID], ids[m.Request.RequestID] = true, true, true
		if m.FirstInput.RequestID != "" {
			ids[m.FirstInput.RequestID] = true
		}
		files[m.Sampled.Directory], files[m.Sampled.Journal], files[m.Sampled.Lock] = true, true, true
		if c.IRC != nil && ref.Member == c.IRC.Member {
			grantMatched = ref.AddID == c.IRC.AddID && ref.MemberIncarnation == c.IRC.MemberIncarnation &&
				c.IRC.MemberSession == owner.SessionID && c.IRC.MemberInstance == owner.InstanceID
		}
		cut := c.memberCut(i)
		if m.Request.Owner != (sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID}) ||
			m.Request.Watermark != (sessionview.DirectWatermark{Sequence: cut.Sequence, End: cut.End, SHA256: cut.SHA256}) ||
			m.Request.Generation > math.MaxInt64 || (sampled || unfinished) && m.Request.Generation != 0 {
			return false
		}
		if m.Receipt == nil {
			unfinished = true
			continue
		}
		if m.Request.Generation == 0 || !m.Receipt.ScopedFor(m.Request) {
			return false
		}
		switch m.Receipt.Status {
		case sessionview.Prepared:
			proof := m.Receipt.Proof
			if !m.matchesProof(proof, authBound) {
				return false
			}
			readyCount++
		case sessionview.Rejected:
			// Only the last issued request can be the terminal refusal.
			// Earlier projection refusals still belong to this same attempt.
			later := i+1 < len(c.Members) && c.Members[i+1].Request.Generation != 0
			if record.ProjectionRefusal(m.Receipt) && (record.Phase != "rejected" || later) {
				readyCount++
				continue
			}
			refusalCount++
			unfinished = true
		default:
			return false
		}
	}
	if !grantMatched {
		return false
	}
	switch record.Phase {
	case "prepared", "draining", "drained":
		return readyCount == len(c.Members)
	case "rejected":
		return record.Receipt != nil && (record.leadShutdownRecorded() && refusalCount == 1 ||
			record.Receipt.Status == sessionview.Rejected && refusalCount == 0)
	default:
		return refusalCount == 0
	}
}

func (c SnajpagentArchiveCohort) matchesRoom(record SnajpagentArchiveRecord) bool {
	room := c.RoomIRC
	sample := record.Sample
	if !snajpagentNativeID.MatchString(room.Generation) ||
		(room.State != "enabled" && room.State != "closing" && room.State != "revoked") ||
		!strings.HasPrefix(room.Endpoint, "team/") || !snajpagentNativeID.MatchString(strings.TrimPrefix(room.Endpoint, "team/")) ||
		room.RosterRevision != sample.Target.BindingRevision-3 ||
		room.SupervisorSHA256 != inputdelivery.Digest(sample.Worker.Host.WorkerHost()) || len(room.Owners) != len(c.Members)+1 {
		return false
	}
	if !archiveRoomOwner(room.Owners[0], sample.Worker.Worker, sample.Owner) {
		return false
	}
	for i, peer := range c.Members {
		if !archiveRoomOwner(room.Owners[i+1], peer.Worker.Worker, peer.Sampled.Owner) {
			return false
		}
	}
	return true
}

func archiveRoomOwner(got teamruntime.SnajpagentIRCRoomOwner, ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner) bool {
	return got == (teamruntime.SnajpagentIRCRoomOwner{
		Address: ref.Member, WorkerSHA256: inputdelivery.Digest(ref), Session: owner.SessionID, Instance: owner.InstanceID,
	})
}

// AdvancesCohort compares both copies of a paired lifecycle record. Only one
// persisted final cut or one prepare checkpoint may be added at a time.
func (r SnajpagentArchiveRecord) AdvancesCohort(previous SnajpagentArchiveRecord) bool {
	if r.Schema != previous.Schema || !reflect.DeepEqual(r.CompletedResume, previous.CompletedResume) || r.Cohort == nil || previous.Cohort == nil || r.Sample != previous.Sample ||
		!previous.Valid(previous.OperationID, previous.Sample.Target.Session.Workspace, previous.Sample.Target.Session.Slug) ||
		r.OperationID != previous.OperationID || !r.Valid(r.OperationID, r.Sample.Target.Session.Workspace, r.Sample.Target.Session.Slug) {
		return false
	}
	a, b := previous.Cohort, r.Cohort
	if a.providerIdentity() != b.providerIdentity() || a.RosterSHA256 != b.RosterSHA256 || a.AttemptsSHA256 != b.AttemptsSHA256 || !reflect.DeepEqual(a.IRC, b.IRC) || !reflect.DeepEqual(a.RoomIRC, b.RoomIRC) || len(a.Members) != len(b.Members) ||
		r.Request.RequestID != previous.Request.RequestID || r.Request.Owner != previous.Request.Owner {
		return false
	}
	finalized := a.Final == nil && b.Final != nil
	if !finalized && (!reflect.DeepEqual(a.Final, b.Final) || r.Request.Watermark != previous.Request.Watermark) {
		return false
	}
	changes := 0
	compare := func(before, after sessionview.PrepareShutdownRequest, prior, next *sessionview.PrepareShutdownReceipt) bool {
		if before.RequestID != after.RequestID || before.Owner != after.Owner ||
			(!finalized && before.Watermark != after.Watermark) || before.Generation != 0 && before.Generation != after.Generation ||
			prior != nil && !reflect.DeepEqual(prior, next) {
			return false
		}
		if before.Generation != after.Generation {
			if next != nil {
				return false
			}
			changes++
		}
		if prior == nil && next != nil {
			changes++
		}
		return true
	}
	if !compare(previous.Request, r.Request, previous.Receipt, r.Receipt) {
		return false
	}
	for i, m := range b.Members {
		prior := a.Members[i]
		if m.ReadySHA256 != prior.ReadySHA256 || m.FirstInput != prior.FirstInput || m.Startup != prior.Startup || m.Worker != prior.Worker || m.Sampled != prior.Sampled ||
			!compare(prior.Request, m.Request, prior.Receipt, m.Receipt) {
			return false
		}
	}
	if finalized {
		return previous.Phase == "quiescing" && r.Phase == "quiescing" && changes == 0
	}
	switch previous.Phase {
	case "rejected":
		return previous.NeedsArchiveVerifier() && r.Phase == "bound" && changes == 0
	case "sampled":
		return r.Phase == "quiescing" && changes == 0
	case "quiescing":
		return r.Phase == "bound" && r.Request.Generation != 0 && changes == 1
	case "bound":
		return (r.Phase == "bound" || r.Phase == "rejected") && changes == 1 || r.Phase == "prepared" && changes == 0
	case "prepared":
		return r.Phase == "draining" && changes == 0
	case "draining":
		return r.Phase == "drained" && changes == 0
	default:
		return false
	}
}

// finishSnajpagentCohortCut accepts only fresh, independently proved idle cuts
// and the exact durable revocation of the sampled grant. It proves continuity
// for every changed writer before returning the single pair update.
func finishSnajpagentCohortCut(ctx context.Context, record SnajpagentArchiveRecord, roster teamruntime.SnajpagentRoster,
	lead ownerlaunch.StoppedJournalSnapshot, members []ownerlaunch.StoppedJournalSnapshot,
	chain func(context.Context, ownerlaunch.StoppedJournalSnapshot, ownerlaunch.StoppedJournalSnapshot) error,
) (SnajpagentArchiveRecord, error) {
	c := record.Cohort
	if ctx.Err() != nil || chain == nil || record.Phase != "quiescing" || c == nil || c.ReleaseGeneration() == "" || c.Final != nil ||
		!record.Valid(record.OperationID, record.Sample.Target.Session.Workspace, record.Sample.Target.Session.Slug) ||
		len(c.Members) != len(members) || !c.matchesRevokedRoster(roster) {
		return SnajpagentArchiveRecord{}, sessionlaunch.ErrHeld
	}
	final := *c
	final.Final = &SnajpagentArchiveCohortCut{RosterSHA256: inputdelivery.Digest(roster), ReleasedGeneration: c.ReleaseGeneration(),
		Lead: lead, Members: slices.Clone(members)}
	final.Members = slices.Clone(c.Members)
	next := record
	next.Cohort, next.Request.Watermark = &final, archiveShutdownWatermark(lead)
	for i, m := range members {
		final.Members[i].Request.Watermark = archiveShutdownWatermark(m)
	}
	if !next.AdvancesCohort(record) {
		return SnajpagentArchiveRecord{}, sessionlaunch.ErrHeld
	}
	if lead != record.Sample.Journal {
		if err := chain(ctx, record.Sample.Journal, lead); err != nil {
			return SnajpagentArchiveRecord{}, err
		}
	}
	for i, m := range members {
		if prior := c.Members[i].Sampled; m != prior {
			if err := chain(ctx, prior, m); err != nil {
				return SnajpagentArchiveRecord{}, err
			}
		}
	}
	return next, ctx.Err()
}

func archiveShutdownWatermark(j ownerlaunch.StoppedJournalSnapshot) sessionview.DirectWatermark {
	return sessionview.DirectWatermark{Sequence: j.Sequence, End: j.End, SHA256: j.SHA256}
}

func (c SnajpagentArchiveCohort) matchesTerminalRoster(roster teamruntime.SnajpagentRoster) bool {
	if c.Final == nil {
		return c.ReleaseGeneration() == "" && inputdelivery.Digest(roster) == c.RosterSHA256
	}
	return inputdelivery.Digest(roster) == c.Final.RosterSHA256 && c.matchesRevokedRoster(roster)
}

func (c SnajpagentArchiveCohort) matchesRevokedRoster(current teamruntime.SnajpagentRoster) bool {
	if c.RoomIRC != nil {
		return current.RoomIRC != nil && current.RoomIRC.State == "revoked" && c.matchesRosterTransition(current)
	}
	return current.IRC != nil && current.IRC.State == "revoked" && c.matchesRosterTransition(current)
}

func (c SnajpagentArchiveCohort) matchesRosterTransition(current teamruntime.SnajpagentRoster) bool {
	if current.Validate() != nil {
		return false
	}
	if c.RoomIRC != nil {
		if current.RoomIRC == nil || c.RoomIRC.State == "closing" && current.RoomIRC.State == "enabled" {
			return false
		}
		grant, observed := *c.RoomIRC, *current.RoomIRC
		grant.State = observed.State
		grant.Recovery, observed.Recovery = nil, nil
		if !reflect.DeepEqual(observed, grant) {
			return false
		}
		current.RoomIRC = c.RoomIRC
		return c.RosterSHA256 == inputdelivery.Digest(current)
	}
	if c.IRC == nil || current.IRC == nil ||
		c.IRC.State == "closing" && current.IRC.State == "enabled" {
		return false
	}
	grant := *c.IRC
	grant.State = current.IRC.State
	if *current.IRC != grant {
		return false
	}
	current.IRC = c.IRC
	return c.RosterSHA256 == inputdelivery.Digest(current)
}

func (r SnajpagentArchiveRecord) finalizeCohortIdleCut(ctx context.Context, roster teamruntime.SnajpagentRoster,
	lead ownerlaunch.StoppedJournalSnapshot, members []ownerlaunch.StoppedJournalSnapshot, check func(context.Context, string) error,
) (SnajpagentArchiveRecord, error) {
	return finishSnajpagentCohortCut(ctx, r, roster, lead, members,
		func(ctx context.Context, sampled, final ownerlaunch.StoppedJournalSnapshot) error {
			return stop.VerifyIdleJournalChain(ctx, sampled, final, r.Sample.ControlGroup, check)
		})
}

// sampleSnajpagentArchiveMembers binds each closed writer to its own Add,
// assignment receipt and launch. The caller has already verified the full
// binding and holds ordered destination exclusions for the frozen roster.
func sampleSnajpagentArchiveMembers(ctx context.Context, services snajpagentArchiveServices, scope SnajpagentReceiptScope,
	lead sessionlaunch.LeadCustody, leadSample SnajpagentArchiveSample, roster teamruntime.SnajpagentRoster,
	previous *SnajpagentArchiveCohort, check func(context.Context) error,
) (_ SnajpagentArchiveCohort, _ archiveTeamAttempts, result error) {
	var resultCohort SnajpagentArchiveCohort
	var zeroPlan archiveTeamAttempts
	if len(roster.Members) == 0 || len(roster.Members)+1 != len(lead.Binding.Conversations) ||
		previous != nil && len(previous.Members) != len(roster.Members) ||
		lead.Owner != leadSample.Owner ||
		lead.Supervisor != leadSample.Worker.Host || check == nil || check(ctx) != nil {
		return resultCohort, zeroPlan, sessionlaunch.ErrHeld
	}
	if roster.RoomIRC != nil {
		members := []string{"lead"}
		for _, member := range roster.Members {
			members = append(members, member.Selection.Address)
		}
		if err := verifySnajpagentCohortDirectories(lead.Spec.InstanceDirectory, members); err != nil {
			return resultCohort, zeroPlan, err
		}
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, services.storeVersion, check)
	if err != nil {
		return resultCohort, zeroPlan, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	host := snajpagentArchiveCurrentHost{snajpagentArchiveHost: services.host, invocation: lead.Running.InvocationRef, running: services.running, check: check}
	verifyHost := func(ctx context.Context) (string, error) { return host.verifyOwner(ctx, lead) }
	resultCohort.NativeTeamFallback = lead.Spec.Worker.NativeTeamFallback
	resultCohort.NativeDirect = lead.Spec.Worker.NativeDirect
	resultCohort.PrimaryDaybreak = lead.Spec.Worker.PrimaryDaybreak
	resultCohort.RosterSHA256 = inputdelivery.Digest(roster)
	resultCohort.RoomIRC = roster.RoomIRC
	if roster.IRC != nil && roster.IRC.State != "revoked" {
		resultCohort.IRC = roster.IRC
	}
	verifyLocal := func(ctx context.Context) bool { return check(ctx) == nil }
	controller := snajpagentCommandContinuity(scope, leadSample.ReceiptSHA256, check, services.recovery)
	boundaries := snajpagentCommandBoundaries(services.boundaries, scope, leadSample.ReceiptSHA256, check)
	leadContinuity, err := readSnajpagentCommandWriterIssuers(ctx, &controller, lead, nil, boundaries)
	if err != nil {
		return resultCohort, zeroPlan, err
	}
	leadContinuity, err = leadContinuity.Seal(leadSample.Journal)
	if err != nil {
		return resultCohort, zeroPlan, err
	}
	fork, err := readWholeForkForCustody(scope, lead, leadSample.ReceiptSHA256)
	if err != nil || !matchesWholeForkBinding(fork, lead.Binding, true) {
		return resultCohort, zeroPlan, sessionlaunch.ErrHeld
	}
	roleProofs := make(map[string]teamruntime.SnajpagentLifecycleMember, len(roster.Members))
	cuts := map[string]ownerlaunch.StoppedJournalSnapshot{"lead": leadSample.Journal}
	for i, m := range roster.Members {
		original, ready, continuity, err := readSnajpagentCommandMember(ctx, &controller, store, roster, lead, m, nil, fork, boundaries)
		if err != nil || ready.Worker.Owner.BootID != lead.Supervisor.BootID || m.ExecutionAccess != "full_access" {
			return SnajpagentArchiveCohort{}, zeroPlan, errors.Join(err, sessionlaunch.ErrHeld)
		}
		readLaunch := services.launch
		if readLaunch == nil {
			readLaunch = supervisor.ReadWorkerLaunch
		}
		executable := leadSample.Journal.Executable
		worker, err := readLaunch(lead.Spec.InstanceDirectory, lead.Supervisor, ready.WorkerRef, ready.Worker.Owner, executable, services.authDirectory)
		if err != nil || worker.Owner != ready.Worker.Owner ||
			worker.Request.ConfigDigest != m.ConfigDigest || worker.Native.AuthDirectory != services.authDirectory ||
			worker.Native.Dotdir != ready.Caller.Identity.Directory || worker.Request.AllowPrimarySelection ||
			!resultCohort.providerIdentity().matchesProvider(worker.Request) ||
			worker.Predecessor.Worker != ready.WorkerRef || worker.Predecessor.Host != lead.Supervisor {
			return SnajpagentArchiveCohort{}, zeroPlan, errors.Join(err, sessionlaunch.ErrHeld)
		}
		if err := services.checkUpdateModels(worker); err != nil {
			return SnajpagentArchiveCohort{}, zeroPlan, err
		}
		wire := supervisor.WorkerWireRequest{Version: supervisor.MemberWorkerWireVersion, Operation: supervisor.WorkerWireInspect,
			Host: lead.Supervisor.WorkerHost(), Worker: ready.WorkerRef}
		switch worker.Request.Action {
		case supervisor.WorkerStart:
			verify := teamruntime.VerifySnajpagentMemberStage
			if ready.Startup != nil {
				verify = teamruntime.VerifySnajpagentPeerStage
			}
			if _, err := verify(ctx, store, lead, m, lead.Supervisor, wire, worker.Request); err != nil {
				return SnajpagentArchiveCohort{}, zeroPlan, err
			}
		case supervisor.WorkerResume:
			if i >= len(lead.Members) || lead.Members[i].Spec.Request != worker.Request ||
				lead.Members[i].Worker != ready.WorkerRef || lead.Members[i].Ready != ready.Worker {
				return SnajpagentArchiveCohort{}, zeroPlan, sessionlaunch.ErrHeld
			}
		default:
			return SnajpagentArchiveCohort{}, zeroPlan, sessionlaunch.ErrHeld
		}
		reopen := func(ctx context.Context) error {
			current, err := readLaunch(lead.Spec.InstanceDirectory, lead.Supervisor, ready.WorkerRef, ready.Worker.Owner, executable, services.authDirectory)
			if err != nil || !reflect.DeepEqual(worker, current) || check(ctx) != nil {
				return sessionlaunch.ErrHeld
			}
			return nil
		}
		ref := agentbackend.ConversationRef{Session: roster.Scope(), Backend: snajpagentNewBackend,
			Member: m.Selection.Address, Incarnation: m.Incarnation, NativeID: ready.Worker.Owner.SessionID}
		role, err := wholeForkMemberRole(ctx, store, lead, m, original, fork)
		if err != nil {
			return resultCohort, zeroPlan, err
		}
		var forkPage *history.ForkPageOrigin
		if role != nil {
			page, err := history.NewForkRolePageOrigin(role.Ref, role.Seed)
			if err != nil {
				return resultCohort, zeroPlan, err
			}
			forkPage = &page
		}
		readySHA := inputdelivery.Digest(ready)
		var requestID string
		var queueCut *ownerlaunch.StoppedJournalSnapshot
		var startup sessionview.StartupAnchor
		last := ready.FirstInput.Sequence
		if ready.Startup != nil {
			startup, last = *ready.Startup, ready.Startup.Sequence
		}
		if forkPage != nil {
			last = 2
		}
		if previous != nil {
			if !previous.Members[i].matchesOrigin(ready.FirstInput, ready.Startup) {
				return resultCohort, zeroPlan, sessionlaunch.ErrHeld
			}
			requestID, queueCut, err = previous.memberQueueEvidence(i, worker.Predecessor, readySHA, ready.FirstInput)
			if err != nil {
				return resultCohort, zeroPlan, err
			}
		}
		writer := snajpagentArchiveWriterIdle{dotdir: worker.Native.Dotdir, executable: executable, owner: ready.Worker.Owner,
			ref: ref, initial: ready.FirstInput, startup: startup, last: last, worker: worker.Request, fork: forkPage,
			menu: services.memberMenu, directModel: providerconfig.Model{ID: m.Selection.Model, Effort: m.Selection.Effort},
			emptyQueue: true, queueCut: queueCut, continuity: continuity}
		if forkPage != nil || services.restartVerifier != "" {
			admission := SnajpagentReceiptAdmission{ExpectedReceiptID: leadSample.ReceiptID, ExpectedReceiptSHA256: leadSample.ReceiptSHA256}
			writer.memberDirect = func(ctx context.Context, through uint64) (*history.MemberDirectInputs, error) {
				return readSnajpagentMemberDirectInputs(ctx, store, ref, continuity, through, admission)
			}
		}
		services.restartLaunch = worker.Native
		cut, err := verifySnajpagentArchiveWriterIdle(ctx, services, writer, verifyHost, check, reopen, verifyLocal)
		if err != nil {
			return SnajpagentArchiveCohort{}, zeroPlan, err
		}
		if previous == nil {
			requestID, err = archiveCohortRequestID()
			if err != nil {
				return SnajpagentArchiveCohort{}, zeroPlan, err
			}
		}
		cuts[m.Selection.Address] = cut
		continuity, err = continuity.Seal(cut)
		if err != nil {
			return resultCohort, zeroPlan, err
		}
		roleProofs[m.Selection.Address] = teamruntime.SnajpagentLifecycleMember{
			Member: m, Original: original, Ready: ready, Continuity: continuity, Cut: cut.Sequence,
		}
		resultCohort.Members = append(resultCohort.Members, SnajpagentArchiveMemberSeal{ReadySHA256: readySHA,
			FirstInput: ready.FirstInput, Startup: startup, Worker: worker.Predecessor, Sampled: cut,
			Request: sessionview.PrepareShutdownRequest{Owner: ready.Caller.Owner, RequestID: requestID, Watermark: archiveShutdownWatermark(cut)}})
	}
	caller := (&SnajpagentTeamScope{Custody: lead}).leadCaller()
	plan, err := readArchiveTeamAttempts(ctx, store, roster, caller, leadSample.Journal, leadSample.InitialRequestID, leadSample.ControlGroup, roleProofs, leadSample.ReceiptSHA256,
		func(ctx context.Context, row inputdelivery.ManagedAttempt) (inputdelivery.ManagedInputProof, error) {
			return lookupArchiveTeamAttempt(ctx, row, roster, cuts, leadSample.ControlGroup, leadSample.ReceiptSHA256, check)
		}, leadContinuity)
	if err != nil {
		return SnajpagentArchiveCohort{}, zeroPlan, err
	}
	resultCohort.AttemptsSHA256 = plan.Digest
	return resultCohort, plan, check(ctx)
}

// memberQueueEvidence joins the ordered writer to the already validated cohort.
// A later unbound member still needs its own live Queue read.
func (c SnajpagentArchiveCohort) memberQueueEvidence(index int, worker supervisor.ManagedResumePredecessor,
	readySHA string, firstInput sessionview.Receipt,
) (string, *ownerlaunch.StoppedJournalSnapshot, error) {
	member := c.Members[index]
	if member.Worker != worker || member.ReadySHA256 != readySHA || member.FirstInput != firstInput {
		return "", nil, sessionlaunch.ErrHeld
	}
	if member.Request.Generation == 0 {
		return member.Request.RequestID, nil, nil
	}
	cut := c.memberCut(index)
	return member.Request.RequestID, &cut, nil
}

func archiveCohortRequestID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func reconcileSnajpagentArchiveCohort(ctx context.Context, options SnajpagentArchivePreflightOptions, scope SnajpagentReceiptScope,
	record SnajpagentArchiveRecord, sample SnajpagentArchiveSample, cut SnajpagentArchiveCohort,
	team *snajpagentArchiveTeamRead, attempts archiveTeamAttempts, contactsClosed bool, check func(context.Context) error,
) (_ SnajpagentArchiveRecord, result error) {
	zero := SnajpagentArchiveRecord{}
	c := record.Cohort
	want := record.LeadCut()
	changed := want.Journal != sample.Journal
	want.Journal = sample.Journal
	newFinal := c.ReleaseGeneration() != "" && c.Final == nil
	if c.providerIdentity() != cut.providerIdentity() || c.AttemptsSHA256 != cut.AttemptsSHA256 || len(c.Members) != len(cut.Members) || want != sample ||
		(!newFinal && changed) || check(ctx) != nil || matchingArchiveCohortOperation(options, record) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	members := make([]ownerlaunch.StoppedJournalSnapshot, len(c.Members))
	for i, m := range c.Members {
		current := cut.Members[i]
		if current.ReadySHA256 != m.ReadySHA256 || current.FirstInput != m.FirstInput || current.Startup != m.Startup || current.Worker != m.Worker ||
			current.Request.RequestID != m.Request.RequestID || current.Request.Owner != m.Request.Owner ||
			(!newFinal && current.Sampled != c.memberCut(i)) {
			return zero, sessionlaunch.ErrHeld
		}
		members[i] = current.Sampled
	}
	if team.communication.cut.DisconnectPending && !contactsClosed {
		return zero, sessionlaunch.ErrHeld
	}
	if newFinal {
		// The caller publishes this exact cut and reenters quiescing before
		// the archive can settle Communication or prepare shutdown.
		return record.finalizeCohortIdleCut(ctx, team.roster, sample.Journal, members,
			func(ctx context.Context, executable string) error {
				if executable != record.Sample.Journal.Executable || matchingArchiveCohortOperation(options, record) != nil {
					return sessionlaunch.ErrHeld
				}
				return check(ctx)
			})
	}
	if (c.Final == nil && cut.RosterSHA256 != c.RosterSHA256) ||
		(c.Final != nil && (cut.RosterSHA256 != c.Final.RosterSHA256 || !c.matchesRevokedRoster(team.roster))) {
		return zero, sessionlaunch.ErrHeld
	}
	if record.Phase != "quiescing" {
		if team.communication.cut.Active || len(attempts.retire) != 0 || len(attempts.settle) != 0 {
			return zero, sessionlaunch.ErrHeld
		}
		return record, check(ctx)
	}
	fenced := func(ctx context.Context) error {
		if matchingArchiveCohortOperation(options, record) != nil {
			return sessionlaunch.ErrHeld
		}
		return check(ctx)
	}
	store, err := openSnajpagentArchiveDelivery(ctx, scope, 2, fenced)
	if err != nil {
		return zero, err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(ctx))) }()
	if err := attempts.settleFenced(ctx, store, c.AttemptsSHA256, fenced); err != nil {
		return zero, err
	}
	if sample.CommunicationSHA256 != "" {
		if err := team.communication.expire(ctx, scope, archiveCommunicationRef(sample), store, sample.CommunicationSHA256, contactsClosed, fenced); err != nil {
			return zero, err
		}
	}
	return record, fenced(ctx)
}
