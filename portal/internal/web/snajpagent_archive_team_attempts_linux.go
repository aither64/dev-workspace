//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
)

type archiveTeamAttempts struct {
	Digest string
	retire []inputdelivery.ManagedAttempt
	settle []archiveTeamSettlement
}

type archiveTeamSettlement struct {
	row   inputdelivery.ManagedAttempt
	proof inputdelivery.ManagedInputProof
}

type archiveTeamLookup func(context.Context, inputdelivery.ManagedAttempt) (inputdelivery.ManagedInputProof, error)

// readArchiveTeamAttempts checks original owners only. Pending or unknown
// issued effects require exact passive reconciliation before this scan can
// certify a cut. Unissued reservations are projected as retired so their keys,
// claims and intent stay frozen on both sides of the lifecycle fence.
func readArchiveTeamAttempts(ctx context.Context, store *inputdelivery.ManagedStore, roster teamruntime.SnajpagentRoster,
	lead teamruntime.SnajpagentTeamCaller, leadCut ownerlaunch.StoppedJournalSnapshot, leadInitial, cgroup string,
	members map[string]teamruntime.SnajpagentLifecycleMember, receiptSHA string, lookup archiveTeamLookup,
	continuity ...sessionlaunch.WriterContinuity,
) (archiveTeamAttempts, error) {
	var plan archiveTeamAttempts
	if roster.Validate() != nil || len(roster.Members) != len(members) || roster.Scope() != lead.Session ||
		roster.LeadIncarnation != lead.Incarnation {
		return plan, sessionlaunch.ErrHeld
	}
	for _, m := range roster.Members {
		if saved, exists := members[m.Selection.Address]; !exists || !reflect.DeepEqual(saved.Member, m) ||
			m.Ready == nil || saved.Cut < saved.Ready.FirstInput.Sequence {
			return plan, sessionlaunch.ErrHeld
		}
	}
	scan := func(record func(inputdelivery.ManagedAttempt, uint64) bool) error {
		err := teamruntime.ReadSnajpagentLifecycleTeam(ctx, store, lead, leadCut.Owner, leadCut.Executable, cgroup, members,
			func(row inputdelivery.ManagedAttempt) bool {
				return row.Claim != nil && row.Claim.RequestID != leadInitial && record(row, leadCut.Sequence)
			}, continuity...)
		if err != nil {
			return err
		}
		receipt := SnajpagentReceiptAdmission{ExpectedReceiptID: roster.RootCreationID, ExpectedReceiptSHA256: receiptSHA}
		if err := store.ReadDirect(ctx, roster.Scope(), func(row inputdelivery.ManagedAttempt) bool {
			if row.Key.Member == "lead" {
				return true
			}
			member, exists := members[row.Key.Member]
			if !exists {
				return false
			}
			interval, ok := snajpagentMemberDirectInterval(row, member.Continuity, member.Cut)
			if !ok {
				return false
			}
			_, err := inspectSnajpagentMemberDirect(row, snajpagentMemberDirectRef(member.Ready), interval.Owner, receipt)
			return err == nil && record(row, member.Cut)
		}); err != nil {
			return err
		}
		return store.ReadTeamLifecycle(ctx, roster.Scope(), inputdelivery.ManagedIRC, func(row inputdelivery.ManagedAttempt) bool {
			caller, owner, initial, bound := lead, leadCut.Owner, leadInitial, leadCut.Sequence
			var proof sessionlaunch.WriterContinuity
			if len(continuity) == 1 {
				proof = continuity[0]
			}
			if row.Key.Member != "lead" {
				if roster.RoomIRC != nil {
					return false
				}
				m, exists := members[row.Key.Member]
				if !exists {
					return false
				}
				caller, owner, initial, bound = m.Ready.Caller, m.Ready.Worker.Owner, m.Ready.FirstInput.RequestID, m.Cut
				proof = m.Continuity
			}
			if len(proof.Intervals) != 0 {
				if row.Claim == nil {
					return false
				}
				interval, ok := proof.ClaimedBy(row.Claim.SessionID, row.Claim.InstanceID)
				if !ok || interval.Outgoing == nil || row.Intent.BindingRevision < interval.FromRevision ||
					row.Intent.BindingRevision > interval.Binding.Revision ||
					row.InputProof.Sequence != 0 && !interval.Contains(row.InputProof.Sequence, 0) {
					return false
				}
				owner, bound = interval.Owner, interval.Outgoing.Sequence
				caller.Owner.InstanceID, caller.Identity.Generation = owner.InstanceID, owner.InstanceID
			}
			return archiveIRCIntentMatches(row, roster, caller, owner, initial) && record(row, bound)
		})
	}
	const maxUnsettledTeamAttempts = 128
	pending := make(map[inputdelivery.ManagedKey]uint64)
	var unsettled []inputdelivery.ManagedAttempt
	if lookup != nil {
		if err := scan(func(row inputdelivery.ManagedAttempt, bound uint64) bool {
			if !row.InputIssued || archiveTeamTerminal(row) {
				return true
			}
			if row.Retired || len(unsettled) == maxUnsettledTeamAttempts {
				return false
			}
			pending[row.Key] = bound
			unsettled = append(unsettled, row)
			return true
		}); err != nil {
			return archiveTeamAttempts{}, err
		}
	}
	resolved := make(map[inputdelivery.ManagedKey]archiveTeamSettlement, len(unsettled))
	for _, row := range unsettled {
		proof, err := lookup(ctx, row)
		settle := archiveTeamSettlement{row: row, proof: proof}
		next := row
		next.InputProof = proof
		if err != nil || !archiveTeamTerminal(next) || proof.Sequence > pending[row.Key] || next.Validate(roster.Workspace) != nil {
			return archiveTeamAttempts{}, errors.Join(err, sessionlaunch.ErrHeld)
		}
		resolved[row.Key] = settle
	}
	hash := sha256.New()
	err := scan(func(row inputdelivery.ManagedAttempt, bound uint64) bool {
		if settle, exists := resolved[row.Key]; exists {
			if !reflect.DeepEqual(row, settle.row) {
				return false
			}
			row.InputProof = settle.proof
			plan.settle = append(plan.settle, settle)
		}
		if row.InputIssued {
			if row.Retired || !archiveTeamTerminal(row) || row.InputProof.Sequence > bound {
				return false
			}
		} else if !row.Retired {
			if len(plan.retire) == maxUnsettledTeamAttempts {
				return false
			}
			plan.retire = append(plan.retire, row)
			row.Retired = true
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return false
		}
		digest := sha256.Sum256(encoded)
		_, _ = hash.Write(digest[:])
		return true
	})
	if err != nil || len(plan.settle) != len(resolved) {
		return archiveTeamAttempts{}, errors.Join(err, sessionlaunch.ErrHeld)
	}

	// The assignment rows are checked against the exact per-member Ready
	// digests already frozen in the archive cohort.
	plan.Digest = hex.EncodeToString(hash.Sum(nil))
	return plan, ctx.Err()
}

func archiveIRCIntentMatches(row inputdelivery.ManagedAttempt, roster teamruntime.SnajpagentRoster,
	caller teamruntime.SnajpagentTeamCaller, owner ownerlaunch.Owner, initial string,
) bool {
	key, intent, claim, proof := row.Key, row.Intent, row.Claim, row.InputProof
	if key.Kind != inputdelivery.ManagedIRC || key != snajpagentIRCKey(caller, key.ExternalID) || claim == nil ||
		*claim != (inputdelivery.ManagedClaim{SessionID: owner.SessionID, InstanceID: owner.InstanceID, RequestID: key.ExternalID}) ||
		claim.RequestID == initial || intent.Incarnation != caller.Incarnation || intent.BindingRevision <= 3 ||
		intent.BindingRevision-3 > roster.Revision || !archiveIRCReadyPrefix(roster, caller.Member, intent.BindingRevision-3) {
		return false
	}
	var grant struct {
		Generation string `json:"generation"`
	}
	if json.Unmarshal(intent.Detail, &grant) != nil || !(queueClientMessageIDPattern.MatchString(grant.Generation) || roster.RoomIRC != nil && snajpagentNativeID.MatchString(grant.Generation)) ||
		string(intent.Detail) != string(snajpagentIRCDetail(owner, teamruntime.SnajpagentIRCGrant{Generation: grant.Generation})) {
		return false
	}
	if current := roster.IRC; current != nil && current.Generation == grant.Generation {
		if intent.BindingRevision != current.RosterRevision+3 ||
			caller.Member == "lead" && (owner.SessionID != current.LeadSession || owner.InstanceID != current.LeadInstance) ||
			caller.Member != "lead" && (caller.Member != current.Member || caller.Incarnation != current.MemberIncarnation ||
				owner.SessionID != current.MemberSession || owner.InstanceID != current.MemberInstance) {
			return false
		}
	}
	if current := roster.RoomIRC; current != nil && current.Generation == grant.Generation &&
		(caller.Member != "lead" || len(current.Owners) == 0 || intent.BindingRevision != current.RosterRevision+3 ||
			owner.SessionID != current.Owners[0].Session || owner.InstanceID != current.Owners[0].Instance) {
		return false
	}
	if row.InputIssued && archiveTeamTerminal(row) && (proof.RequestID != key.ExternalID || string(proof.Detail) != `{"schema":1}`) {
		return false
	}
	return row.Validate(roster.Workspace) == nil
}

func archiveIRCReadyPrefix(roster teamruntime.SnajpagentRoster, address string, revision uint64) bool {
	found, complete := address == "lead", false
	for _, m := range roster.Members {
		if m.PriorRosterRevision >= revision {
			break
		}
		if m.Ready == nil || m.Ready.RosterRevision > revision {
			return false
		}
		complete = true
		found = found || m.Selection.Address == address
	}
	return complete && found
}

func (p archiveTeamAttempts) settleFenced(ctx context.Context, store *inputdelivery.ManagedStore, expected string,
	check func(context.Context) error,
) error {
	if p.Digest != expected || check == nil || check(ctx) != nil {
		return sessionlaunch.ErrHeld
	}
	for _, settlement := range p.settle {
		prior, next := settlement.row, settlement.row
		next.InputProof = settlement.proof
		won, err := store.CAS(ctx, &prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return check(ctx) })
		if err != nil || !won {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	for _, prior := range p.retire {
		next := prior
		next.Retired = true
		won, err := store.CAS(ctx, &prior, next, func(ctx context.Context, _ inputdelivery.ManagedAttempt) error { return check(ctx) })
		if err != nil || !won {
			return errors.Join(err, sessionlaunch.ErrHeld)
		}
	}
	return check(ctx)
}

func archiveTeamTerminal(row inputdelivery.ManagedAttempt) bool {
	return row.InputProof.State == inputdelivery.ManagedProofAccepted || row.InputProof.State == inputdelivery.ManagedProofRefused
}

func lookupArchiveTeamAttempt(ctx context.Context, row inputdelivery.ManagedAttempt, roster teamruntime.SnajpagentRoster,
	cuts map[string]ownerlaunch.StoppedJournalSnapshot, cgroup, receiptSHA string, check func(context.Context) error,
) (_ inputdelivery.ManagedInputProof, result error) {
	var zero inputdelivery.ManagedInputProof
	address := row.Key.Member
	if row.Key.Kind == inputdelivery.ManagedReport {
		address = "lead"
	}
	cut, ok := cuts[address]
	if !ok || row.Claim == nil || row.Claim.SessionID != cut.Owner.SessionID || row.Claim.InstanceID != cut.Owner.InstanceID || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if row.Key.Kind == inputdelivery.ManagedIRC {
		grant := roster.IRC
		if grant == nil || string(row.Intent.Detail) != string(snajpagentIRCDetail(cut.Owner, *grant)) ||
			row.Intent.BindingRevision != grant.RosterRevision+3 ||
			(address == "lead" && (grant.LeadSession != cut.Owner.SessionID || grant.LeadInstance != cut.Owner.InstanceID)) ||
			(address != "lead" && (grant.Member != address || grant.MemberIncarnation != row.Intent.Incarnation ||
				grant.MemberSession != cut.Owner.SessionID || grant.MemberInstance != cut.Owner.InstanceID)) {
			return zero, sessionlaunch.ErrHeld
		}
	}
	client, peer, err := ownerlaunch.ConnectView(ctx, cut.Dotdir, cut.Executable, cut.Owner, cgroup)
	if err != nil {
		return zero, err
	}
	defer func() { result = errors.Join(result, client.Close()) }()
	if peer(ctx) != nil || check(ctx) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	if row.Key.Kind == inputdelivery.ManagedReport {
		proof, err := teamruntime.LookupSnajpagentLifecycleReport(ctx, client, row)
		return proof, errors.Join(err, peer(ctx), check(ctx))
	}
	if row.Key.Kind == inputdelivery.ManagedDirect {
		for _, member := range roster.Members {
			if member.Selection.Address != address || member.Ready == nil || member.Ready.Startup == nil {
				continue
			}
			ref := agentbackend.ConversationRef{Session: roster.Scope(), Backend: snajpagentNewBackend,
				Member: address, Incarnation: member.Incarnation, NativeID: cut.Owner.SessionID}
			saved, err := snajpagentMemberDirectReceipt(row, ref, cut.Owner, SnajpagentReceiptAdmission{
				ExpectedReceiptID: roster.RootCreationID, ExpectedReceiptSHA256: receiptSHA})
			if err != nil {
				return zero, err
			}
			observed, err := client.LookupDirectReceipt(ctx, saved.Request)
			if err != nil || peer(ctx) != nil || check(ctx) != nil {
				return zero, errors.Join(err, sessionlaunch.ErrHeld)
			}
			return snajpagentDirectProof(observed, saved.Request)
		}
		return zero, sessionlaunch.ErrHeld
	}
	receipt, err := client.LookupReceipt(ctx, row.Claim.RequestID)
	if err != nil || receipt.RequestID != row.Claim.RequestID || peer(ctx) != nil || check(ctx) != nil {
		return zero, errors.Join(err, sessionlaunch.ErrHeld)
	}
	proof := inputdelivery.ManagedInputProof{RequestID: receipt.RequestID, Event: receipt.Event,
		Sequence: receipt.Sequence, Detail: json.RawMessage(`{"schema":1}`)}
	switch receipt.Status {
	case sessionview.Committed:
		proof.State = inputdelivery.ManagedProofAccepted
	case sessionview.Rejected, sessionview.Discarded:
		proof.State = inputdelivery.ManagedProofRefused
	default:
		return zero, sessionlaunch.ErrHeld
	}
	return proof, nil
}
