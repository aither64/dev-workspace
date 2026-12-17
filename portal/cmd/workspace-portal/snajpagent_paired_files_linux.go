package main

import (
	"context"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

const snajpagentPairedFilesPath = "/etc/dev-workspaces/snajpagent-paired-files.json"

type snajpagentPairedFilePermissions struct {
	Schema       int    `json:"schema"`
	Workspace    string `json:"workspace_name"`
	Root         string `json:"workspace_root"`
	DirectUpload *bool  `json:"direct_upload"`
	Recovery     *bool  `json:"recovery"`
	Download     *bool  `json:"download"`
}

// Files have their own live permissions. Supervisors and lifecycle commands
// keep the complete original authority they already verify.
func bindSnajpagentPairedFiles(pair *portalweb.SnajpagentPairedWriter, authority snajpagentNewAuthority, load func() ([]byte, error)) {
	permission := func(allowed func(snajpagentPairedFilePermissions) bool) func(context.Context) error {
		return func(ctx context.Context) error {
			if err := pair.Check(ctx); err != nil {
				return err
			}
			data, err := load()
			if err != nil {
				return errSnajpagentNewAuthority
			}
			var current snajpagentPairedFilePermissions
			if decodeSnajpagentInstalledObject(data, &current, "schema", "workspace_name", "workspace_root",
				"direct_upload", "recovery", "download") != nil || current.Schema != 1 ||
				current.Workspace != authority.WorkspaceName || current.Root != authority.WorkspaceRoot ||
				current.DirectUpload == nil || current.Recovery == nil || current.Download == nil || !allowed(current) {
				return errSnajpagentNewAuthority
			}
			return ctx.Err()
		}
	}
	if authority.GatewayTurns == "write" {
		pair.CheckDirectUpload = permission(func(p snajpagentPairedFilePermissions) bool { return *p.DirectUpload })
	}
	pair.CheckFileRecovery = permission(func(p snajpagentPairedFilePermissions) bool { return *p.Recovery })
	pair.CheckFileDownload = permission(func(p snajpagentPairedFilePermissions) bool { return *p.Download })
}
