package main

import (
	"context"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

const snajpagentPairedForkPath = "/etc/dev-workspaces/snajpagent-paired-fork.json"

func bindSnajpagentPairedFork(pair *portalweb.SnajpagentPairedWriter, authority snajpagentNewAuthority, load func() ([]byte, error)) {
	if authority.GatewayTurns != "write" {
		return
	}
	pair.CheckWholeFork = func(ctx context.Context) error {
		if err := pair.Check(ctx); err != nil {
			return err
		}
		data, err := load()
		if err != nil {
			return errSnajpagentNewAuthority
		}
		var current struct {
			Schema         int    `json:"schema"`
			WorkspaceName  string `json:"workspace_name"`
			WorkspaceRoot  string `json:"workspace_root"`
			DestinationApp string `json:"destination_app"`
			ForkTransfer   bool   `json:"fork_transfer"`
		}
		if decodeSnajpagentInstalledObject(data, &current, "schema", "workspace_name", "workspace_root", "destination_app", "fork_transfer") != nil ||
			current.Schema != 1 || current.WorkspaceName != authority.WorkspaceName || current.WorkspaceRoot != authority.WorkspaceRoot ||
			current.DestinationApp != pair.PackageRoot || !current.ForkTransfer {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
}
