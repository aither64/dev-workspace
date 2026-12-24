//go:build linux

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func handleSnajpagentRuntime(args []string) error {
	if len(args) > 0 && args[0] == "recovery-continue" {
		return handleSnajpagentRecoveryContinue(args[1:])
	}
	if len(args) > 0 && args[0] == "provision-managed" {
		return handleSnajpagentManagedProvision(args[1:], verifySnajpagentGatewayTurnsPackage)
	}
	if len(args) > 0 && args[0] == "retained-inventory" {
		return handleSnajpagentInventory(args[1:])
	}
	if len(args) > 0 && args[0] == "worktree" {
		return handleSnajpagentWorktree(args[1:])
	}
	if len(args) > 0 && args[0] == "archive-preflight" {
		return handleSnajpagentArchivePreflight(args[1:])
	}
	if len(args) > 0 && args[0] == "archive-continue" {
		return handleSnajpagentArchiveContinue(args[1:])
	}
	if len(args) > 0 && (args[0] == "delete-preflight" || args[0] == "delete-continue") {
		return handleSnajpagentDelete(args[1:], args[0] == "delete-continue")
	}
	if len(args) > 0 && (args[0] == "revive-preflight" || args[0] == "revive-continue") {
		return handleSnajpagentManagedResume(args[1:], args[0] == "revive-preflight")
	}
	if len(args) > 0 && args[0] == "attach-lead" {
		return handleSnajpagentAttach(args[1:])
	}
	if (len(args) != 11 && len(args) != 13) || args[0] != "supervise" || args[1] != "--launch-request" ||
		args[3] != "--instance" || args[5] != "--request" || args[7] != "--digest" || args[9] != "--instance-dir" {
		return supervisor.ErrIdentity
	}
	var auth string
	if len(args) == 13 {
		if args[11] != "--auth-dir" || args[12] == "" {
			return supervisor.ErrIdentity
		}
		auth = args[12]
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	launch := supervisor.Launch{
		LaunchRequest: args[2], InstanceID: args[4], RequestID: args[6], Digest: args[8], InstanceDirectory: args[10],
		CredentialsDir: os.Getenv("CREDENTIALS_DIRECTORY"), InvocationID: os.Getenv("INVOCATION_ID"), AuthDirectory: auth,
	}
	descriptor, err := launch.ReadDescriptor()
	if err != nil {
		return err
	}
	launch.Team = installedSnajpagentSupervisorTeam(ctx, args[10], auth, launch.Digest, descriptor)
	return supervisor.Run(ctx, launch)
}
