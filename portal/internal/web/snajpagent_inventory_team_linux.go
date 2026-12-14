//go:build linux

package web

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/codex-web/conversation/backend"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func (inv *retainedInventory) inspectTeamRosters() error {
	inv.rosters = make(map[string]teamruntime.SnajpagentRoster)
	dir := inv.namespace("codex-teams")
	names, err := inv.list(inv.UserStateRoot, dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		slug, roster := strings.CutSuffix(name, ".json")
		if !roster {
			continue
		}
		if !session.ValidSlug(slug) {
			return retainedInventoryUnsafe
		}
		raw, err := inv.readTeamArtifact(filepath.Join(dir, name), 256<<10)
		if err != nil {
			return err
		}
		record, err := teamruntime.DecodeRosterRecord(raw)
		if err != nil {
			return retainedInventoryUnsafe
		}
		if record.Snajpagent != nil {
			if record.Snajpagent.Workspace != inv.Workspace || record.Snajpagent.Slug != slug {
				return retainedInventoryUnsafe
			}
			inv.rosters[slug] = *record.Snajpagent
			inv.fact(slug)
		}
	}
	return nil
}

func (inv *retainedInventory) inspectCommunication() error {
	const limit = 16 << 20
	dir := filepath.Join(inv.UserStateRoot, "session-communication", planDigest(inv.Workspace))
	if exists, err := inv.directory(inv.UserStateRoot, dir); err != nil || !exists {
		return errors.Join(err, inv.verifyArchivedCommunication(nil))
	}
	path := filepath.Join(dir, "state.json")
	if exists, err := inv.regular(path, true, limit); err != nil || !exists {
		return errors.Join(err, inv.verifyArchivedCommunication(nil))
	}
	if err := inv.required(filepath.Join(dir, "state.lock"), true, 0); err != nil {
		return err
	}
	raw, err := inv.readTeamArtifact(path, limit)
	var header struct{ Schema int }
	if err != nil || json.Unmarshal(raw, &header) != nil {
		return retainedInventoryUnsafe
	}
	if header.Schema == 1 {
		return errors.Join(communication.ValidateCommunicationRecord(raw, inv.Workspace), inv.verifyArchivedCommunication(nil))
	}
	state, err := communication.DecodePiCommunication(raw)
	if err != nil || state.Workspace != inv.Workspace {
		return retainedInventoryUnsafe
	}
	cuts, err := communication.InspectSnajpagentLifecycleCuts(state)
	if err != nil {
		return retainedInventoryUnsafe
	}
	retired := make(map[agentbackend.ConversationRef]bool, len(inv.retired))
	for _, sample := range inv.retired {
		retired[archiveCommunicationRef(sample)] = true
	}
	for ref, cut := range cuts {
		if retired[ref] && !cut.Active {
			continue
		}
		fact := inv.facts[ref.Session.Slug]
		if fact == nil || fact.lead == nil || fact.lead.Phase != sessionlaunch.InputProved ||
			fact.lead.Binding.SessionIncarnation != ref.Session.Incarnation || fact.lead.Spec.LeadIncarnation != ref.Incarnation ||
			fact.lead.Owner.SessionID != ref.NativeID || inv.drains != nil && cut.Active {
			return retainedInventoryUnsafe
		}
		inv.phases["communication-retained"] = true
	}
	return inv.verifyArchivedCommunication(cuts)
}

func (inv *retainedInventory) verifyArchivedCommunication(cuts map[agentbackend.ConversationRef]communication.SnajpagentLifecycle) (result error) {
	if len(inv.drains) == 0 && len(inv.retired) == 0 {
		return inv.ctx.Err()
	}
	gate := func(_ context.Context, run func() error) error { return run() }
	store, err := inputdelivery.OpenProvisionedManaged(inv.ctx, inv.UserStateRoot, inputdelivery.ManagedProvisionScope{
		WorkspaceName: inv.WorkspaceName, Workspace: inv.Workspace, StoreVersion: 2,
	}, gate)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(inv.ctx))) }()
	for _, records := range []map[string]SnajpagentArchiveSample{inv.drains, inv.retired} {
		for id, sample := range records {
			ref := archiveCommunicationRef(sample)
			cut := cuts[ref]
			if cut.Digest != sample.CommunicationSHA256 || cut.Active {
				return retainedInventoryUnsafe
			}
			rev := sample.Target.BindingRevision
			issuer, hasProof := inv.issuers[id]
			var chain []sessionlaunch.WriterContinuity
			if hasProof {
				chain = append(chain, issuer.proof)
			}
			if team, exists := inv.cohorts[id]; exists {
				rev = 3
				caller := teamruntime.SnajpagentTeamCaller{Session: ref.Session, Incarnation: ref.Incarnation, Member: "lead",
					Owner: sessionview.Identity{SessionID: sample.Owner.SessionID, InstanceID: sample.Owner.InstanceID},
					Identity: backend.Identity{BackendID: string(ref.Backend), ConversationID: ref.NativeID, Directory: sample.Journal.Dotdir,
						Generation: sample.Owner.InstanceID,
						ScopeKey:   inputdelivery.Digest([]string{"snajpagent-team-lead", sample.ReceiptID, sample.LeadIncarnation})}}
				var proof *archiveTeamContinuity
				if hasProof {
					proof = &issuer
				}
				if checkArchiveTeamAttemptCut(inv.ctx, store, team.Roster, caller, team.Record, proof) != nil {
					return retainedInventoryUnsafe
				}
			} else if present, err := store.HasMemberAttempts(inv.ctx, ref.Session); err != nil || present {
				return retainedInventoryUnsafe
			}
			if err := checkArchivedComposerCut(inv.ctx, store, sample, chain...); err != nil {
				return retainedInventoryUnsafe
			}
			custody := sessionlaunch.LeadCustody{
				Owner: sample.Owner, Binding: session.BackendBinding{Revision: rev},
				Spec: sessionlaunch.Spec{InitialOperationID: sample.InitialRequestID},
			}
			proof := SnajpagentReceiptAdmission{ExpectedReceiptID: sample.ReceiptID, ExpectedReceiptSHA256: sample.ReceiptSHA256}
			seq, err := readSnajpagentArchiveDirectCut(inv.ctx, store, ref, custody, proof, stop.Settled{}, chain...)
			if err != nil || seq > sample.Journal.Sequence {
				return retainedInventoryUnsafe
			}
			plan, err := readArchiveCommunication(inv.ctx, store, cut, ref, custody, sample.Target.BindingRevision, chain...)
			if err != nil || !plan.settledAt(sample.Journal.Sequence) {
				return retainedInventoryUnsafe
			}
		}
	}
	return inv.ctx.Err()
}

func (inv *retainedInventory) readTeamArtifact(path string, limit int64) ([]byte, error) {
	if err := inv.required(path, true, limit); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	raw, err := readSnajpagentPrivateRecord(file, limit)
	return raw, errors.Join(err, file.Close())
}
