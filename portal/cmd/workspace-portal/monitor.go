package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
)

const monitorRequestLimit = 128 * 1024

type monitorRequest struct {
	Action     string
	ID         string
	Start      monitoroperation.StartRequest
	Report     monitoroperation.ReportRequest
	Resolution monitoroperation.ResolutionRequest
}

// Decode each action independently: report cannot carry an operation selector,
// and status/cancel cannot smuggle launch or outcome fields.
func decodeMonitorRequest(raw []byte) (monitorRequest, error) {
	var header struct {
		Action string `json:"action"`
	}
	if len(raw) > monitorRequestLimit || json.Unmarshal(raw, &header) != nil {
		return monitorRequest{}, errors.New("invalid monitor operation request")
	}
	request := monitorRequest{Action: header.Action}
	switch header.Action {
	case "start":
		var value struct {
			Action string `json:"action"`
			monitoroperation.StartRequest
		}
		if err := teamMCPDecode(raw, &value); err != nil {
			return request, err
		}
		request.Start = value.StartRequest
	case "report":
		var value struct {
			Action string `json:"action"`
			monitoroperation.ReportRequest
		}
		if err := teamMCPDecode(raw, &value); err != nil {
			return request, err
		}
		request.Report = value.ReportRequest
	case "resolve":
		var value struct {
			Action string `json:"action"`
			monitoroperation.ResolutionRequest
		}
		if err := teamMCPDecode(raw, &value); err != nil {
			return request, err
		}
		request.Resolution = value.ResolutionRequest
	case "status", "cancel":
		var value struct {
			Action      string `json:"action"`
			ID          string `json:"id"`
			OperationID string `json:"operationId"`
		}
		if err := teamMCPDecode(raw, &value); err != nil || value.ID != "" && value.OperationID != "" && value.ID != value.OperationID {
			return request, errors.New("conflicting monitor operation selectors")
		}
		if value.ID == "" {
			value.ID = value.OperationID
		}
		if (value.ID != "" && !teamMCPMessageIDPattern.MatchString(value.ID)) || header.Action == "cancel" && value.ID == "" {
			return request, errors.New("monitor status/cancel requires an exact operation ID")
		}
		request.ID = value.ID
	default:
		return request, errors.New("unknown monitor operation action")
	}
	return request, nil
}

func monitorCommand(args []string) error {
	flags := flag.NewFlagSet("monitor", flag.ContinueOnError)
	workspace := flags.String("workspace", "", "canonical workspace")
	state := flags.String("user-state-root", "", "private state root")
	authorityDir := flags.String("authority-dir", "", "runtime authority directory")
	socket := flags.String("socket", "", "Codex socket")
	slug := flags.String("session-slug", "", "owning session")
	caller := flags.String("expected-caller-thread-id", "", "native monitor caller")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !canonicalAbsolutePath(*workspace) || !canonicalAbsolutePath(*state) ||
		!canonicalAbsolutePath(*authorityDir) || !canonicalAbsolutePath(*socket) ||
		!session.ValidSlug(*slug) || !teamMCPThreadIDPattern.MatchString(*caller) {
		return errors.New("monitor requires exact workspace, private state, authority, socket, session and native caller")
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, monitorRequestLimit+1))
	if err != nil {
		return err
	}
	request, err := decodeMonitorRequest(raw)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	client := newCodexClient(*socket, *workspace, *state)
	defer client.Close()
	service, err := newMonitorService(*workspace, *state, *authorityDir, *socket,
		filepath.Dir(filepath.Dir(executable)), client)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	owner, err := monitorCaller(ctx, service.Store, *workspace, *caller, request, monitoroperation.NativeAuthority{Workspace: *workspace, StateRoot: *state, AuthorityDir: *authorityDir, Socket: *socket})
	if err != nil || owner.Slug != *slug {
		return errors.New("monitor caller does not own this session")
	}
	if request.Action == "status" || request.Action == "resolve" {
		id := request.ID
		if request.Action == "resolve" {
			id = request.Resolution.OperationID
		}
		if id != "" {
			if observer, observerErr := service.Store.GetObserver(ctx, id); observerErr == nil && observer.Driver == "direct-ci" {
				if request.Action != "status" {
					return errors.New("direct observer does not accept native resolution")
				}
				service.ResolveLead = func(_ context.Context, thread string) (monitoroperation.Owner, error) {
					return monitorRecoveryOwner(*workspace, monitoroperation.Operation{Workspace: observer.Workspace, Owner: observer.Owner}, thread)
				}
				service.Resolve = func(string) (monitoroperation.Owner, error) {
					return monitorRecoveryOwner(*workspace, monitoroperation.Operation{Workspace: observer.Workspace, Owner: observer.Owner}, *caller)
				}
				delivery := monitoroperation.DeliveryService{Store: service.Store, Resolve: service.Resolve, LockSession: service.LockSession, Transport: monitoroperation.NativeDelivery{Client: client}}
				if err := delivery.ReconcileReceipts(ctx, id); err != nil {
					return err
				}
			} else {
				if observerErr != nil && !errors.Is(observerErr, os.ErrNotExist) {
					return observerErr
				}
				op, err := service.Store.Get(ctx, id)
				if request.Action == "status" && errors.Is(err, os.ErrNotExist) {
					result, err := service.Lookup(ctx, owner, *caller, monitoroperation.LookupRequest{ID: id})
					if err != nil {
						return err
					}
					return json.NewEncoder(os.Stdout).Encode(result)
				}
				if err != nil {
					return err
				}
				if *caller == op.Owner.LeadTarget() {
					// These callbacks admit only metadata reconciliation for this exact
					// request, including its original pending lifecycle owner. They do
					// not replace the ordinary start/report authority callbacks.
					service.ResolveLead = func(_ context.Context, thread string) (monitoroperation.Owner, error) {
						return monitorRecoveryOwner(*workspace, op, thread)
					}
					service.Resolve = func(slug string) (monitoroperation.Owner, error) {
						if slug != op.Owner.Slug {
							return monitoroperation.Owner{}, errors.New("monitor recovery session changed")
						}
						return monitorRecoveryOwner(*workspace, op, *caller)
					}
				}
				if *caller != op.Owner.LeadTarget() && *caller != op.Launch.ThreadID {
					return errors.New("monitor operation is not owned by this caller")
				}
				if err := reconcileMonitorReceipts(ctx, service, client, id, *caller); err != nil {
					return err
				}
			}
		}
	}
	var result any
	nativeResult := func(op monitoroperation.Operation, e error) (any, error) {
		if e != nil {
			return nil, e
		}
		return service.AcknowledgeNative(ctx, op)
	}
	switch request.Action {
	case "start":
		result, err = service.StartManaged(ctx, *caller, request.Start)
		if err != nil && request.Start.Source.Kind == "local" && monitoroperation.ValidateStart(request.Start) == nil {
			result, err = service.Lookup(ctx, owner, *caller, monitoroperation.LookupRequest{ID: request.Start.ID, FailedStart: &request.Start, Cause: err})
		}
	case "report":
		result, err = nativeResult(service.Report(ctx, *caller, request.Report))
	case "status":
		if request.ID == "" && *caller == owner.LeadTarget() {
			result, err = service.Lookup(ctx, owner, *caller, monitoroperation.LookupRequest{})
		} else if observer, e := service.Store.GetObserver(ctx, request.ID); e == nil && observer.Driver == "direct-ci" {
			observer, err = service.ObserverStatus(ctx, *caller, request.ID)
			result = monitoroperation.ObserverStatus{ObserverRecord: observer, ExecutionOwner: "runtime-ci"}
		} else if e != nil && request.ID != "" && !errors.Is(e, os.ErrNotExist) {
			err = e
		} else {
			result, err = nativeResult(service.Status(ctx, *caller, request.ID))
		}
	case "cancel":
		if observer, e := service.Store.GetObserver(ctx, request.ID); e == nil && observer.Driver == "direct-ci" {
			observer, err = service.CancelCIObservation(ctx, *caller, request.ID)
			result = monitoroperation.ObserverStatus{ObserverRecord: observer, ExecutionOwner: "runtime-ci"}
		} else if e != nil && !errors.Is(e, os.ErrNotExist) {
			err = e
		} else {
			result, err = nativeResult(service.Cancel(ctx, *caller, request.ID))
			if errors.Is(err, os.ErrNotExist) {
				result, err = service.Lookup(ctx, owner, *caller, monitoroperation.LookupRequest{ID: request.ID, Cancel: true})
			}
		}
	case "resolve":
		result, err = nativeResult(service.ResolveEffects(ctx, *caller, request.Resolution))
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}

// Each retained utility needs several native reads. Retirement also checks
// the result of each native archive. Keep the existing minimums for small
// sessions without imposing one status timeout on hundreds of RPCs.
func monitorBatchLimit(action string, count int) time.Duration {
	base, perOperation := 30*time.Second, time.Second
	if action == "archive" {
		base, perOperation = 3*time.Minute, 3*time.Second
	}
	return base + time.Duration(count)*perOperation
}

// The existing Ruby lifecycle owner calls this while retaining its exclusive
// session lock. Native tools cannot request these internal lifecycle actions.
func monitorLifecycleCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("monitor lifecycle action is required")
	}
	action := args[0]
	flags := flag.NewFlagSet("monitor-lifecycle", flag.ContinueOnError)
	workspace := flags.String("workspace", "", "canonical workspace")
	stateRoot := flags.String("user-state-root", "", "private state root")
	slug := flags.String("session-slug", "", "owning session")
	root := flags.String("root-thread-id", "", "retained lead")
	socket := flags.String("socket", "", "Codex socket")
	authorityDir := flags.String("authority-dir", "", "selected runtime authority directory")
	archiveID := flags.String("archive-operation-id", "", "accepted archive operation")
	receiptID := flags.String("receipt-id", "", "accepted browser archive receipt")
	targetID := flags.String("target-id", "", "current version-2 target")
	archiveMode := flags.String("archive-mode", "", "accepted archive policy")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || !canonicalAbsolutePath(*workspace) || !canonicalAbsolutePath(*stateRoot) ||
		!session.ValidSlug(*slug) || (*root != "" && (!canonicalAbsolutePath(*socket) || !teamMCPThreadIDPattern.MatchString(*root))) {
		return errors.New("monitor lifecycle requires exact workspace, state, session, lead and socket")
	}
	if action == "check-archive-executor" {
		check, err := monitorArchiveExecutor(*stateRoot, *workspace)
		if err != nil {
			return err
		}
		return check()
	}
	if action == "archive" || action == "revoke" {
		pending, err := session.PendingLifecycle(*workspace, *slug)
		if err != nil || (pending != "archive" && pending != "delete") {
			return errors.New("monitor retirement requires the original archive/delete journal owner")
		}
	}
	store, err := monitoroperation.NewStore(*stateRoot, *workspace)
	if err != nil {
		return err
	}
	if *root == "" {
		operations, err := store.List(context.Background(), *slug)
		observers, observerErr := store.ListObservers(context.Background(), *slug)
		if err != nil || observerErr != nil || len(operations) != 0 || len(observers) != 0 {
			return errors.Join(err, observerErr, errors.New("threadless tracking contradicts retained monitor ownership"))
		}
		if action == "assess-local" {
			return json.NewEncoder(os.Stdout).Encode(monitoroperation.LocalSafety{State: "quiescent", OperationIDs: []string{}})
		}
		if action == "begin-archive" || action == "complete-archive" {
			return errors.New("monitor archive requires a retained lead")
		}
		return nil
	}
	construct := newCodexClient
	if action == "require-execution-idle" {
		construct = newTransitionClient
	}
	client := construct(*socket, *workspace, *stateRoot)
	defer client.Close()
	lifecycle := monitoroperation.Lifecycle{Store: store, Client: client}
	limit := 30 * time.Second
	switch action {
	case "begin-archive", "complete-archive", "archive", "assess-local", "require-idle", "require-archived":
		// Size the deadline only. Each phase still reads its own fresh inventory
		// and retirement checks the individual operation again under its lock.
		inventory, stop := context.WithTimeout(context.Background(), limit)
		ops, err := store.List(inventory, *slug)
		stop()
		if err != nil {
			return err
		}
		limit = monitorBatchLimit(action, len(ops))
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	if action == "begin-archive" || action == "complete-archive" {
		return monitorAcceptedArchive(ctx, action, *workspace, *stateRoot, *authorityDir, *slug, *root, *socket,
			monitoroperation.ArchiveAuthority{OperationID: *archiveID, ReceiptID: *receiptID, TargetID: *targetID, Mode: *archiveMode}, client)
	}
	switch action {
	case "assess-local":
		view, err := lifecycle.AssessLocalSafety(ctx, *slug, *root)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(view)
	case "require-idle":
		return lifecycle.RequireIdle(ctx, *slug, *root, false)
	case "require-execution-idle":
		return lifecycle.RequireIdle(ctx, *slug, *root, true)
	case "require-archived":
		return lifecycle.RequireArchived(ctx, *slug, *root)
	case "revoke":
		return lifecycle.Revoke(ctx, *slug, *root)
	case "archive":
		return lifecycle.Archive(ctx, *slug, *root)
	default:
		return errors.New("unknown monitor lifecycle action")
	}
}

func newMonitorService(workspace, state, authorityDir, socket, packageRoot string, client *workspacecodex.Client) (*monitoroperation.Service, error) {
	store, err := monitoroperation.NewStore(state, workspace)
	if err != nil {
		return nil, err
	}
	authority := monitoroperation.NativeAuthority{
		Workspace: workspace, StateRoot: state, AuthorityDir: authorityDir, Socket: socket, Client: client.Client,
		Admission: func(owner monitoroperation.Owner) error {
			provider, err := monitorProviderState(workspace, state, socket)
			if err != nil {
				return err
			}
			if provider != nil && provider.BlocksSession(owner.Slug, owner.RootThreadID) {
				return errors.New("monitor owner provider transition is reserved")
			}
			return nil
		},
		Provider: func(slug string) (string, error) {
			provider, err := monitorProviderState(workspace, state, socket)
			if err != nil {
				return "", err
			}
			summary, err := session.Find(workspace, slug)
			if err != nil {
				return "", err
			}
			if provider != nil {
				if summary.Codex.BindingSchema >= 3 {
					b, ok := provider.Bindings[slug]
					if !ok {
						return "", errors.New("monitor lead binding missing")
					}
					return provider.WorkerProvider(codexproviders.BindingKey{Workspace: workspace, Slug: slug, Incarnation: b.Incarnation, RootThreadID: summary.Codex.ThreadID, Member: "lead", OriginalThreadID: summary.Codex.ThreadID}), nil
				}
				return provider.Provider(slug, summary.Codex.ThreadID), nil
			}
			// The reusable settings projection omits modelProvider. Read only
			// that required native metadata field; never infer a default name.
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			var metadata struct {
				Thread struct {
					ID, Cwd, ModelProvider string
				} `json:"thread"`
			}
			if err := client.Client.Request(ctx, "thread/read", map[string]any{"threadId": summary.Codex.ThreadID, "excludeTurns": true}, &metadata); err != nil {
				return "", err
			}
			if metadata.Thread.ID != summary.Codex.ThreadID || metadata.Thread.Cwd != filepath.Join(workspace, "work", slug) || metadata.Thread.ModelProvider == "" {
				return "", errors.New("monitor effective native provider cannot be verified")
			}
			return metadata.Thread.ModelProvider, nil
		},
	}
	return &monitoroperation.Service{Store: store, Client: client.Client, LaunchSocket: socket,
		StartUtility: func(ctx context.Context, op monitoroperation.Operation, environment map[string]string, settings codex.ThreadSettings) (string, error) {
			return client.StartMonitorUtility(ctx, monitorUtilityProof(op), environment, settings)
		},
		SendUtility: func(ctx context.Context, op monitoroperation.Operation) (codex.SendReceipt, error) {
			return client.SendMonitorUtility(ctx, monitorUtilityProof(op), op.Launch.Envelope, op.Launch.MessageID, op.Launch.Options)
		},
		ResolveLead: authority.ResolveLead, Resolve: authority.Resolve,
		LockSession: func(ctx context.Context, slug string) (func(), error) {
			release, err := authority.LockSession(ctx, slug)
			if err != nil {
				return nil, err
			}
			teams, err := teamruntime.NewStore(state, workspace)
			if err != nil {
				release()
				return nil, err
			}
			teamRelease, err := teams.LockOperation(ctx, slug)
			if err != nil {
				release()
				return nil, err
			}
			return func() { teamRelease(); release() }, nil
		},
		// Resolve also authenticates source reports and receipt-only recovery.
		// Maintenance holds only new effects, never those completion paths.
		Admit: func(ctx context.Context, owner monitoroperation.Owner) error {
			if err := maintenance.RequireAdmission(state, monitorMaintenanceProfile(state, client.HostProfile), workspace); err != nil {
				return err
			}
			return authority.Admit(ctx, owner)
		},
		Activate: func(ctx context.Context, owner monitoroperation.Owner, thread string) error {
			if err := maintenance.RequireAdmission(state, monitorMaintenanceProfile(state, client.HostProfile), workspace); err != nil {
				return err
			}
			return authority.Activate(ctx, owner, thread)
		},
		CheckResolution: (monitoroperation.Lifecycle{Store: store, Client: client}).ProveQuiescent,
		Policy: func(context.Context, monitoroperation.Owner) (monitoroperation.UtilityPolicy, error) {
			installed, err := agentteams.LoadInstalled(packageRoot)
			if err != nil {
				return monitoroperation.UtilityPolicy{}, err
			}
			if !installed.Managed || installed.Catalog == nil {
				return monitoroperation.UtilityPolicy{}, errors.New("monitor requires an installed verification utility policy")
			}
			metadata := installed.Metadata.AgentTeams
			pin := agentteams.CatalogPin{PackagePath: packageRoot, CatalogPath: metadata.Catalog.Path,
				CatalogDigest: metadata.Catalog.Digest, SchemaVersion: metadata.Catalog.SchemaVersion,
				MetadataSchema: metadata.MetadataSchema, Generator: metadata.Generator,
				NativeAdapter: metadata.NativeAdapter, Capacity: metadata.Capacity}
			retained, err := agentteams.LoadPinned(packageRoot, pin)
			if err != nil {
				return monitoroperation.UtilityPolicy{}, err
			}
			return monitoroperation.PolicyFromCatalog(packageRoot, &retained, installed.Catalog)
		}}, nil
}

func monitorUtilityProof(op monitoroperation.Operation) workspacecodex.MonitorUtility {
	return workspacecodex.MonitorUtility{
		Workspace: op.Workspace, Slug: op.Owner.Slug, Root: op.Owner.RootThreadID, Lead: op.Owner.LeadTarget(),
		Incarnation: op.Owner.Incarnation, Socket: op.Owner.Socket, SocketEpoch: op.Owner.SocketEpoch, Provider: op.Owner.Provider,
		RuntimeSchema: op.Owner.RuntimeSchema, OperationID: op.ID, ProjectID: op.Launch.ProjectID, ThreadID: op.Launch.ThreadID,
		BootstrapMarker: op.Launch.BootstrapMarker, ActivatedEpoch: op.Launch.ActivatedEpoch,
	}
}

func monitorProviderState(workspace, stateRoot, socket string) (*codexproviders.State, error) {
	name := os.Getenv("DEV_WORKSPACE_NAME")
	if name == "" {
		return nil, nil
	}
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if errors.Is(err, os.ErrNotExist) {
		path, pathErr := codexproviders.StatePath(stateRoot, name)
		if pathErr != nil {
			return nil, pathErr
		}
		if _, stateErr := os.Lstat(path); errors.Is(stateErr, os.ErrNotExist) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	state, err := codexproviders.ReadState(stateRoot, name, workspace, socket, catalog)
	return &state, err
}

func monitorCaller(ctx context.Context, store *monitoroperation.Store, workspace, thread string, request monitorRequest, authorities ...monitoroperation.NativeAuthority) (monitoroperation.Owner, error) {
	var leadErr error
	if request.Action != "report" {
		owner, err := monitoroperation.ResolveLead(workspace, thread)
		// Partial inventory cannot grant fresh authority. One native pass may
		// only disprove uniqueness before exact retained receipt recovery.
		if errors.Is(err, monitoroperation.ErrLeadInventory) && len(authorities) == 1 {
			if _, ambiguity := authorities[0].ResolveCaller(thread); errors.Is(ambiguity, monitoroperation.ErrAmbiguousLead) {
				err = ambiguity
			}
		} else if err != nil && !errors.Is(err, monitoroperation.ErrAmbiguousLead) && len(authorities) == 1 {
			// An ordinary legacy refusal may instead be a schema3 caller.
			owner, err = authorities[0].ResolveCaller(thread)
		}
		if err == nil {
			return owner, nil
		}
		leadErr = err
		if errors.Is(err, monitoroperation.ErrAmbiguousLead) || (request.Action != "status" && request.Action != "resolve") {
			return monitoroperation.Owner{}, err
		}
		// Only an explicitly named, unchanged retained owner can recover a
		// receipt without a current lead lookup. This grants no new launch.
		id := request.ID
		if request.Action == "resolve" {
			id = request.Resolution.OperationID
		}
		if id != "" {
			if op, err := store.Get(ctx, id); err == nil && op.Owner.LeadTarget() == thread {
				return monitorRecoveryResult(workspace, op, thread, leadErr)
			}
			if observer, err := store.GetObserver(ctx, id); err == nil && observer.Driver == "direct-ci" && request.Action == "status" {
				return monitorRecoveryResult(workspace, monitoroperation.Operation{Workspace: observer.Workspace, Owner: observer.Owner}, thread, leadErr)
			}
		}
	}
	if request.Action == "report" || request.Action == "status" {
		operation, err := store.ResolveReporter(ctx, thread)
		if err == nil || !errors.Is(leadErr, monitoroperation.ErrLeadInventory) {
			return operation.Owner, err
		}
	}
	return monitoroperation.Owner{}, leadErr
}

func monitorRecoveryResult(workspace string, op monitoroperation.Operation, thread string, leadErr error) (monitoroperation.Owner, error) {
	owner, err := monitorRecoveryOwner(workspace, op, thread)
	if err != nil && errors.Is(leadErr, monitoroperation.ErrLeadInventory) {
		return monitoroperation.Owner{}, leadErr
	}
	return owner, err
}

func monitorRecoveryOwner(workspace string, op monitoroperation.Operation, thread string) (monitoroperation.Owner, error) {
	if thread != op.Owner.LeadTarget() || op.Workspace != workspace {
		return monitoroperation.Owner{}, errors.New("monitor recovery caller changed")
	}
	summary, err := session.Find(workspace, op.Owner.Slug)
	if err != nil || summary.Codex.ThreadID != op.Owner.RootThreadID || summary.Codex.SocketPath != op.Owner.Socket || summary.Creation.State == "creating" {
		return monitoroperation.Owner{}, errors.New("monitor recovery retained owner changed")
	}
	incarnation, err := session.ObservationIdentity(workspace, op.Owner.Slug, filepath.Join(workspace, summary.Root, summary.Slug), op.Owner.RootThreadID)
	if err != nil || incarnation != op.Owner.Incarnation {
		return monitoroperation.Owner{}, errors.New("monitor recovery incarnation changed")
	}
	progress, err := session.PendingLifecycleProgress(workspace, op.Owner.Slug)
	if err != nil {
		return monitoroperation.Owner{}, err
	}
	if progress != nil {
		if progress.Operation != "archive" && progress.Operation != "delete" ||
			progress.RootRecorded && (progress.RetainedThreadID == nil || *progress.RetainedThreadID != op.Owner.RootThreadID) {
			return monitoroperation.Owner{}, errors.New("monitor recovery lifecycle owner changed")
		}
	} else if summary.Archived {
		return monitoroperation.Owner{}, errors.New("monitor recovery session is retired")
	}
	// Completed tracking under work/ can still need monitor evidence before
	// archive. Only exact status and resolve use this recovery owner.
	owner := op.Owner
	if epoch, err := session.SocketIdentity(owner.Socket); err == nil {
		owner.SocketEpoch = epoch
	}
	return owner, nil
}

func reconcileMonitorReceipts(ctx context.Context, service *monitoroperation.Service, client *workspacecodex.Client, id, caller string) error {
	op, err := service.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	unlock, err := service.LockSession(ctx, op.Owner.Slug)
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := service.Store.Lock(ctx, id)
	if err != nil {
		return err
	}
	defer tx.Close()
	if caller != tx.Operation.Owner.LeadTarget() && caller != tx.Operation.Launch.ThreadID {
		return errors.New("monitor receipt recovery caller changed")
	}
	if _, err := monitorRecoveryOwner(tx.Operation.Workspace, *tx.Operation, tx.Operation.Owner.LeadTarget()); err != nil {
		return err
	}
	// Keep every recovered receipt even when another original send is unknown.
	_ = monitoroperation.ReconcileMonitorEvents(ctx, tx.Operation, monitoroperation.NativeDelivery{Client: client})
	return tx.Save()
}

func monitorMaintenanceProfile(root, profile string) string {
	if profile != "" {
		return profile
	}
	if selected := os.Getenv("DEV_WORKSPACES_PROFILE"); selected != "" {
		return selected
	}
	return filepath.Join(root, "profile")
}

// This runs under the utility's command tool, outside the bounded MCP call.
func monitorSourceCommand(args []string) error {
	if len(args) != 3 {
		return errors.New("monitor-source requires state root, workspace and operation ID")
	}
	store, err := monitoroperation.NewStore(args[0], args[1])
	if err != nil {
		return err
	}
	thread := os.Getenv("CODEX_THREAD_ID")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	op, err := store.Get(ctx, args[2])
	if err != nil {
		return err
	}
	epoch, err := session.SocketIdentity(op.Owner.Socket)
	if err != nil || epoch != op.Owner.SocketEpoch {
		return errors.New("monitor source native runtime changed")
	}
	service := monitoroperation.Service{Store: store, LaunchSocket: op.Owner.Socket}
	if op.Launch.Receipt == nil {
		client := newTransitionClient(op.Owner.Socket, args[1], args[0])
		defer client.Close()
		service.Client = client.Client
	}
	cmd, err := service.StartSource(ctx, args[2], thread)
	if cmd == nil {
		return err
	}
	waitErr := cmd.Wait()
	if err != nil {
		return errors.Join(err, waitErr)
	}
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		os.Exit(128 + int(status.Signal()))
	}
	if cmd.ProcessState.ExitCode() > 0 {
		os.Exit(cmd.ProcessState.ExitCode())
	}
	return waitErr
}

func monitorLaunchProof(executable, workspace, stateRoot, socket string) monitoroperation.LaunchReceiptProof {
	return func(ctx context.Context, request monitoroperation.LaunchReceiptRequest) (monitoroperation.LaunchReceiptResult, error) {
		if request.Workspace != workspace || request.Owner.Socket != socket {
			return monitoroperation.LaunchReceiptResult{}, errors.New("monitor receipt namespace changed")
		}
		helper := executable
		if helper == "" {
			var err error
			helper, err = os.Executable()
			if err != nil {
				return monitoroperation.LaunchReceiptResult{}, err
			}
		}
		return monitoroperation.RunLaunchReceiptProofProcess(ctx, helper, []string{"monitor-launch-proof"}, stateRoot, request)
	}
}

func monitorLaunchProofCommand(args []string, input io.Reader, output io.Writer) error {
	if len(args) != 0 {
		return errors.New("monitor launch proof accepts only private input")
	}
	return monitoroperation.ServeLaunchReceiptProof(input, output,
		func(stateRoot string, request monitoroperation.LaunchReceiptRequest) (monitoroperation.LaunchReceiptResult, error) {
			client := newTransitionClient(request.Owner.Socket, request.Workspace, stateRoot)
			defer client.Close()
			return monitoroperation.LookupLaunchReceipt(context.Background(), client.Client, request)
		})
}

func managedMonitorSource(args []string) error {
	if len(args) != 5 {
		return errors.New("invalid managed monitor source")
	}
	store := monitoroperation.ManagedStore{Root: args[0], Workspace: args[1]}
	return store.RunLocal(monitoroperation.ManagedKey{Slug: args[2], ID: args[3]}, args[4])
}
