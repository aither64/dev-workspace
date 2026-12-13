//go:build linux

package main

import (
	"encoding/json"
	"os"

	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func handleSnajpagentManagedResume(args []string, preflight bool) error {
	if len(args) == 0 || !snajpagentArchiveID.MatchString(args[0]) {
		return errSnajpagentArchive
	}
	operation := args[0]
	options, err := parseSnajpagentArchive(args[1:])
	if err != nil {
		return err
	}
	options.kind = "revive"
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return err
	}
	defer scope.close()
	if preflight {
		proof := scope.preflightOptions(nil)
		proof.Operation, proof.OperationID, proof.ArchivedFrom = "revive", operation, options.operation
		digest, err := portalweb.PreflightSnajpagentArchivedResume(scope.ctx, proof)
		if err != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			Schema int    `json:"schema"`
			Digest string `json:"archive_sha256"`
		}{Schema: 1, Digest: digest})
	}
	if _, err := portalweb.ResumeSnajpagentArchivedLead(scope.ctx, portalweb.SnajpagentManagedResumeOptions{
		Config: scope.config, Slug: options.slug, ArchiveOperationID: options.operation, OperationID: operation,
		Transition: scope.transition, Creation: scope.creation, Runtime: scope.runtime, Check: scope.check,
	}); err != nil || scope.check(scope.ctx) != nil {
		return errSnajpagentArchive
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Schema      int    `json:"schema"`
		OperationID string `json:"operation_id"`
		Status      string `json:"status"`
	}{Schema: 1, OperationID: operation, Status: "resumed"})
}
