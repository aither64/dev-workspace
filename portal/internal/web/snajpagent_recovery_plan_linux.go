package web

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// SnajpagentRecoveryInstalledPair binds the measured packages for one stopped attempt.
type SnajpagentRecoveryInstalledPair struct {
	SourceApp  string `json:"source_app"`
	TargetApp  string `json:"target_app"`
	UpdateHost string `json:"update_host"`
	ViewerApp  string `json:"viewer_app"`
}

type SnajpagentRecoveryStockMask struct {
	PriorAlias       string `json:"prior_alias"`
	Device           uint64 `json:"device"`
	Inode            uint64 `json:"inode"`
	OwnerGuardSHA256 string `json:"owner_guard_sha256"`
}

type SnajpagentRecoveryInstalledPlan struct {
	Pair               SnajpagentRecoveryInstalledPair
	Mask               SnajpagentRecoveryStockMask
	NewAuthoritySHA256 string
	DeliverySHA256     string
	PlanSHA256         string
	AdapterSHA256      string
	BackupParts        map[string]string
}

// ReadSnajpagentRecoveryInstalledPlan follows the existing stopped handoff
// to the approved plan. The consumer must recheck actual installed rights.
func ReadSnajpagentRecoveryInstalledPlan(attempt *os.File, scope SnajpagentReceiptScope, stoppedSHA string) (SnajpagentRecoveryInstalledPlan, error) {
	var zero SnajpagentRecoveryInstalledPlan
	if !scope.valid() || attempt == nil || !privateRecoveryDirectory(attempt) {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err := readRecoveryProof(attempt, "stopped.json", stoppedSHA)
	var record snajpagentStoppedRecovery
	if err != nil || decodeCreationJSON(raw, &record) != nil || record.Schema != 1 {
		return zero, sessionlaunch.ErrHeld
	}
	retirement, err := readRecoveryProof(attempt, "retirement.json", record.RetirementSHA256)
	if err != nil {
		return zero, err
	}
	return readSnajpagentRecoveryInstalledPlan(attempt, scope, record, retirement)
}

func readSnajpagentRecoveryInstalledPlan(attempt *os.File, scope SnajpagentReceiptScope,
	record snajpagentStoppedRecovery, retirement []byte,
) (SnajpagentRecoveryInstalledPlan, error) {
	var zero SnajpagentRecoveryInstalledPlan
	var retired snajpagentOutgoingRetirement
	if decodeCreationJSON(retirement, &retired) != nil || retired.Kind != "sysinfo-original-retired" ||
		retired.Terminal.Host != record.Predecessor || retired.Terminal.BackupSHA256 != record.PreservationSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err := readRecoveryProof(attempt, "intent.json", retired.IntentSHA256)
	var intent snajpagentOutgoingIntent
	if err != nil || decodeCreationJSON(raw, &intent) != nil || intent.Slug != scope.Slug ||
		intent.RoomState != "closing" || intent.Host != record.Predecessor || intent.Operation != record.Operation ||
		intent.TargetSHA256 != record.TargetSHA256 || intent.BackupSHA256 != record.PreservationSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	if intent.PlanSHA256 == nil && intent.AdapterSHA256 == nil {
		raw, err := readRecoveryProof(attempt, "scope.json", record.ScopeSHA256)
		if err != nil {
			return zero, err
		}
		return readSnajpagentOriginalInstalledSelection(raw, scope, record)
	}
	var planSHA, adapterSHA string
	if json.Unmarshal(intent.PlanSHA256, &planSHA) != nil || json.Unmarshal(intent.AdapterSHA256, &adapterSHA) != nil {
		return zero, sessionlaunch.ErrHeld
	}
	raw, err = readRecoveryProof(attempt, "installed-plan.json", planSHA)
	var plan struct {
		Kind, Slug, Workspace, Operation string
		StateRoot                        string            `json:"state_root"`
		SourceApp                        string            `json:"source_app"`
		TargetApp                        string            `json:"target_app"`
		Mask                             json.RawMessage   `json:"stock_portal_mask"`
		Selection                        json.RawMessage   `json:"selection"`
		Pair                             json.RawMessage   `json:"installed_pair"`
		PairSHA256                       string            `json:"installed_pair_sha256"`
		AdapterSHA256                    string            `json:"adapter_sha256"`
		BackupParts                      map[string]string `json:"backup_parts"`
		Delivery                         struct {
			SHA256 string `json:"sha256"`
		}
		StockAuthority struct {
			Rights struct {
				PairSHA256 string `json:"installed_pair_sha256"`
			}
		} `json:"stock_authority"`
	}
	if err != nil || rejectDuplicateCreationJSONKeys(raw) != nil || json.Unmarshal(raw, &plan) != nil || plan.Kind != "p43-installed-disposable-outgoing" ||
		plan.Slug != scope.Slug || plan.Workspace != scope.Workspace || plan.StateRoot != scope.UserStateRoot ||
		plan.Operation != record.Operation || plan.SourceApp != record.SourceApp || plan.TargetApp != record.TargetApp ||
		planDigest(string(plan.Selection)+"\n") != record.TargetSHA256 || !messageDigestPattern.MatchString(plan.Delivery.SHA256) ||
		plan.StockAuthority.Rights.PairSHA256 != plan.PairSHA256 || plan.AdapterSHA256 != adapterSHA {
		return zero, sessionlaunch.ErrHeld
	}
	var selected struct {
		Kind       string `json:"kind"`
		PairSHA256 string `json:"installed_pair_sha256"`
	}
	pair, err := readSnajpagentRecoveryInstalledPair(plan.Pair, plan.PairSHA256, record)
	if err != nil || json.Unmarshal(plan.Selection, &selected) != nil || selected.Kind == "p43-installed-original" ||
		selected.PairSHA256 != plan.PairSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	var mask SnajpagentRecoveryStockMask
	if decodeCreationJSON(plan.Mask, &mask) != nil || !filepath.IsAbs(mask.PriorAlias) ||
		filepath.Clean(mask.PriorAlias) != mask.PriorAlias || mask.Inode == 0 ||
		!messageDigestPattern.MatchString(mask.OwnerGuardSHA256) {
		return zero, sessionlaunch.ErrHeld
	}
	if _, err := readRecoveryProof(attempt, "installed.py", adapterSHA); err != nil {
		return zero, err
	}
	return SnajpagentRecoveryInstalledPlan{Pair: pair, Mask: mask, DeliverySHA256: plan.Delivery.SHA256,
		PlanSHA256: planSHA, AdapterSHA256: adapterSHA, BackupParts: plan.BackupParts}, nil
}

func readSnajpagentRecoveryInstalledPair(raw json.RawMessage, digest string,
	record snajpagentStoppedRecovery,
) (SnajpagentRecoveryInstalledPair, error) {
	var zero, pair SnajpagentRecoveryInstalledPair
	if decodeCreationJSON(raw, &pair) != nil || pair.SourceApp != record.SourceApp || pair.TargetApp != record.TargetApp ||
		!snajpagentAppStorePath.MatchString(pair.SourceApp) || !snajpagentAppStorePath.MatchString(pair.TargetApp) ||
		!snajpagentAppStorePath.MatchString(pair.ViewerApp) || pair.SourceApp == pair.TargetApp ||
		pair.ViewerApp == pair.SourceApp || pair.ViewerApp == pair.TargetApp ||
		!snajpagentAppStorePath.MatchString(filepath.Dir(filepath.Dir(pair.UpdateHost))) ||
		filepath.Base(pair.UpdateHost) != "workspace-snajpagent-update-host" || filepath.Base(filepath.Dir(pair.UpdateHost)) != "bin" ||
		filepath.Clean(pair.UpdateHost) != pair.UpdateHost {
		return zero, sessionlaunch.ErrHeld
	}
	pairBytes, err := json.Marshal(pair)
	if err != nil || string(pairBytes) != string(raw) || planDigest(string(pairBytes)+"\n") != digest {
		return zero, sessionlaunch.ErrHeld
	}
	return pair, nil
}

func readSnajpagentOriginalInstalledSelection(raw []byte, scope SnajpagentReceiptScope, record snajpagentStoppedRecovery,
) (SnajpagentRecoveryInstalledPlan, error) {
	var zero SnajpagentRecoveryInstalledPlan
	var saved snajpagentOutgoingScope
	if decodeCreationJSON(raw, &saved) != nil || saved.Slug != scope.Slug ||
		saved.RoomBefore != "enabled" || saved.RoomNow != "closing" || saved.RosterRevision == 0 ||
		saved.Predecessor != record.Predecessor || saved.SourceApp != record.SourceApp || saved.TargetApp != record.TargetApp ||
		planDigest(string(saved.Selection)+"\n") != record.TargetSHA256 {
		return zero, sessionlaunch.ErrHeld
	}
	var selection struct {
		BackupParts    map[string]string `json:"backup_parts"`
		DeliverySHA256 string            `json:"delivery_sha256"`
		Pair           json.RawMessage   `json:"installed_pair"`
		PairSHA256     string            `json:"installed_pair_sha256"`
		Kind           string            `json:"kind"`
		Operation      string            `json:"operation"`
		Rights         struct {
			PairSHA256         string `json:"installed_pair_sha256"`
			NewAuthoritySHA256 string `json:"new_authority_sha256"`
		} `json:"rights"`
		Slug                  string `json:"slug"`
		SourceSelectionSHA256 string `json:"source_selection_sha256"`
		StateRoot             string `json:"state_root"`
		Workspace             string `json:"workspace"`
	}
	if decodeCreationJSON(saved.Selection, &selection) != nil || selection.Kind != "p43-installed-original" ||
		selection.Workspace != scope.Workspace || selection.StateRoot != scope.UserStateRoot ||
		selection.Slug != scope.Slug || selection.Operation != record.Operation || selection.Rights.PairSHA256 != selection.PairSHA256 ||
		!messageDigestPattern.MatchString(selection.SourceSelectionSHA256) ||
		!messageDigestPattern.MatchString(selection.Rights.NewAuthoritySHA256) ||
		!messageDigestPattern.MatchString(selection.DeliverySHA256) ||
		!sessionlaunch.ValidRecoveryMemberCount(len(record.Seats)-1) || len(selection.BackupParts) != 3*len(record.Seats) {
		return zero, sessionlaunch.ErrHeld
	}
	canonical, err := json.Marshal(selection)
	if err != nil || string(canonical) != string(saved.Selection) {
		return zero, sessionlaunch.ErrHeld
	}
	pair, err := readSnajpagentRecoveryInstalledPair(selection.Pair, selection.PairSHA256, record)
	if err != nil {
		return zero, err
	}
	return SnajpagentRecoveryInstalledPlan{Pair: pair, NewAuthoritySHA256: selection.Rights.NewAuthoritySHA256,
		DeliverySHA256: selection.DeliverySHA256, BackupParts: selection.BackupParts}, nil
}
