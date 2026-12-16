package workspacecodex

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/session"
)

// MonitorUtility comes from the exact locked operation. It grants no generic
// conversation access. The adapter verifies its live authority before use.
type MonitorUtility struct {
	Workspace, Slug, Root, Lead, Incarnation, Socket, SocketEpoch, Provider string
	OperationID, ProjectID, ThreadID, BootstrapMarker, ActivatedEpoch       string
	RuntimeSchema                                                           int
}

type monitorUtilityPurpose struct {
	utility  MonitorUtility
	method   string
	revision uint64
	used     bool
}

type monitorUtilityKey struct{}

func (c *Client) StartMonitorUtility(ctx context.Context, utility MonitorUtility, environment map[string]string, settings codex.ThreadSettings) (string, error) {
	if utility.ThreadID != "" || utility.BootstrapMarker != "" || utility.ActivatedEpoch != "" || settings.ProjectID != utility.ProjectID || settings.ModelProvider != utility.Provider {
		return "", errors.New("monitor utility creation identity changed")
	}
	revision, err := c.verifyMonitorUtility(ctx, utility)
	if err != nil {
		return "", err
	}
	purpose := &monitorUtilityPurpose{utility: utility, method: "thread/start", revision: revision}
	return c.Client.StartThreadWithSettings(context.WithValue(ctx, monitorUtilityKey{}, purpose), filepath.Join(c.workspace, "work", utility.Slug), environment, settings)
}

func (c *Client) SendMonitorUtility(ctx context.Context, utility MonitorUtility, envelope, messageID string, options codex.TurnOptions) (codex.SendReceipt, error) {
	if utility.ThreadID == "" || utility.BootstrapMarker == "" || utility.ActivatedEpoch == "" || envelope == "" || messageID == "" {
		return codex.SendReceipt{}, &codex.MessageNotSentError{Err: errors.New("monitor utility assignment identity is incomplete")}
	}
	revision, err := c.verifyMonitorUtility(ctx, utility)
	if err != nil {
		return codex.SendReceipt{}, &codex.MessageNotSentError{Err: err}
	}
	purpose := &monitorUtilityPurpose{utility: utility, method: "thread/resume", revision: revision}
	return c.Client.SendWithOptions(context.WithValue(ctx, monitorUtilityKey{}, purpose), utility.ThreadID, envelope, messageID, "monitor-launch:"+utility.OperationID, options)
}

func (c *Client) monitorUtilitySettings(ctx context.Context, req codex.LifecycleRequest, purpose *monitorUtilityPurpose) (codex.ThreadSettings, error) {
	u := purpose.utility
	cwd := filepath.Join(c.workspace, "work", u.Slug)
	if purpose.used || req.Method != purpose.method || req.ThreadID != u.ThreadID || req.Cwd != cwd && (req.Method != "thread/resume" || req.Cwd != "") {
		return codex.ThreadSettings{}, errors.New("monitor utility lifecycle purpose changed")
	}
	purpose.used = true
	revision, err := c.verifyMonitorUtility(ctx, u)
	if err != nil {
		return codex.ThreadSettings{}, err
	}
	if revision != purpose.revision {
		return codex.ThreadSettings{}, errors.New("monitor utility binding revision changed")
	}
	return codex.ThreadSettings{ModelProvider: u.Provider}, nil
}

func (c *Client) verifyMonitorUtility(ctx context.Context, u MonitorUtility) (uint64, error) {
	if err := c.maintenanceAdmission(); err != nil {
		return 0, err
	}
	if u.Workspace != c.workspace || !session.ValidSlug(u.Slug) || u.Socket != c.socket || u.Root == "" || u.Lead == "" || u.Provider == "" || u.OperationID == "" || u.ProjectID == "" || u.RuntimeSchema < 3 || u.ThreadID == u.Root || u.ThreadID == u.Lead {
		return 0, errors.New("monitor utility owner identity changed")
	}
	epoch, err := session.SocketIdentity(c.socket)
	if err != nil || epoch != u.SocketEpoch || u.ThreadID != "" && u.ActivatedEpoch != epoch {
		return 0, errors.New("monitor utility native epoch changed")
	}
	cwd := filepath.Join(c.workspace, "work", u.Slug)
	summary, err := session.Find(c.workspace, u.Slug)
	if err != nil || summary.Archived || summary.Terminal || summary.Codex.ThreadID != u.Root || summary.Codex.BindingSchema != u.RuntimeSchema || session.RequireRetainedReady(summary, c.socket) != nil {
		return 0, errors.New("monitor utility session is no longer ready")
	}
	incarnation, err := session.ObservationIdentity(c.workspace, u.Slug, cwd, u.Root)
	if err != nil || incarnation != u.Incarnation {
		return 0, errors.New("monitor utility session incarnation changed")
	}
	if pending, err := session.PendingLifecycle(c.workspace, u.Slug); err != nil || pending != "" {
		return 0, errors.New("monitor utility session lifecycle is unresolved")
	}
	state, err := c.providerState()
	if err != nil || state == nil || state.BlocksSession(u.Slug, u.Root) {
		return 0, errors.New("monitor utility provider binding is unavailable")
	}
	authority, err := session.LoadRuntimeAuthority(filepath.Join(filepath.Dir(c.socket), "authority"), u.Slug, c.workspace)
	if err != nil {
		return 0, err
	}
	lead, err := authority.ResolveCodexBinding(summary, *state, "lead", u.Root, true)
	if err != nil || lead.ThreadID != u.Lead || lead.Provider != u.Provider {
		return 0, errors.New("monitor utility effective lead binding changed")
	}
	for _, binding := range state.Bindings {
		for original, conversation := range binding.Conversations {
			if u.ThreadID != "" && (original == u.ThreadID || conversation.ThreadID == u.ThreadID) {
				return 0, errors.New("monitor utility is a managed conversation")
			}
		}
	}
	recovery, err := (session.RecoveryStore{Root: c.RecoveryRoot, Workspace: c.workspace}).Load(u.Slug)
	if err != nil || recovery.ThreadID != u.Root || recovery.SocketPath != u.Socket || !recovery.Active(u.Lead, epoch) || u.ThreadID != "" && !recovery.Active(u.ThreadID, epoch) {
		return 0, errors.New("monitor utility execution is held")
	}
	project, err := c.Client.ReadProject(ctx, u.ProjectID)
	if err != nil || project.ID != u.ProjectID || project.Name != "monitor "+u.OperationID {
		return 0, errors.New("monitor utility project identity changed")
	}
	if u.ThreadID != "" {
		metadata, err := c.ReadThreadMetadata(ctx, u.ThreadID, false)
		if err != nil || metadata.ID != u.ThreadID || metadata.Cwd != cwd || metadata.ModelProvider != u.Provider || metadata.ProjectID == nil || *metadata.ProjectID != u.ProjectID || metadata.ForkedFromID != "" {
			return 0, errors.New("monitor native utility identity changed")
		}
		if metadata.Path == nil || !canonicalArchivePath(c.CodexHome) || !canonicalArchivePath(*metadata.Path) ||
			!archivePathWithin(filepath.Join(c.CodexHome, "sessions"), *metadata.Path) {
			return 0, errors.New("monitor utility has no active rollout")
		}
		if err := c.VerifyHeadlessBootstrap(ctx, u.ThreadID, cwd, u.ProjectID, u.BootstrapMarker); err != nil {
			return 0, errors.New("monitor native utility bootstrap cannot be verified")
		}
	}
	return lead.Revision, nil
}
