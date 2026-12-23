package web

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// SnajpagentRecoveryInstalledPair is the exact ordered object sealed by the
// existing measured Stock plan. Its digest authorizes no operation itself.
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
	Pair           SnajpagentRecoveryInstalledPair
	Mask           SnajpagentRecoveryStockMask
	DeliverySHA256 string
	PlanSHA256     string
	AdapterSHA256  string
	BackupParts    map[string]string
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
	if err != nil || decodeCreationJSON(raw, &intent) != nil {
		return zero, sessionlaunch.ErrHeld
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
		PairSHA256 string `json:"installed_pair_sha256"`
	}
	var pair SnajpagentRecoveryInstalledPair
	if json.Unmarshal(plan.Selection, &selected) != nil || selected.PairSHA256 != plan.PairSHA256 ||
		decodeCreationJSON(plan.Pair, &pair) != nil || pair.SourceApp != record.SourceApp || pair.TargetApp != record.TargetApp ||
		!snajpagentAppStorePath.MatchString(pair.SourceApp) || !snajpagentAppStorePath.MatchString(pair.TargetApp) ||
		!snajpagentAppStorePath.MatchString(pair.ViewerApp) || pair.SourceApp == pair.TargetApp ||
		pair.ViewerApp == pair.SourceApp || pair.ViewerApp == pair.TargetApp ||
		!snajpagentAppStorePath.MatchString(filepath.Dir(filepath.Dir(pair.UpdateHost))) ||
		filepath.Base(pair.UpdateHost) != "workspace-snajpagent-update-host" || filepath.Base(filepath.Dir(pair.UpdateHost)) != "bin" ||
		filepath.Clean(pair.UpdateHost) != pair.UpdateHost {
		return zero, sessionlaunch.ErrHeld
	}
	pairBytes, err := json.Marshal(pair)
	if err != nil || string(pairBytes) != string(plan.Pair) || planDigest(string(pairBytes)+"\n") != plan.PairSHA256 {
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
