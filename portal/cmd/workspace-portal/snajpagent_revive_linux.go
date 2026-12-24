//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/session"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func handleSnajpagentManagedResume(args []string, preflight bool) error {
	moved := preflight && len(args) > 0 && args[0] == "--moved-tracking"
	if moved {
		args = args[1:]
	}
	if len(args) == 0 || !snajpagentArchiveID.MatchString(args[0]) {
		return errSnajpagentArchive
	}
	operation := args[0]
	options, err := parseSnajpagentArchive(args[1:])
	if err != nil {
		return err
	}
	options.kind = "revive"
	if moved {
		options.revivePreparation = operation
	} else if !preflight {
		options.reviveContinuation = operation
	}
	scope, err := openSnajpagentArchiveCommand(options)
	if err != nil {
		return err
	}
	defer scope.close()
	bindings := session.BackendBindingStore{Root: options.stateRoot, Workspace: options.workspace}
	if binding, err := bindings.LoadRetained(options.slug); err == nil {
		scope.extendReviveDeadline(binding, preflight)
	}
	if preflight {
		proof := scope.preflightOptions(nil)
		proof.Operation, proof.OperationID, proof.ArchivedFrom = "revive", operation, options.operation
		var digest string
		if moved {
			progress, err := session.PendingLifecycleProgress(options.workspace, options.slug)
			if err != nil || progress == nil || progress.Operation != "revive" || progress.JournalID != operation ||
				progress.ManagedRevive == nil || progress.ManagedRevive.ArchiveOperation != options.operation {
				return errSnajpagentArchive
			}
			digest = progress.ManagedRevive.ArchiveSHA256
		} else {
			digest, err = portalweb.PreflightSnajpagentArchivedResume(scope.ctx, proof)
		}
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

func (s *snajpagentArchiveCommandScope) extendReviveDeadline(binding session.BackendBinding, preflight bool) {
	if s.ctx.Err() != nil {
		return
	}
	budget := 60 * time.Second
	if snajpagentFullLifecycleBudgetBinding(binding) {
		if !preflight {
			budget = 180 * time.Second
		}
	} else if preflight || binding.Backend != "snajpagent" || binding.State != "ready" ||
		binding.Revision != 3 || len(binding.Conversations) != 1 ||
		binding.Conversations[0].Address != "lead" || binding.Conversations[0].State != "ready" {
		return
	}
	// Solo continuation needs time to verify the live lead after recovery.
	// All extensions still expire relative to the original command entry.
	s.cancel()
	s.ctx, s.cancel = context.WithDeadline(context.Background(), s.started.Add(budget))
}
