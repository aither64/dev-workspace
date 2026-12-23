//go:build linux

package primaryselection

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"golang.org/x/sys/unix"
)

const (
	maxRecord    = 64 << 10
	namespace    = "snajpagent-provider-operations"
	maxProfiles  = 16
	maxModelRows = 256
	maxEfforts   = 16
)

var (
	errEvidence = errors.New("managed selection evidence is incomplete or conflicting")
	uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	hex32       = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hex64       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Store uses the caller's exact registered workspace and per-slug lock.
type Store struct {
	Root string
	// Managed opts this client into the provisioned v2 selection store. A nil
	// value preserves the original per-operation file store.
	Managed *ManagedStorage

	syncDir          func(string) error // Simulate uncertain legacy publication in tests.
	reserveManaged   func(context.Context, *inputdelivery.ManagedStore, inputdelivery.ManagedSelectionRecord, inputdelivery.ManagedSelectionValidator) (bool, error)
	finishManaged    func(context.Context, *inputdelivery.ManagedStore, inputdelivery.ManagedSelectionRecord, []byte, inputdelivery.ManagedSelectionValidator) (bool, error)
	closeManaged     func(context.Context, *inputdelivery.ManagedStore) error
	afterManagedOpen func()
}

// ManagedStorage identifies the already-provisioned registered workspace.
// Provisioning remains a separate offline operation.
type ManagedStorage struct {
	WorkspaceName string
}

// operationStore is opened only while one operation admission owns its
// transition and runtime locks. Managed handles must be closed before those
// locks are released; legacy callers retain their original file behavior.
type operationStore struct {
	legacy  Store
	managed *inputdelivery.ManagedStore
	paired  bool
}

// Origin is the private identity of the originally admitted invocation.
// It contains no configuration or credential material.
type Origin struct {
	Package    string
	Invocation hostcontroller.InvocationRef
	MainPID    int
	Supervisor supervisor.WorkerHostRef
	Worker     supervisor.WorkerRequestRef
	Owner      ownerlaunch.Owner
}

type record struct {
	Schema            int                              `json:"schema"`
	Scope             Scope                            `json:"scope"`
	Origin            Origin                           `json:"origin"`
	Requested         backend.WorkerProviderChange     `json:"requested"`
	Observed          sessionview.PrimarySettings      `json:"observed"`
	Original          Source                           `json:"original_source"`
	Selected          Source                           `json:"selected_source"`
	OriginalChoice    string                           `json:"original_choice"`
	AuthorityRevision string                           `json:"authority_revision"`
	CatalogRevision   string                           `json:"catalog_revision"`
	Choices           []backend.ProviderChoice         `json:"choices"`
	Request           sessionview.SelectPrimaryRequest `json:"native_request"`
	Terminal          *terminal                        `json:"terminal,omitempty"`
}

type terminal struct {
	State   string                            `json:"state"`
	Reason  string                            `json:"reason,omitempty"`
	Proof   *sessionview.SelectPrimaryReceipt `json:"proof,omitempty"`
	Applied *backend.WorkerProviderState      `json:"applied,omitempty"`
}

func (r record) result() backend.WorkerProviderOperation {
	out := backend.WorkerProviderOperation{OperationID: r.Requested.OperationID,
		Requested: r.Requested, State: "recovery_required", Reason: "selection_unresolved"}
	if r.Terminal != nil {
		out.State, out.Reason, out.Applied = r.Terminal.State, r.Terminal.Reason, r.Terminal.Applied
	}
	return out
}

func project(scope Scope, origin Origin, authority, catalog, revision, provider string,
	tuple sessionview.PrimarySettings, choices []backend.ProviderChoice,
) backend.WorkerProviderState {
	data, _ := json.Marshal(struct {
		Scope                                  Scope
		Origin                                 Origin
		Authority, Catalog, Revision, Provider string
		Tuple                                  sessionview.PrimarySettings
		Choices                                []backend.ProviderChoice
	}{scope, origin, authority, catalog, revision, provider, tuple, choices})
	digest := sha256.Sum256(data)
	return backend.WorkerProviderState{Revision: hex.EncodeToString(digest[:]),
		ProviderID: provider, Model: tuple.Model, ReasoningEffort: tuple.Effort, Choices: slices.Clone(choices)}
}

func scalar(value string, max int) bool {
	return value != "" && len(value) <= max && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func absolute(path string) bool {
	return scalar(path, 4096) && filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func (s Scope) valid() bool {
	return absolute(s.Session.Workspace) && session.ValidSlug(s.Session.Slug) && hex64.MatchString(s.Session.Incarnation) &&
		hex64.MatchString(s.DeletionEpoch) && hex64.MatchString(s.ReceiptID) && hex64.MatchString(s.ReceiptSHA256) &&
		hex64.MatchString(s.LeadIncarnation) && hex32.MatchString(s.NativeSessionID) && s.BindingRevision == 3
}

func (o Origin) valid(s Scope) bool {
	h, v, worker, owner := o.Invocation, o.Supervisor, o.Worker, o.Owner
	start, err := strconv.ParseUint(v.PIDStart, 10, 64)
	return absolute(o.Package) && absolute(h.ControlGroup) && o.MainPID > 0 &&
		uuidPattern.MatchString(h.InstanceID) && uuidPattern.MatchString(h.RequestID) && hex64.MatchString(h.Digest) &&
		uuidPattern.MatchString(h.BootID) && hex32.MatchString(h.InvocationID) && strings.Trim(h.InvocationID, "0") != "" &&
		v.InstanceID == h.InstanceID && v.RequestID == h.RequestID && v.Digest == h.Digest &&
		v.BootID == h.BootID && v.InvocationID == h.InvocationID && v.PID == o.MainPID && err == nil && start > 0 &&
		strconv.FormatUint(start, 10) == v.PIDStart && worker.Member == "lead" && uuidPattern.MatchString(worker.RequestID) &&
		hex64.MatchString(worker.Digest) && owner.BootID == h.BootID && owner.PID > 0 && owner.StartTicks > 0 &&
		owner.SessionID == s.NativeSessionID && hex32.MatchString(owner.InstanceID)
}

func validChange(change backend.WorkerProviderChange) bool {
	if !uuidPattern.MatchString(change.OperationID) || !scalar(change.ExpectedRevision, 256) ||
		change.Inherit == (change.ProviderID != nil) {
		return false
	}
	for _, field := range []*string{change.ProviderID, change.Model, change.ReasoningEffort} {
		if field != nil && !scalar(*field, 256) {
			return false
		}
	}
	return true
}

func (s Source) valid() bool {
	return scalar(s.Provider, 63) && hex64.MatchString(s.EndpointSHA256) && scalar(s.Protocol, 63)
}

func validTuple(s sessionview.PrimarySettings) bool {
	return scalar(s.Provider, 63) && scalar(s.Model, 255) && scalar(s.Effort, 63)
}

func validChoices(choices []backend.ProviderChoice) bool {
	if len(choices) == 0 || len(choices) > maxProfiles {
		return false
	}
	seen := make(map[string]bool, len(choices))
	for _, choice := range choices {
		if !scalar(choice.ID, 256) || !scalar(choice.Label, 256) || seen[choice.ID] {
			return false
		}
		seen[choice.ID] = true
	}
	return true
}

func (c Catalog) valid() bool {
	return hex64.MatchString(c.SettingsRevision) && c.staticValid()
}

func (c Catalog) staticValid() bool {
	if !scalar(c.AuthorityRevision, 256) || !scalar(c.Revision, 256) ||
		len(c.Profiles) == 0 || len(c.Profiles) > maxProfiles || len(c.Loaded) == 0 || len(c.Loaded) > maxModelRows {
		return false
	}
	type modelKey struct {
		source Source
		model  string
	}
	seenRows := make(map[modelKey]bool, len(c.Loaded))
	loadedSources := make(map[string]Source)
	for _, row := range c.Loaded {
		prior, found := loadedSources[row.Source.Provider]
		key := modelKey{row.Source, row.Model}
		if !row.Source.valid() || found && prior != row.Source || !scalar(row.Model, 255) ||
			seenRows[key] || !validEfforts(row.Efforts) {
			return false
		}
		loadedSources[row.Source.Provider], seenRows[key] = row.Source, true
	}
	choices := make([]backend.ProviderChoice, 0, len(c.Profiles))
	providers := make(map[string]bool, len(c.Profiles))
	for _, profile := range c.Profiles {
		if !profile.Source.valid() || providers[profile.Source.Provider] ||
			len(profile.Models) == 0 || len(profile.Models) > maxModelRows {
			return false
		}
		providers[profile.Source.Provider] = true
		choices = append(choices, profile.Choice)
		models := make(map[string]bool, len(profile.Models))
		for _, model := range profile.Models {
			if !scalar(model.ID, 256) || !scalar(model.Model, 255) || models[model.Model] ||
				len(model.SupportedReasoningEfforts) > maxEfforts {
				return false
			}
			efforts := make([]string, 0, len(model.SupportedReasoningEfforts))
			for _, effort := range model.SupportedReasoningEfforts {
				efforts = append(efforts, effort.ReasoningEffort)
			}
			if !validEfforts(efforts) {
				return false
			}
			models[model.Model] = true
		}
	}
	return validChoices(choices)
}

func validEfforts(efforts []string) bool {
	if len(efforts) == 0 || len(efforts) > maxEfforts {
		return false
	}
	for i, effort := range efforts {
		if !scalar(effort, 63) || slices.Contains(efforts[:i], effort) {
			return false
		}
	}
	return true
}

func (r record) valid() bool {
	if r.Schema != 1 || !r.Scope.valid() || !r.Origin.valid(r.Scope) || !validChange(r.Requested) ||
		r.Requested.ProviderID == nil || !hex64.MatchString(r.Requested.ExpectedRevision) ||
		!validTuple(r.Observed) || !r.Original.valid() || r.Original.Provider != r.Observed.Provider ||
		!r.Selected.valid() || !validTuple(r.Request.Target) || !hex32.MatchString(r.Request.RequestID) ||
		r.Request.RequestID == strings.ReplaceAll(r.Requested.OperationID, "-", "") ||
		r.Request.Owner.SessionID != r.Origin.Owner.SessionID || r.Request.Owner.InstanceID != r.Origin.Owner.InstanceID ||
		!hex64.MatchString(r.Request.ExpectedSettingsRevision) || !scalar(r.AuthorityRevision, 256) ||
		!scalar(r.CatalogRevision, 256) || !validChoices(r.Choices) {
		return false
	}
	for _, id := range []string{r.OriginalChoice, *r.Requested.ProviderID} {
		if !slices.ContainsFunc(r.Choices, func(choice backend.ProviderChoice) bool { return choice.ID == id }) {
			return false
		}
	}
	target := r.Observed
	target.Provider = r.Selected.Provider
	if r.Requested.Model != nil {
		target.Model = *r.Requested.Model
	}
	if r.Requested.ReasoningEffort != nil {
		target.Effort = *r.Requested.ReasoningEffort
	}
	before := project(r.Scope, r.Origin, r.AuthorityRevision, r.CatalogRevision,
		r.Request.ExpectedSettingsRevision, r.OriginalChoice, r.Observed, r.Choices)
	return r.Request.Target == target && before.Revision == r.Requested.ExpectedRevision &&
		(r.OriginalChoice == *r.Requested.ProviderID) == (r.Original == r.Selected) &&
		(r.Terminal == nil || r.validTerminal())
}

func (r record) validTerminal() bool {
	t, p := r.Terminal, r.Terminal.Proof
	switch t.State {
	case "failed":
		if t.Applied != nil {
			return false
		}
		if t.Reason == "selection_not_entered" {
			return p == nil
		}
		return t.Reason == "native_rejected" && p != nil &&
			*p == (sessionview.SelectPrimaryReceipt{Request: r.Request, Status: sessionview.Rejected})
	case "completed":
		if t.Reason != "" || t.Applied == nil || p == nil || p.Request != r.Request || p.Status != sessionview.Committed ||
			p.Applied != r.Request.Target || !hex64.MatchString(p.SettingsRevision) || p.Detail != "" ||
			p.Boundary.Sequence == 0 || p.Boundary.End == 0 || p.Boundary.Sequence > math.MaxInt64 ||
			p.Boundary.End > math.MaxInt64 || !hex64.MatchString(p.Boundary.SHA256) ||
			p.Changed != (p.Applied != r.Observed) {
			return false
		}
		if p.Changed {
			if p.Sequence == 0 || p.Sequence > p.Boundary.Sequence || p.Event != "model_selection_changed" ||
				p.SettingsRevision == r.Request.ExpectedSettingsRevision {
				return false
			}
		} else if p.Sequence != 0 || p.Event != "" || p.SettingsRevision != r.Request.ExpectedSettingsRevision {
			return false
		}
		applied := project(r.Scope, r.Origin, r.AuthorityRevision, r.CatalogRevision,
			p.SettingsRevision, *r.Requested.ProviderID, p.Applied, r.Choices)
		return reflect.DeepEqual(*t.Applied, applied)
	default:
		return false
	}
}

func managedSelectionProjection(value record) (inputdelivery.ManagedSelectionRecord, error) {
	if !value.valid() {
		return inputdelivery.ManagedSelectionRecord{}, errEvidence
	}
	issued := value
	issued.Terminal = nil
	issuedBytes, err := json.Marshal(issued)
	if err != nil {
		return inputdelivery.ManagedSelectionRecord{}, errEvidence
	}
	var proof []byte
	if value.Terminal != nil {
		proof, err = json.Marshal(value.Terminal)
		if err != nil {
			return inputdelivery.ManagedSelectionRecord{}, errEvidence
		}
	}
	if len(issuedBytes) == 0 || len(issuedBytes)+len(proof) > maxRecord {
		return inputdelivery.ManagedSelectionRecord{}, errEvidence
	}
	return inputdelivery.ManagedSelectionRecord{
		Key: inputdelivery.ManagedKey{
			Kind:         inputdelivery.ManagedSelection,
			Session:      value.Scope.Session,
			Member:       "lead",
			Conversation: value.Scope.LeadIncarnation,
			ExternalID:   value.Requested.OperationID,
		},
		Claim: inputdelivery.ManagedClaim{
			SessionID:  value.Request.Owner.SessionID,
			InstanceID: value.Request.Owner.InstanceID,
			RequestID:  value.Request.RequestID,
		},
		Issued: issuedBytes,
		Proof:  proof,
	}, nil
}

func decodeManagedSelection(value inputdelivery.ManagedSelectionRecord) (record, error) {
	if len(value.Issued) == 0 || len(value.Issued)+len(value.Proof) > maxRecord {
		return record{}, errEvidence
	}
	var issued record
	if json.Unmarshal(value.Issued, &issued) != nil || issued.Terminal != nil {
		return record{}, errEvidence
	}
	canonical, err := json.Marshal(issued)
	if err != nil || !bytes.Equal(canonical, value.Issued) {
		return record{}, errEvidence
	}
	if value.Proof != nil {
		var proof terminal
		if len(value.Proof) == 0 || json.Unmarshal(value.Proof, &proof) != nil {
			return record{}, errEvidence
		}
		canonical, err = json.Marshal(proof)
		if err != nil || !bytes.Equal(canonical, value.Proof) {
			return record{}, errEvidence
		}
		issued.Terminal = &proof
	}
	if !issued.valid() {
		return record{}, errEvidence
	}
	want, err := managedSelectionProjection(issued)
	if err != nil || want.Key != value.Key || want.Claim != value.Claim ||
		!bytes.Equal(want.Issued, value.Issued) ||
		(want.Proof == nil) != (value.Proof == nil) || !bytes.Equal(want.Proof, value.Proof) {
		return record{}, errEvidence
	}
	return issued, nil
}

func validateManagedSelection(value inputdelivery.ManagedSelectionRecord) error {
	_, err := decodeManagedSelection(value)
	return err
}

func unconditionalStoreGate(_ context.Context, run func() error) error {
	return run()
}

func (s Store) open(ctx context.Context, scope Scope) (*operationStore, error) {
	opened := &operationStore{legacy: s}
	if s.Managed == nil {
		return opened, nil
	}
	managed, err := inputdelivery.OpenProvisionedManaged(ctx, s.Root, inputdelivery.ManagedProvisionScope{
		WorkspaceName: s.Managed.WorkspaceName,
		Workspace:     scope.Session.Workspace,
		StoreVersion:  2,
	}, unconditionalStoreGate)
	if err != nil {
		return nil, err
	}
	if s.afterManagedOpen != nil {
		s.afterManagedOpen()
	}
	opened.managed, opened.paired = managed, true
	return opened, nil
}

func (s *operationStore) Close(ctx context.Context) error {
	if s == nil || s.managed == nil {
		return nil
	}
	managed := s.managed
	s.managed = nil
	if s.legacy.closeManaged != nil {
		return s.legacy.closeManaged(ctx, managed)
	}
	return managed.Close(ctx)
}

func (s *operationStore) load(ctx context.Context, workspace, uuid string) (record, error) {
	if !s.paired {
		return s.legacy.load(workspace, uuid)
	}
	value, err := s.managed.LoadSelection(ctx, uuid, validateManagedSelection)
	if errors.Is(err, inputdelivery.ErrNotFound) {
		return record{}, os.ErrNotExist
	}
	if err != nil {
		return record{}, err
	}
	return decodeManagedSelection(value)
}

func (s *operationStore) confirm(ctx context.Context, value record) error {
	if !s.paired {
		return s.legacy.confirm(value)
	}
	loaded, err := s.load(ctx, value.Scope.Session.Workspace, value.Requested.OperationID)
	if err != nil || !reflect.DeepEqual(loaded, value) {
		if err != nil {
			return err
		}
		return errEvidence
	}
	return nil
}

func (s *operationStore) save(ctx context.Context, before *record, next record) (bool, error) {
	if !s.paired {
		if err := s.legacy.save(before, next); err != nil {
			return false, err
		}
		return true, nil
	}
	projection, err := managedSelectionProjection(next)
	if err != nil {
		return false, err
	}
	if before == nil {
		if next.Terminal != nil {
			return false, errEvidence
		}
		if s.legacy.reserveManaged != nil {
			return s.legacy.reserveManaged(ctx, s.managed, projection, validateManagedSelection)
		}
		return s.managed.ReserveSelection(ctx, projection, validateManagedSelection)
	}
	issued, err := managedSelectionProjection(*before)
	if err != nil || before.Terminal != nil || next.Terminal == nil || projection.Proof == nil {
		return false, errEvidence
	}
	nextIssued := projection
	nextIssued.Proof = nil
	if issued.Key != nextIssued.Key || issued.Claim != nextIssued.Claim || !bytes.Equal(issued.Issued, nextIssued.Issued) {
		return false, errEvidence
	}
	if s.legacy.finishManaged != nil {
		return s.legacy.finishManaged(ctx, s.managed, issued, projection.Proof, validateManagedSelection)
	}
	return s.managed.FinishSelection(ctx, issued, projection.Proof, validateManagedSelection)
}

func (s Store) path(workspace, uuid string) (string, error) {
	if s.Managed != nil || !absolute(s.Root) || !absolute(workspace) || !uuidPattern.MatchString(uuid) {
		return "", errEvidence
	}
	return filepath.Join(userstate.WorkspaceDirectory(s.Root, namespace, workspace), uuid+".json"), nil
}

func (s Store) load(workspace, uuid string) (record, error) {
	path, err := s.path(workspace, uuid)
	if err != nil {
		return record{}, err
	}
	dir := filepath.Dir(path)
	for _, dir := range []string{filepath.Dir(dir), dir} {
		if err := privateDirectory(dir); err != nil {
			return record{}, err
		}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return record{}, err
	}
	defer f.Close()
	var info unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &info); err != nil {
		return record{}, err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0o777 != 0600 || info.Uid != uint32(os.Geteuid()) || info.Size > maxRecord {
		return record{}, errEvidence
	}
	data, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
	if err != nil {
		return record{}, err
	}
	var value record
	if len(data) > maxRecord || json.Unmarshal(data, &value) != nil ||
		value.Scope.Session.Workspace != workspace || value.Requested.OperationID != uuid || !value.valid() {
		return record{}, errEvidence
	}
	canonical, err := json.Marshal(value)
	if err != nil || !bytes.Equal(data, canonical) {
		return record{}, errEvidence
	}
	return value, nil
}

func (s Store) confirm(value record) error {
	path, err := s.path(value.Scope.Session.Workspace, value.Requested.OperationID)
	if err != nil {
		return err
	}
	return s.sync(filepath.Dir(path))
}

func (s Store) save(before *record, next record) error {
	if !next.valid() {
		return errEvidence
	}
	path, err := s.path(next.Scope.Session.Workspace, next.Requested.OperationID)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if before == nil {
		if next.Terminal != nil {
			return errEvidence
		}
		for _, name := range []string{filepath.Dir(dir), dir} {
			if err := os.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			if err := privateDirectory(name); err != nil {
				return err
			}
			if err := s.sync(filepath.Dir(name)); err != nil {
				return err
			}
		}
	} else {
		issued := next
		issued.Terminal = nil
		prior, err := s.load(next.Scope.Session.Workspace, next.Requested.OperationID)
		if err != nil || before.Terminal != nil || next.Terminal == nil ||
			!reflect.DeepEqual(prior, *before) || !reflect.DeepEqual(issued, *before) {
			return errEvidence
		}
	}
	data, err := json.Marshal(next)
	if err != nil || len(data) > maxRecord {
		return errEvidence
	}
	f, err := os.CreateTemp(dir, ".selection-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if before == nil {
		if err := os.Link(f.Name(), path); err != nil {
			return err
		}
		err = os.Remove(f.Name())
	} else {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	return s.sync(dir)
}

func (s Store) sync(path string) error {
	if s.syncDir != nil {
		return s.syncDir(path)
	}
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func privateDirectory(path string) error {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0o777 != 0700 || stat.Uid != uint32(os.Geteuid()) {
		return errEvidence
	}
	return nil
}
