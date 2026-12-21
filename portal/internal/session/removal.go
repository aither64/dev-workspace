package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const removalRecoveryMaxBytes = 64 * 1024

// CompletedRemoval reports whether dev-session durably completed a deletion
// after notBefore. Merely failing to discover a portal manifest is not proof
// that the session's tracking, runtime, clusters, and worktrees were removed.
func CompletedRemoval(
	workspace, slug, configuredStateRoot, operationID string, notBefore time.Time,
) (bool, error) {
	if !validLifecycleJournalID(operationID) {
		return false, errors.New("invalid removal operation identity")
	}
	removals, err := completedRemovals(workspace, slug, configuredStateRoot, operationID, notBefore, nil, noRemovalSource)
	if err != nil {
		return false, err
	}
	for _, removal := range removals {
		if removal.OperationID == operationID && !removal.RemovedAt.Before(notBefore) {
			return true, nil
		}
	}
	return false, nil
}

// CompletedRemovalForTarget proves the accepted Codex selection and original
// root from the same terminal removal candidate. Nil targets expects absence.
func CompletedRemovalForTarget(workspace, slug, configuredStateRoot, operationID string, notBefore time.Time, originalRoot string, targets *CodexTargets) (bool, error) {
	if !validLifecycleJournalID(operationID) {
		return false, errors.New("invalid removal operation identity")
	}
	if targets != nil {
		if err := targets.Validate(true); err != nil || originalRoot == "" {
			return false, errors.New("invalid captured removal target")
		}
	}
	removals, err := completedRemovals(workspace, slug, configuredStateRoot, operationID, notBefore, &completedRemovalTarget{originalRoot: originalRoot, targets: targets.Clone()}, noRemovalSource)
	return len(removals) != 0 && err == nil, err
}

// CompletedRemovalAtTracking checks a schema-3 removal against the target
// digest accepted before tracking moved. Ordinary markers retain their
// operation-only completion rule.
func CompletedRemovalAtTracking(workspace, slug, stateRoot, operationID string, notBefore time.Time, targetID string) (bool, error) {
	if !validLifecycleJournalID(operationID) || !validLifecycleJournalID(targetID) {
		return false, errors.New("invalid removal operation or target")
	}
	removals, err := completedRemovals(workspace, slug, stateRoot, operationID, notBefore, &completedRemovalTarget{trackingID: targetID}, noRemovalSource)
	return len(removals) == 1 && err == nil, err
}

// CompletedRemovalHistory identifies completed deletion operations without
// ordering them by wall-clock time. Callers hold the session runtime lock.
func CompletedRemovalHistory(workspace, slug, configuredStateRoot string) (string, error) {
	removals, err := completedRemovals(workspace, slug, configuredStateRoot, "", time.Time{}, nil, noRemovalSource)
	if err != nil {
		return "", err
	}
	return removalHistoryDigest(removals, ""), nil
}

// SnajpagentRemovalTarget identifies the exact last owner of a removed lead.
// The receipt and pre-deletion epoch disambiguate reuse of the same slug.
type SnajpagentRemovalTarget struct {
	Session                                                  agentbackend.SessionRef
	LeadIncarnation, ReceiptID, ReceiptSHA256, DeletionEpoch string
	NativeSession, OwnerInstance                             string
}

// CompletedSnajpagentRemoval requires a verified terminal recovery marker
// for the original destination. The caller holds session runtime admission.
func CompletedSnajpagentRemoval(stateRoot string, want SnajpagentRemovalTarget) (bool, error) {
	removals, err := snajpagentRemovalHistory(stateRoot, want, noRemovalSource)
	if err != nil {
		return false, err
	}
	for _, removed := range removals {
		if removed.snajpagent != nil && *removed.snajpagent == want {
			return true, nil
		}
	}
	return false, nil
}

// SnajpagentLeadRemoval is the verified terminal source for the original
// conversation. An earlier owner must be proved against its sealed writers.
type SnajpagentLeadRemoval struct {
	Directory, OperationID, ArchivedFrom, FinalOwner string
	Record                                           json.RawMessage
	Selectors                                        map[string]string
}

// FindCompletedSnajpagentLeadRemoval requires the same original destination
// as CompletedSnajpagentRemoval, except for the owner. The caller holds runtime
// admission and must prove any earlier owner using this record's sources.
func FindCompletedSnajpagentLeadRemoval(stateRoot string, want SnajpagentRemovalTarget) (*SnajpagentLeadRemoval, error) {
	removals, err := snajpagentRemovalHistory(stateRoot, want, leadRemovalSource)
	if err != nil {
		return nil, err
	}
	var found *SnajpagentLeadRemoval
	for _, removed := range removals {
		if removed.snajpagent == nil {
			continue
		}
		target := *removed.snajpagent
		target.OwnerInstance = want.OwnerInstance
		if target != want {
			continue
		}
		if found != nil || removed.snajpagentLeadSource == nil {
			return nil, errors.New("conflicting managed snajpagent lead removal records")
		}
		found = removed.snajpagentLeadSource
	}
	return found, nil
}

func snajpagentRemovalHistory(stateRoot string, want SnajpagentRemovalTarget, source removalSource) ([]completedRemoval, error) {
	if !validLifecycleJournalID(want.Session.Incarnation) || !validLifecycleJournalID(want.LeadIncarnation) ||
		!validLifecycleJournalID(want.ReceiptID) || !validLifecycleJournalID(want.ReceiptSHA256) ||
		!validLifecycleJournalID(want.DeletionEpoch) || len(want.NativeSession) != 32 || len(want.OwnerInstance) != 32 ||
		!validLifecycleJournalID(want.NativeSession+want.OwnerInstance) {
		return nil, errors.New("invalid managed snajpagent removal target")
	}
	removals, err := completedRemovals(want.Session.Workspace, want.Session.Slug, stateRoot, "", time.Time{}, nil, source)
	if err != nil || removalHistoryDigest(removals, "") == want.DeletionEpoch {
		return nil, err
	}
	return removals, nil
}

// CompletedSnajpagentMemberRemoval checks a drained, original seat in verified
// terminal recovery. The caller holds session runtime admission.
func CompletedSnajpagentMemberRemoval(stateRoot string, ref agentbackend.ConversationRef, owner, receiptID, receiptSHA, epoch string,
	bindingRevision uint64,
) (bool, error) {
	removed, err := FindCompletedSnajpagentMemberRemoval(stateRoot, ref, owner, receiptID, receiptSHA, epoch, bindingRevision)
	return removed != nil && removed.FinalOwner == owner, err
}

// SnajpagentMemberRemoval is a verified terminal recovery source for an
// exact seat. A different final owner requires the sealed outgoing chain.
type SnajpagentMemberRemoval struct {
	Directory, OperationID, ArchivedFrom, FinalOwner string
	Record                                           json.RawMessage
	Selectors                                        map[string]string
}

// FindCompletedSnajpagentMemberRemoval admits only the original session,
// receipt, epoch and Ready seat. It does not prove a preceding writer.
// The caller holds session runtime admission across use of the source.
func FindCompletedSnajpagentMemberRemoval(stateRoot string, ref agentbackend.ConversationRef, owner, receiptID, receiptSHA, epoch string,
	bindingRevision uint64,
) (*SnajpagentMemberRemoval, error) {
	if ref.Backend != "snajpagent" || ref.Member == "" || ref.Member == "lead" || bindingRevision == 0 ||
		!validLifecycleJournalID(ref.Session.Incarnation) || !validLifecycleJournalID(ref.Incarnation) ||
		!validLifecycleJournalID(receiptID) || !validLifecycleJournalID(receiptSHA) || !validLifecycleJournalID(epoch) ||
		len(ref.NativeID) != 32 || len(owner) != 32 || !validLifecycleJournalID(ref.NativeID+owner) {
		return nil, errors.New("invalid managed snajpagent member removal target")
	}
	removals, err := completedRemovals(ref.Session.Workspace, ref.Session.Slug, stateRoot, "", time.Time{}, nil, memberRemovalSource)
	if err != nil || removalHistoryDigest(removals, "") == epoch {
		return nil, err
	}
	var found *SnajpagentMemberRemoval
	for _, removed := range removals {
		root := removed.snajpagent
		if root == nil || root.Session != ref.Session || root.ReceiptID != receiptID || root.ReceiptSHA256 != receiptSHA || root.DeletionEpoch != epoch {
			continue
		}
		for _, member := range removed.snajpagentMembers {
			if member.ref == ref && bindingRevision >= member.readyRevision && bindingRevision <= member.cutRevision && removed.snajpagentSource != nil {
				if found != nil {
					return nil, errors.New("conflicting managed snajpagent member removal records")
				}
				source := *removed.snajpagentSource
				source.FinalOwner = member.ownerInstance
				found = &source
			}
		}
	}
	return found, nil
}

func removalHistoryDigest(removals []completedRemoval, exclude string) string {
	unique := make(map[string]bool)
	for _, removal := range removals {
		if removal.OperationID != exclude {
			unique[removal.OperationID] = true
		}
	}
	ids := make([]string, 0, len(unique))
	for id := range unique {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	digest := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return hex.EncodeToString(digest[:])
}

// RemovedPreparationIdentity is the original tracking and thread proof from a
// validated ready creation. It carries no authority to remove files or state.
type RemovedPreparationIdentity struct {
	ThreadID, GoalSHA256, Epoch   string
	TrackingDevice, TrackingInode uint64
	Sensitive                     bool
	// LiveTracking allows only a passive hold of an original Delete journal.
	LiveTracking string
	// CheckPreparedTargets permits passive observation of the first marker
	// for a separately proved live tombstone before the journal exists.
	CheckPreparedTargets func(*CodexTargets) error
}

// InspectRemovedPreparation joins the original tracking inode to its one
// ordinary removal. The caller holds runtime admission. A false result holds
// a still-owned deletion. Only a terminal marker with no journal can return
// true. Earlier interruption points require the original catalog claim to
// remain intact. Neither outcome grants cleanup authority.
func InspectRemovedPreparation(ctx context.Context, workspace, slug, stateRoot string, original RemovedPreparationIdentity, catalogRemoved bool) (bool, error) {
	held := errors.New("cannot verify which session was removed")
	roots := []string{"work", "archive"}
	switch original.LiveTracking {
	case "":
		roots = append(roots, "worktrees")
	case "work", "archive":
	default:
		return false, held
	}
	for _, root := range roots {
		if root == original.LiveTracking {
			continue
		}
		if _, err := os.Lstat(filepath.Join(workspace, root, slug)); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return false, err
			}
			return false, held
		}
	}
	pending, err := PendingLifecycleProgress(workspace, slug)
	if err != nil {
		return false, err
	}
	if pending != nil && (pending.Operation != "delete" || pending.ServicePrelude) {
		return false, held
	}
	beforeJournal := original.LiveTracking != "" && pending == nil && original.CheckPreparedTargets != nil
	if original.LiveTracking != "" && (pending == nil && !beforeJournal || catalogRemoved) {
		return false, held
	}
	candidates, err := removalRecoveryCandidates(workspace, slug, stateRoot)
	if err != nil {
		return false, err
	}
	var owner removalRecoveryMarker
	var ownerFields map[string]json.RawMessage
	var ownerTargets *CodexTargets
	var completed []completedRemoval
	seenOperations := make(map[string]bool)
	for _, directory := range candidates {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		marker, data, err := readRemovalRecoveryMarker(directory)
		if beforeJournal && errors.Is(err, os.ErrNotExist) {
			if info, statErr := os.Lstat(directory); statErr == nil && validatePrivateRemovalDirectory(info) == nil {
				if entries, readErr := os.ReadDir(directory); readErr == nil && len(entries) == 0 {
					continue // The first marker was never accepted here.
				}
			}
		}
		if err != nil {
			return false, err
		}
		if marker.Workspace != workspace || marker.Recovery != directory ||
			(marker.Tracking != "work" && marker.Tracking != "archive") || !validLifecycleJournalID(marker.OperationID) || seenOperations[marker.OperationID] {
			return false, held
		}
		seenOperations[marker.OperationID] = true
		if marker.Slug != slug {
			proved, err := provedUnrelatedRemoval(directory, workspace, marker, data)
			if err != nil {
				return false, err
			}
			if !proved || (pending != nil && pending.JournalID == marker.OperationID) {
				return false, held
			}
			continue
		}
		terminal, err := completedRemovalCandidate(directory, workspace, slug, "", time.Time{}, nil, noRemovalSource)
		if err != nil {
			return false, err
		}
		if terminal != nil {
			if beforeJournal {
				if _, _, err := decodeRemovalLifecycleObject(data); err != nil {
					return false, err
				}
			}
			completed = append(completed, *terminal)
		}
		trackingRoot, relativeTracking := directory, marker.Tracking
		firstMarker := beforeJournal && terminal == nil
		if firstMarker || original.LiveTracking != "" && pending != nil && marker.OperationID == pending.JournalID {
			if marker.Tracking != original.LiveTracking || terminal != nil {
				return false, held
			}
			if _, err := os.Lstat(filepath.Join(directory, marker.Tracking)); !errors.Is(err, os.ErrNotExist) {
				if err != nil {
					return false, err
				}
				return false, held
			}
			trackingRoot, relativeTracking = workspace, filepath.Join(marker.Tracking, slug)
		}
		info, err := os.Lstat(filepath.Join(trackingRoot, relativeTracking))
		if err != nil {
			return false, err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false, held
		}
		if stat.Dev != original.TrackingDevice || stat.Ino != original.TrackingInode {
			if terminal == nil || (pending != nil && pending.JournalID == marker.OperationID) {
				return false, held
			}
			continue
		}
		if owner.OperationID != "" || marker.Schema != 1 || len(marker.Pi) != 0 || (terminal == nil && marker.State != "prepared") {
			return false, held
		}
		fields, targets, err := decodeRemovalLifecycleObject(data)
		if err != nil {
			return false, err
		}
		if firstMarker && !firstPreparedRemovalMarker(directory, marker, fields) {
			return false, held
		}
		if err := verifyRemovedPreparationManifest(trackingRoot, relativeTracking, marker.Slug, original, targets); err != nil {
			return false, err
		}
		owner, ownerFields, ownerTargets = marker, fields, targets
	}
	if beforeJournal {
		if removalHistoryDigest(completed, "") != original.Epoch {
			return false, held
		}
		if owner.OperationID != "" {
			if err := original.CheckPreparedTargets(ownerTargets); err != nil {
				return false, err
			}
		}
		return false, ctx.Err()
	}
	if owner.OperationID == "" {
		return false, held
	}
	if pending != nil {
		phasesMatch := pendingRemovalPhasesMatch(pending.Phase, owner.Phase, catalogRemoved)
		if original.LiveTracking != "" {
			phasesMatch = liveRemovalPhasesMatch(pending.Phase, owner.Phase)
			var force bool
			var created time.Time
			if json.Unmarshal(ownerFields["force"], &force) != nil || json.Unmarshal(ownerFields["created_at"], &created) != nil {
				return false, held
			}
		}
		if pending.JournalID != owner.OperationID || !phasesMatch {
			return false, held
		}
		journal, data, err := readRemovalMarkerFile(filepath.Join(workspace, "worktrees", ".locks", slug+".removal.json"))
		if err != nil {
			return false, err
		}
		fields, targets, err := decodeRemovalLifecycleObject(data)
		if err != nil {
			return false, err
		}
		if journal.State != "prepared" || journal.Phase != pending.Phase || !SameCodexTargets(ownerTargets, targets) {
			return false, held
		}
		for _, key := range []string{"schema", "workspace", "slug", "operation_id", "created_at", "tracking", "recovery"} {
			if len(fields[key]) == 0 || !bytes.Equal(fields[key], ownerFields[key]) {
				return false, held
			}
		}
	} else if owner.State != "removed" || owner.Phase != "removed" {
		return false, held
	}
	if removalHistoryDigest(completed, owner.OperationID) != original.Epoch {
		return false, held
	}
	return pending == nil, ctx.Err()
}

func firstPreparedRemovalMarker(directory string, marker removalRecoveryMarker, fields map[string]json.RawMessage) bool {
	// Ruby has written only the initial owner envelope at this cut.
	required := [...]string{"schema", "slug", "workspace", "created_at", "operation_id", "state", "phase", "force", "tracking", "recovery"}
	for _, key := range required {
		if _, present := fields[key]; !present {
			return false
		}
	}
	count := len(required)
	if _, captured := fields["codex_targets"]; captured {
		count++
	}
	var force bool
	var created time.Time
	return marker.Phase == "prepared" && len(fields) == count && matchesRemovalDirectoryName(directory, marker.Slug) &&
		json.Unmarshal(fields["force"], &force) == nil && json.Unmarshal(fields["created_at"], &created) == nil
}

func liveRemovalPhasesMatch(journal, marker string) bool {
	// Each advance publishes the marker before its journal. The live inode
	// excludes any phase that would require tracking to have moved.
	phases := [...]string{"prepared", "validated", "thread_retiring", "thread_retired", "clusters_released", "worktrees_removed", "runtime_retired"}
	for i, phase := range phases {
		if journal == phase {
			return marker == phase || i+1 < len(phases) && marker == phases[i+1]
		}
	}
	return false
}

func pendingRemovalPhasesMatch(journal, marker string, catalogRemoved bool) bool {
	// The marker advances before the journal. Ruby can also move tracking
	// before either write, then repair only the journal on the next retry.
	switch journal {
	case "runtime_retired":
		return !catalogRemoved && (marker == "runtime_retired" || marker == "tracking_preserved")
	case "tracking_preserved":
		return !catalogRemoved && (marker == "runtime_retired" || marker == "tracking_preserved" || marker == "tracking_committed")
	case "tracking_committed":
		return marker == "tracking_committed" || marker == "removed"
	default:
		return false
	}
}

// The directory lookup also finds prefix-sharing slugs. Ignore a neighbor
// only when its private marker and generated name prove its own completion.
func provedUnrelatedRemoval(directory, workspace string, marker removalRecoveryMarker, data []byte) (bool, error) {
	if !ValidSlug(marker.Slug) || marker.State != "removed" || marker.Phase != "removed" || !matchesRemovalDirectoryName(directory, marker.Slug) {
		return false, nil
	}
	if _, _, err := decodeRemovalLifecycleObject(data); err != nil {
		return false, err
	}
	completed, err := completedRemovalCandidate(directory, workspace, marker.Slug, "", time.Time{}, nil, noRemovalSource)
	return completed != nil, err
}

func matchesRemovalDirectoryName(directory, slug string) bool {
	stamp, tail, found := strings.Cut(filepath.Base(directory), "-")
	pid, matches := strings.CutPrefix(tail, slug+"-")
	process, pidErr := strconv.Atoi(pid)
	_, stampErr := time.Parse("20060102T150405.000000Z", stamp)
	return found && matches && stampErr == nil && pidErr == nil && process > 0 && strconv.Itoa(process) == pid
}

func verifyRemovedPreparationManifest(root, tracking, slug string, original RemovedPreparationIdentity, targets *CodexTargets) error {
	file, info, err := OpenRegularFile(root, filepath.Join(tracking, ManifestName))
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, manifestMaxSize+1))
	if err != nil || len(data) > manifestMaxSize || info.Size() > manifestMaxSize {
		return errors.New("cannot read the retained session manifest")
	}
	var manifest Manifest
	if err := decodeManifest(data, &manifest); err != nil {
		return err
	}
	if err := manifest.Validate(slug); err != nil || manifest.Backend != nil || manifest.ForkedFrom != "" ||
		manifest.Codex.ThreadID != original.ThreadID || manifest.Sensitive != original.Sensitive ||
		manifest.Creation.State != "ready" || !manifest.Creation.InitialGoalSent || manifest.Creation.GoalSHA256 != original.GoalSHA256 ||
		(targets != nil && ((manifest.Schema != 6 && manifest.Schema != 7) || manifest.Codex.BindingSchema < 3)) {
		return errors.New("retained session manifest does not match the original creation")
	}
	return nil
}

// RequireNoPendingRemoval is an absence proof for a fresh lifecycle owner.
// Callers retain runtime/team ownership through their acceptance publication.
// It deliberately returns no target or operation to adopt.
func RequireNoPendingRemoval(workspace, slug, configuredStateRoot string) error {
	candidates, err := removalRecoveryCandidates(workspace, slug, configuredStateRoot)
	if err != nil {
		return err
	}
	ownerChanged := errors.New("removal recovery candidate has a different or malformed owner")
	seenOperations := make(map[string]bool)
	for _, directory := range candidates {
		info, err := os.Lstat(directory)
		if err != nil {
			return err
		}
		if err := validatePrivateRemovalDirectory(info); err != nil {
			return err
		}
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			continue
		} // No marker was ever accepted here.
		marker, data, err := readRemovalRecoveryMarker(directory)
		if err != nil {
			return err
		}
		if !validRemovalSchema(marker.Schema) || marker.Workspace != workspace || marker.Recovery != directory ||
			!validLifecycleJournalID(marker.OperationID) || seenOperations[marker.OperationID] {
			return ownerChanged
		}
		seenOperations[marker.OperationID] = true
		if marker.Slug != slug {
			proved, err := provedUnrelatedRemoval(directory, workspace, marker, data)
			if err != nil {
				return err
			}
			if !proved {
				return ownerChanged
			}
			continue
		}
		_, targets, err := decodeRemovalLifecycleObject(data)
		if err != nil {
			return err
		}
		if targets != nil {
			if targets.Validate(true) != nil || marker.Schema != 1 || len(marker.Pi) != 0 {
				return errors.New("invalid removal capture reserves lifecycle acceptance")
			}
		}
		if marker.State != "removed" || marker.Phase != "removed" {
			return errors.New("an accepted removal reserves this session; retry its original deletion")
		}
		completed, err := completedRemovalCandidate(directory, workspace, slug, "", time.Time{}, nil, noRemovalSource)
		if err != nil {
			return err
		}
		if completed == nil {
			return errors.New("removal history has incomplete terminal proof")
		}
	}
	return nil
}

type completedRemoval struct {
	OperationID          string
	RemovedAt            time.Time
	snajpagent           *SnajpagentRemovalTarget
	snajpagentMembers    []removedSnajpagentMember
	snajpagentSource     *SnajpagentMemberRemoval
	snajpagentLeadSource *SnajpagentLeadRemoval
}

type removedSnajpagentMember struct {
	ref                        agentbackend.ConversationRef
	ownerInstance              string
	readyRevision, cutRevision uint64
}

type completedRemovalTarget struct {
	originalRoot string
	targets      *CodexTargets
	trackingID   string
}

func removalRecoveryCandidates(workspace, slug, configuredStateRoot string) ([]string, error) {
	if !ValidSlug(slug) {
		return nil, errors.New("invalid session slug")
	}
	stateRoot := configuredStateRoot
	if stateRoot == "" {
		stateHome := os.Getenv("XDG_STATE_HOME")
		if stateHome == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, fmt.Errorf("find removal recovery state home: %w", err)
			}
			stateHome = filepath.Join(home, ".local", "state")
		}
		stateRoot = filepath.Join(stateHome, "dev-workspaces")
	}
	absoluteStateRoot, err := filepath.Abs(stateRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve removal recovery state root: %w", err)
	}
	root := userstate.WorkspaceDirectory(absoluteStateRoot, "removed", workspace)
	rootInfo, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect removal recovery root: %w", err)
	}
	if err := validatePrivateRemovalDirectory(rootInfo); err != nil {
		return nil, fmt.Errorf("removal recovery root is unsafe: %w", err)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil || canonicalRoot != filepath.Clean(root) {
		return nil, errors.New("removal recovery root has unsafe path components")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read removal recovery root: %w", err)
	}
	var candidates []string
	for _, entry := range entries {
		if strings.Contains(entry.Name(), "-"+slug+"-") {
			candidates = append(candidates, filepath.Join(root, entry.Name()))
		}
	}
	return candidates, nil
}

type removalSource uint8

const (
	noRemovalSource removalSource = iota
	leadRemovalSource
	memberRemovalSource
)

func completedRemovals(workspace, slug, configuredStateRoot, operationID string, notBefore time.Time, target *completedRemovalTarget, source removalSource) ([]completedRemoval, error) {
	candidates, err := removalRecoveryCandidates(workspace, slug, configuredStateRoot)
	if err != nil {
		return nil, err
	}
	var removals []completedRemoval
	for _, directory := range candidates {
		completed, err := completedRemovalCandidate(
			directory, workspace, slug, operationID, notBefore, target, source,
		)
		if err != nil {
			return nil, err
		}
		if completed != nil {
			removals = append(removals, *completed)
			if operationID != "" && target == nil {
				return removals, nil
			}
		}
	}
	return removals, nil
}

type removalRecoveryMarker struct {
	Schema      int             `json:"schema"`
	Slug        string          `json:"slug"`
	Workspace   string          `json:"workspace"`
	State       string          `json:"state"`
	Phase       string          `json:"phase"`
	Tracking    string          `json:"tracking"`
	Recovery    string          `json:"recovery"`
	OperationID string          `json:"operation_id"`
	RemovedAt   string          `json:"removed_at"`
	Pi          json.RawMessage `json:"pi"`
}

func readRemovalRecoveryMarker(directory string) (removalRecoveryMarker, []byte, error) {
	info, err := os.Lstat(directory)
	if err != nil {
		return removalRecoveryMarker{}, nil, fmt.Errorf("inspect removal recovery candidate: %w", err)
	}
	if err := validatePrivateRemovalDirectory(info); err != nil {
		return removalRecoveryMarker{}, nil, fmt.Errorf("removal recovery candidate is unsafe: %w", err)
	}
	return readRemovalMarkerFile(filepath.Join(directory, "recovery.json"))
}

// ValidateLargeManagedRemoval checks the managed envelope when a reader needs
// the larger limit. The caller still verifies recovery location and custody.
func ValidateLargeManagedRemoval(data []byte) error {
	_, _, err := decodeRemovalLifecycleObject(data)
	return err
}

func decodeRemovalLifecycleObject(data []byte) (map[string]json.RawMessage, *CodexTargets, error) {
	if len(data) <= removalRecoveryMaxBytes {
		return decodeLifecycleObject(data, removalRecoveryMaxBytes)
	}
	fields, err := readLargeManagedLifecycleObject(data, "delete")
	if err != nil {
		return nil, nil, err
	}
	if _, err := managedDrainEvidence(fields["snajpagent"]); err != nil {
		return nil, nil, err
	}
	targets, err := validateLifecycleFields(fields)
	return fields, targets, err
}

func readRemovalMarkerFile(path string) (removalRecoveryMarker, []byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return removalRecoveryMarker{}, nil, fmt.Errorf("open removal recovery marker: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return removalRecoveryMarker{}, nil, fmt.Errorf("inspect removal recovery marker: %w", err)
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	if !opened.Mode().IsRegular() || !ok || stat.Uid != uint32(os.Geteuid()) ||
		opened.Mode().Perm() != 0o600 || opened.Size() > MaxManagedCohortLifecycleBytes {
		return removalRecoveryMarker{}, nil, errors.New("removal recovery marker is unsafe")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxManagedCohortLifecycleBytes+1))
	if err != nil {
		return removalRecoveryMarker{}, nil, fmt.Errorf("read removal recovery marker: %w", err)
	}
	if len(data) > removalRecoveryMaxBytes {
		if err := ValidateLargeManagedRemoval(data); err != nil {
			return removalRecoveryMarker{}, nil, err
		}
	}
	var marker removalRecoveryMarker
	if err := json.Unmarshal(data, &marker); err != nil {
		return removalRecoveryMarker{}, nil, fmt.Errorf("decode removal recovery marker: %w", err)
	}
	return marker, data, nil
}

func completedRemovalCandidate(
	directory, workspace, slug, operationID string, notBefore time.Time,
	target *completedRemovalTarget, source removalSource,
) (*completedRemoval, error) {
	marker, data, err := readRemovalRecoveryMarker(directory)
	if err != nil {
		return nil, err
	}
	var captured *CodexTargets
	if target != nil && target.trackingID == "" && marker.OperationID == operationID {
		_, value, err := decodeRemovalLifecycleObject(data)
		if err != nil {
			return nil, err
		}
		if value != nil {
			if value.Validate(true) != nil || len(marker.Pi) != 0 || marker.Schema == 2 {
				return nil, errors.New("invalid captured removal proof")
			}
			captured = value
		}
		if !SameCodexTargets(target.targets, captured) {
			return nil, errors.New("completed removal captured targets changed")
		}
		if !validRemovalSchema(marker.Schema) || marker.Slug != slug || marker.Workspace != workspace || marker.State != "removed" || marker.Phase != "removed" ||
			marker.Recovery != directory || marker.Tracking != "work" && marker.Tracking != "archive" {
			return nil, errors.New("captured removal candidate is incomplete or changed")
		}
	}
	if !validRemovalSchema(marker.Schema) || marker.Slug != slug || marker.Workspace != workspace ||
		marker.State != "removed" || marker.Phase != "removed" ||
		(marker.Tracking != "work" && marker.Tracking != "archive") ||
		marker.Recovery != directory || !validLifecycleJournalID(marker.OperationID) ||
		(operationID != "" && marker.OperationID != operationID) {
		return nil, nil
	}
	if marker.Schema == 2 {
		capture, err := DecodePiLifecycleCapture(marker.Pi, workspace, slug)
		if err != nil || capture.Terminal == nil {
			return nil, errors.New("invalid Pi removal proof")
		}
	} else if len(marker.Pi) != 0 {
		return nil, errors.New("mixed Pi removal proof")
	}
	removedAt, err := time.Parse(time.RFC3339Nano, marker.RemovedAt)
	if err != nil {
		return nil, errors.New("removal recovery marker has an invalid completion time")
	}
	if !notBefore.IsZero() && removedAt.Before(notBefore) {
		if target != nil {
			return nil, errors.New("captured removal predates the accepted request")
		}
		return nil, nil
	}
	trackingInfo, err := os.Lstat(filepath.Join(directory, marker.Tracking))
	if err != nil {
		return nil, fmt.Errorf("inspect preserved removal tracking: %w", err)
	}
	if !trackingInfo.IsDir() || trackingInfo.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("preserved removal tracking is unsafe")
	}
	if marker.Schema == 3 {
		trackingID := ""
		if target != nil {
			trackingID = target.trackingID
		}
		completed := &completedRemoval{OperationID: marker.OperationID, RemovedAt: removedAt}
		if target != nil && (target.originalRoot != "" || target.targets != nil) ||
			verifyRemovedSnajpagentTracking(marker, data, trackingInfo, trackingID, completed, source) != nil {
			return nil, errors.New("invalid managed snajpagent removal proof")
		}
		return completed, nil
	}
	if target != nil && target.trackingID == "" {
		file, info, err := OpenRegularFile(directory, filepath.Join(marker.Tracking, ManifestName))
		if err != nil {
			return nil, fmt.Errorf("read captured removal original manifest: %w", err)
		}
		defer file.Close()
		if info.Size() > manifestMaxSize {
			return nil, errors.New("captured removal manifest exceeds 1 MiB")
		}
		data, err := io.ReadAll(io.LimitReader(file, manifestMaxSize+1))
		if err != nil || len(data) > manifestMaxSize {
			return nil, errors.New("captured removal manifest cannot be read")
		}
		var manifest Manifest
		if err := decodeManifest(data, &manifest); err != nil {
			return nil, err
		}
		if err := manifest.Validate(slug); err != nil || manifest.Codex.ThreadID != target.originalRoot {
			return nil, errors.New("completed removal original root changed")
		}
		if captured != nil && ((manifest.Schema != 6 && manifest.Schema != 7) || manifest.Codex.BindingSchema < 3 || manifest.Backend != nil) {
			return nil, errors.New("captured removal has no Codex binding origin")
		}
	}
	return &completedRemoval{OperationID: marker.OperationID, RemovedAt: removedAt}, nil
}

func validRemovalSchema(schema int) bool {
	return schema == 1 || schema == 2 || schema == 3
}

func verifyRemovedSnajpagentTracking(marker removalRecoveryMarker, data []byte, tracking os.FileInfo, trackingID string,
	proof *completedRemoval, source removalSource,
) error {
	held := errors.New("invalid managed snajpagent removal proof")
	fields, targets, err := decodeRemovalLifecycleObject(data)
	if err != nil || targets != nil {
		return held
	}
	var native struct {
		Tracking struct {
			Device   uint64 `json:"device"`
			Inode    uint64 `json:"inode"`
			Manifest string `json:"manifest_sha256"`
		} `json:"snajpagent_tracking"`
		Selectors map[string]string `json:"snajpagent_selectors"`
		Archive   string            `json:"snajpagent_archive_operation"`
		Record    struct {
			Schema          int                      `json:"schema"`
			Phase           string                   `json:"phase"`
			Operation       string                   `json:"operation_id"`
			CompletedResume json.RawMessage          `json:"completed_resume"`
			Cohort          *removedSnajpagentCohort `json:"cohort"`
			Sample          struct {
				ReceiptSHA      string          `json:"receipt_sha256"`
				OriginSequence  uint64          `json:"initial_seq"`
				OriginID        string          `json:"initial_request_id"`
				ReceiptID       string          `json:"receipt_id"`
				LeadIncarnation string          `json:"lead_incarnation"`
				Owner           json.RawMessage `json:"owner"`
				Worker          struct {
					Host   json.RawMessage `json:"host"`
					Worker json.RawMessage `json:"worker"`
				} `json:"worker"`
				Target struct {
					BindingRevision uint64                                        `json:"binding_revision"`
					BindingDigest   string                                        `json:"binding_digest"`
					Session         struct{ Workspace, Slug, Incarnation string } `json:"session"`
				} `json:"target"`
			} `json:"sample"`
		} `json:"snajpagent"`
	}
	if len(fields["pi"]) != 0 || json.Unmarshal(data, &native) != nil {
		return held
	}
	operation := marker.OperationID
	if marker.Tracking == "archive" {
		if !validLifecycleJournalID(native.Archive) {
			return held
		}
		operation = native.Archive
	} else if native.Archive != "" {
		return held
	}
	record, identity := native.Record, native.Record.Sample.Target.Session
	stat, ok := tracking.Sys().(*syscall.Stat_t)
	if !ok || stat.Dev != native.Tracking.Device || stat.Ino != native.Tracking.Inode ||
		record.Schema < 1 || record.Schema > 5 || (record.Schema == 5) != (len(record.CompletedResume) != 0) ||
		(record.Schema < 5 && (record.Schema == 4) != (record.Cohort != nil)) || record.Phase != "drained" || record.Operation != operation ||
		identity.Workspace != marker.Workspace || identity.Slug != marker.Slug ||
		!validLifecycleJournalID(identity.Incarnation) || !validLifecycleJournalID(native.Tracking.Manifest) ||
		!validLifecycleJournalID(record.Sample.ReceiptSHA) || record.Sample.ReceiptSHA != native.Selectors["creation"] {
		return held
	}
	var coldCompleted json.RawMessage
	if record.Schema == 5 {
		var completed struct {
			Phase      string            `json:"phase"`
			Owner      json.RawMessage   `json:"owner"`
			Host       json.RawMessage   `json:"host"`
			Running    json.RawMessage   `json:"running"`
			Supervisor json.RawMessage   `json:"supervisor"`
			Worker     json.RawMessage   `json:"worker"`
			Members    []json.RawMessage `json:"members"`
			Request    struct {
				Operation string          `json:"operation_id"`
				Spec      json.RawMessage `json:"spec"`
				Cold      json.RawMessage `json:"cold"`
				Archive   *struct {
					Operation string `json:"archive_operation"`
					SHA256    string `json:"archive_sha256"`
				} `json:"archive"`
				Cohort *struct {
					Members []json.RawMessage `json:"members"`
				} `json:"cohort"`
			} `json:"request"`
		}
		if json.Unmarshal(record.CompletedResume, &completed) != nil || !validLifecycleJournalID(completed.Request.Operation) ||
			!sameRemovedSnajpagentObject(completed.Owner, record.Sample.Owner) ||
			!sameRemovedSnajpagentObject(completed.Worker, record.Sample.Worker.Worker) ||
			!sameRemovedSnajpagentObject(completed.Supervisor, record.Sample.Worker.Host) ||
			!removedSnajpagentObject(completed.Host) || !removedSnajpagentObject(completed.Running) || !removedSnajpagentObject(completed.Request.Spec) ||
			(record.Cohort == nil) != (completed.Request.Cohort == nil) ||
			(record.Cohort == nil && (completed.Phase != "lead-proved" || len(completed.Members) != 0)) ||
			(record.Cohort != nil && (completed.Phase != "ready" || len(completed.Members) == 0 || len(completed.Members) != len(completed.Request.Cohort.Members))) {
			return held
		}
		if link := completed.Request.Archive; link != nil && (!validLifecycleJournalID(link.Operation) ||
			!validLifecycleJournalID(link.SHA256) || link.Operation == operation || link.Operation == completed.Request.Operation) {
			return held
		}
		if link := completed.Request.Cold; len(link) != 0 {
			var cold map[string]string
			if completed.Request.Archive != nil || json.Unmarshal(link, &cold) != nil || len(cold) != 2 ||
				cold["operation_id"] != completed.Request.Operation || !validLifecycleJournalID(cold["source_sha256"]) {
				return held
			}
			coldCompleted = record.CompletedResume
		}
	}
	original := fmt.Sprintf("2\x00%s\x00%s\x00%s\x00%d\x00%d\x00snajpagent\x00%s\x00%s",
		marker.Workspace, marker.Slug, marker.Tracking, stat.Dev, stat.Ino, identity.Incarnation, native.Archive)
	digest := sha256.Sum256([]byte(original))
	if trackingID != "" && hex.EncodeToString(digest[:]) != trackingID {
		return held
	}
	verifyDigest := func(relative, expected string) error {
		file, info, err := OpenRegularFile(marker.Recovery, relative)
		if err != nil {
			return err
		}
		defer file.Close()
		if info.Size() > manifestMaxSize {
			return held
		}
		sum := sha256.New()
		if size, err := io.Copy(sum, io.LimitReader(file, manifestMaxSize+1)); err != nil || size != info.Size() ||
			hex.EncodeToString(sum.Sum(nil)) != expected {
			return held
		}
		return nil
	}
	for _, name := range []string{"binding", "creation", "continuation"} {
		if native.Selectors[name] == "" {
			return held
		}
	}
	origin, err := readRemovedSnajpagentOrigin(marker, native.Selectors["creation"], identity.Incarnation,
		record.Sample.ReceiptID, record.Sample.LeadIncarnation, record.Sample.OriginSequence, record.Sample.OriginID,
		native.Selectors["continuation"], record.CompletedResume, coldCompleted)
	if err != nil || origin.inputRequired != (native.Selectors["input"] != "") {
		return held
	}
	if !origin.inputRequired {
		_, err := os.Lstat(filepath.Join(marker.Recovery, "snajpagent-selectors", "input.json"))
		if !errors.Is(err, os.ErrNotExist) || record.Cohort != nil && origin.fork == nil ||
			native.Selectors["mapping"] != "" || native.Selectors["preparation"] != "" {
			return held
		}
	}
	if (native.Selectors["archive"] != "") != (native.Archive != "") ||
		native.Selectors["mapping"] != "" && native.Selectors["preparation"] != "" {
		return held
	}
	if (native.Selectors["roster"] != "") != (record.Cohort != nil) {
		return held
	}
	var forkBinding BackendBinding
	if origin.fork != nil {
		raw, err := readRemovedSnajpagentObject(marker, "binding", native.Selectors["binding"])
		if err != nil || json.Unmarshal(raw, &forkBinding) != nil ||
			!origin.fork.matchesBinding(marker, forkBinding, record.Sample.Target.BindingDigest, record.Sample.Target.BindingRevision,
				identity.Incarnation, record.Sample.ReceiptID, record.Sample.LeadIncarnation, record.Sample.Owner, record.Cohort) {
			return held
		}
	}
	for name, digest := range native.Selectors {
		switch name {
		case "creation", "continuation":
			continue // The typed origin was verified against these digests above.
		case "roster":
			if record.Cohort == nil {
				return held
			}
			roster, err := readRemovedSnajpagentRoster(marker, native.Archive != "", digest,
				record.Cohort.RosterSHA256, func() string {
					if record.Cohort.Final != nil {
						return record.Cohort.Final.RosterSHA256
					}
					return ""
				}())
			if err != nil || origin.fork != nil && !origin.fork.matchesRoster(roster, forkBinding, record.Cohort) {
				return held
			}
			if proof != nil && source == memberRemovalSource {
				raw, err := readRemovedSnajpagentObject(marker, "binding", native.Selectors["binding"])
				var binding BackendBinding
				if err == nil && json.Unmarshal(raw, &binding) == nil {
					proof.snajpagentMembers = removedSnajpagentMembers(roster, binding, record.Cohort, agentbackend.SessionRef(identity),
						record.Sample.ReceiptID, record.Sample.LeadIncarnation, record.Sample.Target.BindingDigest, record.Sample.Target.BindingRevision)
				}
			}
			continue
		case "binding", "input", "archive", "privacy", "stop", "mapping", "preparation":
		default:
			return held
		}
		if !validLifecycleJournalID(digest) || verifyDigest(filepath.Join("snajpagent-selectors", name+".json"), digest) != nil {
			return held
		}
	}
	if err := verifyDigest(filepath.Join(marker.Tracking, ManifestName), native.Tracking.Manifest); err != nil {
		return err
	}
	var owner ownerlaunch.Owner
	if proof != nil && json.Unmarshal(record.Sample.Owner, &owner) == nil {
		proof.snajpagent = &SnajpagentRemovalTarget{
			Session: agentbackend.SessionRef(identity), LeadIncarnation: record.Sample.LeadIncarnation,
			ReceiptID: record.Sample.ReceiptID, ReceiptSHA256: record.Sample.ReceiptSHA,
			DeletionEpoch: origin.deletionEpoch, NativeSession: owner.SessionID, OwnerInstance: owner.InstanceID,
		}
		if source == memberRemovalSource && len(proof.snajpagentMembers) > 0 {
			proof.snajpagentSource = &SnajpagentMemberRemoval{
				Directory: marker.Recovery, OperationID: marker.OperationID, ArchivedFrom: native.Archive,
				Record: fields["snajpagent"], Selectors: native.Selectors,
			}
		}
	}
	if proof != nil && source == leadRemovalSource {
		proof.snajpagentLeadSource = &SnajpagentLeadRemoval{Directory: marker.Recovery, OperationID: marker.OperationID,
			ArchivedFrom: native.Archive, FinalOwner: owner.InstanceID, Record: fields["snajpagent"], Selectors: native.Selectors}
	}
	return nil
}

func removedSnajpagentObject(raw json.RawMessage) bool {
	return len(raw) != 0 && raw[0] == '{'
}

// Both projections were already parsed as bounded JSON without duplicate keys.
func sameRemovedSnajpagentObject(a, b json.RawMessage) bool {
	if !removedSnajpagentObject(a) || !removedSnajpagentObject(b) {
		return false
	}
	left, right := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	left.UseNumber()
	right.UseNumber()
	var aa, bb map[string]any
	return left.Decode(&aa) == nil && right.Decode(&bb) == nil && reflect.DeepEqual(aa, bb)
}

func readRemovedSnajpagentObject(marker removalRecoveryMarker, name, digest string) ([]byte, error) {
	held := errors.New("invalid managed snajpagent removal selector")
	if !validLifecycleJournalID(digest) {
		return nil, held
	}
	file, info, err := OpenRegularFile(marker.Recovery, "snajpagent-selectors/"+name+".json")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, owned := info.Sys().(*syscall.Stat_t)
	if info.Size() > manifestMaxSize || !owned || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0600 {
		return nil, held
	}
	data, err := io.ReadAll(io.LimitReader(file, manifestMaxSize+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, held
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, held
	}
	if _, err := readLifecycleObject(data, manifestMaxSize); err != nil {
		return nil, err
	}
	return data, nil
}

type removedSnajpagentOrigin struct {
	inputRequired bool
	fork          *removedWholeFork
	deletionEpoch string
}

type removedSnajpagentCohort struct {
	RosterSHA256 string `json:"roster_sha256"`
	Final        *struct {
		RosterSHA256       string                               `json:"roster_sha256"`
		ReleasedGeneration string                               `json:"released_generation"`
		Members            []ownerlaunch.StoppedJournalSnapshot `json:"members"`
	} `json:"final"`
	RoomIRC json.RawMessage `json:"room_irc"`
	Members []struct {
		Worker struct {
			Ref removedForkWorkerRef `json:"worker"`
		} `json:"worker"`
		Sampled    ownerlaunch.JournalSnapshot `json:"sampled"`
		Startup    sessionview.StartupAnchor   `json:"startup"`
		FirstInput sessionview.Receipt         `json:"first_input"`
	} `json:"members"`
}

// A legacy roster can still prove removal of the lead without supplying
// evidence for a durable member admitted on a Startup and version 2 Room.
func removedSnajpagentMembers(raw []byte, binding BackendBinding, cohort *removedSnajpagentCohort, session agentbackend.SessionRef,
	receipt, lead, bindingSHA string, revision uint64,
) []removedSnajpagentMember {
	var roster struct {
		Schema, BackendContract                                                       int
		Backend, Workspace, Slug, RootCreationID, SessionIncarnation, LeadIncarnation string
		RoomIRC                                                                       *struct{ State, Generation string }
		Members                                                                       []struct {
			Selection          struct{ Address string }
			AddID, Incarnation string
			Ready              *struct {
				SessionID       string
				BindingRevision uint64
				Startup         sessionview.StartupAnchor
			}
		}
	}
	var sampledRoom struct{ State, Generation string }
	encoded, err := json.Marshal(binding)
	if err != nil || binding.validate(session.Workspace, session.Slug, true) != nil || binding.Backend != "snajpagent" || binding.State != "ready" ||
		binding.SessionIncarnation != session.Incarnation || binding.CreationReceiptID != receipt || binding.Conversations[0].Incarnation != lead ||
		binding.Revision != revision || fmt.Sprintf("%x", sha256.Sum256(encoded)) != bindingSHA ||
		json.Unmarshal(raw, &roster) != nil || roster.Schema != 6 || roster.BackendContract != 1 || roster.Backend != "snajpagent" ||
		roster.Workspace != session.Workspace || roster.Slug != session.Slug || roster.SessionIncarnation != session.Incarnation ||
		roster.RootCreationID != receipt || roster.LeadIncarnation != lead || roster.RoomIRC == nil || roster.RoomIRC.State != "revoked" ||
		json.Unmarshal(cohort.RoomIRC, &sampledRoom) != nil || len(sampledRoom.Generation) != 32 ||
		!validLifecycleJournalID(sampledRoom.Generation+sampledRoom.Generation) || roster.RoomIRC.Generation != sampledRoom.Generation ||
		(cohort.Final == nil && sampledRoom.State != "revoked") ||
		(cohort.Final != nil && (sampledRoom.State != "enabled" && sampledRoom.State != "closing" ||
			cohort.Final.ReleasedGeneration != sampledRoom.Generation)) ||
		len(roster.Members) != len(cohort.Members) || len(binding.Conversations) != 1+len(roster.Members) ||
		cohort.Final != nil && len(cohort.Final.Members) != len(cohort.Members) {
		return nil
	}
	out := make([]removedSnajpagentMember, 0, len(roster.Members))
	for i, m := range roster.Members {
		seat, cut := binding.Conversations[i+1], cohort.Members[i]
		owner, worker := cut.Sampled.Owner, cut.Worker.Ref
		if seat.Address != m.Selection.Address || seat.Address == "lead" || seat.Incarnation != m.Incarnation || seat.State != "ready" ||
			worker.Member != seat.Address || worker.MemberIncarnation != seat.Incarnation || worker.AddID == "" || worker.AddID != m.AddID ||
			worker.RequestID == "" || !validLifecycleJournalID(worker.Digest) ||
			m.Ready == nil || m.Ready.SessionID != seat.NativeID || m.Ready.BindingRevision == 0 || m.Ready.BindingRevision > revision ||
			!m.Ready.Startup.Valid() || m.Ready.Startup != cut.Startup || cut.Sampled.Sequence < cut.Startup.Sequence ||
			cut.Sampled.End < cut.Startup.End || !validLifecycleJournalID(cut.Sampled.SHA256) ||
			owner.SessionID != seat.NativeID || len(owner.InstanceID) != 32 || !validLifecycleJournalID(owner.InstanceID+owner.InstanceID) ||
			owner.PID <= 0 || owner.StartTicks == 0 || owner.BootID == "" ||
			cohort.Final != nil && (cohort.Final.Members[i].Owner != owner || cohort.Final.Members[i].Sequence < cut.Sampled.Sequence ||
				cohort.Final.Members[i].End < cut.Sampled.End || !validLifecycleJournalID(cohort.Final.Members[i].SHA256)) {
			return nil
		}
		ref := agentbackend.ConversationRef{Session: session, Backend: binding.Backend, Member: seat.Address, Incarnation: seat.Incarnation, NativeID: seat.NativeID}
		out = append(out, removedSnajpagentMember{ref: ref, ownerInstance: owner.InstanceID, readyRevision: m.Ready.BindingRevision, cutRevision: revision})
	}
	return out
}

type removedForkDescriptor struct {
	Workspace   string `json:"workspace"`
	Slug        string `json:"slug"`
	Incarnation string `json:"session_incarnation"`
	App         string `json:"app_store_path"`
}

func (d removedForkDescriptor) matches(marker removalRecoveryMarker, incarnation, app string) bool {
	return d == (removedForkDescriptor{Workspace: marker.Workspace, Slug: marker.Slug, Incarnation: incarnation, App: app})
}

type removedForkWorker struct {
	Fork           json.RawMessage `json:"fork,omitempty"`
	ForkRole       json.RawMessage `json:"fork_role,omitempty"`
	ManagedNew     string          `json:"managed_new_v1"`
	Action         string          `json:"action"`
	Member         string          `json:"member"`
	SessionID      string          `json:"session_id"`
	IRC            bool            `json:"irc_control"`
	Peer           bool            `json:"irc_startup_peer"`
	SelectPrimary  bool            `json:"allow_primary_selection"`
	HostContextSHA string          `json:"host_context_sha256"`
}

func (w removedForkWorker) matchesOriginal(role ownerlaunch.ForkRoleRef, irc uint8) bool {
	ref, err := json.Marshal(role)
	return err == nil && w.Action == "start" && w.Member == "lead" && w.SessionID == "" &&
		len(w.Fork) == 0 && sameRemovedSnajpagentObject(w.ForkRole, ref) && w.ManagedNew == role.SHA256 &&
		w.IRC == (irc != 0) && !w.Peer && !w.SelectPrimary &&
		(irc == 2 && validLifecycleJournalID(w.HostContextSHA) || irc != 2 && w.HostContextSHA == "")
}

func (w removedForkWorker) matchesSuccessor(role ownerlaunch.ForkRoleRef) bool {
	return w.Action == "resume" && w.Member == role.Address && w.SessionID == role.Child &&
		len(w.Fork) == 0 && len(w.ForkRole) == 0 && !w.SelectPrimary
}

type removedWholeFork struct {
	app     string
	irc     uint8
	roles   []ownerlaunch.ForkRoleRef
	addIDs  []string
	resumed []removedForkResumeMember
}

type removedForkResumeMember struct {
	Worker  removedForkWorkerRef    `json:"worker"`
	Ready   *removedForkWorkerReady `json:"ready"`
	startup sessionview.StartupAnchor
}

type removedForkWorkerRef struct {
	Member            string `json:"member"`
	MemberIncarnation string `json:"member_incarnation"`
	AddID             string `json:"add_id"`
	RequestID         string `json:"request_id"`
	Digest            string `json:"digest"`
}

type removedForkWorkerReady struct {
	RequestID string            `json:"request_id"`
	State     string            `json:"state"`
	Owner     ownerlaunch.Owner `json:"owner"`
}

func decodeRemovedWholeFork(raw, teamRaw json.RawMessage, slug, operation string, irc uint8, goalPolicy bool) (*removedWholeFork, bool) {
	var whole struct {
		SourceSlug   string `json:"sourceSlug"`
		SourceRoster string `json:"sourceRosterSha256"`
		App          string `json:"destinationApp"`
		Roles        []struct {
			Ref  json.RawMessage `json:"ref"`
			Seed json.RawMessage `json:"seed"`
		} `json:"roles"`
	}
	if !removedSnajpagentObject(raw) || json.Unmarshal(raw, &whole) != nil ||
		!ValidSlug(whole.SourceSlug) || whole.SourceSlug == slug || !backendCanonicalPath(whole.App) || len(whole.Roles) == 0 {
		return nil, false
	}
	var team struct {
		AddIDs []string `json:"addIds"`
		Preset struct {
			Members []struct{ Address string }
		} `json:"preset"`
	}
	if len(teamRaw) == 0 {
		if irc > 1 || whole.SourceRoster != "" || len(whole.Roles) != 1 {
			return nil, false
		}
	} else if irc != 2 || !validLifecycleJournalID(whole.SourceRoster) || !removedSnajpagentObject(teamRaw) ||
		json.Unmarshal(teamRaw, &team) != nil || len(team.AddIDs) == 0 || len(team.AddIDs)+1 != len(whole.Roles) ||
		len(team.Preset.Members) != len(team.AddIDs) {
		return nil, false
	}
	fork := &removedWholeFork{app: whole.App, irc: irc, addIDs: team.AddIDs}
	seen := map[string]bool{operation: true}
	for i, role := range whole.Roles {
		address := "lead"
		if i > 0 {
			address = team.Preset.Members[i-1].Address
			if address == "lead" || team.AddIDs[i-1] == "" {
				return nil, false
			}
		}
		var seed ownerlaunch.ForkRoleSeed
		decoder := json.NewDecoder(bytes.NewReader(role.Seed))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&seed) != nil || seed.Goals != "" && !goalPolicy {
			return nil, false
		}
		ref, err := seed.Ref()
		canonical, marshalErr := json.Marshal(ref)
		if err != nil || marshalErr != nil || ref.Address != address || ref.Operation != operation ||
			seen[ref.Child] || seen[ref.Source] || !sameRemovedSnajpagentObject(role.Ref, canonical) {
			return nil, false
		}
		fork.roles = append(fork.roles, ref)
		seen[ref.Child], seen[ref.Source] = true, true
	}
	return fork, true
}

func (f *removedWholeFork) matchesResume(schema int, resume, completed json.RawMessage, cold bool,
	marker removalRecoveryMarker, incarnation, receiptID, lead, operation string,
) bool {
	if len(completed) == 0 {
		return schema == 1 && len(resume) == 0
	}
	if !sameRemovedSnajpagentObject(resume, completed) || (cold && schema != 5) || (!cold && schema != 4) {
		return false
	}
	var finished struct {
		Members []removedForkResumeMember `json:"members"`
		Request struct {
			Archive json.RawMessage `json:"archive"`
			Cold    json.RawMessage `json:"cold"`
			Spec    struct {
				ReceiptID  string                `json:"receipt_id"`
				Lead       string                `json:"lead_incarnation"`
				Operation  string                `json:"initial_operation_id"`
				Descriptor removedForkDescriptor `json:"descriptor"`
				Worker     removedForkWorker     `json:"worker"`
			} `json:"spec"`
			Cohort *struct {
				Members []struct {
					Worker     removedForkWorker         `json:"request"`
					Startup    sessionview.StartupAnchor `json:"startup"`
					FirstInput sessionview.Receipt       `json:"first_input"`
				} `json:"members"`
			} `json:"cohort"`
		} `json:"request"`
	}
	if json.Unmarshal(completed, &finished) != nil {
		return false
	}
	request := finished.Request
	spec := request.Spec
	if (cold && (len(request.Archive) != 0 || !removedSnajpagentObject(request.Cold))) ||
		(!cold && (len(request.Cold) != 0 || !removedSnajpagentObject(request.Archive))) ||
		spec.ReceiptID != receiptID || spec.Lead != lead || spec.Operation != operation ||
		!spec.Descriptor.matches(marker, incarnation, f.app) ||
		!spec.Worker.matchesSuccessor(f.roles[0]) || spec.Worker.ManagedNew != f.roles[0].SHA256 ||
		spec.Worker.IRC != (f.irc != 0) || spec.Worker.Peer {
		return false
	}
	if len(f.roles) == 1 {
		return request.Cohort == nil
	}
	if request.Cohort == nil || len(request.Cohort.Members) != len(f.addIDs) || len(finished.Members) != len(f.addIDs) {
		return false
	}
	for i, member := range request.Cohort.Members {
		ready := finished.Members[i].Ready
		if !member.Worker.matchesSuccessor(f.roles[i+1]) || !member.Worker.IRC || !member.Worker.Peer ||
			!member.Startup.Valid() || member.FirstInput != (sessionview.Receipt{}) || ready == nil ||
			ready.State != "ready" || ready.RequestID != finished.Members[i].Worker.RequestID ||
			ready.Owner.SessionID != f.roles[i+1].Child {
			return false
		}
		finished.Members[i].startup = member.Startup
	}
	f.resumed = finished.Members
	return true
}

func (f *removedWholeFork) matchesBinding(marker removalRecoveryMarker, binding BackendBinding, digest string, revision uint64,
	incarnation, receiptID, lead string, sampledOwner json.RawMessage, cohort *removedSnajpagentCohort,
) bool {
	data, err := json.Marshal(binding)
	hash := sha256.Sum256(data)
	if err != nil || digest != hex.EncodeToString(hash[:]) || binding.validate(marker.Workspace, marker.Slug, true) != nil ||
		binding.Backend != snajpagentBindingKind || binding.State != "ready" || binding.SessionIncarnation != incarnation ||
		binding.CreationReceiptID != receiptID || binding.Revision != revision || revision != 3+2*uint64(len(f.addIDs)) ||
		len(binding.Conversations) != len(f.roles) || binding.Conversations[0].Incarnation != lead ||
		(cohort != nil) != (len(f.addIDs) != 0) {
		return false
	}
	var owner ownerlaunch.Owner
	if json.Unmarshal(sampledOwner, &owner) != nil || owner.SessionID != f.roles[0].Child {
		return false
	}
	for i, seat := range binding.Conversations {
		if seat.Address != f.roles[i].Address || seat.NativeID != f.roles[i].Child || seat.State != "ready" {
			return false
		}
	}
	if cohort == nil {
		return true
	}
	if !removedSnajpagentObject(cohort.RoomIRC) || len(cohort.Members) != len(f.addIDs) {
		return false
	}
	for i, member := range cohort.Members {
		seat, ref := binding.Conversations[i+1], member.Worker.Ref
		sample := member.Sampled
		bound := sessionview.DirectWatermark{Sequence: sample.Sequence, End: sample.End, SHA256: sample.SHA256}
		if ref.Member != seat.Address || ref.MemberIncarnation != seat.Incarnation || ref.AddID != f.addIDs[i] ||
			sample.Owner.SessionID != seat.NativeID || sample.Sequence < 2 ||
			!member.Startup.Matches(bound) || member.FirstInput != (sessionview.Receipt{}) {
			return false
		}
		if len(f.resumed) != 0 {
			resumed := f.resumed[i]
			if resumed.Worker != ref || resumed.Ready.Owner != sample.Owner || resumed.startup != member.Startup {
				return false
			}
		}
	}
	return true
}

func (f *removedWholeFork) matchesRoster(data []byte, binding BackendBinding, cohort *removedSnajpagentCohort) bool {
	var roster struct {
		Schema             int
		Backend            string
		BackendContract    int
		Workspace, Slug    string
		RootCreationID     string
		SessionIncarnation string
		LeadIncarnation    string
		IRC                json.RawMessage
		RoomIRC            *struct{ State string }
		Members            []struct {
			Selection          struct{ Address string }
			AddID, Incarnation string
			PackageRoot        string
			HostContextSHA256  string
			Ready              *struct {
				InputID, SessionID string
				Startup            sessionview.StartupAnchor
			}
		}
	}
	if _, err := readLifecycleObject(data, 256<<10); err != nil || json.Unmarshal(data, &roster) != nil ||
		roster.Schema != 6 || roster.Backend != string(binding.Backend) || roster.BackendContract != 1 ||
		roster.Workspace != binding.Workspace || roster.Slug != binding.Slug || roster.RootCreationID != binding.CreationReceiptID ||
		roster.SessionIncarnation != binding.SessionIncarnation || roster.LeadIncarnation != binding.Conversations[0].Incarnation ||
		len(roster.IRC) != 0 || roster.RoomIRC == nil || roster.RoomIRC.State != "revoked" || len(roster.Members) != len(f.addIDs) {
		return false
	}
	for i, member := range roster.Members {
		seat := binding.Conversations[i+1]
		if member.Selection.Address != seat.Address || member.Incarnation != seat.Incarnation || member.AddID != f.addIDs[i] ||
			member.PackageRoot != f.app || member.Ready == nil || member.Ready.InputID != "" || member.Ready.SessionID != seat.NativeID ||
			member.Ready.Startup != cohort.Members[i].Startup || member.HostContextSHA256 != member.Ready.Startup.ContextSHA256 {
			return false
		}
	}
	return true
}

// Select the retired arm using the original receipt and continuation.
func readRemovedSnajpagentOrigin(marker removalRecoveryMarker, digest, incarnation, receiptID, lead string,
	sequence uint64, operation, continuationDigest string, completed, coldCompleted json.RawMessage,
) (removedSnajpagentOrigin, error) {
	var zero removedSnajpagentOrigin
	held := errors.New("invalid managed snajpagent removal origin")
	creation, err := readRemovedSnajpagentObject(marker, "creation", digest)
	if err != nil {
		return zero, err
	}
	continuation, err := readRemovedSnajpagentObject(marker, "continuation", continuationDigest)
	if err != nil {
		return zero, err
	}
	var receipt struct {
		Schema        int    `json:"schema"`
		Workspace     string `json:"workspace"`
		ReceiptID     string `json:"receiptId"`
		DeletionEpoch string `json:"deletionHistorySha256"`
		Request       struct {
			Kind, Backend, Slug string
			InitialInput        json.RawMessage `json:"initialInput"`
			Fork                json.RawMessage `json:"fork"`
			WholeFork           json.RawMessage `json:"wholeFork"`
			Team                json.RawMessage `json:"team"`
			Plan                json.RawMessage `json:"plan"`
			PreparationID       json.RawMessage `json:"preparationId"`
			PreparationDigest   json.RawMessage `json:"preparationDigest"`
		} `json:"request"`
		Native struct {
			Incarnation string `json:"sessionIncarnation"`
			Lead        string `json:"leadIncarnation"`
			Contract    int    `json:"backendContract"`
			IRC         uint8  `json:"ircControlVersion"`
			Direct      bool   `json:"nativeDirect"`
			GoalPolicy  bool   `json:"goalPolicyV1"`
		} `json:"snajpagent"`
	}
	var original struct {
		Schema int    `json:"schema"`
		Phase  string `json:"phase"`
		Spec   struct {
			ReceiptID  string                `json:"receipt_id"`
			Lead       string                `json:"lead_incarnation"`
			Operation  string                `json:"initial_operation_id"`
			Descriptor removedForkDescriptor `json:"descriptor"`
			Worker     removedForkWorker     `json:"worker"`
		} `json:"spec"`
		Input  json.RawMessage `json:"input"`
		Resume json.RawMessage `json:"resume"`
		Owner  struct {
			SessionID string
		} `json:"owner"`
	}
	if json.Unmarshal(creation, &receipt) != nil || receipt.Workspace != marker.Workspace || receipt.Request.Slug != marker.Slug ||
		receipt.Request.Backend != "snajpagent" || receipt.Native.Incarnation != incarnation ||
		receipt.ReceiptID != receiptID || !validLifecycleJournalID(receiptID) || receipt.Native.Lead != lead || !validLifecycleJournalID(lead) ||
		json.Unmarshal(continuation, &original) != nil || original.Schema < 1 || original.Schema > 5 ||
		original.Spec.ReceiptID != receiptID || original.Spec.Lead != lead || original.Spec.Operation != operation ||
		len(operation) != 32 || !validLifecycleJournalID(operation+operation) || sequence == 0 {
		return zero, held
	}
	if original.Schema == 5 || len(coldCompleted) != 0 {
		if original.Schema != 5 || !sameRemovedSnajpagentObject(coldCompleted, original.Resume) {
			return zero, held
		}
	} else if len(original.Resume) != 0 {
		var resume struct {
			Request struct {
				Cold json.RawMessage `json:"cold"`
			} `json:"request"`
		}
		if json.Unmarshal(original.Resume, &resume) != nil || len(resume.Request.Cold) != 0 {
			return zero, held
		}
	}
	request := receipt.Request
	if receipt.Schema == 10 {
		if request.Kind != "fork" || receipt.Native.Contract != 1 || receipt.Native.IRC == 1 && !receipt.Native.Direct ||
			sequence != 2 || original.Phase != "fork-proved" ||
			len(original.Input) != 0 || len(request.Fork) != 0 || len(request.InitialInput) != 0 ||
			len(request.Plan) != 0 || len(request.PreparationID) != 0 || len(request.PreparationDigest) != 0 {
			return zero, held
		}
		fork, ok := decodeRemovedWholeFork(request.WholeFork, request.Team, marker.Slug, operation, receipt.Native.IRC, receipt.Native.GoalPolicy)
		if !ok || original.Owner.SessionID != fork.roles[0].Child ||
			!original.Spec.Descriptor.matches(marker, incarnation, fork.app) ||
			!original.Spec.Worker.matchesOriginal(fork.roles[0], receipt.Native.IRC) ||
			!fork.matchesResume(original.Schema, original.Resume, completed, len(coldCompleted) != 0, marker, incarnation, receiptID, lead, operation) {
			return zero, held
		}
		return removedSnajpagentOrigin{fork: fork, deletionEpoch: receipt.DeletionEpoch}, nil
	}
	if len(request.WholeFork) != 0 || len(original.Spec.Worker.ForkRole) != 0 {
		return zero, held
	}
	if receipt.Schema == 7 && request.Kind == "fork" {
		var fork struct {
			Source string          `json:"sourceSlug"`
			Seed   json.RawMessage `json:"seed"`
		}
		var seed struct {
			Child, Operation string
		}
		if len(request.InitialInput) != 0 || len(request.Plan) != 0 || len(request.PreparationID) != 0 || len(request.PreparationDigest) != 0 ||
			!removedSnajpagentObject(request.Fork) || json.Unmarshal(request.Fork, &fork) != nil || !ValidSlug(fork.Source) || fork.Source == marker.Slug ||
			!sameRemovedSnajpagentObject(fork.Seed, original.Spec.Worker.Fork) || json.Unmarshal(fork.Seed, &seed) != nil ||
			sequence != 2 || seed.Operation != operation || seed.Child != original.Owner.SessionID ||
			original.Phase != "fork-proved" || len(original.Input) != 0 {
			return zero, held
		}
		return removedSnajpagentOrigin{deletionEpoch: receipt.DeletionEpoch}, nil
	}
	newInput := receipt.Schema == 6 && request.Kind == "new" && len(request.Plan) == 0
	teamInput := receipt.Schema == 9 && request.Kind == "new" && len(request.Plan) == 0 &&
		receipt.Native.Contract == 1 && receipt.Native.IRC == 2 && removedSnajpagentObject(request.Team)
	if teamInput && (len(completed) == 0 && (original.Schema != 1 || len(original.Resume) != 0) ||
		len(completed) != 0 && !sameRemovedSnajpagentObject(completed, original.Resume)) {
		return zero, held
	}
	planInput := receipt.Schema == 8 && request.Kind == "plan" && removedSnajpagentObject(request.Plan)
	var initial struct {
		Operation string  `json:"operationId"`
		Text      *string `json:"text"`
	}
	var committed struct {
		RequestID, Status, Event string
		Sequence                 uint64
	}
	if (!newInput && !teamInput && !planInput) || len(request.Fork) != 0 || original.Phase != "input-proved" ||
		!removedSnajpagentObject(request.InitialInput) || json.Unmarshal(request.InitialInput, &initial) != nil ||
		initial.Text == nil || initial.Operation != operation || (planInput && *initial.Text == "") ||
		!removedSnajpagentObject(original.Input) || json.Unmarshal(original.Input, &committed) != nil ||
		committed.RequestID != operation || committed.Status != "committed" || committed.Event != "input_received" || committed.Sequence != sequence {
		return zero, held
	}
	return removedSnajpagentOrigin{inputRequired: true, deletionEpoch: receipt.DeletionEpoch}, nil
}

func readRemovedSnajpagentRoster(marker removalRecoveryMarker, archived bool, selector, sampled, final string) ([]byte, error) {
	held := errors.New("invalid managed snajpagent roster removal proof")
	if !validLifecycleJournalID(sampled) || final != "" && !validLifecycleJournalID(final) {
		return nil, held
	}
	want := sampled
	if final != "" {
		want = final
	}
	if (archived && selector != want) || (!archived && selector != sampled) {
		return nil, held
	}
	file, info, err := OpenRegularFile(marker.Recovery, "snajpagent-selectors/roster.json")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const maximum = 256 << 10
	if info.Size() > maximum {
		return nil, held
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil || len(data) < 2 || int64(len(data)) != info.Size() || data[len(data)-1] != '\n' {
		return nil, held
	}
	sum := sha256.Sum256(data[:len(data)-1])
	if hex.EncodeToString(sum[:]) != want {
		return nil, held
	}
	return data, nil
}

func validatePrivateRemovalDirectory(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !ok ||
		stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm() != 0o700 {
		return errors.New("expected an owner-only directory")
	}
	return nil
}
