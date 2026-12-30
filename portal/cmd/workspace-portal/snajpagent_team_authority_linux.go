//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/stop"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/tasks"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

type snajpagentTeamPaths struct {
	Schema        int    `json:"schema"`
	Registry      string `json:"registry"`
	UserStateRoot string `json:"user_state_root"`
	HostProfile   string `json:"host_profile"`
	AuthorityDir  string `json:"authority_dir"`
}

func installedSnajpagentSupervisorTeam(ctx context.Context, instance, auth, digest string, descriptor supervisor.Descriptor) *supervisor.TeamAuthority {
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || authority.Schema != snajpagentGatewayTurnsSchema || authority.OwnerUID != os.Geteuid() ||
		auth != snajpagentNewAuthDirectory(authority) || filepath.Dir(instance) != filepath.Join(authority.StateRoot, "instances") {
		return nil
	}
	path, err := os.Executable()
	if err != nil {
		return nil
	}
	app := filepath.Dir(filepath.Dir(path))
	if path != filepath.Join(app, "bin", "workspace-portal") {
		return nil
	}
	paths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil {
		return nil
	}
	original, err := filepath.EvalSymlinks(paths.HostProfile)
	if err != nil {
		return nil
	}
	options := serveOptions{
		workspace: authority.WorkspaceRoot, workspaceName: authority.WorkspaceName,
		userStateRoot: paths.UserStateRoot, registrationMarker: paths.Registry, packageRoot: original,
		hostProfile: paths.HostProfile, authorityDir: paths.AuthorityDir, pairedCommand: true,
		transitionLock: filepath.Join(paths.UserStateRoot, "transition.lock"),
	}
	updateSource, checkCurrent, err := installedSnajpagentUpdateSupervisor(ctx, authority, paths, options, descriptor, app, digest)
	if err != nil {
		return nil
	}
	var selected *portalServingSelection
	var openRecovery func(context.Context, supervisor.Observation) (portalweb.SnajpagentRecoverySupervisorProof, bool, error)
	var finish portalweb.SnajpagentReleasedRecoveryCheck
	var recovered bool
	if updateSource == "" {
		selected, openRecovery, finish, recovered, err = installedSnajpagentRecoverySupervisor(ctx, authority, paths, options, descriptor, app)
	}
	if recovered {
		if err != nil || selected == nil || selected.recoveryPackage != app {
			return nil
		}
		checkCurrent = func(ctx context.Context) error {
			if err := selected.check(); err != nil {
				return err
			}
			return ctx.Err()
		}
	} else if app != original && updateSource == "" {
		selection, err := openFreshPortalServingSelection(options)
		if err != nil {
			return nil
		}
		pair, err := preparePairedSnajpagentWriter(ctx, options, authority, selection, app)
		if err != nil || pair.PackageRoot != app {
			return nil
		}
		checkCurrent = pair.Check
	}

	catalog, err := loadSnajpagentTeamCatalog(app)
	if err != nil {
		return nil
	}
	native, err := snajpagentReadNative(app)
	if err != nil {
		return nil
	}
	if checkCurrent == nil {
		checkCurrent = func(ctx context.Context) error { return paths.checkCurrent(ctx, app, authority, native) }
	}
	if checkCurrent(ctx) != nil {
		return nil
	}
	checkDirectMenu := bindSnajpagentDirectMenu(authority, newSnajpagentNativeDirectCheck(app, checkCurrent))
	checkAuthority := func(ctx context.Context, write bool) error {
		if write && authority.GatewayTurns != "write" {
			return errSnajpagentNewAuthority
		}
		if err := maintenance.RequireAdmission(paths.UserStateRoot, paths.HostProfile, authority.WorkspaceRoot); err != nil {
			return err
		}
		// The canonical startup app supplies this invocation's immutable
		// catalog. Recheck current authority and selection on every use.
		return checkCurrent(ctx)
	}
	config := portalweb.SnajpagentTeamConfig{PackageRoot: app, HostStateRoot: authority.StateRoot, AuthorityDir: paths.AuthorityDir,
		Catalog: catalog, CheckDirectProviderMenu: checkDirectMenu, OrdinaryUpdateSource: updateSource,
		IRCWatchPaths: []portalweb.IRCAuthorityPath{
			// checkCurrent already reloads the New declaration before each
			// effect and on the Room timer. NixOS replaces it on activation
			// even when the effective authorization is unchanged.
			{Path: paths.Registry, Component: supervisor.IRCRoomComponentRegistry},
			{Path: paths.HostProfile, Component: supervisor.IRCRoomComponentProfile},
			{Path: options.transitionLock, Component: supervisor.IRCRoomComponentTransition},
		}, Scope: portalweb.SnajpagentReceiptScope{
			WorkspaceName: authority.WorkspaceName, Workspace: authority.WorkspaceRoot, UserStateRoot: paths.UserStateRoot,
		}, Check: func(ctx context.Context, transition *os.File, write bool) error {
			if !validSnajpagentColdTransition(options, transition) {
				return errSnajpagentNewAuthority
			}
			return checkAuthority(ctx, write)
		}, CheckIRCRoomWatch: func(ctx context.Context, transition *os.File) error {
			if !validSnajpagentColdTransitionFile(options, transition) {
				return errSnajpagentNewAuthority
			}
			return checkAuthority(ctx, true)
		}, CheckGoalPolicy: func(ctx context.Context) error {
			if !authority.GoalPolicy {
				return errSnajpagentNewAuthority
			}
			return checkCurrent(ctx)
		}}
	config.OpenRecovery, config.CheckReleasedRecovery = openRecovery, finish
	if recovered && openRecovery == nil {
		pair, _, err := composeSnajpagentCommandRecovery(options, authority, selected, checkCurrent)
		if err != nil {
			return nil
		}
		config.RecoveryWriterBoundaries, config.CheckRecoveryCommandPackage = pair.writerBoundaries, pair.checkPackage
		config.ReleasedColdSupervisor = true
	}
	config.RoomRecoveryAuthDirectory = auth
	config.CheckRoomRecoveryPackage = func(ctx context.Context, candidate string) (bool, error) {
		if updateSource != "" {
			return false, nil
		}
		if candidate != app {
			return false, errSnajpagentNewAuthority
		}
		return portalweb.CheckSnajpagentRoomRecoveryPackage(ctx, candidate, func(ctx context.Context) error {
			return checkAuthority(ctx, true)
		})
	}
	if err := config.SelectSnajpagentRoomRecovery(ctx); err != nil {
		return nil
	}
	config.OpenRoomRecoveryEnrollment = func(ctx context.Context) (*portalweb.SnajpagentEnrollmentPin, error) {
		executable, err := verifySnajpagentEnrollmentPair(app)
		if err != nil || executable != native {
			return nil, errSnajpagentEnrollment
		}
		return pinSnajpagentEnrollment(ctx, executable, auth, uint32(os.Geteuid()), func(ctx context.Context) error {
			return checkAuthority(ctx, true)
		})
	}
	team := portalweb.SnajpagentSupervisorTeam(config, authority.HostHelper)
	team.HostTools = func(worker supervisor.WorkerRequest) ([]supervisor.HostTool, error) {
		version, err := snajpagentHostToolsVersion(native)
		if err != nil || version == 0 {
			return nil, err
		}
		tool := supervisor.HostTool{Name: tasks.ToolName, Description: tasks.Description, Parameters: tasks.Schema(), LegacyTasks: version == 1}
		tool.Call = func(ctx context.Context, host supervisor.Observation, ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner, raw json.RawMessage) supervisor.HostResult {
			scoped := config
			scoped.Scope.Slug = host.Descriptor.Slug
			request, err := tasks.Decode(raw)
			if err != nil {
				return supervisor.HostResult{Status: "rejected", Text: err.Error()}
			}
			write := request.Action != "get" && request.Action != "list"
			op, err := portalweb.OpenSnajpagentTeamScope(ctx, scoped, write, false, "", nil)
			if err != nil {
				return supervisor.HostResult{Status: "rejected", Text: "The current task session is unavailable."}
			}
			defer op.Close(ctx)
			valid := op.Custody.Supervisor == host && host.Descriptor.Workspace == authority.WorkspaceRoot && host.Descriptor.AppStorePath == app
			if ref.Member == "lead" {
				valid = valid && op.Custody.Worker == ref && op.Custody.Owner == owner
			} else {
				proof, err := op.VerifyReadyMember(ctx, ref.Member, authority.HostHelper)
				valid = valid && err == nil && proof.WorkerRef == ref && proof.Worker.Owner == owner
			}
			if !valid || op.Check(ctx) != nil {
				return supervisor.HostResult{Status: "rejected", Text: "The current task caller is unavailable."}
			}
			caller := tasks.Caller{HostProfile: paths.HostProfile, AuthorityDir: paths.AuthorityDir, Root: paths.UserStateRoot, Workspace: authority.WorkspaceRoot, Slug: host.Descriptor.Slug, Identity: host.Descriptor.Incarnation, Actor: ref.Member, DevSession: filepath.Join(paths.HostProfile, "bin", "dev-session")}
			data, err := caller.ToolResult(ctx, request)
			if err != nil {
				status := "rejected"
				if tasks.Uncertain(err) {
					status = "unknown"
				}
				return supervisor.HostResult{Status: status, Text: tasks.PublicError(err)}
			}
			return supervisor.HostResult{Status: "committed", Object: data}
		}
		tools := []supervisor.HostTool{tool}
		if worker.Member == "lead" && version == 2 && config.Catalog.FullExecutionAccess() {
			monitor := supervisor.HostTool{Name: "monitor_operation", Description: monitoroperation.ManagedDescription, Parameters: monitoroperation.ManagedSchema()}
			monitor.Call = func(ctx context.Context, host supervisor.Observation, ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner, raw json.RawMessage) supervisor.HostResult {
				scoped := config
				scoped.Scope.Slug = host.Descriptor.Slug
				denied := supervisor.HostResult{Status: "rejected", Text: "Monitor requires the current managed lead."}
				if ref.Member != "lead" || host.Descriptor.Workspace != authority.WorkspaceRoot || host.Descriptor.AppStorePath != app {
					return denied
				}
				op, err := portalweb.OpenSnajpagentTeamScope(ctx, scoped, true, false, "", nil)
				if err != nil {
					return denied
				}
				defer op.Close(ctx)
				lead := op.Custody
				if lead.Supervisor != host || lead.Worker != ref || lead.Owner != owner || op.Check(ctx) != nil {
					return denied
				}
				conversation := agentbackend.ConversationRef{Session: agentbackend.SessionRef{Workspace: authority.WorkspaceRoot, Slug: host.Descriptor.Slug, Incarnation: lead.Binding.SessionIncarnation}, Member: "lead", Backend: "snajpagent", Incarnation: lead.Spec.LeadIncarnation, NativeID: owner.SessionID}
				store := monitoroperation.ManagedStore{Root: paths.UserStateRoot, Workspace: authority.WorkspaceRoot}
				prior, err := (stop.Store{Root: paths.UserStateRoot}).Load(conversation)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return denied
				}
				store.StopID = prior.OperationID
				store.HasHandoff = func(ctx context.Context, id string) (bool, error) {
					delivery, err := inputdelivery.OpenProvisionedManaged(ctx, paths.UserStateRoot, inputdelivery.ManagedProvisionScope{WorkspaceName: authority.WorkspaceName, Workspace: authority.WorkspaceRoot, StoreVersion: 2}, func(ctx context.Context, run func() error) error {
						if err := op.Check(ctx); err != nil {
							return err
						}
						return run()
					})
					if err != nil {
						return false, err
					}
					defer delivery.Close(context.WithoutCancel(ctx))
					_, err = delivery.LoadIntake(ctx, inputdelivery.ManagedIntakeKey{Session: conversation.Session, Member: "lead", Conversation: conversation.Incarnation, ID: id})
					if errors.Is(err, inputdelivery.ErrNotFound) {
						return false, nil
					}
					return err == nil, err
				}
				data, err := store.Call(ctx, conversation, supervisor.HostTurn(ctx), raw)
				if err != nil {
					var path *os.PathError
					if errors.As(err, &path) {
						return supervisor.HostResult{Status: "unknown", Text: "Check status with the same monitor ID."}
					}
					return supervisor.HostResult{Status: "rejected", Text: err.Error()}
				}
				return supervisor.HostResult{Status: "committed", Object: data}
			}
			tools = append(tools, monitor, managedCommunicationTool(config, app))
		}
		return tools, nil
	}
	return team
}

// Read capabilities only from the package of the qualified executable.
// A malformed or conflicting declaration must stop this launch.
func snajpagentHostToolsVersion(native string) (int, error) {
	dir := filepath.Join(filepath.Dir(filepath.Dir(native)), "share/snajpagent")
	version := 0
	for _, marker := range []struct {
		name, content string
		version       int
	}{
		{"host-tools", "2\n", 2}, {"host-tasks", "1\n", 1},
	} {
		data, err := os.ReadFile(filepath.Join(dir, marker.name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || string(data) != marker.content || version != 0 {
			return 0, errors.New("invalid Snajpagent host tool declaration")
		}
		version = marker.version
	}
	return version, nil
}

func readSnajpagentTeamPaths(hostHelper string) (snajpagentTeamPaths, error) {
	var paths snajpagentTeamPaths
	if !snajpagentStoreProgram(hostHelper, "workspace-snajpagent-host") {
		return paths, errSnajpagentNewAuthority
	}
	path := filepath.Join(filepath.Dir(filepath.Dir(hostHelper)), "share", "dev-workspace", "snajpagent-team-authority.json")
	data, err := readSnajpagentAuthorityFile(path, 0)
	if err != nil {
		return paths, err
	}
	if decodeSnajpagentInstalledObject(data, &paths, "schema", "registry", "user_state_root", "host_profile", "authority_dir") != nil ||
		paths.Schema != 1 || !canonicalAbsolutePath(paths.Registry) || !canonicalAbsolutePath(paths.UserStateRoot) ||
		!canonicalAbsolutePath(paths.HostProfile) || !canonicalAbsolutePath(paths.AuthorityDir) ||
		paths.UserStateRoot == "/" || paths.AuthorityDir == "/" {
		return snajpagentTeamPaths{}, errSnajpagentNewAuthority
	}
	return paths, nil
}

func (paths snajpagentTeamPaths) verifyPackage(app string, authority snajpagentNewAuthority, expectedNative string) error {
	opts := serveOptions{workspace: authority.WorkspaceRoot, packageRoot: app, hostProfile: paths.HostProfile}
	native, err := verifySnajpagentGatewayTurnsPackage(opts, authority)
	if err != nil || expectedNative != "" && native != expectedNative {
		return errSnajpagentNewAuthority
	}
	if enabled, err := supervisor.ReadManagedSessionMarker(app); err != nil || !enabled {
		return errSnajpagentNewAuthority
	}
	return nil
}

func loadSnajpagentTeamCatalog(app string) (*agentteams.Catalog, error) {
	policy, err := agentteams.LoadInstalled(app)
	if err != nil || !policy.Managed || policy.Catalog == nil || !policy.Catalog.FullExecutionAccess() {
		return nil, errSnajpagentNewAuthority
	}
	return policy.Catalog, nil
}

func (paths snajpagentTeamPaths) check(ctx context.Context, app string, authority snajpagentNewAuthority, expectedNative string) error {
	if err := paths.verifyCurrent(app, authority, expectedNative); err != nil {
		return err
	}
	if _, err := loadSnajpagentTeamCatalog(app); err != nil {
		return err
	}
	return workspaceRegistrationCheck(paths.Registry)(ctx, authority.WorkspaceName, authority.WorkspaceRoot)
}

func (paths snajpagentTeamPaths) checkCurrent(ctx context.Context, app string, authority snajpagentNewAuthority, expectedNative string) error {
	if err := paths.verifyCurrent(app, authority, expectedNative); err != nil {
		return err
	}
	return workspaceRegistrationCheck(paths.Registry)(ctx, authority.WorkspaceName, authority.WorkspaceRoot)
}

func (paths snajpagentTeamPaths) verifyCurrent(app string, authority snajpagentNewAuthority, expectedNative string) error {
	current, err := loadInstalledSnajpagentNewAuthority()
	if err != nil || current != authority || int(os.Geteuid()) != current.OwnerUID || current.Schema != snajpagentGatewayTurnsSchema {
		return errSnajpagentNewAuthority
	}
	reopened, err := readSnajpagentTeamPaths(current.HostHelper)
	if err != nil || reopened != paths {
		return errSnajpagentNewAuthority
	}
	return paths.verifyPackage(app, current, expectedNative)
}
