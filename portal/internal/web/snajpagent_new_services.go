package web

import (
	"context"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
)

// EnrollmentState is the installed native observer's local credential result.
type EnrollmentState string

const (
	EnrollmentValid      EnrollmentState = "valid"
	EnrollmentAbsent     EnrollmentState = "absent"
	EnrollmentExpired    EnrollmentState = "expired"
	EnrollmentRefreshDue EnrollmentState = "refresh_due"
	EnrollmentUnknown    EnrollmentState = "unknown"
)

// SnajpagentEnrollmentPin is private to one trusted operation. Its callbacks
// keep the installed directory open without exposing the descriptor to Web.
type SnajpagentEnrollmentPin struct {
	Directory sessionview.ManagedAuthDirectory
	Sample    func(context.Context) (EnrollmentState, error)
	Recheck   func(context.Context) error
	Close     func() error
}

// GatewayTurnsMode selects the paired gateway contract. The zero value
// keeps the legacy contract.
type GatewayTurnsMode string

const (
	GatewayTurnsRead  GatewayTurnsMode = "read"
	GatewayTurnsWrite GatewayTurnsMode = "write"
)

// SnajpagentNewServices is supplied only by trusted installed portal startup.
// SnajpagentRecoveryWriterBoundaries binds the terminal issuer proof to an
// already admitted receipt. It grants no transcript coverage.
type SnajpagentRecoveryWriterBoundaries func(SnajpagentReceiptScope, string) sessionlaunch.ReadRecoveryWriterBoundaries

// CheckAuthority reopens the root-managed declaration and checks the selected
// package. The creation owner independently checks registration and generation
// with its transition and destination locks held.
type SnajpagentNewServices struct {
	RecoveryWriterBoundaries SnajpagentRecoveryWriterBoundaries
	// CheckRecoveryCommandPackage is for retained commands after exact
	// custody and terminal handback have been established.
	CheckRecoveryCommandPackage func(context.Context, string) error
	// Qualified selected viewer for managed Full lead reports.
	CheckReportServing func() error
	// DurableSend requires a serving package and lifecycle paths that
	// understand retained durable Send intake before admitting any jobs.
	DurableSend                         bool
	DurableSendComposer                 bool
	HostStateRoot, HostHelper, NixStore string
	AuthDirectory, GatewayProvider      string
	CheckAuthority                      func(context.Context) error
	CheckSubscriptionEnrollment         func(context.Context) (EnrollmentState, error)
	OpenSubscriptionEnrollment          func(context.Context) (*SnajpagentEnrollmentPin, error)
	// CheckHistoryPair rechecks the declaration and exact qualified app/native
	// pair. It admits no action. The Web caller independently checks ingress
	// and the installed audience under its transition lock.
	CheckHistoryPair func(context.Context) error
	// Only the independently qualified Room selection may set this port.
	// False takes the strict legacy path. An error holds the landing.
	checkRoomLandingPair func(context.Context, session.BackendBinding) (bool, error)
	// CheckReleasedRecovery admits the scope of one completed recovery arm
	// through the terminal handback proof. Each caller still checks its rights.
	CheckReleasedRecovery SnajpagentReleasedRecoveryCheck
	// OpenHistoryReader qualifies a passive display helper for the proved writer.
	// A nil callback keeps the original reader and grants no live display mode.
	OpenHistoryReader func(context.Context, string) (string, error)
	// OpenRecoveryIntervalReader qualifies the passive helper only for the
	// checked recovered interval. A missing selection holds that interval.
	OpenRecoveryIntervalReader func(ctx context.Context, app, writer string) (string, error)
	// FailedDirectReaderMode qualifies the exact writer and passive reader
	// for a private proof. It grants no Send authority.
	FailedDirectReaderMode func(writer, reader string) history.FailedDirectProofMode
	// SupportsHistoryActivity applies only to the already qualified reader path.
	SupportsHistoryActivity func(string) bool
	// SupportsHistoryReadSteps binds the measured passive reader of the matched app.
	SupportsHistoryReadSteps func(string) bool
	// SupportsHistorySessionTiming enables timing v2 only for the paired executable.
	SupportsHistorySessionTiming func(string) bool
	TeamTotalsReader             string
	// SupportsHistoryTimerDue opts an exact passive reader in to wake metadata.
	SupportsHistoryTimerDue func(string) bool
	// SupportsHistoryEarlier qualifies only the exact retained passive reader.
	SupportsHistoryEarlier func(string) bool
	// SupportsHistoryEarlierFrontier qualifies the retained reader's exact older predecessor proof.
	SupportsHistoryEarlierFrontier func(string) bool
	// SupportsHistoryGoalField opts an exact paired reader in to selected optional fields.
	SupportsHistoryGoalField func(string) bool
	// Allows timer display for the selected original primary, if the reader advertises it.
	SupportsHistoryTimerWakes func(string) bool
	// SupportsHistoryNativePlain binds receipt-independent display to the reviewed reader.
	SupportsHistoryNativePlain func(string) bool
	// PairedWriter admits the independently qualified serving app for managed
	// New. A persisted reservation selects its writer on every continuation.
	PairedWriter *SnajpagentPairedWriter
	// RetainedPairedWriter qualifies the incumbent app for saved operations.
	// It has no fresh intake.
	RetainedPairedWriter *SnajpagentPairedWriter
	// PreviousPrimaryWriter retains an earlier primary for saved work and Whole Fork.
	PreviousPrimaryWriter *SnajpagentPairedWriter
	// SavedPrimaryWriter keeps the original authority of the intervening primary.
	// It supplies neither fresh New nor the Whole Fork destination.
	SavedPrimaryWriter *SnajpagentPairedWriter
	// SavedNWriter resolves the previous N owner's receipts and operations
	// after R becomes primary. It has no fresh intake.
	SavedNWriter *SnajpagentPairedWriter
	// SavedRWriter resolves the R owner's existing receipts and operations.
	SavedRWriter *SnajpagentPairedWriter
	// SavedOrdinaryWriters keep their own receipts and commands without fresh intake.
	SavedOrdinaryWriters []*SnajpagentPairedWriter
	// UpdateWriter is the independently qualified writer for an explicit
	// drained update. CheckUpdate validates the installed pair without a host
	// exchange. Explicit preflight uses CheckUpdateHelper before permitting Stop.
	UpdateWriter *SnajpagentPairedWriter
	// UpdateSources contains only qualified ordinary predecessors. Empty retains the legacy N pair.
	UpdateSources []string
	CheckUpdate   func(context.Context, string, string) error
	// OpenUpdateRoomVerifier qualifies the passive correction for an exact Update pair.
	OpenUpdateRoomVerifier func(context.Context, string, string) (string, error)
	// UpdateHostHelper is optional and is never used for ordinary host operations.
	UpdateHostHelper string
	// A display successor can supply an attach client for its admitted B pair.
	AttachCLI string
	// RecoveredAttachCLI is the checked viewer's public command for a
	// retained, released recovery target.
	RecoveredAttachCLI string
	// PairedLifecycleCLI runs managed lifecycle commands with the selected
	// serving helper while A's profile and B's writer remain selected.
	PairedLifecycleCLI string
	HoldPairedQueue    bool
	// CheckStop admits a fresh protected Stop. CheckStopRecovery admits only
	// reconciliation of an exact retained Stop slot. Both are installed Web
	// checks and grant nothing to CLI or legacy callers.
	CheckStop         func(context.Context) error
	CheckStopRecovery func(context.Context) error
	// CheckForkTransfer is the write-mode installed permission for one
	// explicit Fork transfer. The caller separately retains the exact source
	// audience and destination creation admission through issue.
	CheckForkTransfer func(context.Context) error
	// CheckTeam proves the same selected app/native pair also supports the
	// managed member host-tool and IRC contracts. It grants no Team action.
	CheckTeam func(context.Context) error
	// CheckNativeTeam additionally proves that the selected pair can stage
	// context-bound workers and release a qualified native IRC room.
	CheckNativeTeam func(context.Context) error
	// CheckNativeTeamFallback proves that the same package qualified fixed Full
	// workers with an enrolled native fallback. It grants no provider action.
	CheckNativeTeamFallback func(context.Context) error
	// CheckFixedPrimarySelection reads the exact writer package's optional
	// same-provider selection proof. It grants no Settings operation.
	CheckFixedPrimarySelection func(context.Context, string) (bool, error)
	// CheckNativeTeamGoals proves the fixed Full lead goal contract on the
	// selected package. Goal policy, writes and fields remain separate grants.
	CheckNativeTeamGoals func(context.Context) error
	// Optional workspace offers for fresh managed launches. Retained workers
	// keep the provider configuration they actually started with.
	WorkspaceModels      []*providerconfig.LaunchMenu
	CheckWorkspaceModels func(context.Context) error
	// Direct New uses a separate root declaration and package qualification.
	DirectSelectionMenu     *providerconfig.LaunchMenu
	CheckDirectProviderMenu func(context.Context) error
	CheckNativeDirect       func(context.Context) error
	// ReadDirectProvider checks live provider access independently of new model offers.
	ReadDirectProvider func() (*providerconfig.LaunchMenu, error)
	// Only receipts with the roles1 marker use this separate launch authority.
	DirectRoleMenu      *providerconfig.LaunchMenu
	CheckDirectRoleMenu func(context.Context) error
	// OriginalEffortFallbackMenu is selected only at fresh New or by its exact receipt.
	OriginalEffortFallbackMenu      *providerconfig.LaunchMenu
	CheckOriginalEffortFallbackMenu func(context.Context) error
	// CheckOperator verifies the original request's transport-owned operator
	// provenance. A nil callback holds operator actions for a qualified pair.
	CheckOperator func(context.Context) error
	// OpenRecoveryHistory supplies checked, released successor custody. The
	// paired relay holds admitted recovery when the producer cannot reprove it.
	OpenRecoveryHistory SnajpagentRecoveryHistoryOpen
	// CheckRecoveredDurableSend admits only the measured lasting writer and its interval reader.
	CheckRecoveredDurableSend func(ctx context.Context, app, reader string) error
	// Plan approval has separate grants for the original lead and a fresh
	// destination. Both callers also require the paired operator and read grants.
	CheckPlanSame     func(context.Context) error
	CheckPlanTransfer func(context.Context) error
	// File upload/use, original receipt recovery and content read are separate
	// installed Web permissions. None grants transcript, New or Send.
	CheckAttachmentUpload   func(context.Context) error
	CheckAttachmentRecovery func(context.Context) error
	CheckAttachmentDownload func(context.Context) error
	// GatewayTextV1 carries the installed declaration's text-only mode for
	// the qualified audience and pair. Mutations require fresh admission.
	GatewayTextV1 bool
	// GatewayTurns selects the paired contract. It grants no operation.
	GatewayTurns GatewayTurnsMode
	// SelectionMenu is the root-managed finite launch menu. Nil preserves the
	// existing nonselectable owner contract.
	SelectionMenu *providerconfig.LaunchMenu
	// CheckProviderMenu revalidates the menu and its catalog independently
	// of the grant to read an original, already saved operation receipt.
	CheckProviderMenu func(context.Context) error
	// ManagedSessionV1 is set only by the qualified app/native composition.
	ManagedSessionV1 bool
	CheckGoalField   func(context.Context) error
	CheckGoalWrite   func(context.Context) error
	CheckGoalPolicy  func(context.Context) error

	// Tests supply an isolated catalog. The installed default is host-owned.
	readProviderCatalog func() (codexproviders.Catalog, error)
}

func (services *SnajpagentNewServices) wholeForkWriter() *SnajpagentPairedWriter {
	if services == nil {
		return nil
	}
	if services.PreviousPrimaryWriter != nil {
		return services.PreviousPrimaryWriter
	}
	return services.PairedWriter
}

type SnajpagentPairedWriter struct {
	PackageRoot string
	Check       func(context.Context) error
	// EarlierHistory identifies a measured original D or H writer.
	EarlierHistory bool
	// AllowsDirectReadmission is qualified by the exact installed native writer.
	AllowsDirectReadmission bool
	// DurableDirectSnapshotReady qualifies the original Direct writer for
	// typed refusal retry and its positive native timer proof before issue.
	DurableDirectSnapshotReady bool
	// AllowsFreshDurableComposer qualifies new targeted admissions for this writer.
	AllowsFreshDurableComposer bool
	// Fresh validates intake and returns the release function for its serving lock.
	Fresh func(context.Context) (release func(), err error)
	// CheckFileContinuity revalidates the retained pair and its writer's file
	// proof. The caller still joins the exact lead and its upload permission.
	CheckFileContinuity func(context.Context) error
	// New and active Direct uploads require the exact paired writer.
	CheckDirectUpload func(context.Context) error
	CheckFileRecovery func(context.Context) error
	CheckFileDownload func(context.Context) error
	// CheckWholeFork admits a fresh schema-10 Fork into the exact own writer.
	CheckWholeFork func(context.Context) error
}

func (s *Server) snajpagentGatewayTurns() GatewayTurnsMode {
	if services := s.config.SnajpagentNew; services != nil {
		return services.GatewayTurns
	}
	return ""
}

func (s *Server) snajpagentGoalLaunchQualified() bool {
	services := s.config.SnajpagentNew
	return services != nil && services.ManagedSessionV1 && services.GatewayTurns == GatewayTurnsWrite &&
		!services.GatewayTextV1
}

func (s *Server) verifySnajpagentGoalOperator(ctx context.Context) error {
	installed := s.config.SnajpagentNew
	if !s.snajpagentGoalLaunchQualified() || installed.CheckOperator == nil {
		return userstate.ErrGoalPolicyUnavailable
	}
	return installed.CheckOperator(ctx)
}

func (s *Server) snajpagentAutomaticGoalsSupported(ctx context.Context) bool {
	return s.verifySnajpagentGoalOperator(ctx) == nil &&
		s.config.SnajpagentNew.CheckGoalPolicy != nil &&
		s.config.SnajpagentNew.CheckGoalPolicy(ctx) == nil
}

func (services *SnajpagentNewServices) checkNativeTeamGoals(ctx context.Context) error {
	if services == nil || !services.ManagedSessionV1 || services.CheckNativeTeamGoals == nil {
		return userstate.ErrGoalPolicyUnavailable
	}
	return services.CheckNativeTeamGoals(ctx)
}

const SnajpagentTeamScopeHeader = "X-Workspace-Team-Scope"

// SnajpagentTeamScopeKey correlates a user request to the original ready
// lead. It is independent of transport identity and survives roster appends.
func SnajpagentTeamScopeKey(binding session.BackendBinding) string {
	if binding.Backend != "snajpagent" || binding.State != "ready" || binding.Revision < 3 || len(binding.Conversations) == 0 {
		return ""
	}
	lead := binding.Conversations[0]
	if lead.Address != "lead" || lead.State != "ready" || lead.NativeID == "" {
		return ""
	}
	return inputdelivery.Digest([]any{"snajpagent-team-scope-v1", binding.Workspace, binding.Slug,
		binding.SessionIncarnation, binding.CreationReceiptID, lead})
}
