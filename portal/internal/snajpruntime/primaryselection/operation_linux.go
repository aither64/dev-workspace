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
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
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
	Custody         sessionlaunch.LeadCustody
	OriginalBinding session.BackendBinding
	Host            hostcontroller.HostObservation
	Supervisor      supervisor.Observation
	Worker          supervisor.WorkerWireReply
	Selection       *SelectionLaunch
}

// SelectionLaunch is the independently authorized selectable-menu witness for
// one managed fresh owner. The Live opener supplies it only after checking the
// exact frozen ConfigPath bytes against Request.ConfigDigest. Catalog binds the
// complete launch-time menu to those bytes, the original owner, executable and
// auth directory. Initial is the admitted tuple at launch; later settings
// revisions remain independent native CAS values.
type SelectionLaunch struct {
	Request ownerlaunch.Request
	Catalog Catalog
	Initial sessionview.PrimarySettings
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

// Admission holds transition SH then the exact slug's runtime lock. Check
// revalidates the registration, package, grant, scope and lifecycle/Stop holds
// at use. Live separately authorizes an original-owner observation or lookup,
// and Catalog only returns admitted source evidence. Check also keeps an opened
// catalog witness authorized through issue. All run under these locks. Reading
// saved terminal evidence does not require Live or Catalog.
// In the private pairing passive Settings and models hold runtime SH. Change
// and operation recovery hold runtime EX. Preflight retains the fresh claim
// exclusion until Release, before AdmitDispatch re-enters the same grant.
type Admission struct {
	Scope           Scope
	Check           func(context.Context) error
	Release         func()
	Live            func(context.Context) (LiveLead, error)
	Catalog         func(context.Context, ownerlaunch.Owner, sessionview.State) (Catalog, error)
	Observations    func(context.Context, ownerlaunch.Owner, sessionview.State) (*backend.WorkerProviderObservations, error)
	BeforeSelection func(context.Context, sessionview.State, sessionview.PrimarySettings) error
	// Preflight synchronously borrows store for this callback only. File mode
	// passes nil. The callback must not retain, reopen, relock, or close it.
	Preflight     func(ctx context.Context, scope Scope, origin Origin, requestID string, store *inputdelivery.ManagedStore) error
	AdmitDispatch func(context.Context) (Admission, error)
}

type Client struct {
	busyRequest  string
	rememberBusy func(string) error
	Store        Store
	Admit        func(context.Context, backend.Identity, Access) (Admission, error)
	// afterIssuePeerCheck is an in-package fixture seam at the first publication boundary.
	afterIssuePeerCheck func()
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

func (a Admission) recheckPeer(ctx context.Context, check func(context.Context) error) error {
	if err := a.check(ctx); err != nil {
		return err
	}
	peerErr := check(ctx)
	if err := a.check(ctx); err != nil {
		return err
	}
	return peerErr
}

func releaseAdmission(a *Admission) {
	if a.Release != nil {
		release := a.Release
		a.Release = nil
		release()
	}
}

func (c Client) openOperationStore(ctx context.Context, a Admission) (*operationStore, error) {
	opened, err := c.Store.open(ctx, a.Scope)
	if err != nil {
		return nil, err
	}
	if opened.paired {
		if err := a.check(ctx); err != nil {
			return nil, errors.Join(err, opened.Close(context.WithoutCancel(ctx)))
		}
	}
	return opened, nil
}

func closeOperationStore(ctx context.Context, a Admission, opened **operationStore) error {
	if *opened == nil {
		return nil
	}
	store := *opened
	*opened = nil
	paired := store.paired
	if err := store.Close(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	if paired {
		return a.check(ctx)
	}
	return nil
}

func finishOperationStore(ctx context.Context, a *Admission, opened **operationStore,
	result *backend.WorkerProviderOperation, resultErr *error,
) {
	closeErr := closeOperationStore(ctx, *a, opened)
	releaseAdmission(a)
	if closeErr != nil {
		*result = backend.WorkerProviderOperation{}
		*resultErr = unavailable(errors.Join(*resultErr, closeErr))
	}
}

func admitDispatch(ctx context.Context, id backend.Identity, scope Scope,
	admit func(context.Context) (Admission, error),
) (Admission, error) {
	if err := ctx.Err(); err != nil {
		return Admission{}, unavailable(err)
	}
	if admit == nil {
		return Admission{}, unavailable(errEvidence)
	}
	a, err := admit(ctx)
	if err != nil {
		releaseAdmission(&a)
		return Admission{}, unavailable(err)
	}
	if a.Release != nil && a.Check != nil && a.Scope == scope && a.Scope.valid() &&
		a.Preflight == nil && a.AdmitDispatch == nil && id.ConversationID == a.Scope.NativeSessionID &&
		id.Directory == filepath.Join(a.Scope.Session.Workspace, "work", a.Scope.Session.Slug) {
		if err = a.check(ctx); err == nil {
			return a, nil
		}
	}
	releaseAdmission(&a)
	if err == nil {
		err = errEvidence
	}
	return Admission{}, unavailable(err)
}

type connected struct {
	origin Origin
	client *sessionview.Client
	check  func(context.Context) error
	launch *SelectionLaunch
}

func (a Admission) connect(ctx context.Context, generation string, expected *Origin, issue bool) (connected, error) {
	if a.Live == nil {
		return connected{}, errEvidence
	}
	live, err := a.Live(ctx)
	if err != nil {
		return connected{}, err
	}
	return a.connectLead(ctx, live, generation, expected, issue)
}

func (a Admission) connectLead(ctx context.Context, live LiveLead, generation string, expected *Origin, issue bool) (connected, error) {
	origin, err := originalLead(a.Scope, live)
	if err != nil || expected != nil && origin != *expected || generation != "" && generation != origin.Owner.InstanceID {
		return connected{}, errEvidence
	}
	launch, err := selectionLaunch(live, origin)
	if err != nil {
		return connected{}, err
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
	return connected{origin: origin, client: client, check: check, launch: launch}, nil
}

func selectionLaunch(live LiveLead, origin Origin) (*SelectionLaunch, error) {
	request := live.Custody.Spec.Worker
	ref, err := supervisor.LeadStageRef(live.Supervisor, request)
	if err != nil || ref != live.Custody.Worker {
		return nil, errEvidence
	}
	if request.ManagedNewV1 == "" {
		if live.Selection != nil {
			return nil, errEvidence
		}
		return nil, nil
	}
	if live.Selection == nil {
		return nil, errEvidence
	}
	launch := cloneSelectionLaunch(*live.Selection)
	native := launch.Request
	member := filepath.Join(live.Custody.Spec.InstanceDirectory, "members", "lead")
	expected := ownerlaunch.Request{
		Executable: filepath.Join(origin.Package, "bin", "snajpagent"), WorkingDirectory: request.WorkingDirectory,
		Dotdir: filepath.Join(member, "dotdir"), ConfigPath: filepath.Join(member, "config-"+request.ID+".ini"),
		AuthDirectory: native.AuthDirectory, Environment: slices.Clone(native.Environment), Name: request.Name,
		ManagedNewV1: request.ManagedNewV1, ConfigDigest: request.ConfigDigest,
		Cgroup: live.Supervisor.ControlGroup, AllowPrimarySelection: request.AllowPrimarySelection,
		FixedPrimarySelection: request.FixedPrimarySelection, GoalPolicyV1: request.GoalPolicyV1,
		HostContextSHA256: request.HostContextSHA256, NativeTeamFallback: request.NativeTeamFallback,
		NativeDirect: request.NativeDirect, PrimaryDaybreak: request.PrimaryDaybreak,
		SessionID: request.SessionID, ResumeCut: request.ManagedResume.Cut,
		UpdateOperationID: request.ManagedResume.NativeUpdateOperationID(),
	}
	if request.FixedPrimarySelection && native.ConfigDigest != request.ConfigDigest {
		rows, err := supervisor.ReadTeamModels(origin.Package)
		if err != nil || rows == nil {
			return nil, errEvidence
		}
		expected.ConfigPath = supervisor.TeamConfigPath(member, request.ID)
		expected.ConfigDigest = launch.Catalog.Revision
	}
	if native.Environment != nil || !absolute(native.AuthDirectory) || !reflect.DeepEqual(native, expected) ||
		launch.Catalog.Owner != origin.Owner || launch.Catalog.SettingsRevision != "" ||
		!launch.Catalog.staticValid() || !validTuple(launch.Initial) ||
		!request.AllowPrimarySelection && !fixedTeamCatalog(origin.Package, request, launch.Catalog) ||
		!launch.Catalog.permitsTuple(launch.Initial) {
		return nil, errEvidence
	}
	return &launch, nil
}

func fixedTeamCatalog(app string, worker supervisor.WorkerRequest, catalog Catalog) bool {
	if !worker.FixedPrimarySelection {
		return false
	}
	if len(catalog.Profiles) == 1 {
		return true
	}
	if len(catalog.Profiles) != 2 || worker.Member != "lead" || !worker.IRCControl ||
		catalog.Profiles[0].Source.Provider != "codex-lb" || catalog.Profiles[1].Source.Provider != "codex" {
		return false
	}
	qualified, err := supervisor.ReadTeamProviderMarker(app)
	return err == nil && qualified
}

func cloneSelectionLaunch(launch SelectionLaunch) SelectionLaunch {
	launch.Catalog = cloneCatalog(launch.Catalog)
	return launch
}

func cloneCatalog(c Catalog) Catalog {
	c.Profiles = slices.Clone(c.Profiles)
	for i := range c.Profiles {
		c.Profiles[i].Models = slices.Clone(c.Profiles[i].Models)
		for j := range c.Profiles[i].Models {
			model := &c.Profiles[i].Models[j]
			model.SupportedReasoningEfforts = slices.Clone(model.SupportedReasoningEfforts)
			if model.AvailableAccessPrograms != nil {
				programs := *model.AvailableAccessPrograms
				programs.Cyber = slices.Clone(programs.Cyber)
				model.AvailableAccessPrograms = &programs
			}
		}
	}
	c.Loaded = slices.Clone(c.Loaded)
	for i := range c.Loaded {
		c.Loaded[i].Efforts = slices.Clone(c.Loaded[i].Efforts)
	}
	return c
}

func (c Catalog) permitsTuple(tuple sessionview.PrimarySettings) bool {
	for _, profile := range c.Profiles {
		if profile.Source.Provider == tuple.Provider && c.permits(profile, tuple.Model, tuple.Effort) {
			return true
		}
	}
	return false
}

func (c Catalog) authorizedChoices() []backend.ProviderChoice {
	choices := make([]backend.ProviderChoice, 0, len(c.Profiles))
	for _, profile := range c.Profiles {
		if len(c.models(profile)) != 0 {
			choices = append(choices, profile.Choice)
		}
	}
	return choices
}

func sameLaunchCatalog(current, launch Catalog) bool {
	current.SettingsRevision = ""
	return reflect.DeepEqual(current, launch)
}

func (l SelectionLaunch) permitsRecord(saved record) bool {
	if l.Catalog.AuthorityRevision != saved.AuthorityRevision || l.Catalog.Revision != saved.CatalogRevision ||
		!reflect.DeepEqual(l.Catalog.authorizedChoices(), saved.Choices) ||
		!l.Catalog.permitsTuple(saved.Observed) || !l.Catalog.permitsTuple(saved.Request.Target) {
		return false
	}
	var original, selected *Profile
	for i := range l.Catalog.Profiles {
		profile := &l.Catalog.Profiles[i]
		if profile.Choice.ID == saved.OriginalChoice {
			original = profile
		}
		if profile.Choice.ID == *saved.Requested.ProviderID {
			selected = profile
		}
	}
	return original != nil && selected != nil && original.Source == saved.Original && selected.Source == saved.Selected
}

func validateManagedState(state sessionview.State, launch *SelectionLaunch, issue bool) error {
	if launch != nil && launch.Request.UpdateOperationID != "" {
		owner := launch.Catalog.Owner
		target := sessionview.UpdateResumeTarget{
			Owner:       sessionview.Identity{SessionID: owner.SessionID, InstanceID: owner.InstanceID},
			OperationID: launch.Request.UpdateOperationID,
			Cut:         ownerlaunch.ResumeCutWatermark(launch.Request.ResumeCut),
		}
		if state.UpdateResume.Status != sessionview.UpdateResumeReleased || !state.UpdateResume.Matches(target) {
			return errEvidence
		}
	} else if state.UpdateResume.Status != "" {
		return errEvidence
	}
	if launch != nil {
		if launch.Request.GoalPolicyV1 {
			if state.GoalPolicy.Present() && state.GoalPolicy.Selectable == launch.Request.AllowPrimarySelection &&
				(!issue || state.GoalPolicy.Phase == sessionview.GoalPolicyActive) {
				return nil
			}
		} else if state.ManagedNewSelectV1 == launch.Request.AllowPrimarySelection &&
			state.ManagedNewOffV1 == launch.Request.FixedPrimarySelection {
			return nil
		}
	} else if !state.ManagedNewSelectV1 && !state.ManagedNewOffV1 && !state.GoalPolicy.Present() {
		return nil
	}
	return errEvidence
}

func originalLead(scope Scope, live LiveLead) (Origin, error) {
	lead, host := live.Custody, live.Host
	spec, binding := lead.Spec, lead.Binding
	if live.OriginalBinding.Revision != 0 {
		// The admission owner provides the original r3 only after proving
		// the entire current roster and binding under Team SH.
		if len(binding.Conversations) == 0 || len(live.OriginalBinding.Conversations) != 1 ||
			binding.Conversations[0] != live.OriginalBinding.Conversations[0] ||
			binding.Revision < live.OriginalBinding.Revision {
			return Origin{}, errEvidence
		}
		binding = live.OriginalBinding
	}
	d := spec.Descriptor
	member := session.BackendConversation{Address: "lead", State: "ready", Incarnation: scope.LeadIncarnation, NativeID: scope.NativeSessionID}
	if lead.Phase != sessionlaunch.InputProved || lead.Input.Status != sessionview.Committed ||
		lead.Input.RequestID != spec.InitialOperationID || !hex32.MatchString(spec.InitialOperationID) ||
		lead.Input.Event != "input_received" || lead.Input.Sequence == 0 ||
		d.Schema != 1 || d.BindingRevision != 1 ||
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
		!sessionlaunch.MatchesLeadWorkerInspect(lead, live.Supervisor, live.Worker) {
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
	if a.Live == nil || a.Catalog == nil {
		return selection{}, errEvidence
	}
	live, err := a.Live(ctx)
	if err != nil {
		return selection{}, err
	}
	view, state, err := a.initialState(ctx, live, id.Generation, issue)
	if err != nil {
		return selection{}, err
	}
	result, err := a.catalog(ctx, view, state, issue)
	if err != nil {
		_ = view.client.Close()
	}
	return result, err
}

// The short observation budget covers the native connection and first state
// on that same client. Host proof and catalog admission use the original budget.
func (a Admission) initialState(ctx context.Context, live LiveLead, generation string, issue bool) (
	_ connected, _ sessionview.State, resultErr error,
) {
	nativeCtx := ctx
	pairedIssue := issue && a.AdmitDispatch != nil
	if pairedIssue {
		if err := a.check(ctx); err != nil {
			return connected{}, sessionview.State{}, err
		}
		var cancel context.CancelFunc
		nativeCtx, cancel = context.WithTimeout(ctx, time.Second)
		defer func() {
			if resultErr != nil && nativeCtx.Err() != nil {
				resultErr = nativeCtx.Err()
			}
			cancel()
		}()
	}
	view, err := a.connectLead(nativeCtx, live, generation, nil, issue)
	if err != nil {
		return connected{}, sessionview.State{}, err
	}
	defer func() {
		if resultErr != nil {
			_ = view.client.Close()
		}
	}()
	if err := a.check(ctx); err != nil {
		return connected{}, sessionview.State{}, err
	}
	if err := view.check(nativeCtx); err != nil {
		return connected{}, sessionview.State{}, err
	}
	state, err := view.client.NextState(nativeCtx)
	if err != nil {
		return connected{}, sessionview.State{}, err
	}
	if pairedIssue {
		if err := view.check(nativeCtx); err != nil {
			return connected{}, sessionview.State{}, err
		}
	}
	return view, state, nil
}

func (a Admission) catalog(ctx context.Context, view connected, state sessionview.State, issue bool) (selection, error) {
	if err := validateManagedState(state, view.launch, issue); err != nil {
		return selection{}, err
	}
	catalog, err := a.Catalog(ctx, view.origin.Owner, state)
	if err != nil {
		return selection{}, err
	}
	catalog = cloneCatalog(catalog)
	if catalog.Owner != view.origin.Owner || catalog.SettingsRevision != state.SettingsRevision || !catalog.valid() {
		return selection{}, errEvidence
	}
	if view.launch != nil && !sameLaunchCatalog(catalog, view.launch.Catalog) {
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
	return result, a.recheckPeer(ctx, view.check)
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
	result := s.snapshot(a.Scope)
	if a.Observations != nil {
		result.Observations, err = a.Observations(ctx, s.origin.Owner, s.native)
		if err != nil {
			return backend.WorkerProviderState{}, unavailable(err)
		}
		if err := a.recheckPeer(ctx, s.check); err != nil {
			return backend.WorkerProviderState{}, unavailable(err)
		}
	}
	return result, nil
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

// ChangeWithBusy saves a witnessed busy refusal before the legacy receipt
// drops its diagnostic. On recovery only the exact saved native request may
// finish that refusal, without issuing another native selection.
func (c Client) ChangeWithBusy(ctx context.Context, id backend.Identity, change backend.WorkerProviderChange,
	busyRequest string, remember func(string) error,
) (backend.WorkerProviderOperation, error) {
	c.busyRequest, c.rememberBusy = busyRequest, remember
	return c.ChangeWorkerProvider(ctx, id, change)
}

func (c Client) ChangeWorkerProvider(ctx context.Context, id backend.Identity, change backend.WorkerProviderChange) (
	result backend.WorkerProviderOperation, resultErr error,
) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if !validChange(change) {
		return backend.WorkerProviderOperation{}, disposition("invalid_target")
	}
	a, err := c.admit(ctx, id, Change)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	var opened *operationStore
	defer finishOperationStore(ctx, &a, &opened, &result, &resultErr)
	opened, err = c.openOperationStore(ctx, a)
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	saved, err := opened.load(ctx, a.Scope.Session.Workspace, change.OperationID)
	if c.busyRequest != "" {
		if err != nil || saved.Scope != a.Scope || !reflect.DeepEqual(saved.Requested, change) || saved.Request.RequestID != c.busyRequest {
			return backend.WorkerProviderOperation{}, unavailable(errEvidence)
		}
		if saved.Terminal == nil {
			proof := sessionview.SelectPrimaryReceipt{Request: saved.Request, Status: sessionview.Rejected}
			if _, err := c.finish(ctx, a, opened, saved, terminal{State: "failed", Reason: "native_rejected", Proof: &proof}); err != nil {
				return backend.WorkerProviderOperation{}, err
			}
		} else if saved.Terminal.Reason != "native_rejected" || opened.confirm(ctx, saved) != nil {
			return backend.WorkerProviderOperation{}, unavailable(errEvidence)
		}
		return backend.WorkerProviderOperation{OperationID: change.OperationID, Requested: change, State: "failed", Reason: "worker_busy"}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		if err == nil && saved.Terminal == nil && a.AdmitDispatch != nil {
			saved, err = c.reenterRepeat(ctx, id, change.OperationID, &a, &opened)
			if err != nil {
				return backend.WorkerProviderOperation{}, err
			}
		}
		return c.repeat(ctx, a, id, change, saved, err, opened)
	}
	if a.AdmitDispatch != nil && a.Preflight == nil || opened.paired && a.AdmitDispatch == nil {
		return backend.WorkerProviderOperation{}, unavailable(errEvidence)
	}
	s, err := a.observe(ctx, id, true)
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	defer s.client.Close()
	if s.launch != nil && (a.Preflight == nil || a.AdmitDispatch == nil) {
		return backend.WorkerProviderOperation{}, unavailable(errEvidence)
	}
	if s.snapshot(a.Scope).Revision != change.ExpectedRevision {
		return backend.WorkerProviderOperation{}, disposition("stale_revision")
	}
	record, err := s.issue(a.Scope, change)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	if a.BeforeSelection != nil {
		if err := a.BeforeSelection(ctx, s.native, record.Request.Target); err != nil {
			var disposition *backend.WorkerProviderError
			if errors.As(err, &disposition) {
				return backend.WorkerProviderOperation{}, err
			}
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
	}
	if a.Preflight != nil {
		if err := a.Preflight(ctx, a.Scope, record.Origin, record.Request.RequestID, opened.managed); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
	}
	checkPeer := s.check
	if c.afterIssuePeerCheck != nil {
		checkPeer = func(ctx context.Context) error {
			err := s.check(ctx)
			if err == nil {
				c.afterIssuePeerCheck()
			}
			return err
		}
	}
	if err := a.recheckPeer(ctx, checkPeer); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	won, err := opened.save(ctx, nil, record)
	nonwinner := err == nil && !won || !opened.paired && errors.Is(err, os.ErrExist)
	if nonwinner {
		_ = s.client.Close()
		if a.AdmitDispatch != nil {
			saved, err = c.reenterRepeat(ctx, id, change.OperationID, &a, &opened)
			if err != nil {
				return backend.WorkerProviderOperation{}, err
			}
		} else {
			saved, err = opened.load(ctx, a.Scope.Session.Workspace, change.OperationID)
		}
		return c.repeat(ctx, a, id, change, saved, err, opened)
	}
	if err != nil {
		// A visible issue whose acknowledgement or legacy directory sync
		// failed is uncertain and must never dispatch.
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if a.AdmitDispatch != nil {
		if err := c.reenterDispatch(ctx, id, &a, &opened, s, record); err != nil {
			return backend.WorkerProviderOperation{}, err
		}
	}
	return c.dispatch(ctx, a, opened, s, record)
}

func (c Client) reenterRepeat(ctx context.Context, id backend.Identity, uuid string, a *Admission,
	opened **operationStore,
) (record, error) {
	admit, scope := a.AdmitDispatch, a.Scope
	closeErr := closeOperationStore(ctx, *a, opened)
	releaseAdmission(a)
	if closeErr != nil {
		return record{}, unavailable(closeErr)
	}
	next, err := admitDispatch(ctx, id, scope, admit)
	if err != nil {
		return record{}, err
	}
	*a = next
	*opened, err = c.openOperationStore(ctx, *a)
	if err != nil {
		return record{}, unavailable(err)
	}
	saved, err := (*opened).load(ctx, scope.Session.Workspace, uuid)
	if err != nil {
		return record{}, unavailable(err)
	}
	return saved, nil
}

func (c Client) reenterDispatch(ctx context.Context, id backend.Identity, a *Admission,
	opened **operationStore, s selection, saved record,
) error {
	admit, scope := a.AdmitDispatch, a.Scope
	closeErr := closeOperationStore(ctx, *a, opened)
	releaseAdmission(a)
	if closeErr != nil {
		return unavailable(closeErr)
	}
	next, err := admitDispatch(ctx, id, scope, admit)
	if err != nil {
		return err
	}
	*a = next
	*opened, err = c.openOperationStore(ctx, *a)
	if err != nil {
		return unavailable(err)
	}
	current, err := (*opened).load(ctx, scope.Session.Workspace, saved.Requested.OperationID)
	if err != nil {
		return unavailable(err)
	}
	if current.Terminal != nil || !reflect.DeepEqual(current, saved) {
		return unavailable(errEvidence)
	}
	if s.origin != saved.Origin || s.client.Identity() != saved.Request.Owner || s.tuple() != saved.Observed ||
		s.native.SettingsRevision != saved.Request.ExpectedSettingsRevision ||
		s.catalog.AuthorityRevision != saved.AuthorityRevision || s.catalog.Revision != saved.CatalogRevision {
		return unavailable(errEvidence)
	}
	if err := (*opened).confirm(ctx, current); err != nil {
		return unavailable(err)
	}
	if err := a.recheckPeer(ctx, s.check); err != nil {
		return unavailable(err)
	}
	if a.Live == nil || a.Catalog == nil {
		return unavailable(errEvidence)
	}
	live, err := a.Live(ctx)
	if checkErr := a.recheckPeer(ctx, s.check); checkErr != nil {
		return unavailable(checkErr)
	}
	if err != nil {
		return unavailable(err)
	}
	origin, err := originalLead(a.Scope, live)
	if err != nil || origin != saved.Origin || origin != s.origin {
		return unavailable(errEvidence)
	}
	launch, err := selectionLaunch(live, origin)
	if err != nil || !reflect.DeepEqual(launch, s.launch) {
		return unavailable(errEvidence)
	}
	catalog, err := a.Catalog(ctx, origin.Owner, s.native)
	if checkErr := a.recheckPeer(ctx, s.check); checkErr != nil {
		return unavailable(checkErr)
	}
	if err != nil {
		return unavailable(err)
	}
	if !catalog.valid() || !reflect.DeepEqual(catalog, s.catalog) ||
		catalog.Owner != origin.Owner || catalog.SettingsRevision != s.native.SettingsRevision {
		return unavailable(errEvidence)
	}
	return nil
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

func (c Client) dispatch(ctx context.Context, a Admission, opened *operationStore, view selection, saved record) (backend.WorkerProviderOperation, error) {
	check := func(ctx context.Context) error {
		if a.BeforeSelection != nil {
			if err := a.BeforeSelection(ctx, view.native, saved.Request.Target); err != nil {
				return err
			}
		}
		return a.recheckPeer(ctx, view.check)
	}
	if err := check(ctx); err != nil {
		return c.finish(ctx, a, opened, saved, terminal{State: "failed", Reason: "selection_not_entered"})
	}
	controller, err := view.client.AcquireController(ctx)
	if err != nil {
		return c.finish(ctx, a, opened, saved, terminal{State: "failed", Reason: "selection_not_entered"})
	}
	if err := check(ctx); err != nil {
		return c.finish(ctx, a, opened, saved, terminal{State: "failed", Reason: "selection_not_entered"})
	}
	receipt, err := view.client.SelectPrimary(ctx, controller, saved.Request)
	if err == nil && receipt.Status == sessionview.Pending {
		if err := a.recheckPeer(ctx, view.check); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
		receipt, err = view.client.AwaitSelectPrimaryReceipt(ctx, saved.Request)
	}
	return c.resolve(ctx, a, opened, view.connected, saved, receipt, err)
}

func (c Client) ReadWorkerProviderOperation(ctx context.Context, id backend.Identity, uuid string) (
	result backend.WorkerProviderOperation, resultErr error,
) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	a, err := c.admit(ctx, id, ReadOperation)
	if err != nil {
		return backend.WorkerProviderOperation{}, err
	}
	var opened *operationStore
	defer finishOperationStore(ctx, &a, &opened, &result, &resultErr)
	opened, err = c.openOperationStore(ctx, a)
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	saved, err := opened.load(ctx, a.Scope.Session.Workspace, uuid)
	if errors.Is(err, os.ErrNotExist) || err == nil && saved.Scope != a.Scope {
		return backend.WorkerProviderOperation{}, disposition("operation_not_found")
	}
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	return c.recover(ctx, a, id, opened, saved)
}

func (c Client) repeat(ctx context.Context, a Admission, id backend.Identity, change backend.WorkerProviderChange,
	saved record, err error, opened *operationStore,
) (backend.WorkerProviderOperation, error) {
	if err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if saved.Scope != a.Scope || !reflect.DeepEqual(saved.Requested, change) {
		return backend.WorkerProviderOperation{}, disposition("operation_conflict")
	}
	return c.recover(ctx, a, id, opened, saved)
}

func (c Client) recover(ctx context.Context, a Admission, id backend.Identity, opened *operationStore, saved record) (backend.WorkerProviderOperation, error) {
	if err := opened.confirm(ctx, saved); err != nil {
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
	state, stateErr := view.client.NextState(ctx)
	if stateErr != nil || validateManagedState(state, view.launch, false) != nil ||
		view.launch != nil && !view.launch.permitsRecord(saved) || view.check(ctx) != nil {
		if err := a.check(ctx); err != nil {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
		return saved.result(), nil
	}
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	receipt, err := view.client.LookupSelectPrimaryReceipt(ctx, saved.Request)
	return c.resolve(ctx, a, opened, view, saved, receipt, err)
}

func (c Client) resolve(ctx context.Context, a Admission, opened *operationStore, view connected, saved record,
	receipt sessionview.SelectPrimaryReceipt, err error,
) (backend.WorkerProviderOperation, error) {
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if err != nil || receipt.Request != saved.Request {
		return saved.result(), nil
	}
	peerErr := view.check(ctx)
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	if peerErr != nil {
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
		return c.finish(ctx, a, opened, saved, terminal{State: "completed", Proof: &receipt, Applied: &applied})
	case sessionview.Rejected:
		// Give the submitting tab a safe disposition only after a proved
		// refusal. Keep the durable receipt compatible with older readers.
		busy := receipt.Detail == "owner is busy" || receipt.Detail == "owner is busy with foreground work" || receipt.Detail == "stale primary settings observation"
		if busy && c.rememberBusy != nil {
			if err := c.rememberBusy(saved.Request.RequestID); err != nil {
				return backend.WorkerProviderOperation{}, unavailable(err)
			}
		}
		receipt.Detail = ""
		result, err := c.finish(ctx, a, opened, saved, terminal{State: "failed", Reason: "native_rejected", Proof: &receipt})
		if err == nil && busy {
			result.Reason = "worker_busy"
		}
		return result, err
	default:
		return saved.result(), nil
	}
}

func (c Client) finish(ctx context.Context, a Admission, opened *operationStore, saved record, proof terminal) (backend.WorkerProviderOperation, error) {
	if err := a.check(ctx); err != nil {
		return backend.WorkerProviderOperation{}, unavailable(err)
	}
	next := saved
	next.Terminal = &proof
	if _, err := opened.save(ctx, &saved, next); err != nil {
		retained, loadErr := opened.load(ctx, saved.Scope.Session.Workspace, saved.Requested.OperationID)
		if loadErr != nil || !reflect.DeepEqual(retained, next) {
			return backend.WorkerProviderOperation{}, unavailable(err)
		}
		if err := opened.confirm(ctx, retained); err != nil {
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

// RetryRevision checks a proved busy request against a fresh observation.
// Older owners include the journal cursor in SettingsRevision, so a response
// can change the revision without changing any selection or its authority.
// An empty revision means the owner still has foreground work.
func (c Client) RetryRevision(ctx context.Context, id backend.Identity, original backend.WorkerProviderChange) (revision string, err error) {
	a, err := c.admit(ctx, id, ReadSelection)
	if err != nil {
		return "", err
	}
	defer a.Release()
	opened, err := c.openOperationStore(ctx, a)
	if err != nil {
		return "", err
	}
	saved, err := opened.load(ctx, a.Scope.Session.Workspace, original.OperationID)
	if closeErr := closeOperationStore(ctx, a, &opened); closeErr != nil {
		return "", closeErr
	}
	if err != nil {
		return "", err
	}
	if saved.Scope != a.Scope || !reflect.DeepEqual(saved.Requested, original) || saved.Terminal == nil ||
		saved.Terminal.Reason != "native_rejected" {
		return "", disposition("stale_revision")
	}
	view, err := a.observe(ctx, id, false)
	if err != nil {
		return "", err
	}
	defer view.client.Close()
	if view.origin != saved.Origin || view.tuple() != saved.Observed || view.currentProfile.Choice.ID != saved.OriginalChoice ||
		view.catalog.AuthorityRevision != saved.AuthorityRevision || view.catalog.Revision != saved.CatalogRevision ||
		!slices.Equal(view.choices, saved.Choices) {
		return "", disposition("stale_revision")
	}
	if view.native.Active {
		return "", nil
	}
	return view.snapshot(a.Scope).Revision, nil
}
