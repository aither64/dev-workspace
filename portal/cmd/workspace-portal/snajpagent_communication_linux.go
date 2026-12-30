//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

// Use the same tool contract as Codex, with the caller bound to the native
// host channel. The supervisor queues messages only. The serving portal
// owns delivery, including the recipient's current execution policy.
func managedCommunicationTool(config portalweb.SnajpagentTeamConfig, app string) supervisor.HostTool {
	spec := communicationMCPTool()
	tool := supervisor.HostTool{Name: spec["name"].(string), Description: spec["description"].(string), Parameters: spec["inputSchema"].(map[string]any)}
	tool.Description = "Portal lead messages are separate from IRC contacts. Check portal grants with list. The irc_state and peer_session routing rules apply only to irc_send. " + tool.Description
	tool.Call = func(ctx context.Context, host supervisor.Observation, ref supervisor.WorkerRequestRef, owner ownerlaunch.Owner, raw json.RawMessage) supervisor.HostResult {
		denied := supervisor.HostResult{Status: "rejected", Text: "Only the current lead can communicate with another session."}
		var request communication.Request
		if ref.Member != "lead" || host.Descriptor.Workspace != config.Scope.Workspace || host.Descriptor.AppStorePath != app {
			return denied
		}
		if teamMCPDecode(raw, &request) != nil || request.ReportPair != "" || request.GrantID != "" || request.ExchangePair != "" {
			return supervisor.HostResult{Status: "rejected", Text: "Invalid communication request."}
		}
		scoped := config
		scoped.Scope.Slug = host.Descriptor.Slug
		read := request.Action == "list" || request.Action == "history"
		op, err := portalweb.OpenSnajpagentTeamScope(ctx, scoped, !read, false, "", nil)
		if err != nil {
			return denied
		}
		defer op.Close(ctx)
		lead := op.Custody
		if lead.Supervisor != host || lead.Worker != ref || lead.Owner != owner || op.Check(ctx) != nil {
			return denied
		}
		scope := scoped.Scope
		service, err := (communication.Native{Workspace: scope.Workspace, StateRoot: scope.UserStateRoot, AuthorityDir: scoped.AuthorityDir}).Service()
		if err != nil {
			return denied
		}
		service.ResolveEndpoint = func(slug string) (communication.EndpointRecord, error) {
			return communication.EndpointFor(scope.Workspace, scope.UserStateRoot, slug, false)
		}
		caller, err := service.ResolveEndpoint(scope.Slug)
		if err != nil || caller.Snajpagent == nil || caller.Conversation().Session.Incarnation != lead.Binding.SessionIncarnation || caller.Conversation().Incarnation != lead.Spec.LeadIncarnation || caller.Conversation().NativeID != owner.SessionID {
			return denied
		}
		service.AuthorizeEndpoint = func(ctx context.Context, e communication.EndpointRecord) error {
			if e.Conversation() != caller.Conversation() {
				return errors.New("lead identity changed")
			}
			return op.Check(ctx)
		}
		service.Store.Schema2Write = func(ctx context.Context, run func() error) error {
			if err := op.Check(ctx); err != nil {
				return err
			}
			return run()
		}
		var view communication.EndpointView
		if read {
			view, err = service.ReadEndpoint(ctx, caller)
		} else {
			peer, lookup := service.ResolveEndpoint(request.Peer)
			if lookup != nil || communication.LeadPairScope(caller, peer) == "" {
				return supervisor.HostResult{Status: "rejected", Text: "Choose a current Codex or Snajpagent session in this workspace."}
			}
			view, err = service.RunLeadExchange(ctx, caller, request, communication.LeadPairScope(caller, peer))
		}
		if err != nil || op.Check(ctx) != nil {
			return supervisor.HostResult{Status: "unknown", Text: "Check the pair approval and history. Retry only with the same message ID and text."}
		}
		return managedCommunicationResult(view, request)
	}
	return tool
}

func managedCommunicationResult(view communication.EndpointView, request communication.Request) supervisor.HostResult {
	view = view.LeadMessages(request)
	for {
		data, err := json.Marshal(view)
		if err == nil && len(data) < 120*1024 {
			return supervisor.HostResult{Status: "committed", Object: data}
		}
		if len(view.Messages) < 2 {
			return supervisor.HostResult{Status: "unknown", Text: "Check the original message in Communication history."}
		}
		view.Messages = view.Messages[1:]
	}
}
