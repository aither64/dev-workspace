package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/primaryselection"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlifecycle"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const retainedInventoryEntries = 32768

type SnajpagentInventoryScope struct {
	WorkspaceName, Workspace, UserStateRoot  string
	HostStateRoot, HostHelper, AuthDirectory string
	RecoveryApp, RecoveryNative, NixStore    string
	IncludeRetired                           bool
	ManagedSessionV1                         bool
	// A different selected native needs a verified foreign solo archive even
	// when the rest of the stopped inventory is empty.
	RequireForeignSoloArchive bool
	ReadArchivedNative        func(app string) (string, error)
	ReleaseApp                string
	ReleaseRecoveryApp        string
	CheckReleasedRecovery     SnajpagentReleasedRecoveryCheck
}

// SnajpagentInventoryResult contains only closed, scope-wide host diagnostics.
type SnajpagentInventoryResult struct {
	Version     int      `json:"version"`
	Disposition string   `json:"disposition"`
	Phases      []string `json:"phases"`
	Reason      string   `json:"reason,omitempty"`
	Recovery    string   `json:"recovery,omitempty"`
}

var retainedInventoryUnsafe = errors.New("retained inventory is unverified")

type retainedInventory struct {
	ctx context.Context
	SnajpagentInventoryScope
	admit               func(context.Context) error
	delivery            *inputdelivery.ManagedStore
	seal                map[string]inventoryStamp
	portalTransit       string
	teamDirectory       string
	entries             int
	facts               map[string]*retainedSession
	phases              map[string]bool
	drains              map[string]SnajpagentArchiveSample
	retired             map[string]SnajpagentArchiveSample
	rosters             map[string]teamruntime.SnajpagentRoster
	cohorts             map[string]retainedTeamDrain
	issuers             map[string]archiveTeamContinuity
	verifiedForeignSolo bool
	recoveryApps        map[string]bool
	updateDependent     bool
}

type retainedTeamDrain struct {
	Record SnajpagentArchiveRecord
	Roster teamruntime.SnajpagentRoster
}

type retainedSession struct {
	record           *snajpagentCreationReceipt
	raw              []byte
	prepared         *sessionPreparation
	binding          *session.BackendBinding
	lead             *sessionlaunch.LeadCustody
	current          *sessionlaunch.LeadCustody
	tracking         *session.Summary
	issuance         string
	marker           bool
	archive          bool
	archiveCleanup   bool
	otherLifecycle   bool
	ordinary         bool
	manifestlessWork bool
}

type inventoryStamp struct {
	Dev, Ino          uint64
	Mode              uint32
	UID, GID          uint32
	Size              int64
	Modified, Changed unix.Timespec
}

func retainedStamp(path string) (inventoryStamp, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return inventoryStamp{}, err
	}
	return inventoryStamp{uint64(st.Dev), st.Ino, st.Mode, st.Uid, st.Gid, st.Size, st.Mtim, st.Ctim}, nil
}

// ReadSnajpagentInventory is a passive host read. The caller must fence
// eligible writers throughout action admission. An advisory read under SH
// cannot replace the later EX scan.
func ReadSnajpagentInventory(ctx context.Context, scope SnajpagentInventoryScope, admit func(context.Context) error) SnajpagentInventoryResult {
	unknown := SnajpagentInventoryResult{Version: 1, Disposition: "unknown", Phases: []string{}, Reason: "unverified"}
	if scope.Workspace == "/" || !(SnajpagentReceiptScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace, UserStateRoot: scope.UserStateRoot, Slug: "inventory"}).valid() || ctx.Err() != nil || admit == nil || admit(ctx) != nil {
		return unknown
	}
	if scope.ReleaseRecoveryApp != "" && (scope.ReleaseApp == "" || scope.ReleaseRecoveryApp == scope.ReleaseApp ||
		!snajpagentAppStorePath.MatchString(scope.ReleaseRecoveryApp) || scope.CheckReleasedRecovery == nil) {
		return unknown
	}
	inv := retainedInventory{ctx: ctx, SnajpagentInventoryScope: scope, admit: admit,
		seal: map[string]inventoryStamp{}, facts: map[string]*retainedSession{}, phases: map[string]bool{}, recoveryApps: map[string]bool{}}
	if scope.RecoveryNative != "" {
		if !snajpagentAppStorePath.MatchString(scope.RecoveryApp) {
			return unknown
		}
		inv.drains = make(map[string]SnajpagentArchiveSample)
	}
	if inv.drains != nil || scope.IncludeRetired {
		inv.retired = make(map[string]SnajpagentArchiveSample)
	}
	if inv.inspectSealed() != nil || (scope.RequireForeignSoloArchive && !inv.verifiedForeignSolo) ||
		admit(ctx) != nil || ctx.Err() != nil {
		return unknown
	}
	if inv.updateDependent {
		if inv.drains != nil {
			return unknown
		}
		return SnajpagentInventoryResult{Version: 1, Disposition: "retained", Phases: []string{"receipt-accepted"}, Reason: "retained"}
	}
	if scope.ReleaseApp != "" {
		isReleased := func(app string) bool {
			return app != "" && (app == scope.ReleaseApp || app == scope.ReleaseRecoveryApp)
		}
		retained := SnajpagentInventoryResult{Version: 1, Disposition: "retained", Phases: []string{"receipt-accepted"}, Reason: "retained"}
		if inv.recoveryApps[scope.ReleaseApp] || inv.recoveryApps[scope.ReleaseRecoveryApp] {
			return retained
		}
		for _, fact := range inv.facts {
			if (fact.prepared != nil && isReleased(fact.prepared.Managed.Package)) ||
				(fact.record != nil && fact.record.Request.WholeFork != nil &&
					isReleased(fact.record.Request.WholeFork.DestinationApp)) ||
				(fact.lead != nil && isReleased(fact.lead.Spec.Descriptor.AppStorePath)) ||
				(fact.current != nil && isReleased(fact.current.Spec.Descriptor.AppStorePath)) {
				return retained
			}
		}
		return SnajpagentInventoryResult{Version: 1, Disposition: "absent", Phases: []string{}}
	}
	phases := make([]string, 0, len(inv.phases))
	for phase := range inv.phases {
		phases = append(phases, phase)
	}
	slices.Sort(phases)
	if len(phases) == 0 && inv.drains == nil {
		return SnajpagentInventoryResult{Version: 1, Disposition: "absent", Phases: phases}
	}
	if inv.drains != nil {
		var projection any = []map[string]SnajpagentArchiveSample{inv.drains, inv.retired}
		if len(inv.cohorts) != 0 {
			projection = []any{projection, inv.cohorts}
		}
		data, err := json.Marshal(projection)
		if err != nil {
			return unknown
		}
		return SnajpagentInventoryResult{Version: 1, Disposition: "recovery",
			Phases: []string{"archive-drained"}, Recovery: planDigest(string(data))}
	}
	return SnajpagentInventoryResult{Version: 1, Disposition: "retained", Phases: phases, Reason: "retained"}
}

func (inv *retainedInventory) remember(path string) (inventoryStamp, error) {
	stamp, err := retainedStamp(path)
	if errors.Is(err, os.ErrNotExist) {
		stamp, err = inventoryStamp{}, nil
	}
	if err != nil || inv.ctx.Err() != nil || len(inv.seal) >= retainedInventoryEntries*2 {
		return inventoryStamp{}, retainedInventoryUnsafe
	}
	if before, exists := inv.seal[path]; exists {
		if !inv.sameStamp(path, before, stamp) {
			return inventoryStamp{}, retainedInventoryUnsafe
		}
	} else {
		inv.seal[path] = stamp
	}
	return stamp, nil
}

func (inv *retainedInventory) sameStamp(path string, before, after inventoryStamp) bool {
	if before.Mode&unix.S_IFMT == unix.S_IFDIR {
		switch path {
		case inv.portalTransit:
			// This parent is only traversed. Ordinary portal writers can
			// change its entries independently of the inventory children.
			before.Size, before.Modified, before.Changed = after.Size, after.Modified, after.Changed
		case inv.teamDirectory:
			// Older Team writers chmod this listed directory even at the
			// correct mode. Keep mtime and the individual roster seals.
			before.Changed = after.Changed
		}
	}
	return before == after
}

func (inv *retainedInventory) unchanged() bool {
	for path, previous := range inv.seal {
		stamp, err := retainedStamp(path)
		if inv.ctx.Err() != nil || (err != nil && !errors.Is(err, os.ErrNotExist)) || !inv.sameStamp(path, previous, stamp) {
			return false
		}
	}
	return true
}

// Verify every component beneath the trusted scope root before treating a
// missing namespace as absent. Keep the parent and missing slot in the seal.
func (inv *retainedInventory) directory(root, path string) (bool, error) {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return false, retainedInventoryUnsafe
	}
	if resolved, err := filepath.EvalSymlinks(root); err != nil || resolved != root {
		return false, retainedInventoryUnsafe
	}
	components := []string{root}
	if relative != "." {
		for _, name := range strings.Split(relative, "/") {
			components = append(components, filepath.Join(components[len(components)-1], name))
		}
	}
	for i, component := range components {
		stamp, err := inv.remember(component)
		if err != nil {
			return false, err
		}
		if stamp == (inventoryStamp{}) && i > 0 {
			return false, nil
		}
		if stamp.Mode&unix.S_IFMT != unix.S_IFDIR || stamp.UID != uint32(os.Geteuid()) || stamp.Mode&0022 != 0 {
			return false, retainedInventoryUnsafe
		}
	}
	return true, nil
}

func (inv *retainedInventory) list(root, path string) ([]string, error) {
	exists, err := inv.directory(root, path)
	if err != nil || !exists {
		return nil, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	names, err := file.Readdirnames(retainedInventoryEntries - inv.entries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	inv.entries += len(names)
	if inv.entries > retainedInventoryEntries {
		return nil, retainedInventoryUnsafe
	}
	return names, nil
}

func (inv *retainedInventory) regular(path string, private bool, limit int64) (bool, error) {
	stamp, err := inv.remember(path)
	if err != nil || stamp == (inventoryStamp{}) {
		return false, err
	}
	if stamp.Mode&unix.S_IFMT != unix.S_IFREG || stamp.UID != uint32(os.Geteuid()) ||
		stamp.Mode&0022 != 0 || (private && stamp.Mode&0777 != 0600) || stamp.Size > limit {
		return false, retainedInventoryUnsafe
	}
	return true, nil
}

func (inv *retainedInventory) required(path string, private bool, limit int64) error {
	ok, err := inv.regular(path, private, limit)
	if err != nil || !ok {
		return retainedInventoryUnsafe
	}
	return nil
}

func (inv *retainedInventory) fact(slug string) *retainedSession {
	if inv.facts[slug] == nil {
		inv.facts[slug] = &retainedSession{}
	}
	return inv.facts[slug]
}

func (inv *retainedInventory) namespace(name string) string {
	return userstate.WorkspaceDirectory(inv.UserStateRoot, name, inv.Workspace)
}

func (inv *retainedInventory) inspectManagedDelivery() error {
	if inv.delivery != nil {
		if inv.ManagedSessionV1 {
			pending, err := inv.delivery.SelectionPending(inv.ctx)
			if err != nil || pending {
				return retainedInventoryUnsafe
			}
			pending, err = inv.delivery.HasAnyIntakeWork(inv.ctx)
			if err != nil || pending {
				return retainedInventoryUnsafe
			}
		}
		return inv.required(inputdelivery.ManagedProvisionPath(inv.UserStateRoot, inv.Workspace), true, 4096)
	}
	// Provisioning survives loss of the database namespace and is itself a
	// sufficient transition hold. Inventory needs only its fixed path; it never
	// reads the private record or opens the delivery database.
	stamp, err := inv.remember(inputdelivery.ManagedProvisionPath(inv.UserStateRoot, inv.Workspace))
	if err != nil || stamp != (inventoryStamp{}) {
		return retainedInventoryUnsafe
	}
	dir := inv.namespace("snajpagent")
	exists, err := inv.directory(inv.UserStateRoot, dir)
	if err != nil || !exists {
		return err
	}
	// Each recovery file can outlive the database. Include the rollback
	// journal in case initialization was interrupted before WAL setup.
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		stamp, err := inv.remember(filepath.Join(dir, "delivery.sqlite"+suffix))
		if err != nil || stamp != (inventoryStamp{}) {
			return retainedInventoryUnsafe
		}
	}
	return nil
}

// CheckSnajpagentManagedDeliveryAbsent is the bounded cold-start check for an
// ordinary workspace. The caller retains its transition admission throughout
// the call. This checks only the provisioning record and the four SQLite
// recovery names; it neither opens the database nor scans other retained state.
func CheckSnajpagentManagedDeliveryAbsent(ctx context.Context, scope SnajpagentInventoryScope,
	admit func(context.Context) error) error {
	if scope.Workspace == "/" ||
		!(SnajpagentReceiptScope{WorkspaceName: scope.WorkspaceName, Workspace: scope.Workspace,
			UserStateRoot: scope.UserStateRoot, Slug: "cold-admission"}).valid() ||
		ctx.Err() != nil || admit == nil || admit(ctx) != nil {
		return retainedInventoryUnsafe
	}
	inv := retainedInventory{ctx: ctx, SnajpagentInventoryScope: scope, seal: map[string]inventoryStamp{}}
	// inspectManagedDelivery verifies the snajpagent namespace. Verify and seal
	// the record's portal namespace separately before treating a missing record
	// as absence.
	if _, err := inv.directory(scope.UserStateRoot, inv.namespace("portal")); err != nil {
		return retainedInventoryUnsafe
	}
	if err := inv.inspectManagedDelivery(); err != nil || !inv.unchanged() ||
		admit(ctx) != nil || ctx.Err() != nil {
		return retainedInventoryUnsafe
	}
	return nil
}

var retainedCreationCompanion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*\.[0-9a-f]{64}\.complete\.json(\.request)?$`)
var retainedCreationPreset = regexp.MustCompile(`^\.direct-team-[0-9]+\.json$`)

func (inv *retainedInventory) fixedPrimaryCompatible(identity snajpagentCreationIdentity) bool {
	if !identity.FixedPrimarySelection || inv.RecoveryApp == "" {
		return true
	}
	qualified, err := supervisor.ReadFixedPrimarySelectionMarker(inv.RecoveryApp)
	return err == nil && qualified
}

func (inv *retainedInventory) inspectCreations() error {
	path := filepath.Join(inv.namespace("portal"), "creations")
	names, err := inv.list(inv.UserStateRoot, path)
	if err != nil || len(names) == 0 {
		return err
	}
	receiptDir, err := openRetainedSnajpagentDirectory(inv.UserStateRoot, "portal", filepath.Base(inv.namespace("portal")), "creations")
	if err != nil {
		return err
	}
	defer receiptDir.Close()
	var goalFiles, records []string
	for _, name := range names {
		if suffix, goal := strings.CutPrefix(name, ".goal-"); goal && strings.HasSuffix(suffix, ".txt") {
			number := strings.TrimSuffix(suffix, ".txt")
			value, err := strconv.ParseUint(number, 10, 32)
			if err != nil || strconv.FormatUint(value, 10) != number {
				return retainedInventoryUnsafe
			}
			goalFiles = append(goalFiles, name)
		} else {
			records = append(records, name)
		}
	}
	ordinaryGoals := map[string]bool{}
	for _, name := range records {
		if retainedCreationCompanion.MatchString(name) || retainedCreationPreset.MatchString(name) ||
			strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".tmp") {
			continue // Ordinary owners validate these auxiliary files.
		}
		if err := inv.required(filepath.Join(path, name), true, maxCreationReceiptBytes); err != nil {
			return err
		}
		if slug, ok := strings.CutSuffix(name, ".json"); ok && session.ValidSlug(slug) {
			var raw map[string]json.RawMessage
			if err := readCreationJSON(filepath.Join(path, name), &raw); err != nil {
				return err
			}
			var schema int
			if json.Unmarshal(raw["schema"], &schema) != nil {
				return retainedInventoryUnsafe
			}
			fact := inv.fact(slug)
			// The private native identity routes every managed arm through the
			// paired receipt decoder, including an input-bearing Plan receipt.
			if schema == snajpagentNewReceiptSchema || schema == snajpagentForkReceiptSchema || raw["snajpagent"] != nil {
				receipt, data, err := readSnajpagentCreationReceiptAt(receiptDir, inv.WorkspaceName, inv.Workspace, slug)
				if err != nil {
					return err
				}
				if !inv.fixedPrimaryCompatible(receipt.Snajpagent) {
					return retainedInventoryUnsafe
				}
				fact.record, fact.raw = &receipt, data
			} else {
				var ordinary creationReceipt
				if validateCreationReceiptShape(raw) != nil ||
					readCreationJSON(filepath.Join(path, name), &ordinary) != nil ||
					validateOrdinaryCreationReceipt(ordinary, inv.Workspace, slug) != nil {
					return retainedInventoryUnsafe
				}
				fact.ordinary = true
				if len(goalFiles) > 0 && (schema == 1 || schema == 3) && ordinary.Validated &&
					(ordinary.Request.Kind == "new" || ordinary.Request.Kind == "plan") &&
					validCreationRequestText(ordinary.Goal, session.MaxMessageBytes) {
					ordinaryGoals[ordinary.Goal] = true
				}
			}
			continue
		}
		compound, ok := strings.CutSuffix(name, ".initial-input.json")
		slug, receipt, split := strings.Cut(compound, ".")
		if !ok || !split || !session.ValidSlug(slug) || !messageDigestPattern.MatchString(receipt) {
			return retainedInventoryUnsafe
		}
		fact := inv.fact(slug)
		if fact.issuance != "" {
			return retainedInventoryUnsafe
		}
		fact.issuance = name
	}
	for _, name := range goalFiles {
		if err := inv.required(filepath.Join(path, name), true, session.MaxMessageBytes); err != nil {
			return err
		}
		file, err := openRetainedSnajpagentFile(receiptDir, name)
		if err != nil {
			return err
		}
		var stat unix.Stat_t
		if err := unix.Fstat(int(file.Fd()), &stat); err != nil || stat.Nlink != 1 {
			file.Close()
			return retainedInventoryUnsafe
		}
		data, err := readSnajpagentPrivateRecord(file, session.MaxMessageBytes)
		file.Close()
		if err != nil || !ordinaryGoals[string(data)] {
			return retainedInventoryUnsafe
		}
	}
	return nil
}

func (inv *retainedInventory) inspectPreparations() error {
	base := inv.namespace("portal")
	// Seal both directory inventories before the shared parser traverses them.
	for _, name := range []string{"session-preparations", "session-preparation-mappings"} {
		path := filepath.Join(base, name)
		names, err := inv.list(inv.UserStateRoot, path)
		if err != nil {
			return err
		}
		for _, file := range names {
			if strings.HasPrefix(file, ".") && strings.HasSuffix(file, ".tmp") {
				continue
			}
			if err := inv.required(filepath.Join(path, file), true, maxPreparationBytes); err != nil {
				return err
			}
		}
	}
	records, err := readPreparations(inv.ctx, base, inv.Workspace)
	if err != nil {
		return err
	}
	for _, record := range records {
		if !record.managedNew() {
			continue
		}
		fact := inv.fact(record.Slug)
		if fact.prepared != nil || record.Managed.WorkspaceName != inv.WorkspaceName ||
			!inv.fixedPrimaryCompatible(record.Managed.Identity) {
			return retainedInventoryUnsafe
		}
		projection := record.managedReceipt()
		encoded, err := projection.encode()
		if err != nil || (fact.record == nil && record.State == "handed_off") ||
			(fact.record != nil && !bytes.Equal(encoded, fact.raw)) {
			return retainedInventoryUnsafe
		}
		fact.prepared = &record
		inv.phases["preparation-"+record.Phase] = true
	}
	return nil
}

func (inv *retainedInventory) inspectBindingsAndContinuations() error {
	digest := sha256.Sum256([]byte(inv.Workspace))
	path := filepath.Join(inv.UserStateRoot, "session-backends", hex.EncodeToString(digest[:]))
	names, err := inv.list(inv.UserStateRoot, path)
	if err != nil {
		return err
	}
	bindings := session.BackendBindingStore{Root: inv.UserStateRoot, Workspace: inv.Workspace}
	for _, name := range names {
		if strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".tmp") {
			continue
		}
		if slug, lock := strings.CutSuffix(name, ".binding.lock"); lock {
			if !session.ValidSlug(slug) || inv.required(filepath.Join(path, name), true, 0) != nil {
				return retainedInventoryUnsafe
			}
			continue
		}
		slug, ok := strings.CutSuffix(name, ".json")
		if !ok || !session.ValidSlug(slug) || inv.required(filepath.Join(path, name), true, 64<<10) != nil {
			return retainedInventoryUnsafe
		}
		binding, err := bindings.LoadRetained(slug)
		if err != nil {
			return err
		}
		fact := inv.fact(slug)
		if binding.Backend == agentbackend.Pi {
			fact.ordinary = true
			continue
		}
		fact.binding = &binding
	}
	path = filepath.Join(inv.namespace("snajpagent"), "creation")
	names, err = inv.list(inv.UserStateRoot, path)
	if err != nil {
		return err
	}
	for _, name := range names {
		slug, ok := strings.CutSuffix(name, ".json")
		if !ok || !session.ValidSlug(slug) || inv.required(filepath.Join(path, name), true, sessionlaunch.ContinuationReadLimit) != nil {
			return retainedInventoryUnsafe
		}
		fact := inv.fact(slug)
		if fact.record == nil {
			return retainedInventoryUnsafe
		}
		roster, hasRoster := inv.rosters[slug]
		custody, err := sessionlaunch.InspectRetained(inv.ctx, bindings, slug,
			func(_ context.Context, original, current session.BackendBinding) error {
				if !hasRoster {
					return retainedInventoryUnsafe
				}
				return roster.VerifyBinding(original, current)
			})
		if err != nil || !matchesSnajpagentSpec(*fact.record, custody.Spec) ||
			(custody.Binding.Revision == 0 && fact.binding != nil) ||
			(custody.Binding.Revision != 0 && (fact.binding == nil || !reflect.DeepEqual(*fact.binding, custody.Binding))) {
			return retainedInventoryUnsafe
		}
		if p := fact.prepared; p != nil && (custody.Spec.Descriptor.AppStorePath != p.Managed.Package ||
			filepath.Dir(filepath.Dir(custody.Spec.InstanceDirectory)) != p.Managed.HostStateRoot) {
			return retainedInventoryUnsafe
		}
		fact.lead = &custody
		inv.phases[string(custody.Phase)] = true
		if custody.Binding.Revision >= 3 {
			inv.phases["binding-ready"] = true
		} else if custody.Binding.Revision == 2 {
			inv.phases["binding-lead"] = true
		} else if custody.Binding.Revision == 1 {
			inv.phases["binding-creating"] = true
		}
	}
	return nil
}

func (inv *retainedInventory) inspectTracking() error {
	manifests := map[string]bool{}
	for _, root := range []string{"work", "archive"} {
		path := filepath.Join(inv.Workspace, root)
		names, err := inv.list(inv.Workspace, path)
		if err != nil {
			return err
		}
		for _, slug := range names {
			if !session.ValidSlug(slug) {
				continue
			}
			dir := filepath.Join(path, slug)
			stamp, err := inv.remember(dir)
			if err != nil || stamp.Mode&unix.S_IFMT == unix.S_IFLNK {
				return retainedInventoryUnsafe
			}
			if stamp.Mode&unix.S_IFMT != unix.S_IFDIR {
				continue
			}
			if ok, err := inv.directory(inv.Workspace, dir); err != nil || !ok {
				return retainedInventoryUnsafe
			}
			manifest, err := inv.regular(filepath.Join(dir, session.ManifestName), false, 1<<20)
			if err != nil {
				return err
			}
			if !manifest {
				if root == "work" {
					inv.fact(slug).manifestlessWork = true
				}
				continue
			}
			for _, name := range []string{"plan.md", "state.md"} {
				if err := inv.required(filepath.Join(dir, name), false, session.TrackingMaxSize); err != nil {
					return err
				}
			}
			if manifests[slug] {
				return retainedInventoryUnsafe
			}
			manifests[slug] = true
		}
	}
	for slug := range manifests {
		fact := inv.fact(slug)
		summary, err := session.Find(inv.Workspace, slug)
		if err == nil {
			fact.ordinary = true
			continue
		}
		summary, err = session.FindSnajpagentTracking(inv.Workspace, slug)
		if err != nil || fact.record == nil {
			return retainedInventoryUnsafe
		}
		fact.tracking = summary
	}
	path := inv.namespace("sensitive-sessions")
	names, err := inv.list(inv.UserStateRoot, path)
	if err != nil {
		return err
	}
	for _, name := range names {
		slug, ok := strings.CutSuffix(name, ".json")
		if !ok || !session.ValidSlug(slug) || inv.required(filepath.Join(path, name), true, 4096) != nil {
			return retainedInventoryUnsafe
		}
		inv.fact(slug).marker = true
	}
	return nil
}

func (inv *retainedInventory) inspectSealed() (result error) {
	if inv.drains != nil || inv.IncludeRetired {
		gate := func(_ context.Context, run func() error) error { return run() }
		store, err := inputdelivery.OpenProvisionedManaged(inv.ctx, inv.UserStateRoot, inputdelivery.ManagedProvisionScope{
			WorkspaceName: inv.WorkspaceName, Workspace: inv.Workspace, StoreVersion: inputdelivery.ManagedStoreVersion(inv.ManagedSessionV1),
		}, gate)
		if err != nil {
			return err
		}
		// SQLite can create or remove WAL companions while opening or closing
		// the store. Retain the same connection through the directory seal.
		inv.delivery = store
		defer func() { result = errors.Join(result, store.Close(context.WithoutCancel(inv.ctx))) }()
	}
	if err := inv.inspect(); err != nil {
		return err
	}
	if !inv.unchanged() {
		return retainedInventoryUnsafe
	}
	return nil
}

func (inv *retainedInventory) inspect() error {
	inv.portalTransit = inv.namespace("portal")
	inv.teamDirectory = inv.namespace("codex-teams")
	if _, err := inv.directory(inv.UserStateRoot, inv.portalTransit); err != nil {
		return err
	}
	for _, inspect := range []func() error{
		inv.inspectManagedDelivery, inv.inspectCreations, inv.inspectPreparations, inv.inspectTeamRosters, inv.inspectBindingsAndContinuations,
		inv.inspectTracking, inv.inspectLifecycle, inv.inspectRestartUpdateDependencies,
	} {
		if err := inspect(); err != nil {
			return err
		}
	}
	for slug, fact := range inv.facts {
		if err := inv.join(slug, fact); err != nil {
			return err
		}
	}
	if inv.retired != nil {
		if err := inv.inspectCompletedNativeRemovals(); err != nil {
			return err
		}
	}
	if err := inv.inspectStops(); err != nil {
		return err
	}
	if err := inv.inspectProviders(); err != nil {
		return err
	}
	if err := inv.inspectCommunication(); err != nil {
		return err
	}
	if inv.retired != nil {
		existing, err := inv.list(inv.HostStateRoot, filepath.Join(inv.HostStateRoot, "instances"))
		if err != nil || len(existing) != len(inv.drains)+len(inv.retired) ||
			inv.phases["provider-pending"] || inv.IncludeRetired && len(inv.phases) != 0 {
			return retainedInventoryUnsafe
		}
		for _, id := range existing {
			_, retained := inv.drains[id]
			_, retired := inv.retired[id]
			if retained == retired {
				return retainedInventoryUnsafe
			}
		}
	}
	return nil
}

type inventoryRemovalRecovery struct {
	Schema                    int
	Workspace, Slug, Recovery string
	OperationID               string                  `json:"operation_id"`
	Record                    SnajpagentArchiveRecord `json:"snajpagent"`
	ArchiveOperation          string                  `json:"snajpagent_archive_operation"`
	Selectors                 map[string]string       `json:"snajpagent_selectors"`
}

func (inv *retainedInventory) readRemovalRecovery(dir string) (inventoryRemovalRecovery, error) {
	var marker inventoryRemovalRecovery
	path := filepath.Join(dir, "recovery.json")
	if err := inv.required(path, true, session.MaxManagedCohortLifecycleBytes); err != nil {
		return marker, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return marker, retainedInventoryUnsafe
	}
	raw, err := readSnajpagentPrivateRecord(file, session.MaxManagedCohortLifecycleBytes)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return marker, retainedInventoryUnsafe
	}
	if len(raw) > 64<<10 {
		err = session.ValidateLargeManagedRemoval(raw)
	} else {
		err = rejectDuplicateCreationJSONKeys(raw)
	}
	if err != nil || json.Unmarshal(raw, &marker) != nil || marker.Workspace != inv.Workspace || marker.Recovery != dir {
		return marker, retainedInventoryUnsafe
	}
	if marker.Schema == 1 || marker.Schema == 2 {
		return marker, nil
	}
	operation := marker.OperationID
	if marker.ArchiveOperation != "" {
		operation = marker.ArchiveOperation
	}
	if marker.Schema != 3 || marker.Record.Phase != "drained" || !marker.Record.Valid(operation, inv.Workspace, marker.Slug) {
		return marker, retainedInventoryUnsafe
	}
	return marker, nil
}

func (inv *retainedInventory) inspectCompletedNativeRemovals() error {
	path := inv.namespace("removed")
	names, err := inv.list(inv.UserStateRoot, path)
	if err != nil {
		return err
	}
	for _, name := range names {
		dir := filepath.Join(path, name)
		if exists, err := inv.directory(inv.UserStateRoot, dir); err != nil || !exists {
			return retainedInventoryUnsafe
		}
		marker, err := inv.readRemovalRecovery(dir)
		if err != nil {
			return err
		}
		if marker.Schema == 1 || marker.Schema == 2 {
			continue
		}
		valid, err := session.CompletedRemoval(inv.Workspace, marker.Slug, inv.UserStateRoot, marker.OperationID, time.Time{})
		if err != nil || !valid {
			return retainedInventoryUnsafe
		}
		record := marker.Record
		sample := record.LeadCut()
		id := sample.Target.Invocation.InstanceID
		if _, duplicate := inv.retired[id]; duplicate {
			return retainedInventoryUnsafe
		}
		app := sample.Worker.Host.Descriptor.AppStorePath
		root := filepath.Join(inv.HostStateRoot, "instances", id, "requests", sample.Target.Invocation.RequestID, "package-root")
		if newSnajpagentRootVerifier(inv.NixStore, inv.HostStateRoot, root, app)(inv.ctx, root, app, false) != nil {
			return retainedInventoryUnsafe
		}
		host, err := hostcontroller.New(inv.HostStateRoot, inv.HostHelper)
		if err != nil || host.ValidateRequest(sample.Worker.Host.Descriptor, sample.Target.Invocation.RequestRef) != nil {
			return retainedInventoryUnsafe
		}
		observed, err := host.InspectCurrent(inv.ctx, sample.Target.Invocation)
		if err != nil || observed.Outcome != hostcontroller.Stopped || observed.MainPID != 0 ||
			proveSnajpagentArchiveStopped(inv.ctx, sample, func(ctx context.Context) error { return ctx.Err() }) != nil {
			return retainedInventoryUnsafe
		}
		var roster *teamruntime.SnajpagentRoster
		if record.Cohort != nil {
			rosterRaw, err := inv.readTeamArtifact(filepath.Join(dir, "snajpagent-selectors", "roster.json"), 256<<10)
			decoded, decodeErr := teamruntime.DecodeRosterRecord(rosterRaw)
			if err != nil || decodeErr != nil || decoded.Snajpagent == nil || inv.retainCohortDrain(id, record, *decoded.Snajpagent) != nil {
				return retainedInventoryUnsafe
			}
			roster = decoded.Snajpagent
		}
		if marker.Selectors["input"] == "" || record.CompletedResume != nil || record.authBound() {
			scope := SnajpagentReceiptScope{Workspace: inv.Workspace, WorkspaceName: inv.WorkspaceName,
				UserStateRoot: inv.UserStateRoot, Slug: marker.Slug}
			if err := inv.readRetiredArchiveIssuers(dir, scope, record, roster, marker.Selectors); err != nil {
				return err
			}
		}
		inv.retired[id] = sample
	}
	return nil
}

func (inv *retainedInventory) readRetiredArchiveIssuers(dir string, scope SnajpagentReceiptScope, record SnajpagentArchiveRecord,
	roster *teamruntime.SnajpagentRoster, selectors map[string]string,
) error {
	directory := filepath.Join(dir, "snajpagent-selectors")
	read := func(name string, limit int64) ([]byte, error) {
		return inv.readTeamArtifact(filepath.Join(directory, name+".json"), limit)
	}
	source, original, receipt, err := readRetiredArchiveIssuerSource(inv.ctx, inv.continuityController(scope), scope,
		record, roster, directory, selectors, inv.ManagedSessionV1, read)
	if err != nil {
		return err
	}
	_, err = inv.retainArchivedIssuers(source, original, record, receipt)
	return err
}

func readRetiredArchiveIssuerSource(ctx context.Context, controller sessionlaunch.Controller, scope SnajpagentReceiptScope,
	record SnajpagentArchiveRecord, roster *teamruntime.SnajpagentRoster, directory string, selectors map[string]string,
	managedSession bool, readSelector func(string, int64) ([]byte, error),
) (sessionlaunch.Controller, sessionlaunch.LeadCustody, snajpagentCreationReceipt, error) {
	var zero sessionlaunch.LeadCustody
	var noReceipt snajpagentCreationReceipt
	read := func(name string, limit int64) ([]byte, error) {
		raw, err := readSelector(name, limit)
		if err != nil || planDigest(string(raw)) != selectors[name] {
			return nil, retainedInventoryUnsafe
		}
		return raw, nil
	}
	raw, err := read("binding", 64<<10)
	var binding session.BackendBinding
	if err != nil || rejectDuplicateCreationJSONKeys(raw) != nil || json.Unmarshal(raw, &binding) != nil ||
		inputdelivery.Digest(binding) != record.Sample.Target.BindingDigest {
		return controller, zero, noReceipt, retainedInventoryUnsafe
	}
	raw, err = read("creation", 1<<20)
	receipt, decodeErr := decodeSnajpagentCreationReceipt(raw, scope.WorkspaceName, scope.Workspace, scope.Slug)
	if err != nil || decodeErr != nil || planDigest(string(raw)) != record.Sample.ReceiptSHA256 ||
		!record.matchesReceiptProvider(receipt.Snajpagent) {
		return controller, zero, noReceipt, retainedInventoryUnsafe
	}
	if fork := receipt.Request.WholeFork; fork != nil {
		if !snajpagentArchiveOriginSupported(receipt, managedSession) ||
			(receipt.Request.Team != nil) != (roster != nil) || !matchesWholeForkBinding(fork, binding, true) ||
			roster != nil && !matchesSnajpagentFullLifecycleRoster(receipt, *roster) {
			return controller, zero, noReceipt, retainedInventoryUnsafe
		}
	}
	if _, err := read("continuation", sessionlaunch.ContinuationReadLimit); err != nil {
		return controller, zero, noReceipt, err
	}
	var verify sessionlaunch.TeamBindingRead
	if roster != nil {
		verify = func(ctx context.Context, original, current session.BackendBinding) error {
			return errors.Join(ctx.Err(), roster.VerifyBinding(original, current))
		}
	}
	controller, original, err := controller.FromRemoval(ctx, filepath.Join(directory, "continuation.json"),
		retainedSnajpagentCreationRef(receipt), binding, verify)
	if err != nil || !matchesSnajpagentSpec(receipt, original.Spec) {
		return controller, zero, noReceipt, retainedInventoryUnsafe
	}
	if receipt.hasInitialInput() {
		if _, err := read("input", 1<<20); err != nil {
			return controller, zero, noReceipt, err
		}
	} else if receipt.retainedForkSource() == "" || selectors["input"] != "" {
		return controller, zero, noReceipt, retainedInventoryUnsafe
	}
	inputDir, err := openRetainedSnajpagentDirectory(scope.UserStateRoot, "removed", filepath.Base(filepath.Dir(filepath.Dir(directory))),
		filepath.Base(filepath.Dir(directory)), "snajpagent-selectors")
	if err != nil {
		return controller, zero, noReceipt, err
	}
	prefix := binding
	prefix.Revision, prefix.Conversations = 3, prefix.Conversations[:1]
	err = verifySnajpagentLeadOrigin(inputDir, "input.json", receipt, original, prefix, original.Owner)
	if closeErr := inputDir.Close(); err != nil || closeErr != nil {
		return controller, zero, noReceipt, retainedInventoryUnsafe
	}
	return controller, original, receipt, ctx.Err()
}

func (inv *retainedInventory) join(slug string, fact *retainedSession) error {
	receipt := fact.record
	if receipt == nil && fact.prepared != nil {
		projected := fact.prepared.managedReceipt()
		receipt = &projected
	}
	var worktree bool
	if receipt != nil || fact.manifestlessWork {
		var err error
		worktree, err = inv.directory(inv.Workspace, filepath.Join(inv.Workspace, "worktrees", slug))
		if err != nil {
			return err
		}
	}
	if receipt == nil {
		_, hasRoster := inv.rosters[slug]
		if hasRoster || fact.binding != nil || fact.lead != nil || fact.tracking != nil || fact.issuance != "" || fact.archive {
			return retainedInventoryUnsafe
		}
		if !fact.ordinary && (fact.marker || fact.archiveCleanup || fact.manifestlessWork && worktree) {
			if fact.archiveCleanup || fact.otherLifecycle || !inv.matchesLegacyDebris(slug, fact.marker) {
				return retainedInventoryUnsafe
			}
		}
		return nil
	}
	if fact.ordinary || fact.otherLifecycle || fact.binding != nil && fact.lead == nil || fact.record == nil && fact.marker {
		return retainedInventoryUnsafe
	}
	readyPhase := sessionlaunch.InputProved
	if receipt.retainedForkSource() != "" {
		readyPhase = sessionlaunch.ForkProved
		if fact.issuance != "" || fact.prepared != nil {
			return retainedInventoryUnsafe
		}
	}
	roster, hasRoster := inv.rosters[slug]
	if hasRoster {
		if fact.binding == nil || fact.lead == nil || fact.lead.Phase != readyPhase ||
			fact.binding.Revision <= 3 ||
			receipt.Request.WholeFork != nil && !matchesSnajpagentFullLifecycleRoster(*receipt, roster) {
			return retainedInventoryUnsafe
		}
		inv.phases["team-retained"] = true
	}
	if receipt.Request.WholeFork != nil && fact.lead != nil && fact.lead.Phase == sessionlaunch.ForkProved {
		if !snajpagentArchiveOriginSupported(*receipt, inv.ManagedSessionV1) || !matchesWholeForkLead(*receipt, *fact.lead) ||
			fact.tracking != nil && fact.tracking.Creation.State == "ready" &&
				((receipt.Request.Team != nil) != hasRoster || fact.binding == nil ||
					!matchesWholeForkBinding(receipt.Request.WholeFork, *fact.binding, true)) {
			return retainedInventoryUnsafe
		}
	}
	epoch, err := session.CompletedRemovalHistory(inv.Workspace, slug, inv.UserStateRoot)
	if err != nil || epoch != receipt.DeletionHistorySHA256 {
		return retainedInventoryUnsafe
	}
	if fact.record != nil {
		inv.phases["receipt-accepted"] = true
	}
	if fact.lead != nil && fact.lead.Host != (hostcontroller.RequestRef{}) {
		if err := inv.inspectLaunch(*fact.lead); err != nil {
			return err
		}
	}
	if fact.tracking != nil {
		tracking := fact.tracking
		var phase string
		switch tracking.Creation.State {
		case "creating":
			phase = "prepare"
		case "ready":
			phase = "ready"
		default:
			return retainedInventoryUnsafe
		}
		scope := SnajpagentReceiptScope{WorkspaceName: inv.WorkspaceName, Workspace: inv.Workspace, UserStateRoot: inv.UserStateRoot, Slug: slug}
		if fact.marker != tracking.Sensitive {
			return retainedInventoryUnsafe
		}
		if inv.drains != nil || inv.ReleaseApp != "" && tracking.Archived {
			if worktree || inv.inspectArchivedRecovery(scope, fact, *receipt) != nil {
				return retainedInventoryUnsafe
			}
		} else if !worktree || !matchesSnajpagentTracking(tracking, *receipt, phase) ||
			!matchesRetainedSnajpagentPrivacy(scope, tracking.Sensitive) {
			return retainedInventoryUnsafe
		}
		if !tracking.Archived && fact.lead != nil && fact.lead.Phase == readyPhase {
			controller := inv.continuityController(scope)
			admit := func(ctx context.Context, ref sessionlaunch.CreationRef) error {
				if ref != retainedSnajpagentCreationRef(*receipt) {
					return retainedInventoryUnsafe
				}
				return ctx.Err()
			}
			var current sessionlaunch.LeadCustody
			var err error
			ref := retainedSnajpagentCreationRef(*receipt)
			if roster, ok := inv.rosters[scope.Slug]; ok {
				current, err = controller.OpenTeamLead(inv.ctx, ref, fact.lead.Binding, admit,
					func(ctx context.Context, original, full session.BackendBinding) error {
						return errors.Join(ctx.Err(), roster.VerifyBinding(original, full))
					})
			} else {
				current, err = controller.OpenLead(inv.ctx, ref, fact.lead.Binding, admit)
			}
			if err != nil || inv.inspectLaunch(current) != nil ||
				receipt.Request.WholeFork != nil && !matchesWholeForkLead(*receipt, current) {
				return retainedInventoryUnsafe
			}
			fact.current = &current
		}
		inv.phases["tracking-"+tracking.Creation.State] = true
	} else {
		if inv.drains != nil {
			return retainedInventoryUnsafe
		}
		work, err := inv.directory(inv.Workspace, filepath.Join(inv.Workspace, "work", slug))
		if err != nil || fact.marker || work || worktree {
			return retainedInventoryUnsafe
		}
	}
	if fact.issuance != "" {
		if fact.lead == nil || fact.lead.Binding.Revision < 2 || fact.issuance != snajpagentInitialInputName(*receipt) {
			return retainedInventoryUnsafe
		}
		directory, err := openRetainedSnajpagentReceiptDirectory(SnajpagentReceiptScope{
			Workspace: inv.Workspace, WorkspaceName: inv.WorkspaceName, UserStateRoot: inv.UserStateRoot, Slug: slug,
		})
		if err != nil {
			return err
		}
		file, err := openRetainedSnajpagentFile(directory, fact.issuance)
		directory.Close()
		if err != nil {
			return err
		}
		issuance, err := decodeSnajpagentInitialInput(file)
		file.Close()
		binding := fact.lead.Binding
		if binding.Revision > 3 && len(binding.Conversations) > 1 {
			binding.Revision, binding.Conversations = 3, binding.Conversations[:1]
		}
		progress := sessionlaunch.Progress{Binding: binding, Lead: fact.lead.Owner}
		ref := snajpagentRetainedInitialInputRef(progress, *receipt)
		if err != nil || !issuance.matches(*receipt, progress.Binding, ref) {
			return retainedInventoryUnsafe
		}
		inv.phases["input-issued"] = true
	} else if fact.lead != nil && fact.lead.Phase == sessionlaunch.InputProved {
		return retainedInventoryUnsafe
	}
	if fact.tracking != nil && fact.tracking.Creation.State == "ready" &&
		(fact.lead == nil || fact.lead.Binding.Revision < 3 || fact.lead.Phase != readyPhase) {
		return retainedInventoryUnsafe
	}
	if fact.archive {
		lead := fact.current
		if lead == nil {
			lead = fact.lead
		}
		if lead == nil || fact.tracking == nil || fact.tracking.Creation.State != "ready" {
			return retainedInventoryUnsafe
		}
		custody := sessionlifecycle.Retained{Binding: lead.Binding, Descriptor: lead.Spec.Descriptor, Invocation: lead.Running.InvocationRef}
		var drained bool
		if progress, record, err := readSnajpagentManagedDrain(inv.Workspace, slug); err == nil {
			target, err := custody.Target()
			sequence, operation, originErr := lead.Origin()
			if err != nil || originErr != nil || target != record.Sample.Target || progress.Operation != "archive" ||
				!snajpagentArchiveOriginSupported(*receipt, inv.ManagedSessionV1) ||
				record.Sample.InitialSequence != sequence || record.Sample.InitialRequestID != operation ||
				record.Sample.Owner != lead.Owner || record.Sample.ReadySHA256 != inputdelivery.Digest(*lead) ||
				record.Sample.Worker.Host != lead.Supervisor || record.Sample.Worker.Worker != lead.Worker {
				return retainedInventoryUnsafe
			}
			controller := inv.continuityController(SnajpagentReceiptScope{
				WorkspaceName: inv.WorkspaceName, Workspace: inv.Workspace, UserStateRoot: inv.UserStateRoot, Slug: slug,
			})
			arm, err := controller.CompletedResume(inv.ctx, *lead)
			if err != nil || !reflect.DeepEqual(arm, record.CompletedResume) {
				return retainedInventoryUnsafe
			}
			drained = record.Phase == "drained"
		} else {
			if receipt.retainedForkSource() != "" {
				return retainedInventoryUnsafe
			}
			ack, err := sessionlifecycle.InspectRetainedArchiveDrain(inv.Workspace, slug, custody)
			if err != nil {
				return err
			}
			drained = ack
		}
		inv.phases["archive-prepared"] = true
		if drained {
			inv.phases["archive-drained"] = true
		}
	}
	return nil
}

// Managed creation requires an accepted receipt before writing either shape.
// The caller has already checked for competing custody and lifecycle evidence.
func (inv *retainedInventory) matchesLegacyDebris(slug string, marker bool) bool {
	if exists, err := inv.directory(inv.Workspace, filepath.Join(inv.Workspace, "archive", slug)); err != nil || exists {
		return false
	}
	group := filepath.Join(inv.Workspace, "worktrees", slug)
	exists, err := inv.directory(inv.Workspace, group)
	if err != nil || !exists {
		return false
	}
	checkouts, err := inv.list(inv.Workspace, group)
	if err != nil {
		return false
	}
	work := filepath.Join(inv.Workspace, "work", slug)
	if marker {
		scope := SnajpagentReceiptScope{
			WorkspaceName: inv.WorkspaceName, Workspace: inv.Workspace, UserStateRoot: inv.UserStateRoot, Slug: slug,
		}
		exists, err := inv.directory(inv.Workspace, work)
		if err != nil || exists || len(checkouts) == 0 || !matchesRetainedSnajpagentPrivacyState(scope, true, false) {
			return false
		}
		for _, name := range checkouts {
			if !session.ValidSlug(name) {
				return false
			}
			if exists, err := inv.directory(inv.Workspace, filepath.Join(group, name)); err != nil || !exists {
				return false
			}
		}
		return true
	}
	if len(checkouts) != 0 {
		return false
	}
	files, err := inv.list(inv.Workspace, work)
	if err != nil || len(files) != 2 || !slices.Contains(files, "plan.md") || !slices.Contains(files, "state.md") {
		return false
	}
	return inv.matchesBlankTracking(slug)
}

func (inv *retainedInventory) matchesBlankTracking(slug string) bool {
	// Match the two generations of unseeded templates in libexec/dev-session.
	title := "# " + slug + "\n\n"
	oldPlan := title + "## Goal\n\n## Affected repositories\n\n## Approach\n\n## Compatibility and deployment\n\n## Testing plan\n"
	oldState := "---\nlifecycle: active\n---\n\n" + title + "## Repositories\n\n## Status\n\n## Commands run\n\n## Results\n\n## Open questions\n\n## Cleanup\n"
	plan := strings.Replace(oldPlan, "## Compatibility and deployment", "## Decisions\n\n## Compatibility and deployment", 1)
	plan = strings.Replace(plan, "## Testing plan", "## Documentation\n\n## Testing plan", 1)
	state := strings.Replace(oldState, "## Repositories\n\n## Status", "## Status\n\n## Next actions\n\n## Documentation\n\n## Repositories", 1)
	read := func(name string, limit int64) (string, error) {
		relative := filepath.Join("work", slug, name)
		if err := inv.required(filepath.Join(inv.Workspace, relative), false, limit); err != nil {
			return "", err
		}
		file, _, err := session.OpenRegularFile(inv.Workspace, relative)
		if err != nil {
			return "", err
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, limit+1))
		return string(data), err
	}
	gotPlan, err := read("plan.md", int64(max(len(plan), len(oldPlan))))
	if err != nil {
		return false
	}
	gotState, err := read("state.md", int64(max(len(state), len(oldState))))
	return err == nil && (gotPlan == plan && gotState == state || gotPlan == oldPlan && gotState == oldState)
}

func (inv *retainedInventory) continuityController(scope SnajpagentReceiptScope) sessionlaunch.Controller {
	controller := snajpagentContinuityReadController(scope)
	if fact := inv.facts[scope.Slug]; inv.ReleaseApp != "" && fact != nil && fact.record != nil && inv.CheckReleasedRecovery != nil {
		bindSnajpagentReleasedRecovery(&controller, scope, planDigest(string(fact.raw)), inv.admit,
			func(ctx context.Context, selected SnajpagentReceiptScope, receipt string, source sessionlaunch.ManagedRecoveryResumeSource,
				resume sessionlaunch.ManagedResumeRecord,
			) error {
				if err := inv.CheckReleasedRecovery(ctx, selected, receipt, source, resume); err != nil {
					return err
				}
				inv.recoveryApps[source.SourceApp], inv.recoveryApps[source.TargetApp] = true, true
				return ctx.Err()
			})
		read := controller.ResumeRecovery
		controller.ResumeRecovery = func(ctx context.Context, link sessionlaunch.ManagedRecoveryResumeLink) (sessionlaunch.ManagedRecoveryResumeSource, error) {
			if !link.Valid() || inv.required(filepath.Join(inv.namespace("snajpagent"), "recovery", link.OperationID+".json"),
				true, session.MaxManagedCohortLifecycleBytes) != nil {
				return sessionlaunch.ManagedRecoveryResumeSource{}, retainedInventoryUnsafe
			}
			return read(ctx, link)
		}
	}
	coldReader := controller.ResumeCold
	controller.ResumeCold = func(ctx context.Context, link sessionlaunch.ManagedColdResumeLink) (sessionlaunch.ManagedColdResumeSource, error) {
		if !link.Valid() || inv.required(filepath.Join(inv.namespace("snajpagent"), "recovery", link.OperationID+".json"),
			true, session.MaxManagedCohortLifecycleBytes) != nil {
			return sessionlaunch.ManagedColdResumeSource{}, retainedInventoryUnsafe
		}
		return coldReader(ctx, link)
	}
	reader := controller.ResumeArchive
	controller.ResumeArchive = func(ctx context.Context, link sessionlaunch.ManagedResumeLink) (sessionlaunch.ManagedResumeArchive, error) {
		if !link.Valid() || inv.required(filepath.Join(inv.namespace("archived-worktrees"), scope.Slug, link.ArchiveOperation, "lifecycle.json"),
			true, 1<<20) != nil {
			return sessionlaunch.ManagedResumeArchive{}, retainedInventoryUnsafe
		}
		return reader(ctx, link)
	}
	return controller
}

func (inv *retainedInventory) retainArchivedIssuers(controller sessionlaunch.Controller,
	original sessionlaunch.LeadCustody, record SnajpagentArchiveRecord, receipt snajpagentCreationReceipt,
) (sessionlaunch.LeadCustody, error) {
	lead, err := resolveRetiredArchiveLead(inv.ctx, &controller, original, record, receipt)
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	archive := record.resumeArchive()
	writer, err := controller.ReadWriterContinuity(inv.ctx, lead, &archive)
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	if inv.issuers == nil {
		inv.issuers = make(map[string]archiveTeamContinuity)
	}
	inv.issuers[lead.Spec.Descriptor.InstanceID] = archiveTeamContinuity{
		controller: &controller, lead: lead, proof: writer, fork: receipt.Request.WholeFork}
	return lead, nil
}

func resolveRetiredArchiveLead(ctx context.Context, controller *sessionlaunch.Controller,
	original sessionlaunch.LeadCustody, record SnajpagentArchiveRecord, receipt snajpagentCreationReceipt,
) (sessionlaunch.LeadCustody, error) {
	archive := record.resumeArchive()
	lead, err := controller.ArchivedLead(ctx, original, archive)
	if err != nil {
		return sessionlaunch.LeadCustody{}, err
	}
	if !record.matchesProvider(lead.Spec.Worker) {
		return sessionlaunch.LeadCustody{}, retainedInventoryUnsafe
	}
	fork := receipt.Request.WholeFork
	if lead.Phase == sessionlaunch.ForkProved && (receipt.ReceiptID != lead.Spec.ReceiptID || !matchesSnajpagentLeadCommitment(lead, receipt)) ||
		fork != nil && (lead.Phase != sessionlaunch.ForkProved || !matchesWholeForkBinding(fork, lead.Binding, true)) {
		return sessionlaunch.LeadCustody{}, retainedInventoryUnsafe
	}
	if record.nativeDirect() {
		app := lead.Spec.Descriptor.AppStorePath
		direct, err := supervisor.ReadNativeDirectMarker(app)
		if err != nil || !direct {
			return sessionlaunch.LeadCustody{}, retainedInventoryUnsafe
		}
	}
	return lead, nil
}

func (inv *retainedInventory) inspectArchivedRecovery(scope SnajpagentReceiptScope, fact *retainedSession, receipt snajpagentCreationReceipt) error {
	if inv.drains != nil && receipt.Request.WholeFork != nil {
		return retainedInventoryUnsafe
	}
	tracking, lead := fact.tracking, fact.lead
	if lead == nil || fact.binding == nil || !snajpagentArchiveOriginSupported(receipt, inv.ManagedSessionV1) ||
		fact.archive || fact.archiveCleanup || !matchesSnajpagentArchivedTracking(tracking, receipt, tracking.ArchiveOperationID) ||
		!matchesRetainedSnajpagentArchivedPrivacy(scope, tracking.Sensitive) {
		return retainedInventoryUnsafe
	}
	dir := filepath.Join(inv.namespace("archived-worktrees"), scope.Slug, tracking.ArchiveOperationID)
	if exists, err := inv.directory(inv.UserStateRoot, dir); err != nil || !exists ||
		inv.required(filepath.Join(dir, "lifecycle.json"), true, 1<<20) != nil {
		return retainedInventoryUnsafe
	}
	record, finalized, err := readSnajpagentArchivedRecord(scope, tracking.ArchiveOperationID)
	if err != nil || finalized != tracking.FinalizedAt || lead.Spec.ReceiptID != record.Sample.ReceiptID ||
		lead.Phase == sessionlaunch.ForkProved && planDigest(string(fact.raw)) != record.Sample.ReceiptSHA256 ||
		!record.matchesReceiptProvider(receipt.Snajpagent) {
		return retainedInventoryUnsafe
	}
	roster, hasRoster := inv.rosters[scope.Slug]
	if hasRoster != (record.Cohort != nil) || (!hasRoster && len(lead.Binding.Conversations) != 1) {
		return retainedInventoryUnsafe
	}
	controller := inv.continuityController(scope)
	current, err := inv.retainArchivedIssuers(controller, *lead, record, receipt)
	if err != nil {
		return retainedInventoryUnsafe
	}
	fact.current, lead = &current, &current
	if inv.ReleaseApp != "" {
		// Release joins the original archive custody only to account for its
		// writer dependency. It issues no cross-package recovery proof.
		return nil
	}
	app := lead.Spec.Descriptor.AppStorePath
	if app != inv.RecoveryApp && !receipt.supportsForeignArchivedRead() {
		return retainedInventoryUnsafe
	}
	native, err := os.Readlink(filepath.Join(app, "bin", "snajpagent"))
	if err != nil || native == "" ||
		newSnajpagentRootVerifier(inv.NixStore, inv.HostStateRoot, lead.Spec.PackageRoot, app)(inv.ctx, lead.Spec.PackageRoot, app, false) != nil {
		return retainedInventoryUnsafe
	}
	host, err := hostcontroller.New(inv.HostStateRoot, inv.HostHelper)
	if err != nil || verifySnajpagentDrainedLead(inv.ctx, host, *lead, planDigest(string(fact.raw)), record.LeadCut(),
		func(ctx context.Context) error { return ctx.Err() }) != nil {
		return retainedInventoryUnsafe
	}
	id := lead.Spec.Descriptor.InstanceID
	if _, duplicate := inv.drains[id]; duplicate {
		return retainedInventoryUnsafe
	}
	if hasRoster && inv.retainCohortDrain(id, record, roster) != nil {
		return retainedInventoryUnsafe
	}
	if inv.RequireForeignSoloArchive || native != inv.RecoveryNative || !inv.canRecoverArchivedApp(app, record) {
		if app == inv.RecoveryApp || !inv.ManagedSessionV1 ||
			!readForeignStoppedSoloNew(app, native, receipt, record, inv.ReadArchivedNative) {
			return retainedInventoryUnsafe
		}
		if resume, err := controller.CompletedResume(inv.ctx, *lead); err != nil || resume != nil {
			return retainedInventoryUnsafe
		}
		if err := proveSnajpagentTerminalLeadPage(inv.ctx, scope, *lead, record, func(ctx context.Context) error { return ctx.Err() }, stoppedSoloVerifier(receipt, *lead)); err != nil {
			return retainedInventoryUnsafe
		}
		inv.verifiedForeignSolo = true
	}
	inv.drains[id] = record.LeadCut()
	return nil
}

// canRecoverArchivedApp applies to a verified terminal record, without
// inferring resume coverage from a stopped lead. Keep the existing same-native
// policy for archives outside the original solo New read path.
func (inv *retainedInventory) canRecoverArchivedApp(app string, record SnajpagentArchiveRecord) bool {
	return app == inv.RecoveryApp || (record.Cohort == nil && !record.nativeDirect() && !record.Receipt.Proof.DirectCovered)
}

// Keep foreign app recovery bounded to the established New, Fork and Plan
// receipts. Later receipt versions can carry cohort custody without a roster.
func (r snajpagentCreationReceipt) supportsForeignArchivedRead() bool {
	return !r.Snajpagent.NativeDirect &&
		(r.Schema == snajpagentNewReceiptSchema || r.Schema == snajpagentForkReceiptSchema || r.Schema == snajpagentPlanReceiptSchema)
}

// A foreign app may inspect an original solo New archive without accepting
// its prepared receipt as authority to launch a successor. Callers must
// already have joined the terminal record to the retained launch and root.
func readForeignStoppedSoloNew(app, native string, receipt snajpagentCreationReceipt, record SnajpagentArchiveRecord,
	readNative func(string) (string, error),
) bool {
	if receipt.Schema != snajpagentNewReceiptSchema || !receipt.hasInitialInput() || receipt.Snajpagent.NativeDirect || record.nativeDirect() ||
		record.Phase != "drained" || record.Receipt == nil || (record.Receipt.Status != sessionview.Prepared && !record.subscriptionRefused()) ||
		record.Cohort != nil || record.CompletedResume != nil || readNative == nil ||
		record.Sample.Journal.Executable != filepath.Join(app, "bin", "snajpagent") {
		return false
	}
	verified, err := readNative(app)
	return err == nil && native != "" && verified == native
}

func (inv *retainedInventory) retainCohortDrain(id string, record SnajpagentArchiveRecord, roster teamruntime.SnajpagentRoster) error {
	if record.Cohort == nil || !record.Cohort.matchesTerminalRoster(roster) || roster.Scope() != record.Sample.Target.Session ||
		roster.RootCreationID != record.Sample.ReceiptID || roster.LeadIncarnation != record.Sample.LeadIncarnation ||
		proveSnajpagentArchiveCohortFiles(inv.ctx, record, func(ctx context.Context) error { return ctx.Err() }) != nil {
		return retainedInventoryUnsafe
	}
	if record.authBound() {
		app := record.Sample.Worker.Host.Descriptor.AppStorePath
		base, baseErr := supervisor.ReadNativeTeamMarker(app)
		readMarker := supervisor.ReadNativeTeamFallbackMarker
		if record.nativeDirect() {
			readMarker = supervisor.ReadNativeDirectMarker
		}
		qualified, markerErr := readMarker(app)
		if baseErr != nil || markerErr != nil || !base || !qualified ||
			checkSnajpagentAuthBoundArchivedMembers(inv.ctx, record, roster, inv.AuthDirectory) != nil {
			return retainedInventoryUnsafe
		}
	}
	if _, duplicate := inv.cohorts[id]; duplicate {
		return retainedInventoryUnsafe
	}
	if inv.cohorts == nil {
		inv.cohorts = make(map[string]retainedTeamDrain)
	}
	inv.cohorts[id] = retainedTeamDrain{Record: record, Roster: roster}
	return nil
}

func (inv *retainedInventory) inspectLaunch(lead sessionlaunch.LeadCustody) error {
	spec := lead.Spec
	if spec.WorkspaceUID != uint32(os.Geteuid()) ||
		filepath.Dir(filepath.Dir(spec.InstanceDirectory)) != inv.HostStateRoot {
		return retainedInventoryUnsafe
	}
	controller, err := hostcontroller.New(inv.HostStateRoot, inv.HostHelper)
	if err != nil {
		return err
	}
	dir := filepath.Dir(spec.PackageRoot)
	if ok, err := inv.directory(inv.HostStateRoot, dir); err != nil || !ok {
		return retainedInventoryUnsafe
	}
	if err := inv.required(filepath.Join(dir, "launch.json"), true, 64<<10); err != nil {
		return err
	}
	if _, err := inv.remember(spec.PackageRoot); err != nil {
		return err
	}
	return controller.ValidateRequest(spec.Descriptor, lead.Host)
}

func (inv *retainedInventory) inspectLifecycle() error {
	directory := filepath.Join(inv.Workspace, "worktrees", ".locks")
	names, err := inv.list(inv.Workspace, directory)
	if err != nil {
		return err
	}
	other := []string{".archive-cleanup.json", ".services-cleanup.json", ".creation.json", ".start.json", ".fork.json",
		session.AgentTeamRegistration().MigrationJournalSuffix}
	for _, entry := range session.LifecycleJournals() {
		if entry.Name != "archive" {
			other = append(other, "."+entry.Name+".json")
		}
	}
	ordinaryProgress := map[string]bool{}
	for _, name := range names {
		path := filepath.Join(directory, name)
		slug, archive := strings.CutSuffix(name, ".archive.json")
		if !archive {
			for _, suffix := range other {
				slug, matches := strings.CutSuffix(name, suffix)
				if !matches {
					continue
				}
				if !session.ValidSlug(slug) || inv.required(path, true, 1<<20) != nil {
					return retainedInventoryUnsafe
				}
				fact := inv.fact(slug)
				fact.otherLifecycle = true
				fact.archiveCleanup = suffix == ".archive-cleanup.json" || fact.archiveCleanup
				if suffix == ".delete.json" || suffix == ".revive.json" || suffix == ".services-cleanup.json" {
					ordinaryProgress[slug] = true
				}
				break
			}
			continue
		}
		if !session.ValidSlug(slug) || inv.required(path, true, session.MaxManagedCohortLifecycleBytes) != nil {
			return retainedInventoryUnsafe
		}
		file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		data, err := readSnajpagentPrivateRecord(file, session.MaxManagedCohortLifecycleBytes)
		file.Close()
		if err != nil {
			return retainedInventoryUnsafe
		}
		if len(data) > 64<<10 {
			var journal struct {
				Workspace, Slug, Phase string
			}
			if session.ValidateLargeManagedArchive(data) != nil || json.Unmarshal(data, &journal) != nil ||
				journal.Workspace != inv.Workspace || journal.Slug != slug || !session.ValidLifecyclePhase("archive", journal.Phase) {
				return retainedInventoryUnsafe
			}
			inv.fact(slug).archive = true
			continue
		}
		var fields map[string]json.RawMessage
		var schema int
		if decodeCreationJSON(data, &fields) != nil || json.Unmarshal(fields["schema"], &schema) != nil {
			return retainedInventoryUnsafe
		}
		fact := inv.fact(slug)
		if schema == 6 {
			fact.archive = true
		} else if schema < 1 || schema > 5 || fields["snajpagent_stop_target"] != nil || fields["snajpagent_drained"] != nil {
			return retainedInventoryUnsafe
		} else {
			fact.otherLifecycle = true
			ordinaryProgress[slug] = true
		}
	}
	for slug := range ordinaryProgress {
		if inv.fact(slug).archive {
			return retainedInventoryUnsafe
		}
		if progress, err := session.PendingLifecycleProgress(inv.Workspace, slug); err != nil || progress == nil {
			return retainedInventoryUnsafe
		}
	}
	return nil
}

func (inv *retainedInventory) inspectStops() error {
	root := inv.namespace("snajpagent-stop")
	slugs, err := inv.list(inv.UserStateRoot, root)
	if err != nil {
		return err
	}
	store := stop.Store{Root: inv.UserStateRoot}
	retired := make(map[string]SnajpagentArchiveSample, len(inv.retired))
	for _, sample := range inv.retired {
		path, err := store.RetiredDirectory(archiveCommunicationRef(sample))
		if err != nil {
			return retainedInventoryUnsafe
		}
		retired[path] = sample
	}
	for _, slug := range slugs {
		if !session.ValidSlug(slug) {
			return retainedInventoryUnsafe
		}
		directory := filepath.Join(root, slug)
		names, err := inv.list(inv.UserStateRoot, directory)
		if err != nil {
			return err
		}
		if len(names) == 0 {
			continue
		}
		fact := inv.facts[slug]

		var current stop.Intent
		var ref agentbackend.ConversationRef
		var proof sessionlaunch.WriterContinuity
		var activePath, retiredPath string
		if fact != nil && fact.record != nil && fact.lead != nil && fact.lead.Binding.Revision >= 3 {
			lead := fact.lead
			if fact.current != nil {
				lead = fact.current
			}
			ref = agentbackend.ConversationRef{Session: retainedSnajpagentCreationRef(*fact.record).Session,
				Backend: snajpagentNewBackend, Member: "lead", Incarnation: lead.Spec.LeadIncarnation, NativeID: lead.Owner.SessionID}
			scope := SnajpagentReceiptScope{Workspace: inv.Workspace, WorkspaceName: inv.WorkspaceName,
				UserStateRoot: inv.UserStateRoot, Slug: slug}
			if archived, ok := inv.issuers[lead.Spec.Descriptor.InstanceID]; ok {
				proof = archived.proof
			} else {
				reader := inv.continuityController(scope)
				proof, err = reader.ReadWriterContinuity(inv.ctx, *lead, nil)
				if err != nil {
					return retainedInventoryUnsafe
				}
			}
			retiredPath, err = store.RetiredDirectory(ref)
			if err != nil {
				return retainedInventoryUnsafe
			}
			activePath = filepath.Join(directory, planDigest(ref.Session.Incarnation+"/"+ref.Incarnation)+".json")
			current, err = store.Load(ref)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return retainedInventoryUnsafe
			}
			if err == nil {
				retained, err := store.ReadCurrent(current.Target)
				if err != nil || retained != current || !archiveStopIssuer(proof, ref, current) {
					return retainedInventoryUnsafe
				}
				if sample, exists := inv.drains[lead.Spec.Descriptor.InstanceID]; exists {
					if _, err := readArchivedSnajpagentStop(inv.ctx, inv.UserStateRoot, ref, sample.Journal, proof,
						func(ctx context.Context) error { return ctx.Err() }); err != nil {
						return retainedInventoryUnsafe
					}
				}
				inv.phases["stop-retained"] = true
			}
		}
		for _, name := range names {
			path := filepath.Join(directory, name)
			switch {
			case path == activePath:
				intent, err := store.LoadRetainedEntry(ref, name)
				if err != nil || intent != current || inv.required(path, true, 16<<10) != nil {
					return retainedInventoryUnsafe
				}
			case path == retiredPath:
				if current == (stop.Intent{}) || inv.inspectStopAliases(store, path, ref, proof, current.Initial) != nil {
					return retainedInventoryUnsafe
				}
			default:
				sample, ok := retired[path]
				if !ok {
					return retainedInventoryUnsafe
				}
				issuer := inv.issuers[sample.Target.Invocation.InstanceID].proof
				through := stop.Bound{Sequence: sample.Journal.Sequence, End: sample.Journal.End, SHA256: sample.Journal.SHA256}
				if inv.inspectStopAliases(store, path, archiveCommunicationRef(sample), issuer, through) != nil {
					return retainedInventoryUnsafe
				}
			}
		}
	}
	return nil
}

func archiveStopIssuer(proof sessionlaunch.WriterContinuity, ref agentbackend.ConversationRef, intent stop.Intent) bool {
	issuer, ok := proof.Issuer(intent.Target.Owner)
	if !ok || intent.Target != archiveStopTarget(ref, issuer.Owner) ||
		!issuer.ContainsFrontier(sessionview.DirectWatermark(intent.Initial)) {
		return false
	}
	return issuer.Outgoing == nil || issuer.Contains(intent.FinalIdle.Sequence, 0) &&
		issuer.ContainsFrontier(sessionview.DirectWatermark(intent.FinalIdle))
}

func (inv *retainedInventory) inspectStopAliases(store stop.Store, path string, ref agentbackend.ConversationRef,
	proof sessionlaunch.WriterContinuity, bound stop.Bound,
) error {
	aliases, err := inv.list(inv.UserStateRoot, path)
	if err != nil || len(aliases) == 0 || len(aliases)%3 != 0 {
		return retainedInventoryUnsafe
	}
	for _, alias := range aliases {
		if inv.required(filepath.Join(path, alias), true, 16<<10) != nil {
			return retainedInventoryUnsafe
		}
		intent, err := store.LoadRetiredEntry(ref, alias)
		if err != nil || !archiveStopIssuer(proof, ref, intent) ||
			intent.FinalIdle.Sequence >= bound.Sequence || intent.FinalIdle.End >= bound.End {
			return retainedInventoryUnsafe
		}
	}
	return nil
}

func (inv *retainedInventory) inspectProviders() error {
	store := primaryselection.Store{Root: inv.UserStateRoot}
	directory := store.RetainedDirectory(inv.Workspace)
	names, err := inv.list(inv.UserStateRoot, directory)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := inv.required(filepath.Join(directory, name), true, 64<<10); err != nil {
			return err
		}
		scope, origin, terminal, err := store.InspectRetained(inv.ctx, inv.Workspace, name)
		fact := inv.facts[scope.Session.Slug]
		if err != nil || fact == nil || fact.record == nil || fact.lead == nil || fact.tracking == nil ||
			fact.tracking.Creation.State != "ready" ||
			scope.DeletionEpoch != fact.record.DeletionHistorySHA256 || scope.ReceiptSHA256 != planDigest(string(fact.raw)) ||
			!origin.MatchesRetained(scope, *fact.lead) {
			return retainedInventoryUnsafe
		}
		phase := "provider-pending"
		if terminal {
			phase = "provider-terminal"
		}
		inv.phases[phase] = true
	}
	return nil
}
