package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"golang.org/x/sys/unix"
)

// An incompatible selection cannot replace the viewer while an acceptance or
// a retained update link still needs its decoder. The ordinary receipt store
// has no restart-update records.
func (inv *retainedInventory) inspectRestartUpdateDependencies() error {
	path := filepath.Join(inv.portalTransit, "restart-update-operations.json")
	present, err := inv.regular(path, true, maxLifecycleOperationStoreBytes)
	if err != nil {
		return err
	}
	if present {
		raw, err := readUpdateInventoryFile(path, maxLifecycleOperationStoreBytes)
		if err != nil {
			return err
		}
		var receipt lifecycleOperationStorePayload
		if decodeCreationJSON(raw, &receipt) != nil || receipt.Schema != lifecycleOperationStoreSchema ||
			receipt.Workspace != inv.Workspace || receipt.Operations == nil ||
			len(receipt.Operations) > maxLifecycleOperationRecords {
			return retainedInventoryUnsafe
		}
		seen := make(map[string]bool)
		for _, operation := range receipt.Operations {
			if !session.ValidSlug(operation.Slug) || seen[operation.Slug] || operation.Kind != "restart-update" ||
				!messageDigestPattern.MatchString(operation.ReceiptID) ||
				!messageDigestPattern.MatchString(operation.Options.TargetID) ||
				!messageDigestPattern.MatchString(operation.Options.JournalID) {
				return retainedInventoryUnsafe
			}
			seen[operation.Slug] = true
			switch operation.State {
			case "complete", "failed", "paused", "running":
			default:
				return retainedInventoryUnsafe
			}
			switch operation.Phase {
			case "complete", "not_started", "starting", "stopping":
			default:
				return retainedInventoryUnsafe
			}
			if !(operation.State == "complete" && operation.Phase == "complete" ||
				operation.State == "failed" && operation.Phase == "not_started") {
				inv.updateDependent = true
			}
		}
	}
	if inv.updateDependent || len(inv.facts) == 0 {
		return nil
	}
	recovery := filepath.Join(inv.namespace("snajpagent"), "recovery")
	names, err := inv.list(inv.UserStateRoot, recovery)
	if err != nil {
		return err
	}
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !messageDigestPattern.MatchString(id) {
			continue
		}
		path := filepath.Join(recovery, name)
		if err := inv.required(path, true, session.MaxManagedCohortLifecycleBytes); err != nil {
			return err
		}
		raw, err := readUpdateInventoryFile(path, session.MaxManagedCohortLifecycleBytes)
		if err != nil {
			return err
		}
		var envelope struct {
			Schema    int                     `json:"schema"`
			Session   agentbackend.SessionRef `json:"session"`
			ReceiptID json.RawMessage         `json:"receipt_id"`
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.Session.Workspace != inv.Workspace ||
			!session.ValidSlug(envelope.Session.Slug) || !messageDigestPattern.MatchString(envelope.Session.Incarnation) {
			return retainedInventoryUnsafe
		}
		scope := SnajpagentReceiptScope{
			WorkspaceName: inv.WorkspaceName, Workspace: inv.Workspace, UserStateRoot: inv.UserStateRoot, Slug: envelope.Session.Slug,
		}
		if envelope.Schema == 1 && envelope.ReceiptID == nil {
			// Recognize assisted bytes with their own canonical decoder. The
			// retained continuation still owns the installed handback proof.
			var assisted snajpagentRecoverySource
			if json.Unmarshal(raw, &assisted) != nil ||
				!assisted.matchesLinkedBytes(raw, scope, sessionlaunch.ManagedRecoveryResumeLink{
					OperationID: id, SourceSHA256: planDigest(string(raw)), StoppedSHA256: assisted.Source.StoppedSHA256,
				}) {
				return retainedInventoryUnsafe
			}
			continue
		}
		source, err := decodeSnajpagentTransferSource(raw, scope, id, envelope.Schema == 2)
		if err != nil {
			return retainedInventoryUnsafe
		}
		fact := inv.facts[source.Session.Slug]
		if source.Update != nil && fact != nil && (fact.binding != nil &&
			fact.binding.SessionIncarnation == source.Session.Incarnation ||
			fact.record != nil && fact.record.ReceiptID == source.ReceiptID) {
			inv.updateDependent = true
		}
	}
	return nil
}

func readUpdateInventoryFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readSnajpagentPrivateRecord(file, limit)
}
