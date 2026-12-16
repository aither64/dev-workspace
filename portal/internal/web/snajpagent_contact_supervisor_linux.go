//go:build linux

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

func SnajpagentSupervisorContact(config SnajpagentTeamConfig) supervisor.ContactAuthority {
	store, err := communication.NewStore(config.Scope.UserStateRoot, config.Scope.Workspace)
	if err != nil || len(config.IRCWatchPaths) == 0 {
		return supervisor.ContactAuthority{}
	}
	refs := func(request supervisor.ContactRequest) [2]agentbackend.ConversationRef {
		return [2]agentbackend.ConversationRef{request.Binding.Leads[0].Conversation, request.Binding.Leads[1].Conversation}
	}
	return supervisor.ContactAuthority{
		Admit: func(ctx context.Context, request supervisor.ContactRequest, effect func() error) error {
			for _, witness := range request.Binding.Leads {
				scoped := config
				scoped.Scope.Slug = witness.Conversation.Session.Slug
				op, err := OpenSnajpagentTeamScope(ctx, scoped, true, false, "", nil)
				if err != nil {
					return err
				}
				defer op.Close(ctx)
				if snajpagentContactLead(op) != witness {
					return teamruntime.ErrSnajpagentTeamHeld
				}
				lead := op.Custody
				capable, err := snajpagentContactCapability(ctx, lead, lead.Supervisor.ControlGroup)
				if err != nil || !capable {
					return errors.Join(err, communication.ErrSnajpagentNativeContact)
				}
			}
			return store.WithSnajpagentContact(ctx, request.Binding.Grant, refs(request), effect)
		},
		Watch: func(ctx context.Context, request supervisor.ContactRequest, arm func(func() error)) error {
			paths := slices.Clone(config.IRCWatchPaths)
			owners := make([]unix.PollFd, 0, 4)
			defer func() {
				for _, owner := range owners {
					_ = unix.Close(int(owner.Fd))
				}
			}()
			for _, lead := range request.Binding.Leads {
				ref := lead.Conversation
				workspace, slug := ref.Session.Workspace, ref.Session.Slug
				for _, pid := range []int{int(lead.Owner.PID), lead.Supervisor.PID} {
					fd, err := unix.PidfdOpen(pid, 0)
					if err != nil {
						return err
					}
					owners = append(owners, unix.PollFd{Fd: int32(fd), Events: unix.POLLIN})
				}
				locks := filepath.Join(workspace, "worktrees", ".locks")
				digest := sha256.Sum256([]byte(workspace))
				paths = append(paths, filepath.Join(config.AuthorityDir, slug+".lock"),
					filepath.Join(config.Scope.UserStateRoot, "session-backends", hex.EncodeToString(digest[:]), slug+".json"),
					filepath.Join(locks, slug+".archive.json"), filepath.Join(locks, slug+".removal.json"), filepath.Join(locks, slug+".revive.json"))
			}
			watch, err := watchIRCAuthority(paths)
			if err != nil {
				return err
			}
			defer watch.close()
			checkGrant := store.WatchSnajpagentContact(request.Binding.Grant, refs(request))
			check := func(ctx context.Context) error {
				n, err := unix.Poll(owners, 0)
				if err != nil || n != 0 {
					return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
				}
				return errors.Join(watch.drain(), checkGrant(ctx))
			}
			if err := check(ctx); err != nil {
				return err
			}
			arm(watch.drain)
			// The communication state holds grants for unrelated pairs. Verify
			// only a changed state file and leave unaffected contacts connected.
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
					if err := check(ctx); err != nil {
						return err
					}
				}
			}
		},
	}
}

func snajpagentContactLead(op *SnajpagentTeamScope) supervisor.ContactLead {
	lead := op.leadCaller()
	return supervisor.ContactLead{Conversation: agentbackend.ConversationRef{Session: lead.Session,
		Backend: "snajpagent", Member: "lead", Incarnation: lead.Incarnation, NativeID: lead.Owner.SessionID},
		Supervisor: op.Custody.Supervisor.WorkerHost(), Owner: op.Custody.Owner}
}

func snajpagentContactCapability(ctx context.Context, lead sessionlaunch.LeadCustody, group string) (bool, error) {
	client, peer, err := ownerlaunch.ConnectView(ctx, filepath.Join(lead.Spec.InstanceDirectory, "members", "lead", "dotdir"),
		filepath.Join(lead.Spec.Descriptor.AppStorePath, "bin", "snajpagent"), lead.Owner, group)
	if err != nil {
		return false, err
	}
	return client.Supports(supervisor.IRCContactCapability), errors.Join(peer(ctx), client.Close())
}
