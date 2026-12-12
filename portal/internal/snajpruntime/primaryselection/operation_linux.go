//go:build linux

// Package primaryselection owns one private provider choice operation for an
// admitted original ready lead. Workspace dispatch and catalog authority are
// supplied by the embedding application.
package primaryselection

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

type Access string

const (
	ReadSelection Access = "read"
	ReadModels    Access = "models"
	Change        Access = "change"
	ReadOperation Access = "operation"
)

// Scope identifies the admitted original lead independently of its liveness.
// The opener verifies tracking, binding and the original accepted receipt.
type Scope struct {
	Session         agentbackend.SessionRef
	DeletionEpoch   string
	ReceiptID       string
	ReceiptSHA256   string
	LeadIncarnation string
	NativeSessionID string
	BindingRevision uint64
}

// LiveLead combines original ready custody with independently current host,
// supervisor and worker observations, obtained without launching anything.
type LiveLead struct {
	Custody    sessionlaunch.LeadCustody
	Host       hostcontroller.HostObservation
	Supervisor supervisor.Observation
	Worker     supervisor.WorkerWireReply
}

// Source is the exact native routing tuple with the private endpoint represented
// by an agreed digest. A provider ID alone cannot prove a loaded source.
type Source struct {
	Provider       string
	EndpointSHA256 string
	Protocol       string
}

type Profile struct {
	Choice backend.ProviderChoice
	Source Source
	Models []backend.Model
}

type LoadedModel struct {
	Source  Source
	Model   string
	Efforts []string
}

// Catalog is a caller-authorized snapshot of the host profiles and the exact
// owner's loaded rows. Both revisions cover their respective complete inputs.
type Catalog struct {
	AuthorityRevision string
	Revision          string
	Owner             ownerlaunch.Owner
	SettingsRevision  string
	Profiles          []Profile
	Loaded            []LoadedModel
}

// Admission holds transition SH then the exact slug's runtime EX. Check
// revalidates the registration, package, grant, scope and lifecycle/Stop holds
// at use. Live separately authorizes an original-owner observation or lookup,
// and Catalog only returns admitted source evidence. Check also keeps an opened
// catalog witness authorized through issue. All run under these locks. Reading
// saved terminal evidence does not require Live or Catalog.
// In the private pairing the caller takes transition EX from the outset for
// Change and supplies Preflight for the fresh native ID before the first save.
type Admission struct {
	Scope     Scope
	Check     func(context.Context) error
	Release   func()
	Live      func(context.Context) (LiveLead, error)
	Catalog   func(context.Context, ownerlaunch.Owner, sessionview.State) (Catalog, error)
	Preflight func(ctx context.Context, scope Scope, origin Origin, requestID string) error
}

type Client struct {
	Store Store
	Admit func(context.Context, backend.Identity, Access) (Admission, error)
}

var _ backend.WorkerProviderClient = Client{}

const operationTimeout = 30 * time.Second

func unavailable(err error) error {
	return &backend.WorkerProviderError{Code: "provider_unavailable", Err: err}
}

func disposition(code string) error { return &backend.WorkerProviderError{Code: code} }

func (c Client) admit(ctx context.Context, id backend.Identity, access Access) (Admission, error) {
	if c.Admit == nil || id.BackendID != "snajpagent" || id.ScopeKey == "" || ctx.Err() != nil {
		return Admission{}, unavailable(ctx.Err())
	}
	a, err := c.Admit(ctx, id, access)
	if err != nil {
		return Admission{}, unavailable(err)
	}
	if a.Release != nil && a.Check != nil && a.Scope.valid() && id.ConversationID == a.Scope.NativeSessionID &&
		id.Directory == filepath.Join(a.Scope.Session.Workspace, "work", a.Scope.Session.Slug) {
		if err = a.check(ctx); err == nil {
			return a, nil
		}
	}
	if a.Release != nil {
		a.Release()
	}
	return Admission{}, unavailable(err)
}

func (a Admission) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.Check(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

type connected struct {
	origin Origin
	client *sessionview.Client
	check  func(context.Context) error
}

func (a Admission) connect(ctx context.Context, generation string, expected *Origin, issue bool) (connected, error) {
	if a.Live == nil {
		return connected{}, errEvidence
	}
	live, err := a.Live(ctx)
	if err != nil {
		return connected{}, err
	}
	origin, err := originalLead(a.Scope, live)
	if err != nil || expected != nil && origin != *expected || generation != "" && generation != origin.Owner.InstanceID {
		return connected{}, errEvidence
	}
	dir := filepath.Join(live.Custody.Spec.InstanceDirectory, "members", "lead", "dotdir")
	executable := filepath.Join(origin.Package, "bin", "snajpagent")
	client, check, err := ownerlaunch.ConnectView(ctx, dir, executable, origin.Owner, origin.Invocation.ControlGroup)
	if err != nil {
		return connected{}, err
	}
	if !client.Supports(sessionview.SelectPrimaryCapability) ||
		(issue && !client.Supports("control")) ||
		((issue || expected != nil) && !client.Supports("receipts")) {
		_ = client.Close()
		return connected{}, sessionview.ErrUnsupported
	}
	return connected{origin: origin, client: client, check: check}, nil
}

func originalLead(scope Scope, live LiveLead) (Origin, error) {
	lead, host := live.Custody, live.Host
	spec, binding := lead.Spec, lead.Binding
	d := spec.Descriptor
	member := session.BackendConversation{Address: "lead", State: "ready", Incarnation: scope.LeadIncarnation, NativeID: scope.NativeSessionID}
	expectedWorker := supervisor.WorkerWireRequest{Version: supervisor.WorkerWireVersion,
		Operation: supervisor.WorkerWireInspect, Host: live.Supervisor.WorkerHost(), Worker: lead.Worker}
	receipt := live.Worker.Receipt
	if lead.Phase != sessionlaunch.InputProved || lead.Input.Status != sessionview.Committed ||
		lead.Input.RequestID != spec.InitialOperationID || !hex32.MatchString(spec.InitialOperationID) ||
		lead.Input.Event != "input_received" || lead.Input.Sequence == 0 ||
		d.Schema != 1 || d.BindingRevision != 1 || d.ReplacesRequestID != "" ||
		d.Workspace != scope.Session.Workspace || d.Slug != scope.Session.Slug || d.Incarnation != scope.Session.Incarnation ||
		spec.LeadIncarnation != scope.LeadIncarnation || spec.ReceiptID != scope.ReceiptID ||
		spec.WorkspaceUID != uint32(os.Geteuid()) || !absolute(spec.InstanceDirectory) ||
		filepath.Base(spec.InstanceDirectory) != d.InstanceID ||
		binding.Schema != 1 || binding.Backend != "snajpagent" || binding.BackendContract != 1 ||
		binding.Workspace != d.Workspace || binding.Slug != d.Slug || binding.SessionIncarnation != d.Incarnation ||
		binding.CreationReceiptID != spec.ReceiptID || binding.Revision != scope.BindingRevision || binding.State != "ready" ||
		len(binding.Conversations) != 1 || binding.Conversations[0] != member ||
		host.Outcome != hostcontroller.Running || host.RequestRef != lead.Host || host.InvocationRef != lead.Running.InvocationRef ||
		host.MainPID != lead.Running.MainPID || live.Supervisor != lead.Supervisor || live.Supervisor.Descriptor != d ||
		live.Supervisor.Version != 1 || live.Supervisor.ControlGroup != host.ControlGroup ||
		lead.Worker.RequestID != spec.Worker.ID || live.Worker.Request != expectedWorker ||
		live.Worker.Outcome != supervisor.WorkerFound || receipt == nil || receipt.State != supervisor.WorkerReady ||
		receipt.RequestID != lead.Worker.RequestID || receipt.Owner != lead.Owner || receipt.PreviousOwner != (ownerlaunch.Owner{}) {
		return Origin{}, errEvidence
	}
	origin := Origin{Package: d.AppStorePath, Invocation: host.InvocationRef, MainPID: host.MainPID,
		Supervisor: live.Supervisor.WorkerHost(), Worker: lead.Worker, Owner: lead.Owner}
	if !origin.valid(scope) || origin.Invocation.InstanceID != d.InstanceID || origin.Invocation.RequestID != d.RequestID {
		return Origin{}, errEvidence
	}
	return origin, nil
}

type selection struct {
	connected
	native         sessionview.State
	catalog        Catalog
	currentProfile Profile
	choices        []backend.ProviderChoice
}

func (a Admission) observe(ctx context.Context, id backend.Identity, issue bool) (selection, error) {
	if a.Catalog == nil {
		return selection{}, errEvidence
	}
	view, err := a.connect(ctx, id.Generation, nil, issue)
	if err != nil {
		return selection{}, err
	}
	result, err := a.catalog(ctx, view)
	if err != nil {
		_ = view.client.Close()
	}
	return result, err
}

func (a Admission) catalog(ctx context.Context, view connected) (selection, error) {
	if err := a.check(ctx); err != nil {
		return selection{}, err
	}
	if err := view.check(ctx); err != nil {
		return selection{}, err
	}
	state, err := view.client.NextState(ctx)
	if err != nil {
		return selection{}, err
	}
	catalog, err := a.Catalog(ctx, view.origin.Owner, state)
	if err != nil {
		return selection{}, err
	}
	if catalog.Owner != view.origin.Owner || catalog.SettingsRevision != state.SettingsRevision || !catalog.valid() {
		return selection{}, errEvidence
	}
	result := selection{connected: view, native: state, catalog: catalog}
	for _, profile := range catalog.Profiles {
		if len(catalog.models(profile)) == 0 {
			continue
		}
		result.choices = append(result.choices, profile.Choice)
		if profile.Source.Provider == state.Provider && catalog.permits(profile, state.Model, state.Effort) {
			result.currentProfile = profile
		}
	}
	if result.currentProfile.Choice.ID == "" {
		return selection{}, errEvidence
	}
	if err := a.check(ctx); err != nil {
		return selection{}, err
	}
	return result, view.check(ctx)
}

func (c Catalog) models(profile Profile) []backend.Model {
	byModel := make(map[string][]string)
	for _, row := range c.Loaded {
		if row.Source == profile.Source {
			byModel[row.Model] = row.Efforts
		}
	}
	models := make([]backend.Model, 0, len(profile.Models))
	for _, model := range profile.Models {
		var efforts []backend.ReasoningEffortOption
		for _, option := range model.SupportedReasoningEfforts {
			if slices.Contains(byModel[model.Model], option.ReasoningEffort) {
				efforts = append(efforts, backend.ReasoningEffortOption{
					ReasoningEffort: option.ReasoningEffort, Description: option.Description,
				})
			}
		}
		if len(efforts) == 0 {
			continue
		}
		// The intersection authorizes explicit choices, not host defaults or
		// any access programs advertised by the host catalog.
		models = append(models, backend.Model{ID: model.ID, Model: model.Model, DisplayName: model.DisplayName,
			Description: model.Description, SupportedReasoningEfforts: efforts})
	}
	return models
}

func (c Catalog) permits(profile Profile, model, effort string) bool {
	for _, choice := range c.models(profile) {
		if choice.Model == model {
			return slices.ContainsFunc(choice.SupportedReasoningEfforts,
				func(option backend.ReasoningEffortOption) bool { return option.ReasoningEffort == effort })
		}
	}
	return false
}

func (s selection) snapshot(scope Scope) backend.WorkerProviderState {
	return project(scope, s.origin, s.catalog.AuthorityRevision, s.catalog.Revision,
		s.native.SettingsRevision, s.currentProfile.Choice.ID, s.tuple(), s.choices)
}

func (s selection) tuple() sessionview.PrimarySettings {
	return sessionview.PrimarySettings{Provider: s.native.Provider, Model: s.native.Model, Effort: s.native.Effort}
}

func (c Client) ReadWorkerProvider(ctx context.Context, id backend.Identity) (backend.WorkerProviderState, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	a, err := c.admit(ctx, id, ReadSelection)
	if err != nil {
		return backend.WorkerProviderState{}, err
	}
	defer a.Release()
	s, err := a.observe(ctx, id, false)
	if err != nil {
		return backend.WorkerProviderState{}, unavailable(err)
	}
	defer s.client.Close()
	return s.snapshot(a.Scope), nil
}

func (c Client) WorkerProviderModels(ctx context.Context, id backend.Identity, provider string) ([]backend.Model, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	a, err := c.admit(ctx, id, ReadModels)
	if err != nil {
		return nil, err
	}
	defer a.Release()
	s, err := a.observe(ctx, id, false)
	if err != nil {
		return nil, unavailable(err)
	}
	defer s.client.Close()
	for _, profile := range s.catalog.Profiles {
		if profile.Choice.ID == provider && slices.Contains(s.choices, profile.Choice) {
			return s.catalog.models(profile), nil
		}
	}
	return nil, disposition("invalid_target")
}

func (c Client) ChangeWorkerProvider(ctx context.Context, id backend.Identity, change backend.WorkerProviderChange) (backend.WorkerProviderOperation, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if !validChange(change) {
		return backend.WorkerProviderOperation{}, disposition("invalid_target")
	}
	a, err := c.admit(ctx, id, Change)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	defer a.Release()
	saved, err := c.Store.load(a.Scope.Session.Workspace, change.OperationID)
	if !errors.Is(err, os.ErrNotExist) {
		return c.repeat(ctx, a, id, change, saved, err)
	}
	s, err := a.observe(ctx, id, true)
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	defer s.client.Close()
	if s.snapshot(a.Scope).Revision != change.ExpectedRevision {
		return backend.WorkerProviderOperation{}, disposition("stale_revision")
	}
	record, err := s.issue(a.Scope, change)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	if a.Preflight != nil {
		if err := a.Preflight(ctx, a.Scope, record.Origin, record.Request.RequestID); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
	}
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if err := s.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if err := c.Store.save(nil, record); err != nil {
		if errors.Is(err, os.ErrExist) {
			_ = s.client.Close()
			saved, err := c.Store.load(a.Scope.Session.Workspace, change.OperationID)
			return c.repeat(ctx, a, id, change, saved, err)
		}
		// A visible issue whose directory sync failed must never dispatch.
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	return c.dispatch(ctx, a, s.connected, record)
}

func (s selection) issue(scope Scope, change backend.WorkerProviderChange) (record, error) {
	if change.Inherit {
		return record{}, disposition("invalid_target")
	}
	index := slices.IndexFunc(s.catalog.Profiles, func(p Profile) bool { return p.Choice.ID == *change.ProviderID })
	if index == -1 {
		return record{}, disposition("invalid_target")
	}
	profile := s.catalog.Profiles[index]
	target := s.tuple()
	target.Provider = profile.Source.Provider
	if change.Model != nil {
		target.Model = *change.Model
	}
	if change.ReasoningEffort != nil {
		target.Effort = *change.ReasoningEffort
	}
	if !s.catalog.permits(profile, target.Model, target.Effort) {
		return record{}, disposition("invalid_target")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return record{}, unavailable(err)
	}
	return record{Schema: 1, Scope: scope, Origin: s.origin, Requested: change,
		Observed: s.tuple(), AuthorityRevision: s.catalog.AuthorityRevision, CatalogRevision: s.catalog.Revision,
		Original: s.currentProfile.Source, Selected: profile.Source, OriginalChoice: s.currentProfile.Choice.ID, Choices: s.choices,
		Request: sessionview.SelectPrimaryRequest{Owner: s.client.Identity(), RequestID: hex.EncodeToString(nonce[:]),
			ExpectedSettingsRevision: s.native.SettingsRevision, Target: target}}, nil
}

func (c Client) dispatch(ctx context.Context, a Admission, view connected, saved record) (backend.WorkerProviderOperation, error) {
	if err := a.check(ctx); err != nil {
		return c.finish(ctx, a, saved, terminal{State: "failed", Reason: "selection_not_entered"})
	}
	if err := view.check(ctx); err != nil {
		return c.finish(ctx, a, saved, terminal{State: "failed", Reason: "selection_not_entered"})
	}
	controller, err := view.client.AcquireController(ctx)
	if err != nil || a.check(ctx) != nil || view.check(ctx) != nil {
		return c.finish(ctx, a, saved, terminal{State: "failed", Reason: "selection_not_entered"})
	}
	receipt, err := view.client.SelectPrimary(ctx, controller, saved.Request)
	if err == nil && receipt.Status == sessionview.Pending {
		receipt, err = view.client.AwaitSelectPrimaryReceipt(ctx, saved.Request)
	}
	return c.resolve(ctx, a, view, saved, receipt, err)
}

func (c Client) ReadWorkerProviderOperation(ctx context.Context, id backend.Identity, uuid string) (backend.WorkerProviderOperation, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	a, err := c.admit(ctx, id, ReadOperation)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	defer a.Release()
	saved, err := c.Store.load(a.Scope.Session.Workspace, uuid)
	if errors.Is(err, os.ErrNotExist) || err == nil && saved.Scope != a.Scope {
		return backend.WorkerProviderOperation{}, disposition("operation_not_found")
	}
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	return c.recover(ctx, a, id, saved)
}

func (c Client) repeat(ctx context.Context, a Admission, id backend.Identity, change backend.WorkerProviderChange, saved record, err error) (backend.WorkerProviderOperation, error) {
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if saved.Scope != a.Scope || !reflect.DeepEqual(saved.Requested, change) {
		return backend.WorkerProviderOperation{}, disposition("operation_conflict")
	}
	return c.recover(ctx, a, id, saved)
}

func (c Client) recover(ctx context.Context, a Admission, id backend.Identity, saved record) (backend.WorkerProviderOperation, error) {
	if err := c.Store.confirm(saved); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if saved.Terminal != nil {
		return saved.result(), nil
	}
	view, err := a.connect(ctx, id.Generation, &saved.Origin, false)
	if err != nil {
		if err := a.check(ctx); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
		return saved.result(), nil
	}
	defer view.client.Close()
	if _, err := view.client.NextState(ctx); err != nil || view.check(ctx) != nil {
		if err := a.check(ctx); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
		return saved.result(), nil
	}
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	receipt, err := view.client.LookupSelectPrimaryReceipt(ctx, saved.Request)
	return c.resolve(ctx, a, view, saved, receipt, err)
}

func (c Client) resolve(ctx context.Context, a Admission, view connected, saved record,
	receipt sessionview.SelectPrimaryReceipt, err error,
) (backend.WorkerProviderOperation, error) {
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if err != nil || receipt.Request != saved.Request || view.check(ctx) != nil {
		return saved.result(), nil
	}
	switch receipt.Status {
	case sessionview.Pending:
		result := saved.result()
		result.State, result.Reason = "running", ""
		return result, nil
	case sessionview.Committed:
		applied := project(saved.Scope, saved.Origin, saved.AuthorityRevision, saved.CatalogRevision,
			receipt.SettingsRevision, *saved.Requested.ProviderID, receipt.Applied, saved.Choices)
		return c.finish(ctx, a, saved, terminal{State: "completed", Proof: &receipt, Applied: &applied})
	case sessionview.Rejected:
		// The typed client has already checked the complete native attribution.
		// Diagnostics are private and need not be retained to expose refusal.
		receipt.Detail = ""
		return c.finish(ctx, a, saved, terminal{State: "failed", Reason: "native_rejected", Proof: &receipt})
	default:
		return saved.result(), nil
	}
}

func (c Client) finish(ctx context.Context, a Admission, saved record, proof terminal) (backend.WorkerProviderOperation, error) {
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	next := saved
	next.Terminal = &proof
	if err := c.Store.save(&saved, next); err != nil {
		retained, loadErr := c.Store.load(saved.Scope.Session.Workspace, saved.Requested.OperationID)
		if loadErr != nil || !reflect.DeepEqual(retained, next) {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
		if err := c.Store.confirm(retained); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
	}
	// Publication may have outlasted the request or caller grant. Keep the
	// durable evidence for a later admitted read even when the response is held.
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	return next.result(), nil
}
