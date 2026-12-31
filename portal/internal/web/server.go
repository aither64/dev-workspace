package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/codex-web/conversation"
	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/cluster"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/creationprogress"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/piproviders"
	"github.com/aither64/dev-workspace/portal/internal/processgroup"
	"github.com/aither64/dev-workspace/portal/internal/repository"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
	"github.com/aither64/dev-workspace/portal/internal/uploads"
	"github.com/aither64/dev-workspace/portal/internal/userstate"
	"github.com/aither64/dev-workspace/portal/internal/workspacecodex"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	goldmarktext "github.com/yuin/goldmark/text"
	"golang.org/x/sys/unix"
)

//go:embed templates/*.html static/*
var assets embed.FS

var queueClientMessageIDPattern = regexp.MustCompile(
	`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`,
)
var messageDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var sessionAPIOperationPattern = regexp.MustCompile(`^[a-z]+(?:-[a-z]+)*$`)

type codexController interface {
	conversation.Client
	ReadAccountRateLimits(context.Context) (codex.AccountRateLimits, error)
	ListThreadActivity(context.Context, []workspacecodex.ThreadActivity) ([]workspacecodex.ThreadActivity, error)
	PrepareSend(string, string, string, string, bool) error
	ReconcileSend(context.Context, string, string, string, string) (codex.SendReceipt, bool, error)
	DiscardPreparedSend(string, string, string, string) (bool, error)
	ReconcileThreadInstructionsWithPolicy(context.Context, string, codex.ThreadPolicy) error
}

type Config struct {
	PiProviderConfig      *piproviders.PackageConfiguration
	PiProviderConfigError error
	PiMembers             PiMemberPublicationAdapter
	PiCreation            *PiCreationServices
	// PiAuthDirectory is optional trusted startup configuration. It grants no
	// launch capability; the Pi adapter must validate it before loading workers.
	PiAuthDirectory        string
	PiHostStateRoot        string
	HistoryReader          codex.HistoryReader
	RecoverSessions        bool
	ObserveActivity        bool
	QueueNoticeThreads     string
	CollectUploads         bool
	Workspace              string
	BaseURL                string
	TrustedOrigins         []string
	DisplayLabel           string
	HostLabel              string
	SSHHost                string
	DevSession             string
	HostProfile            string
	GH                     string
	Tmux                   string
	AuthorityDir           string
	TransitionLock         string
	NamingSocket           string
	NamingModelCatalogFile string
	CodexSocket            string
	CodexVersion           string
	ClusterProviders       []cluster.Provider
	UserStateRoot          string
	PackageRoot            string
	WorkspaceName          string
	RegistrationMarker     string
	Logger                 *log.Logger
	Codex                  codexController
	VerifyThread           func(context.Context, string, string) error
	ReadThread             func(context.Context, string) (codex.Transcript, error)
	// CodexDaybreakPolicyRoot is the verified paired viewer's package, when
	// applicable. PackageRoot continues to own the catalog and legacy policy.
	CodexDaybreakPolicyRoot string
	// The paired viewer supplies this public command while its selection is current.
	CodexViewerCLI func() string
	// MonitorLaunchProof joins one isolated receipt lookup within the item budget.
	MonitorLaunchProof monitoroperation.LaunchReceiptProof
	// SessionNamer injects the isolated naming boundary in tests. Normal server
	// construction uses the owned naming socket/catalog and resolves the accepted
	// provider selection. Missing inputs leave naming unavailable.
	SessionNamer func(context.Context, string, string) (string, error)
	// CheckWorkspaceRegistration is an optional trusted, fresh read of the
	// active workspace registry. Snajpagent intent requires this check under
	// the controller's existing transition lock.
	CheckWorkspaceRegistration func(ctx context.Context, name, root string) error
	// CheckSnajpagentColdAdmission compares the installed selection and, for a
	// paired selection, opens and closes its provisioned delivery store. NewContext
	// calls it under the startup transition and creation-writer guards before
	// reading any recovery state. It grants no later operation.
	CheckSnajpagentColdAdmission func(context.Context, *os.File) error
	// EnableInternalSnajpagentCreation opts an isolated embedding into the
	// private schema-6 receipt reader and internal creation controller.
	EnableInternalSnajpagentCreation bool
	// SnajpagentNew supplies the installed dependencies and browser policy.
	SnajpagentNew *SnajpagentNewServices
	// SnajpagentHistory opts a trusted candidate into passive lead history.
	SnajpagentHistory *SnajpagentHistoryServices
	// Supplied by a trusted embedding together with protected read authority.
	snajpagentWebNew *snajpagentWebNew
}

type cachedRepositories struct {
	repositories string
	statuses     []repository.Status
	created      time.Time
	updated      time.Time
	terminal     bool
	archived     bool
}

type indexSessionStatus struct {
	Sensitive            bool      `json:"sensitive,omitempty"`
	ObservationIdentity  string    `json:"observationIdentity"`
	Slug                 string    `json:"slug"`
	UpdatedAt            time.Time `json:"updatedAt"`
	Archived             bool      `json:"archived"`
	RepositoryCount      int       `json:"repositoryCount"`
	RunningClusters      int       `json:"runningClusters"`
	RunningClustersKnown bool      `json:"runningClustersKnown"`
	ClusterNotice        string    `json:"clusterNotice,omitempty"`
	PendingLifecycle     string    `json:"pendingLifecycle,omitempty"`
}

type cachedIndexStatus struct {
	statuses      []indexSessionStatus
	created       time.Time
	warning       string
	authoritative bool
}

type lifecycleOperation struct {
	Slug                  string                      `json:"slug,omitempty"`
	Kind                  string                      `json:"kind,omitempty"`
	Managed               bool                        `json:"managed,omitempty"`
	State                 string                      `json:"state"`
	Phase                 string                      `json:"phase,omitempty"`
	StartedAt             string                      `json:"startedAt,omitempty"`
	UpdatedAt             string                      `json:"updatedAt,omitempty"`
	FinishedAt            string                      `json:"finishedAt,omitempty"`
	TrackingSync          *session.TrackingSyncStatus `json:"trackingSync,omitempty"`
	Progress              *session.ArchiveProgress    `json:"progress,omitempty"`
	Error                 string                      `json:"error,omitempty"`
	Redirect              string                      `json:"redirect,omitempty"`
	ReceiptID             string                      `json:"receiptId,omitempty"`
	TargetIdentityVersion int                         `json:"targetIdentityVersion,omitempty"`
	Attempt               int                         `json:"attempt,omitempty"`
	CurrentTarget         *lifecycleTargetSnapshot    `json:"currentTarget,omitempty"`
	ErrorCode             string                      `json:"code,omitempty"`
	UpdateRetryable       bool                        `json:"updateRetryable,omitempty"`
	Options               lifecycleOperationOptions   `json:"options,omitempty"`
}

type lifecycleOperationOptions struct {
	CodexTargets          *session.CodexTargets `json:"codex_targets,omitempty"`
	Mode                  string                `json:"mode,omitempty"`
	SourceVersion         string                `json:"sourceVersion,omitempty"`
	TargetVersion         string                `json:"targetVersion,omitempty"`
	SessionTargetID       string                `json:"sessionTargetId,omitempty"`
	AllowAbandoned        bool                  `json:"allowAbandoned,omitempty"`
	Force                 bool                  `json:"force,omitempty"`
	TargetID              string                `json:"targetId,omitempty"`
	DeletedThreadID       string                `json:"deletedThreadId,omitempty"`
	JournalID             string                `json:"journalId,omitempty"`
	JournalExpected       bool                  `json:"journalExpected,omitempty"`
	TargetLocation        string                `json:"targetLocation,omitempty"`
	JournalEvidence       string                `json:"journalEvidence,omitempty"`
	JournalTargetID       string                `json:"journalTargetId,omitempty"`
	JournalTargetLocation string                `json:"journalTargetLocation,omitempty"`
}

type Server struct {
	inputDeliveryStore   *inputdelivery.Store
	inputDispatcher      *inputdelivery.Dispatcher
	piWorkflows          *piWorkflowComposition
	piCreationCheckpoint func(string) error
	snajpagentHistory    *snajpagentHistoryRuntime
	progressMu           sync.Mutex

	archivePrepMu          sync.Mutex
	archivePreparations    map[string]archivePreparation
	archivePrepWorkers     map[string]*archivePreparationWorker // guarded by operationMu
	closeCatalog           func()
	recoveryMu             sync.Mutex
	recoveryOperations     map[string]recoveryStatus
	recoveryJobs           map[string]bool
	uploadCreationMu       conversation.MutationLocker
	messageDiscoveryKey    [32]byte
	uploadStore            *uploads.Store
	uploadHandler          http.Handler
	reviewOnce             sync.Once
	reviewService          *repositoryReviewService
	activity               *activityMonitor
	monitorCIOnce          sync.Once
	monitorCI              *ciPollController
	monitorCIEpoch         string
	monitorCIError         error
	notifications          *notificationService
	config                 Config
	hostProfile            hostProfileIdentity
	coordination           *coordinationCache
	services               *coordinationCache
	templates              *template.Template
	markdown               goldmark.Markdown
	sanitizer              *bluemonday.Policy
	repository             repository.Runner
	repositoryMu           sync.Mutex
	repositoryCache        map[string]cachedRepositories
	indexStatusMu          sync.Mutex
	indexStatusCache       cachedIndexStatus
	indexStatusWait        chan struct{}
	indexStatusRetryAt     time.Time
	codexLimitsMu          sync.Mutex
	codexLimitsCache       codexLimitsSnapshot
	codexLimitsWait        *codexLimitsCall
	codexLimitsGeneration  uint64
	providerLimits         map[string]*codexLimitsCall
	providerModels         map[string]*providerModelsCall
	providerCountsCache    providerMemberCountsCache
	codexResetMu           sync.Mutex
	messageMu              sync.Mutex
	messageLocks           map[string]conversation.MutationLocker
	clusters               cluster.Runner
	clusterControlMu       sync.Mutex
	clusterControls        map[string]bool
	operationMu            sync.Mutex
	operationRevisions     map[string]uint64
	operationSnapshotMu    sync.RWMutex
	operationSnapshots     map[string]cachedLifecycleSnapshot
	operationStatusWarning string
	displayRefreshMu       sync.Mutex
	displayRefreshWake     chan struct{}
	displayRefreshPending  bool
	displayFullPending     bool
	creations              map[string]creationReceipt
	preparations           map[string]sessionPreparation
	preparationUnconfirmed map[string]string
	preparationWork        map[string]preparationWork
	preparationSync        func(string) error
	creationWriter         *os.File
	creationColdAuthority  bool
	foreignPreparations    map[string]bool
	foreignCreations       map[string]bool
	creationUnconfirmed    map[string]bool
	creationStopped        map[string]string
	namingSlots            chan struct{}
	operations             map[string]lifecycleOperation
	restartGoalNotices     map[string]restartUpdateGoalNotice
	operationStore         *lifecycleOperationStore
	operationContext       context.Context
	cancelOperations       context.CancelFunc
	operationWG            sync.WaitGroup
	communicationWake      chan struct{}
	displayRefreshWG       sync.WaitGroup
	closing                bool
	stopOnce               sync.Once
	stopping               chan struct{}
	conversation           http.Handler
	trustedOrigins         []string
	installedTeams         *agentteams.Installed
	readDiagnostics        readDiagnosticState

	snajpagentDurableSendWake   chan struct{}
	snajpagentPlainSendPriority snajpagentPlainSendPriority
}

type hostProfileIdentity struct {
	device, inode       uint64
	ctimeSec, ctimeNSec int64
	mtimeSec, mtimeNSec int64
	target              string
}

type pageData struct {
	ProtectedRecoveredDeliveryKey string

	CodexMessageDiscovery        bool
	CodexFreshSend               bool
	TeamView                     *teamManagementView
	ForkAvailable                bool
	ForkInheritsSettings         bool
	ForkWholeSession             bool
	ForkNotificationsDisabled    bool
	PiCreation                   *piCreationPage
	NewCodexProviderDefault      string
	DaybreakStartingModel        string
	DirectDaybreakPolicy         string
	CodexDaybreakPolicy          string
	CodexDaybreakCLI             string
	CodexDaybreakCLIWorkspace    string
	SnajpagentGateway            string
	SnajpagentProviderOptions    string
	ManagedNewAttachments        bool
	SessionBackend               string
	PiWorkflow                   string
	ProtectedLead                bool
	ProtectedPaging              bool
	ProtectedTurns               bool
	ProtectedReadSteps           bool
	ProtectedRecoveryInterval    bool
	ProtectedComposer            bool
	ProtectedPlan                bool
	ProtectedPlanGateway         string
	ProtectedStop                bool
	ProtectedActivity            bool
	ProtectedDirectKey           string
	ProtectedSend                bool
	ProtectedMemberSend          bool
	ProtectedAttachments         bool
	ProtectedResources           bool
	ProtectedTeam                bool
	ConversationScope            string
	ProtectedContinuity          string
	RecentMessages               func() string
	ProtectedOriginalPrevious    bool
	ProtectedSendLookupRenewal   bool
	ProtectedDurableDelivery     bool
	ProtectedDeliverySelection   string
	protectedTeamContinuity      string
	CommunicationScope           string
	HasConversation              bool
	CodexAutomaticGoalsSupported bool
	GoalReadSupported            bool
	GoalWriteSupported           bool
	GoalPolicySupported          bool
	ConversationReady            bool
	ConversationInteractive      bool
	ConversationHeld             bool
	InitialRequest               string
	Preparation                  *preparationStatus
	StyleNonce                   string
	BaseURL                      string
	DisplayLabel                 string
	HostLabel                    string
	SSHHost                      string
	CreationDate                 string
	IndexGeneratedAt             string
	MaxMessageBytes              int
	Error                        string
	Active                       []session.Summary
	Archived                     []session.Summary
	ProtectedWorkLinks           []string
	ProtectedNavigation          bool
	ProtectedMonitors            bool
	ProtectedAttachCLI           string
	ProtectedAttachWorkspace     string
	WorkCount                    int
	Session                      *session.Summary
	Repositories                 []repository.Status
	RepositoryWarning            string
	repositoryCheckoutPresence   map[string]checkoutPresence
	repositoryCheckoutCountKnown bool
	Clusters                     []cluster.Status
	ClusterCount                 countSnapshot
	Services                     *serviceProjection
	ServiceCount                 countSnapshot
	TeamCount                    countSnapshot
	RepositoryCount              countSnapshot
	Artifacts                    []session.Artifact
	PendingLifecycle             string
	LifecycleOnly                bool
	RestartUpdateAvailable       bool
	LifecycleTargetID            string
	ProtectedLifecycle           bool
	AgentTeams                   *agentTeamsPage
	TeamStatusError              string
	DirectTeam                   *teamruntime.Roster
	TeamExecutionAccess          string
	RemovedMembers               []teamruntime.Member
	TeamPresets                  []teamruntime.Preset
	PiTeam                       *teamruntime.PiRoster
	PiDerivedSolo                *PiDerivedSolo
	PiTeamScope                  string
	TeamRoles                    []teamRoleOption
	TeamRoleDefaults             []teamRoleDefault
	ReadyMembers                 []teamruntime.Member
	SelectedMember               string
	SelectedThreadID             string
	ConversationID               string
	MemberNotice                 string
	Recovery                     recoveryStatus
	SourceFileAPI                string
	ProviderOverviewJSON         string

	SnajpagentAutomaticGoalsSupported bool
	SnajpagentFullGoalsSupported      bool
	ProtectedGoalField                bool
	ProtectedGoalAccounting           bool
	ProtectedGoalObjectiveAuto        bool
	ProtectedProviderSettings         string
	ProtectedSettingsModel            string
	ProtectedSettingsEffort           string
	ProtectedProviderWrite            bool
	TeamIRCGeneration                 string
	TeamIRCAutomatic                  bool
	TeamIRCClosing                    bool
	TeamIRCLookupGeneration           string
	TeamIRCLookupMember               string
	TeamOperatorScope                 string
	RoomLanding                       *snajpagentRoomLandingAttributes
}

// Room attributes are produced only on an independently admitted Team landing.
type snajpagentRoomLandingAttributes struct {
	Continuity, Generation, PreviousGeneration, Phase string
	Epoch                                             uint64
}

type teamRoleOption struct {
	ID    string
	Label string
}

type teamRoleDefault struct {
	Role   string `json:"role"`
	Model  string `json:"model"`
	Effort string `json:"reasoningEffort"`
	Source string `json:"source"`
}

func (s *Server) roleDefaults(roster *teamruntime.Roster, roles []teamRoleOption) []teamRoleDefault {
	var catalog *agentteams.Catalog
	if s.installedTeams != nil && s.installedTeams.Managed {
		catalog = s.installedTeams.Catalog
	}
	teamID := ""
	if roster != nil {
		teamID = roster.PresetID
	}
	defaults := make([]teamRoleDefault, 0, len(roles))
	for _, role := range roles {
		resolved, err := teamruntime.ResolveRole(catalog, teamID, role.ID, teamID != "")
		if err != nil {
			continue
		}
		defaults = append(defaults, teamRoleDefault{Role: role.ID, Model: resolved.Model, Effort: resolved.Effort, Source: resolved.Source})
	}
	return defaults
}

func teamRoles(presets []teamruntime.Preset) []teamRoleOption {
	roles := make(map[string]bool)
	for _, preset := range presets {
		for _, member := range preset.Members {
			roles[member.Role] = true
		}
		if len(preset.Members) == 0 {
			for _, role := range preset.Roles {
				if role != "lead" {
					roles[role] = true
				}
			}
		}
	}
	ids := make([]string, 0, len(roles))
	for role := range roles {
		ids = append(ids, role)
	}
	sort.Strings(ids)
	options := make([]teamRoleOption, 0, len(ids))
	for _, role := range ids {
		label := strings.ReplaceAll(role, "_", " ")
		if label != "" {
			label = strings.ToUpper(label[:1]) + label[1:]
		}
		options = append(options, teamRoleOption{ID: role, Label: label})
	}
	return options
}

type agentTeamsPage struct {
	Managed       bool
	CatalogDigest string
	DefaultTeam   string
	Teams         []agentTeamRow
}

type agentTeamRow struct {
	Name                    string
	Label                   string
	Description             string
	MemberCount             int
	RoleSummary             string
	LeadModel               string
	LeadEffort              string
	PiLeadModel             string
	PiLeadEffort            string
	StartingMembers         string
	PiStartingMembers       string
	DaybreakBlueLeadModel   string
	DaybreakBlueMembers     string
	DirectDaybreakLeadModel string
	DirectDaybreakMembers   string
	SnajpagentTeam          bool
	SnajpagentProviderIDs   string
}

func startingMemberSettings(preset teamruntime.Preset) string {
	type memberSettings struct {
		Role   string `json:"role"`
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}
	members := make([]memberSettings, 0, len(preset.Members))
	for _, member := range preset.Members {
		members = append(members, memberSettings{Role: member.Role, Model: member.Model, Effort: member.Effort})
	}
	encoded, _ := json.Marshal(members)
	return string(encoded)
}

func New(config Config) (*Server, error) {
	return NewContext(context.Background(), config)
}

// NewContext permits canceling initialization while a package transition owns
// admission. After initialization, Close owns worker shutdown and its ordering.
func NewContext(ctx context.Context, config Config) (*Server, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if config.RecoverSessions && (config.UserStateRoot == "" || config.AuthorityDir == "" || config.DevSession == "" || config.Codex == nil) {
		return nil, errors.New("session recovery requires complete private runtime configuration")
	}
	if config.RecoverSessions {
		if _, ok := config.Codex.(recoveryController); !ok {
			return nil, errors.New("session recovery requires a cold recovery client")
		}
	}
	var installedTeams *agentteams.Installed
	if config.Logger == nil {
		config.Logger = log.Default()
	}
	if config.DisplayLabel == "" {
		config.DisplayLabel = "Development workspace"
	}
	if config.HostLabel == "" {
		config.HostLabel = "this host"
	}
	if config.Tmux == "" {
		config.Tmux = "tmux"
	}
	if config.VerifyThread == nil && config.Codex != nil {
		config.VerifyThread = config.Codex.VerifyThread
	}
	if config.ReadThread == nil && config.Codex != nil {
		config.ReadThread = config.Codex.ReadThread
	}
	workspace, err := filepath.Abs(config.Workspace)
	if err != nil {
		return nil, err
	}
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	config.Workspace = workspace
	if config.PackageRoot != "" || config.WorkspaceName != "" || config.RegistrationMarker != "" {
		if config.PackageRoot == "" || config.WorkspaceName == "" || config.RegistrationMarker == "" || config.UserStateRoot == "" {
			return nil, errors.New("portal agent team authorities are incomplete")
		}
		if !filepath.IsAbs(config.PackageRoot) || filepath.Clean(config.PackageRoot) != config.PackageRoot ||
			!filepath.IsAbs(config.RegistrationMarker) || filepath.Clean(config.RegistrationMarker) != config.RegistrationMarker ||
			!filepath.IsAbs(config.CodexSocket) || filepath.Clean(config.CodexSocket) != config.CodexSocket ||
			filepath.Base(config.RegistrationMarker) != "registration.json" ||
			filepath.Dir(config.RegistrationMarker) != filepath.Dir(config.CodexSocket) {
			return nil, errors.New("portal agent team authorities must be absolute and canonical")
		}
		resolvedPackageRoot, resolveErr := filepath.EvalSymlinks(config.PackageRoot)
		if resolveErr != nil || resolvedPackageRoot != config.PackageRoot {
			return nil, errors.New("portal package root must be a resolved canonical path")
		}
		installed, loadErr := agentteams.LoadInstalled(config.PackageRoot)
		if loadErr != nil {
			return nil, fmt.Errorf("load installed agent teams: %w", loadErr)
		}
		if installed.Managed && installed.Catalog == nil {
			return nil, errors.New("managed package has no agent team catalog")
		}
		config.PackageRoot = filepath.Clean(config.PackageRoot)
		installedTeams = &installed
	}
	baseURL, err := url.Parse(config.BaseURL)
	if err != nil || baseURL.Scheme == "" || baseURL.Host == "" || baseURL.Path != "" || baseURL.RawQuery != "" || baseURL.Fragment != "" || baseURL.User != nil {
		return nil, fmt.Errorf("invalid base URL %q", config.BaseURL)
	}
	if baseURL.Scheme != "https" {
		return nil, fmt.Errorf("portal requires an HTTPS base URL")
	}
	trustedOrigins, err := portalTrustedOrigins(config.BaseURL, config.TrustedOrigins)
	if err != nil {
		return nil, err
	}
	if config.DevSession == "" || !filepath.IsAbs(config.DevSession) {
		return nil, errors.New("portal requires an absolute dev-session command")
	}
	if config.HostProfile == "" || !filepath.IsAbs(config.HostProfile) {
		return nil, errors.New("portal requires an absolute workspace host profile")
	}
	hostProfile, err := readHostProfileIdentity(config.HostProfile)
	if err != nil {
		return nil, fmt.Errorf("read workspace host profile: %w", err)
	}
	configurePiCreation(&config)
	if config.PiProviderConfig != nil && config.PiProviderConfigError == nil {
		services, composeErr := newPiCreationManager(config, hostProfile, config.PiCreation)
		if composeErr != nil {
			config.PiProviderConfigError = composeErr
			configurePiCreation(&config)
		} else {
			config.PiCreation = services
		}
	}
	templates, err := template.New("pages").Funcs(template.FuncMap{
		"shortSHA": func(value string) string {
			if len(value) > 10 {
				return value[:10]
			}
			return value
		},
		"shortThread": func(value string) string {
			if len(value) > 13 {
				return value[:8] + "…" + value[len(value)-4:]
			}
			return value
		},
		"timeAgo":         timeAgo,
		"workflowSummary": workflowSummary,
		"artifactTree":    artifactTree,
	}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	policy := bluemonday.UGCPolicy()
	// Source titles are text attributes and may contain Unicode punctuation.
	policy.AllowAttrs("title").OnElements("a")
	policy.RequireNoFollowOnLinks(true)
	policy.RequireNoReferrerOnLinks(true)
	policy.AllowAttrs("target").Matching(regexp.MustCompile(`^_blank$`)).OnElements("a")
	operationContext, cancelOperations := context.WithCancel(context.Background())
	operationStore, err := newLifecycleOperationStore(workspace, config.UserStateRoot)
	if err != nil {
		cancelOperations()
		return nil, err
	}
	operations, err := operationStore.load()
	if err == nil {
		var updates map[string]lifecycleOperation
		updates, err = operationStore.restartUpdateStore().load()
		if err == nil {
			err = mergeRestartUpdateReceipts(operations, updates)
		}
	}
	if err != nil {
		cancelOperations()
		return nil, err
	}
	server := &Server{
		uploadCreationMu: conversation.NewMutationLock(),
		config:           config, hostProfile: hostProfile, templates: templates,
		markdown: goldmark.New(goldmark.WithExtensions(extension.Table)), sanitizer: policy,
		repository:         repository.Runner{Workspace: workspace, GH: config.GH},
		clusters:           cluster.Runner{Workspace: workspace, Providers: config.ClusterProviders, Cache: &cluster.StatusCache{}},
		repositoryCache:    make(map[string]cachedRepositories),
		messageLocks:       make(map[string]conversation.MutationLocker),
		operations:         operations,
		operationRevisions: make(map[string]uint64),
		operationSnapshots: make(map[string]cachedLifecycleSnapshot),
		displayRefreshWake: make(chan struct{}, 1),
		operationStore:     operationStore,
		operationContext:   operationContext,
		communicationWake:  make(chan struct{}, 1),
		coordination:       newCoordinationCache(operationContext),
		services:           newCoordinationCache(operationContext),
		cancelOperations:   cancelOperations,
		stopping:           make(chan struct{}),
		trustedOrigins:     trustedOrigins,
		installedTeams:     installedTeams,
		namingSlots:        make(chan struct{}, 2),
	}
	if _, err := rand.Read(server.messageDiscoveryKey[:]); err != nil {
		cancelOperations()
		return nil, err
	}
	server.piWorkflows = newPiWorkflowComposition(server)
	server.snajpagentHistory = newSnajpagentHistoryRuntime(snajpagentHistoryServices(config))
	if server.snajpagentHistory != nil && config.SnajpagentNew != nil {
		server.snajpagentHistory.services.roomLanding = newSnajpagentRoomLandingServices(
			config.SnajpagentNew.checkRoomLandingPair, server.proveSnajpagentRoomLanding)
	}
	server.composeInstalledSnajpagentWebNew()
	if config.SessionNamer == nil && (config.NamingSocket != "" || config.NamingModelCatalogFile != "") {
		server.config.SessionNamer = server.normalSessionName
	}
	transferWriter := false
	defer func() {
		if !transferWriter && server.creationWriter != nil {
			server.creationWriter.Close()
		}
	}()
	if config.AuthorityDir != "" {
		startup, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		transition, release, err := server.acquireTransitionContext(startup, unix.LOCK_SH)
		if err != nil {
			cancelOperations()
			return nil, err
		}
		defer release()
		server.creationWriter, server.creationColdAuthority, err = openCreationWriter(startup, config.AuthorityDir)
		if err != nil {
			cancelOperations()
			return nil, err
		}
		if err := server.requireCreationWriter(); err != nil {
			cancelOperations()
			return nil, err
		}
		if config.CheckSnajpagentColdAdmission != nil {
			if err := config.CheckSnajpagentColdAdmission(startup, transition); err != nil {
				cancelOperations()
				return nil, err
			}
		}
	}
	server.preparations = make(map[string]sessionPreparation)
	server.preparationUnconfirmed = make(map[string]string)
	server.preparationWork = make(map[string]preparationWork)
	server.creations = make(map[string]creationReceipt)
	server.creationUnconfirmed = make(map[string]bool)
	server.creationStopped = make(map[string]string)
	// The lifetime lock distinguishes recovery from observation. The short
	// metadata lock makes the two-directory snapshot consistent with moves.
	load := func() error {
		if err := server.loadPreparations(); err != nil {
			return err
		}
		return server.loadCreations()
	}
	if err := server.withExistingCreationMetadataContext(ctx, load); err != nil && !errors.Is(err, os.ErrNotExist) {
		cancelOperations()
		return nil, err
	}
	if server.creationColdAuthority {
		if identity, err := readHostProfileIdentity(config.HostProfile); err != nil || identity != server.hostProfile {
			cancelOperations()
			return nil, creationAdmissionHeld
		}

	}
	conversationHandler, err := conversation.NewHandler(conversation.Options{
		AllowedOrigins: trustedOrigins, BasePath: "/codex", Logger: config.Logger,
		MaxMessageBytes: session.MaxMessageBytes, Shutdown: server.stopping,
		Resolver: conversation.ResolverFunc(server.resolveConversation),
	})
	if err != nil {
		cancelOperations()
		return nil, err
	}
	server.conversation, err = server.piConversationHandler(conversationHandler)
	if err != nil {
		cancelOperations()
		return nil, err
	}
	if err := server.initUploads(ctx); err != nil {
		cancelOperations()
		return nil, err
	}
	server.initNotifications()
	if server.creationColdAuthority {
		if err := server.recoverCreations(); err != nil {
			cancelOperations()
			return nil, err
		}
		if err := server.reconcilePreparations(ctx); err != nil {
			cancelOperations()
			return nil, err
		}
		// flock conversion can release EX before SH is granted. All recovery
		// is complete and no dispatcher or collector exists during that gap.
		conversion, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := flockCreationDirectory(conversion, server.creationWriter, unix.LOCK_SH)
		cancel()
		if err != nil {
			cancelOperations()
			return nil, err
		}
		if err := server.requireCreationWriter(); err != nil {
			cancelOperations()
			return nil, err
		}
		if identity, err := readHostProfileIdentity(config.HostProfile); err != nil || identity != server.hostProfile {
			cancelOperations()
			return nil, creationAdmissionHeld
		}
		server.creationColdAuthority = false
	}
	if err := ctx.Err(); err != nil {
		cancelOperations()
		return nil, err
	}
	if err := server.initInputDelivery(ctx); err != nil {
		cancelOperations()
		return nil, err
	}
	transferWriter = true
	for slug, operation := range operations {
		server.publishLifecycleSnapshot(slug, operation, time.Time{})
	}
	server.closeCatalog = session.StartCatalog(workspace)
	server.displayRefreshWG.Add(1)
	go server.runDisplayRefreshes()
	server.startUploadCollector()
	server.startRecovery()
	server.startTurnRetries()
	server.startProgressObservers()
	server.startActivityMonitor()
	server.startProviderWatchRecovery()
	server.startNotifications()
	server.startCommunication()
	if config.Codex != nil {
		server.operationWG.Add(1)
		go server.reconcileThreadInstructions()
	}
	if err := server.resumeArchivePreparations(); err != nil {
		server.Close()
		return nil, err
	}
	if err := server.startSnajpagentDurableSend(ctx); err != nil {
		server.Close()
		return nil, err
	}
	server.resumeSnajpagentSettings()
	server.startMonitorOperations()
	return server, nil
}

// portalTrustedOrigins extends the canonical portal origin with aliases chosen
// by the registered workspace. Callers must provide complete HTTPS origins so
// browser Origin values can be compared exactly; request Host headers never
// add an origin to this set.
func portalTrustedOrigins(baseURL string, aliases []string) ([]string, error) {
	origins := make([]string, 0, len(aliases)+1)
	seen := make(map[string]struct{}, len(aliases)+1)
	for _, origin := range append([]string{baseURL}, aliases...) {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Path != "" ||
			parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
			return nil, fmt.Errorf("invalid trusted portal origin %q", origin)
		}
		if _, duplicate := seen[origin]; duplicate {
			return nil, fmt.Errorf("duplicate trusted portal origin %q", origin)
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return origins, nil
}

func (s *Server) reconcileThreadInstructions() {
	defer s.operationWG.Done()
	if s.config.Codex == nil {
		return
	}
	ctx := s.operationContext
	pending := make(map[string]string)
	lastErrors := make(map[string]string)
	initialized := false
	var listError string
	retryDelay := 2 * time.Second
	waitForRetry := func() bool {
		timer := time.NewTimer(retryDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			retryDelay = min(2*retryDelay, 30*time.Second)
			return true
		}
	}
	for {
		summaries, err := s.listSessions()
		if err != nil {
			if listError != err.Error() {
				s.config.Logger.Printf("list sessions for Codex instruction reconciliation: %v", err)
				listError = err.Error()
			}
			if len(summaries) == 0 {
				if !waitForRetry() {
					return
				}
				continue
			}
		} else {
			listError = ""
		}
		current := make(map[string]string)
		currentSummaries := make(map[string]*session.Summary)
		for _, summary := range summaries {
			if !summary.Archived && summary.Codex.ThreadID != "" && (summary.Codex.BindingSchema >= 3 || !s.recoveryHeld(summary.Slug, summary.Codex.ThreadID)) {
				current[summary.Slug] = summary.Codex.ThreadID
				currentSummaries[summary.Slug] = &summary
			}
		}
		if !initialized {
			pending = current
			initialized = true
		} else {
			for slug, threadID := range pending {
				if currentThreadID := current[slug]; currentThreadID == "" {
					if err == nil {
						delete(pending, slug)
						delete(lastErrors, slug)
					}
				} else if currentThreadID != threadID {
					pending[slug] = currentThreadID
					delete(lastErrors, slug)
					retryDelay = 2 * time.Second
				}
			}
		}
		if len(pending) == 0 {
			return
		}
		for slug, threadID := range pending {
			if err != nil && current[slug] == "" {
				continue
			}
			if summary := currentSummaries[slug]; summary != nil && summary.Codex.BindingSchema >= 3 {
				attemptCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				attemptErr := s.reconcileCurrentLeadInstructions(attemptCtx, slug, threadID, func() {
					delete(pending, slug)
					delete(lastErrors, slug)
					retryDelay = 2 * time.Second
				})
				cancel()
				if attemptErr != nil && ctx.Err() != nil {
					return
				}
				if attemptErr != nil && lastErrors[slug] != attemptErr.Error() {
					s.config.Logger.Printf("reconcile Codex instructions for %s: %v", slug, attemptErr)
					lastErrors[slug] = attemptErr.Error()
				}
				continue
			}
			var leadInstructions string
			if summary := currentSummaries[slug]; summary != nil {
				roster, loadErr := s.loadTeamRoster(summary)
				if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
					if lastErrors[slug] != loadErr.Error() {
						s.config.Logger.Printf("load lead policy for %s: %v", slug, loadErr)
						lastErrors[slug] = loadErr.Error()
					}
					continue
				}
				if roster != nil {
					leadInstructions = roster.LeadInstructions
				} else if receipt, ok := s.currentCreation(slug); ok && receipt.DirectTeam != nil {
					leadInstructions = receipt.DirectTeam.LeadInstructions
				}
			}
			attemptCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			policy, err := workspacecodex.CurrentLeadThreadPolicy(attemptCtx, s.config.UserStateRoot, s.config.Workspace, slug, threadID, leadInstructions)
			if err == nil {
				err = s.config.Codex.ReconcileThreadInstructionsWithPolicy(attemptCtx, threadID, policy)
			}
			cancel()
			if err == nil {
				delete(pending, slug)
				delete(lastErrors, slug)
				retryDelay = 2 * time.Second
			} else if ctx.Err() != nil {
				return
			} else if lastErrors[slug] != err.Error() {
				s.config.Logger.Printf("reconcile Codex instructions for %s: %v", slug, err)
				lastErrors[slug] = err.Error()
			}
		}
		if len(pending) == 0 {
			return
		}
		if !waitForRetry() {
			return
		}
	}
}

// Each attempt resolves current from the logical pending origin. Runtime EX
// spans legacy ownership reconstruction and the final team owner, which
// stays held through native settings/resume and managed retry publication.
func (s *Server) reconcileCurrentLeadInstructions(ctx context.Context, slug, originalRoot string, completed func(), goalChange ...*goalPolicyRequest) error {
	if len(goalChange) > 1 {
		return userstate.ErrGoalPolicyUnavailable
	}
	goalOnly := len(goalChange) == 1 && goalChange[0] != nil
	client, ok := s.config.Codex.(interface {
		ReconcileCurrentLeadInstructions(context.Context, codexproviders.ResolvedBinding, string, codex.ThreadPolicy) error
	})
	if !ok {
		return errors.New("current lead instruction reconciliation is unavailable")
	}
	_, unlockTransition, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlockTransition()
	if err := s.requireCurrentHostProfileFor(slug); err != nil {
		return err
	}
	lock, err := session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, slug)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := s.requireCurrentHostProfileFor(slug); err != nil {
		return err
	}
	if err := s.requireMaintenanceAdmission(); err != nil {
		return err
	}
	if err := s.requireCodexSessionBackend(slug); err != nil {
		return err
	}
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil || summary.Archived || !goalOnly && ((summary.Schema != 6 && summary.Schema != 7) || summary.Codex.BindingSchema < 3) || summary.Codex.ThreadID != originalRoot || session.RequireRetainedReady(summary, s.config.CodexSocket) != nil {
		return errors.New("current instruction origin is not ready")
	}
	if owner, err := session.PendingLifecycle(s.config.Workspace, slug); err != nil || owner != "" {
		return errors.New("current instruction has an unfinished lifecycle")
	}
	if s.config.RecoverSessions {
		record, err := s.recoveryStore().Load(slug)
		if err != nil || record.ThreadID != originalRoot || record.SocketPath != s.config.CodexSocket || record.Continuation != nil {
			return errors.New("current instruction origin is held for recovery")
		}
	}
	if err := RequireObservationReceipts(summary, s.config.UserStateRoot, "", ""); err != nil {
		return err
	}
	service, err := s.teamService(slug)
	if err != nil {
		return err
	}
	// An active lead cannot accept instruction reconciliation. Avoid preparing
	// its settings update until its latest turn is idle.
	// This is only an early refusal: resolve and validate everything again on
	// the original path below, including the adapter's final idle check.
	preflight, err := service.Store.ResolveConversation(slug, originalRoot, "lead", originalRoot)
	if err != nil {
		return err
	}
	if err := service.Client.RequireThreadTurnsIdle(ctx, preflight.ThreadID); err != nil {
		return errors.New("current instruction lead is busy or unavailable")
	}
	// Creation-backed ownership and the current lead are validated here and in
	// ReconcileCurrentLeadInstructions. This operation changes only that lead;
	// full team/history/monitor observation belongs to session-wide operations.
	// Legacy sessions still need their retained ownership reconstruction.
	if !summary.HasCreation() {
		if err := s.requireOrdinaryRetainedMutation(ctx, summary); err != nil {
			return err
		}
	}
	unlockTeam, err := service.Store.LockOperation(ctx, slug)
	if err != nil {
		return err
	}
	defer unlockTeam()
	again, err := session.Find(s.config.Workspace, slug)
	if err != nil || again.Root != summary.Root || again.Codex != summary.Codex || again.Archived || session.RequireRetainedReady(again, s.config.CodexSocket) != nil {
		return errors.New("current instruction tracking changed")
	}
	if err := s.requireCurrentHostProfileFor(slug); err != nil {
		return err
	}
	authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, slug, s.config.Workspace)
	if err != nil || !goalOnly && authority.Schema != summary.Codex.BindingSchema || authority.State != "ready" {
		return errors.New("current instruction ready authority is unavailable")
	}
	if err := authority.VerifyTmux(ctx, s.config.Tmux); err != nil {
		return err
	}
	current, err := service.Store.ResolveConversation(slug, originalRoot, "lead", originalRoot)
	if goalOnly {
		current, err = workspacecodex.ResolveGoalPolicyLead(s.config.UserStateRoot, s.config.Workspace, slug, originalRoot, s.config.CodexSocket)
		if err == nil && current.Key.Incarnation != authority.TmuxIdentity {
			return errors.New("current goal runtime changed")
		}
	}
	if err != nil || !goalOnly && s.recoveryHeld(slug, current.ThreadID) {
		return errors.New("current instruction route is unavailable or held")
	}
	if s.config.VerifyThread == nil {
		return errors.New("current instruction native proof is unavailable")
	}
	if err := s.config.VerifyThread(ctx, current.ThreadID, filepath.Join(s.config.Workspace, "work", slug)); err != nil {
		return err
	}
	roster, err := service.Store.Load(slug, originalRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	leadInstructions := ""
	if roster != nil {
		leadInstructions = roster.LeadInstructions
	} else {
		var receipt creationReceipt
		if err := readCreationJSON(s.creationPath(slug), &receipt); err == nil {
			if receipt.State != "ready" || receipt.Request.Slug != slug || s.proveCreation(receipt) != nil {
				return errors.New("current instruction creation proof changed")
			}
			if receipt.DirectTeam != nil {
				leadInstructions = receipt.DirectTeam.LeadInstructions
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	basePolicy := workspacecodex.LeadThreadPolicy(slug, s.config.Workspace, leadInstructions)
	if goalOnly {
		if err := s.applyGoalPolicyChange(ctx, current, basePolicy, goalChange[0]); err != nil {
			return err
		}
	} else {
		policy, err := workspacecodex.LeadThreadPolicyWithGoals(ctx, s.config.UserStateRoot, s.config.Workspace, slug, originalRoot, current.ThreadID, leadInstructions)
		if err != nil {
			return err
		}
		if err := client.ReconcileCurrentLeadInstructions(ctx, current, s.config.PackageRoot, policy); err != nil {
			return err
		}
	}
	completed()
	return nil
}

func (s *Server) Close() {
	s.stopOnce.Do(func() {
		started := time.Now()
		defer func() {
			s.config.Logger.Printf("portal_shutdown phase=workers duration_ms=%.3f outcome=complete count=1", float64(time.Since(started))/float64(time.Millisecond))
		}()
		s.operationMu.Lock()
		s.closing = true
		close(s.stopping)
		s.closeStage("archive_preparations", s.parkArchivePreparations)
		s.cancelOperations()
		s.operationMu.Unlock()
		if s.piWorkflows != nil {
			s.piWorkflows.close()
		}
		if s.snajpagentHistory != nil {
			s.closeStage("snajpagent_history", s.snajpagentHistory.close)
		}
		s.closeStage("input_delivery", s.closeInputDelivery)
		s.closeStage("coordination", s.coordination.close)
		s.closeStage("services", s.services.close)
		s.closeStage("operations", s.operationWG.Wait)
		s.closeStage("display_refresh", s.displayRefreshWG.Wait)
		s.closeStage("preparations", s.pausePreparationsOnClose)
		if s.closeCatalog != nil {
			s.closeStage("catalog", s.closeCatalog)
		}
		if s.creationWriter != nil {
			s.creationWriter.Close()
		}
	})
}

func (s *Server) closeStage(phase string, close func()) {
	started := time.Now()
	close()
	s.config.Logger.Printf("portal_shutdown phase=%s duration_ms=%.3f outcome=complete count=1", phase, float64(time.Since(started))/float64(time.Millisecond))
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(assets, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(static))))
	if s.conversation != nil {
		mux.Handle("/codex/", s.conversation)
	}
	if s.uploadHandler != nil {
		mux.HandleFunc("/uploads/", s.serveUploads)
	}
	mux.HandleFunc("GET /notification-worker.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Service-Worker-Allowed", "/")
		data, _ := assets.ReadFile("static/notification-worker.js")
		w.Write(data)
	})
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("/", s.route)
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if communicationLeadPeer(r.Context()) != nil {
			parts, ok := sessionAPIPath(r.URL)
			if r.Method != http.MethodPost || !ok || len(parts) != 2 || parts[1] != "communication" {
				http.NotFound(w, r)
				return
			}
		}
		if s.rejectLegacyRetry(w, r) {
			return
		}
		if looksLikePreparationPath(r.URL) && !validPreparationPath(r.URL) {
			http.NotFound(w, r)
			return
		}
		if s.invalidSourceRequest(r) {
			http.NotFound(w, r)
			return
		}
		if looksLikeSessionAPIPath(r.URL) {
			if _, ok := sessionAPIPath(r.URL); !ok {
				http.NotFound(w, r)
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasSuffix(r.URL.Path, "/interrupt") && !maintenancePromptResponse(r) {
			if err := s.requireMaintenanceAdmission(); err != nil {
				s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Workspace maintenance is waiting; new work is held."})
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
	return s.securityHeaders(s.observeReads(guarded))
}

// Existing prompts must be answerable so source turns can finish naturally.
// Admit only the existing POST routes; the resolver and SDK retain all origin,
// current-thread and offer-token checks.
func maintenancePromptResponse(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if parts, ok := sessionAPIPath(r.URL); ok {
		return len(parts) == 2 && parts[1] == "respond"
	}
	escaped := r.URL.EscapedPath()
	if r.URL.RawPath != "" && r.URL.RawPath != escaped {
		return false
	}
	remainder, found := strings.CutPrefix(escaped, "/codex/conversations/")
	parts := strings.Split(remainder, "/")
	if !found || len(parts) != 2 || parts[1] != "respond" {
		return false
	}
	_, _, valid := parseTeamConversationID(parts[0])
	return valid
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		if !s.validMutation(r) {
			s.writeError(w, r, http.StatusForbidden, "request origin is invalid")
			return
		}
	}
	switch {
	case strings.HasPrefix(r.URL.Path, "/creations/") || strings.HasPrefix(r.URL.Path, "/api/session-creations/"):
		s.preparationRoute(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/":
		s.index(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/automatic-archival":
		s.render(w, "automatic-archival", pageData{})
	case r.Method == http.MethodGet && r.URL.Path == "/browser-notifications":
		s.render(w, "browser-notifications-page", pageData{})
	case r.Method == http.MethodGet && r.URL.Path == "/operations":
		s.render(w, "operations", pageData{})
	case r.Method == http.MethodPost && r.URL.Path == "/api/upload-drafts":
		s.withCreationMutation(w, r, func(*os.File) { s.newUploadDraft(w, r) })
	case r.Method == http.MethodPost && r.URL.Path == "/api/session-name":
		s.suggestManagedSessionName(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/sessions":
		var afterMutation func()
		s.withCreationMutation(w, r, func(transition *os.File) { afterMutation = s.createSession(w, r, transition) })
		if afterMutation != nil {
			afterMutation()
		}
	case r.Method == http.MethodGet && r.URL.Path == "/api/models":
		s.models(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/codex-limits":
		s.codexLimits(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/codex-providers":
		s.codexProviders(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/codex-providers/switch":
		s.providerMutation(w, r, false)
	case r.Method == http.MethodPost && r.URL.Path == "/api/codex-providers/cancel":
		s.providerMutation(w, r, true)
	case r.Method == http.MethodPost && r.URL.Path == "/api/codex-providers/recover":
		s.providerMutation(w, r, false)
	case r.Method == http.MethodPost && r.URL.Path == "/api/codex-providers/dismiss":
		s.providerMutation(w, r, false)
	case r.Method == http.MethodPost && r.URL.Path == "/api/codex-limits/reset":
		s.consumeCodexReset(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/collaboration-modes":
		s.collaborationModes(w, r)
	case r.URL.Path == "/api/auto-archive":
		s.autoArchiveWorkspaceAPI(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/browser-notifications"):
		s.browserNotificationsAPI(w, r)
	case r.URL.Path == "/api/coordination":
		s.coordinationAPI(w, r, "")
	case r.Method == http.MethodGet && r.URL.Path == "/api/index-status":
		s.indexStatus(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/artifacts/"):
		s.artifact(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/artifact-previews/"):
		s.artifactImage(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/files/"):
		s.sourcePage(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/workspace-files":
		s.workspaceSourcePage(w, r)
	case r.Method == http.MethodGet && (r.URL.Path == "/api/workspace/file" || r.URL.Path == "/api/workspace/file/download"):
		s.workspaceSourceFile(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, s.config.Workspace+"/"):
		s.sourceRedirect(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/sessions/"):
		s.sessionAPI(w, r)
	case r.Method == http.MethodGet && strings.Count(strings.Trim(r.URL.Path, "/"), "/") == 0:
		s.sessionPage(w, r, strings.Trim(r.URL.Path, "/"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) withPortalMutation(w http.ResponseWriter, r *http.Request, slug string, mutate func()) {
	s.withPortalMutationInvocation(w, r, slug, func(*piPackageInvocation) { mutate() })
}

func (s *Server) withPortalMutationInvocation(w http.ResponseWriter, r *http.Request, slug string, mutate func(*piPackageInvocation)) {
	s.withPortalMutationProviderAdmission(w, r, func() error { return s.requireProviderAdmission(slug) }, mutate)
}

func (s *Server) withPortalMutationProviderAdmission(w http.ResponseWriter, r *http.Request, admit func() error, mutate func(*piPackageInvocation)) {
	file, unlock, err := s.acquireTransitionContext(r.Context(), unix.LOCK_SH)
	if err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, "workspace runtime is changing; retry shortly")
		return
	}
	defer unlock()
	invocation := s.piPackageInvocation(file)
	defer invocation.expire()
	if err := s.requireCurrentHostProfileIdentity(); err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err := admit(); err != nil {
		s.writeError(w, r, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err := admit(); err != nil {
		s.writeError(w, r, http.StatusConflict, err.Error())
		return
	}
	mutate(invocation)
}

// Keep generation admission around durable result/reconciliation writes.
func (s *Server) withCurrentGeneration(mutate func() error) error {
	return s.withCurrentGenerationInvocation(func(*piPackageInvocation) error { return mutate() })
}

func (s *Server) withCurrentGenerationInvocation(mutate func(*piPackageInvocation) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	file, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return err
	}
	defer unlock()
	invocation := s.piPackageInvocation(file)
	defer invocation.expire()
	if err := s.requireCurrentHostProfile(); err != nil {
		return err
	}
	return mutate(invocation)
}

func (s *Server) lockTransition() (func(), error) {
	return s.lockTransitionMode(unix.LOCK_SH)
}

func (s *Server) lockTransitionContext(ctx context.Context) (func(), error) {
	_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	return unlock, err
}

func (s *Server) lockTransitionMode(mode int) (func(), error) {
	_, unlock, err := s.acquireTransition(mode)
	return unlock, err
}

func (s *Server) acquireTransition(mode int) (*os.File, func(), error) {
	return s.acquireTransitionContext(context.Background(), mode)
}

func (s *Server) acquireTransitionContext(
	ctx context.Context, mode int,
) (*os.File, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if s.config.TransitionLock == "" {
		return nil, func() {}, nil
	}
	file, err := os.OpenFile(s.config.TransitionLock, os.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), mode|unix.LOCK_NB)
		if err == nil {
			break
		}
		if mode&unix.LOCK_NB != 0 || (!errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN)) {
			file.Close()
			return nil, nil, err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			file.Close()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
	}
	return file, func() {
		_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
		_ = file.Close()
	}, nil
}

func readHostProfileIdentity(path string) (hostProfileIdentity, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return hostProfileIdentity{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFLNK {
		return hostProfileIdentity{}, errors.New("workspace host profile is not a symlink")
	}
	target, err := os.Readlink(path)
	if err != nil {
		return hostProfileIdentity{}, err
	}
	return hostProfileIdentity{
		device: uint64(stat.Dev), inode: stat.Ino,
		ctimeSec: stat.Ctim.Sec, ctimeNSec: stat.Ctim.Nsec,
		mtimeSec: stat.Mtim.Sec, mtimeNSec: stat.Mtim.Nsec,
		target: target,
	}, nil
}

func (s *Server) requireCurrentHostProfile() error {
	return s.requireCurrentHostProfileFor()
}

func (s *Server) requireCurrentHostProfileFor(slugs ...string) error {
	if err := s.requireCurrentHostProfileIdentity(); err != nil {
		return err
	}
	return s.requireProviderAdmission(slugs...)
}

func (s *Server) requireCurrentHostProfileIdentity() error {
	current, err := readHostProfileIdentity(s.config.HostProfile)
	if err != nil || current != s.hostProfile {
		return errors.New("portal belongs to a superseded workspace package generation; reload it")
	}
	return nil
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`+"\n")
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validMutation(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	for _, trusted := range s.trustedOrigins {
		if origin == trusted {
			return true
		}
	}
	return false
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	s.indexStatusMu.Lock()
	cached := cloneIndexStatus(s.indexStatusCache)
	s.indexStatusMu.Unlock()
	var summaries []session.Summary
	var err error
	if cached.created.IsZero() {
		summaries, err = s.listSessions()
	} else {
		for _, status := range cached.statuses {
			summaries = append(summaries, session.Summary{Manifest: session.Manifest{Slug: status.Slug, Sensitive: status.Sensitive,
				Repositories: make([]session.Repository, status.RepositoryCount)}, Archived: status.Archived, UpdatedAt: status.UpdatedAt, ObservationIdentity: status.ObservationIdentity})
		}
	}
	now := time.Now().UTC()
	gateway := s.snajpagentNewGateway(r)
	managedTeamNew := gateway != "" && s.snajpagentNewTeamAvailable(r.Context())
	providerOptions := s.snajpagentNewProviderOptions(r.Context(), gateway)
	directTeamNew := providerOptions != "" && s.snajpagentNewTeamAvailableFor(r.Context(), snajpagentCreationIdentity{NativeDirect: true})
	automaticGoals := s.snajpagentAutomaticGoalsSupported(r.Context())
	daybreak, _ := s.codexDaybreakStartingPolicy()
	directPolicy, _ := s.directDaybreakStartingPolicy()
	data := pageData{
		BaseURL: s.config.BaseURL, CreationDate: now.Format(time.DateOnly),
		IndexGeneratedAt: now.Format(time.RFC3339Nano), MaxMessageBytes: session.MaxMessageBytes,
		AgentTeams: s.agentTeamsPageWithManagedNew(managedTeamNew, directTeamNew, daybreak, directPolicy), PiCreation: s.piCreationPage(), SnajpagentGateway: gateway, CodexAutomaticGoalsSupported: s.codexAutomaticGoalsSupported(),
		SnajpagentAutomaticGoalsSupported: automaticGoals,
		SnajpagentProviderOptions:         providerOptions,
		SnajpagentFullGoalsSupported:      (managedTeamNew || directTeamNew) && automaticGoals && s.config.SnajpagentNew.checkNativeTeamGoals(r.Context()) == nil,
	}
	if catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath()); err == nil {
		if _, err := catalog.Find("codex-lb"); err == nil {
			data.NewCodexProviderDefault = "codex-lb"
		}
	}
	profilePolicy, _ := teamruntime.LoadDaybreakStartingPolicy(s.config.PackageRoot)
	data.DaybreakStartingModel = profilePolicy.Model
	data.DirectDaybreakPolicy = directPolicy.SnajpagentPolicy
	if daybreak.OffersBlue() && data.AgentTeams.Managed {
		data.CodexDaybreakPolicy = daybreak.CodexPolicy
		if s.config.CodexViewerCLI != nil {
			data.CodexDaybreakCLI = s.config.CodexViewerCLI()
			data.CodexDaybreakCLIWorkspace = s.config.WorkspaceName
		}
	}
	if data.SnajpagentGateway != "" {
		data.ManagedNewAttachments = s.checkFreshSnajpagentNewUpload(r.Context()) == nil
	}
	if !cached.created.IsZero() {
		data.IndexGeneratedAt = cached.created.Format(time.RFC3339Nano)
	}
	if err != nil {
		data.Error = err.Error()
	}
	for _, summary := range summaries {
		if summary.Archived {
			data.Archived = append(data.Archived, summary)
		} else {
			data.Active = append(data.Active, summary)
		}
	}
	s.withSnajpagentWorkLinks(w, r, false, func(writer http.ResponseWriter, slugs []string) {
		data.ProtectedWorkLinks = slugs
		data.WorkCount = len(data.Active) + len(slugs)
		s.render(writer, "index", data)
	})
}

func (s *Server) indexStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery == "archive=1" {
		s.withSnajpagentWorkLinks(w, r, true, func(writer http.ResponseWriter, slugs []string) {
			s.writeJSON(writer, http.StatusOK, map[string]any{"protectedArchiveLinks": slugs})
		})
		return
	}
	progressOnly := r.URL.Query().Get("progress") == "1"
	if !progressOnly {
		s.requestDisplayRefresh(true)
	}
	s.indexStatusMu.Lock()
	result := cloneIndexStatus(s.indexStatusCache)
	s.indexStatusMu.Unlock()
	operations, _ := s.lifecycleOperations()
	loading := result.created.IsZero() && result.warning == ""

	status := map[string]any{
		"sessions": result.statuses, "generatedAt": result.created,
		"operations": operations, "warning": result.warning,
		"authoritative": result.authoritative,
		"loading":       loading,
	}
	if progressOnly {
		s.writeJSON(w, http.StatusOK, status)
		return
	}

	s.withSnajpagentWorkLinks(w, r, false, func(writer http.ResponseWriter, slugs []string) {
		if len(slugs) != 0 {
			status["protectedWorkLinks"] = slugs
		}
		s.writeJSON(writer, http.StatusOK, status)
	})
}

func cloneIndexStatus(source cachedIndexStatus) cachedIndexStatus {
	source.statuses = append([]indexSessionStatus(nil), source.statuses...)
	return source
}

func (s *Server) computeIndexStatus(ctx context.Context) cachedIndexStatus {
	pending, err := session.PendingLifecycles(s.config.Workspace)
	return s.computeIndexStatusWithPending(ctx, pending, err)
}

func (s *Server) computeIndexStatusWithPending(ctx context.Context, pending map[string]session.LifecycleProgress, pendingErr error) cachedIndexStatus {
	return s.computeIndexStatusPublishing(ctx, pending, pendingErr, nil)
}

func (s *Server) computeIndexStatusPublishing(ctx context.Context, pending map[string]session.LifecycleProgress, pendingErr error, publish func(cachedIndexStatus)) cachedIndexStatus {
	result := cachedIndexStatus{}
	summaries, err := s.listSessionsWithPending(pending, pendingErr)
	operations, _ := s.lifecycleOperations()
	operationsBySlug := make(map[string]lifecycleOperation, len(operations))
	for _, operation := range operations {
		operationsBySlug[operation.Slug] = operation
	}
	result.authoritative = err == nil
	if err != nil {
		s.config.Logger.Printf("list sessions for index status: %v", err)
		result.warning = "Some session status is unavailable."
	}
	// Publish membership before any optional Git, activity or cluster inspection.
	// Counts stay integers for old assets; only same-identity measured cache is known.
	if publish != nil {
		minimal := cachedIndexStatus{authoritative: result.authoritative, warning: result.warning, created: time.Now().UTC()}
		s.indexStatusMu.Lock()
		previous := cloneIndexStatus(s.indexStatusCache)
		s.indexStatusMu.Unlock()
		for _, summary := range summaries {
			item := indexSessionStatus{Slug: summary.Slug, Sensitive: summary.Sensitive, UpdatedAt: summary.UpdatedAt,
				Archived: summary.Archived, ObservationIdentity: summary.ObservationIdentity, RepositoryCount: len(summary.Repositories), PendingLifecycle: pending[summary.Slug].Operation}
			for _, old := range previous.statuses {
				if old.Slug == item.Slug && old.ObservationIdentity == item.ObservationIdentity {
					item.RunningClusters, item.RunningClustersKnown, item.ClusterNotice = old.RunningClusters, old.RunningClustersKnown, old.ClusterNotice
					if old.UpdatedAt.After(item.UpdatedAt) {
						item.UpdatedAt = old.UpdatedAt
					}
				}
			}
			minimal.statuses = append(minimal.statuses, item)
		}
		publish(minimal)
	}
	discovered, discoveryErr := s.discoverRepositories(ctx, false)
	if discoveryErr != nil {
		s.config.Logger.Printf("discover active repositories for index status: %v", discoveryErr)
		result.warning = "Some repository status is unavailable."
	}

	type clusterCount struct {
		slug   string
		count  int
		notice string
		err    error
	}
	clusterResults := make(chan clusterCount, len(summaries))
	var clusterWait sync.WaitGroup
	clusterLimit := make(chan struct{}, 4)
	expected := make([]workspacecodex.ThreadActivity, 0, len(summaries))
	for index := range summaries {
		summary := &summaries[index]
		if !summary.Archived {
			merged, mergeErr := session.MergeActiveRepositories(summary.Repositories, discovered[summary.Slug])
			summary.Repositories = merged
			if mergeErr != nil {
				s.config.Logger.Printf("merge repositories for %s: %v", summary.Slug, mergeErr)
			}
			if summary.Codex.ThreadID != "" {
				expected = append(expected, workspacecodex.ThreadActivity{
					ID:  summary.Codex.ThreadID,
					Cwd: filepath.Join(s.config.Workspace, "work", summary.Slug),
				})
			}
			if s.clusters.MayExist(summary.Slug) {
				clusterWait.Add(1)
				go func(slug string) {
					defer clusterWait.Done()
					select {
					case clusterLimit <- struct{}{}:
						defer func() { <-clusterLimit }()
					case <-ctx.Done():
						clusterResults <- clusterCount{slug: slug, err: ctx.Err()}
						return
					}
					clusters, inspectErr := s.clusters.InspectContext(ctx, slug)
					count := 0
					var notices []string
					for _, item := range clusters {
						if item.Notice != "" {
							notices = append(notices, item.Label+": "+item.Notice)
						}
						if item.State == "running" {
							count++
						}
					}
					clusterResults <- clusterCount{slug: slug, count: count, notice: strings.Join(notices, " "), err: inspectErr}
				}(summary.Slug)
			}
		}
	}
	go func() {
		clusterWait.Wait()
		close(clusterResults)
	}()

	activityByIdentity := make(map[string]time.Time)
	if s.config.Codex != nil && len(expected) > 0 {
		activities, activityErr := s.config.Codex.ListThreadActivity(ctx, expected)
		if activityErr != nil {
			s.config.Logger.Printf("load Codex index activity: %v", activityErr)
			result.warning = "Some recent Codex activity is unavailable."
		} else {
			for _, activity := range activities {
				activityByIdentity[activity.ID+"\x00"+activity.Cwd] = activity.UpdatedAt
			}
		}
	}
	clustersBySlug := make(map[string]*int)
	clusterNotices := make(map[string]string)
	for item := range clusterResults {
		if item.err == nil {
			count := item.count
			clustersBySlug[item.slug] = &count
		}
		clusterNotices[item.slug] = item.notice
		if item.err != nil {
			s.config.Logger.Printf("inspect clusters for %s: %v", item.slug, item.err)
			if item.notice == "" {
				clusterNotices[item.slug] = "Cluster status is temporarily unavailable."
			}
		}
	}
	for _, summary := range summaries {
		if !s.clusters.MayExist(summary.Slug) || summary.Archived {
			count := 0
			clustersBySlug[summary.Slug] = &count
		}
		updated := summary.UpdatedAt
		if !summary.Archived && summary.Codex.ThreadID != "" {
			expectedCwd := filepath.Join(s.config.Workspace, "work", summary.Slug)
			if activity := activityByIdentity[summary.Codex.ThreadID+"\x00"+expectedCwd]; activity.After(updated) {
				updated = activity
			}
		}
		pendingKind := pending[summary.Slug].Operation
		if pendingKind == "" {
			if operation, ok := operationsBySlug[summary.Slug]; ok && operation.State != "complete" {
				pendingKind = operation.Kind
			}
		}
		result.statuses = append(result.statuses, indexSessionStatus{
			Slug: summary.Slug, Sensitive: summary.Sensitive, UpdatedAt: updated, Archived: summary.Archived, ObservationIdentity: summary.ObservationIdentity,
			RepositoryCount:      len(summary.Repositories),
			RunningClustersKnown: clustersBySlug[summary.Slug] != nil, RunningClusters: indexClusterCount(clustersBySlug[summary.Slug]), ClusterNotice: clusterNotices[summary.Slug], PendingLifecycle: pendingKind,
		})
	}
	return result
}

func (s *Server) listSessions() ([]session.Summary, error) {
	pending, pendingErr := session.PendingLifecycles(s.config.Workspace)
	return s.listSessionsWithPending(pending, pendingErr)
}

func (s *Server) listSessionsWithPending(pending map[string]session.LifecycleProgress, pendingErr error) ([]session.Summary, error) {
	summaries, managed, listErr := session.Discover(s.config.Workspace)
	seen := make(map[string]struct{}, len(summaries)+len(managed))
	for _, slug := range managed {
		seen[slug] = struct{}{}
	}
	for index := range summaries {
		summary := &summaries[index]
		seen[summary.Slug] = struct{}{}
		identity, err := session.ObservationIdentity(summary.Workspace, summary.Slug,
			filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
		if err != nil {
			s.config.Logger.Printf("observe session card %s: %v", summary.Slug, err)
			continue
		}
		summary.ObservationIdentity = identity
	}
	for slug, progress := range pending {
		if _, ok := seen[slug]; ok || progress.Operation != "delete" {
			continue
		}
		summaries = append(summaries, session.Summary{
			Manifest: session.Manifest{Slug: slug}, Lifecycle: "active",
			UpdatedAt: progress.UpdatedAt, Workspace: s.config.Workspace,
		})
	}
	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].Archived != summaries[j].Archived {
			return !summaries[i].Archived
		}
		if !summaries[i].UpdatedAt.Equal(summaries[j].UpdatedAt) {
			return summaries[i].UpdatedAt.After(summaries[j].UpdatedAt)
		}
		return summaries[i].Slug < summaries[j].Slug
	})
	return summaries, errors.Join(listErr, pendingErr)
}

func (s *Server) sessionPage(w http.ResponseWriter, r *http.Request, slug string) {
	if s.snajpagentHistoryLanding(w, r, slug) {
		return
	}
	if s.creationPage(w, r, slug) {
		return
	}
	summary, err := session.Find(s.config.Workspace, slug)
	if errors.Is(err, fs.ErrNotExist) {
		progress, progressErr := session.PendingLifecycleProgress(s.config.Workspace, slug)
		if progressErr != nil {
			s.writeError(w, r, http.StatusInternalServerError, progressErr.Error())
			return
		}
		if progress == nil || progress.Operation != "delete" {
			http.NotFound(w, r)
			return
		}
		summary = &session.Summary{
			Manifest: session.Manifest{Slug: slug}, Lifecycle: "active",
			UpdatedAt: progress.UpdatedAt, Workspace: s.config.Workspace,
		}
		err = nil
	}
	if err != nil {
		s.writeError(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if summary.Root == "" {
		data := pageData{
			BaseURL: s.config.BaseURL, Session: summary, PendingLifecycle: "delete",
			CreationDate: time.Now().Format(time.DateOnly), MaxMessageBytes: session.MaxMessageBytes,
			LifecycleOnly: true,
		}
		s.render(w, "session", data)
		return
	}
	observation, observationErr := session.ObservationIdentity(summary.Workspace, summary.Slug,
		filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
	if observationErr != nil {
		s.writeError(w, r, http.StatusConflict, "Session identity changed. Reload the session.")
		return
	}
	if expected := r.URL.Query().Get("attentionIdentity"); expected != "" && expected != observation {
		s.writeError(w, r, http.StatusConflict, "Session identity changed. Reload the session.")
		return
	}
	summary.ObservationIdentity = observation
	lifecycleTargetID, lifecycleIdentityErr := lifecycleTargetIdentity(summary)
	pageBackend, _, backendErr := s.workflowPageBackend(summary)
	if backendErr != nil {
		s.writeError(w, r, http.StatusConflict, "Conversation backend is unavailable.")
		return
	}
	if pageBackend != agentbackend.Pi {
		s.normalizeInteractivity(r.Context(), summary)
	}
	data := pageData{
		BaseURL: s.config.BaseURL, Session: summary,
		CreationDate: time.Now().Format(time.DateOnly), MaxMessageBytes: session.MaxMessageBytes,
		CodexMessageDiscovery: pageBackend == agentbackend.Codex && !summary.Archived && s.codexMessageDiscoveryClient() != nil,
		CodexFreshSend:        pageBackend == agentbackend.Codex && !summary.Archived && s.codexMessageFirstUseClient() != nil,
		LifecycleTargetID:     lifecycleTargetID, CodexAutomaticGoalsSupported: s.codexAutomaticGoalsSupported(),
		AgentTeams:  s.agentTeamsPage(),
		TeamPresets: s.directTeamPresets(),
	}
	if pageBackend == agentbackend.Pi {
		if err := s.configurePiSessionPage(r.Context(), &data, r.URL.Query()["member"]); err != nil {
			s.writeError(w, r, http.StatusConflict, "The selected Pi conversation is unavailable.")
			return
		}
	} else {
		if roster, rosterErr := s.loadTeamRoster(summary); rosterErr != nil && !errors.Is(rosterErr, os.ErrNotExist) {
			data.Error = "Team roster is unavailable: " + rosterErr.Error()
			data.TeamStatusError = data.Error
		} else {
			data.DirectTeam = roster
			if s.installedTeams != nil && s.installedTeams.Catalog.FullExecutionAccess() {
				data.TeamExecutionAccess = "full_access"
			}
			data.RemovedMembers = removedTeamMembers(roster)
		}
		s.setDeferredLeadSettings(&data)
		data.TeamCount = teamCount(data.DirectTeam, data.TeamStatusError)
		data.TeamRoles = teamRoles(data.TeamPresets)
		data.TeamRoleDefaults = s.roleDefaults(data.DirectTeam, data.TeamRoles)
		data.SelectedThreadID = summary.Codex.ThreadID
		if summary.Interactive {
			// normalizeInteractivity already proved this execution target. Keep
			// the persisted root separate from the composer's native thread.
			data.SelectedThreadID = summary.Tmux.CodexThreadID
		}
		data.ConversationID = summary.Slug
		if data.DirectTeam != nil {
			for _, member := range data.DirectTeam.Members {
				if member.State == "ready" && member.RemovedAt == nil && member.RetireIntent == "" && member.Thread != "" && summary.RecoveryReady {
					data.ReadyMembers = append(data.ReadyMembers, member)
				}
			}
		}
		if address := r.URL.Query().Get("member"); address != "" {
			for _, member := range data.ReadyMembers {
				if member.Address == address {
					data.SelectedMember = address
					data.SelectedThreadID = member.Thread
					data.ConversationID = teamConversationID(summary.Slug, address)
					if summary.Interactive && summary.Codex.BindingSchema >= 3 {
						store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
						var current codexproviders.ResolvedBinding
						if err == nil {
							current, err = store.ResolveConversation(summary.Slug, summary.Codex.ThreadID, address, member.Thread)
						}
						if err != nil {
							summary.Interactive, summary.RecoveryReady, summary.ExecutionHeld = false, false, true
						} else {
							data.SelectedThreadID = current.ThreadID
						}
					}
					break
				}
			}
			if data.SelectedMember == "" {
				data.MemberNotice = "That team member is no longer available. Showing lead."
				summary.Interactive, summary.RecoveryReady, summary.ExecutionHeld = false, false, true
			}
		}
		if summary.Interactive {
			summary.ExecutionHeld = s.recoveryHeld(summary.Slug, data.SelectedThreadID)
		}
		data.Recovery, _ = s.selectedRecoveryStatus(summary, data.SelectedMember)
	}
	if lifecycleIdentityErr != nil {
		data.Error = "Session lifecycle identity is unavailable: " + lifecycleIdentityErr.Error()
	}
	data.PendingLifecycle, err = session.PendingLifecycle(s.config.Workspace, summary.Slug)
	if err != nil {
		data.Error = "Session lifecycle state is unsafe: " + err.Error()
	}
	data.Repositories = s.repository.Skeleton(summary.Slug, summary.Repositories, summary.Archived)
	s.loadRepositoryCheckoutPresence(&data)
	data.Clusters, err = s.clusters.InspectSessionContext(r.Context(), summary.Slug, summary.ObservationIdentity)
	if err != nil {
		s.config.Logger.Printf("inspect clusters for %s: %v", summary.Slug, err)
	}

	data.ClusterCount = clusterCount(data.Clusters)
	s.loadServicePage(r.Context(), &data)
	if receipt, ok := s.currentCreation(slug); ok && receipt.State == "conflict" {
		if data.Error != "" {
			data.Error += " "
		}
		data.Error += receipt.Phase
	}
	if pageBackend == agentbackend.Codex {
		data.ProviderOverviewJSON = s.providerOverviewJSON(r.Context(), summary.Slug, summary.ObservationIdentity)
		if data.SelectedMember == "" && data.SelectedThreadID != "" && !summary.Archived {
			// Render backend support once. The browser tracks interactivity and
			// execution holds across recovery, and each write checks both again.
			goals := s.codexGoalOperations(summary.Slug, summary.Codex.ThreadID, data.SelectedThreadID, true, false)
			data.GoalReadSupported, data.GoalWriteSupported = goals.GoalRead != nil, goals.GoalWrite != nil
			_, data.GoalPolicySupported = s.config.Codex.(interface {
				ReconcileCurrentLeadGoalPolicy(context.Context, codexproviders.ResolvedBinding, string, codex.ThreadPolicy) error
			})
			data.GoalPolicySupported = data.GoalPolicySupported && data.GoalReadSupported && s.codexAutomaticGoalsSupported()
		}
	}
	s.render(w, "session", data)
}

// agentTeamsPage is intentionally a presentation-only projection of the
// installed immutable catalog. Creation still resolves every submitted value
// against the catalog and the live App Server inventory before any effect.
func (s *Server) agentTeamsPage() *agentTeamsPage {
	return s.agentTeamsPageWithManagedNew(false, false, teamruntime.DaybreakStartingPolicy{}, teamruntime.DaybreakStartingPolicy{})
}

func (s *Server) agentTeamsPageWithManagedNew(managedTeamNew, directTeamNew bool, daybreak, directPolicy teamruntime.DaybreakStartingPolicy) *agentTeamsPage {
	if s.installedTeams == nil || !s.installedTeams.Managed || s.installedTeams.Catalog == nil {
		return &agentTeamsPage{}
	}
	presets, err := teamruntime.PresetsFromCatalog(*s.installedTeams.Catalog)
	if err != nil {
		s.config.Logger.Printf("project direct team catalog: %v", err)
		return &agentTeamsPage{}
	}
	rows := make([]agentTeamRow, 0, len(presets))
	for _, preset := range presets {
		piPreset, err := teamruntime.ProjectPiPreset(preset)
		if err != nil {
			return &agentTeamsPage{}
		}
		managed := managedTeamNew && s.eligibleSnajpagentNewPreset(preset)
		direct := directTeamNew && s.eligibleSnajpagentPresetFor(preset, true)
		var providerIDs string
		if managed || direct {
			providers := []string{}
			if managed {
				providers = append(providers, s.config.SnajpagentNew.GatewayProvider)
			}
			if direct {
				providers = append(providers, "openai")
			}
			encoded, _ := json.Marshal(providers)
			providerIDs = string(encoded)
		}
		row := agentTeamRow{
			Name: preset.ID, Label: preset.Name, Description: preset.Description,
			MemberCount: preset.MemberCount(), RoleSummary: preset.RoleSummary(),
			LeadModel: preset.LeadModel, LeadEffort: preset.LeadEffort,
			PiLeadModel: piPreset.LeadModel, PiLeadEffort: piPreset.LeadEffort,
			StartingMembers: startingMemberSettings(preset), PiStartingMembers: startingMemberSettings(piPreset),
			SnajpagentTeam: managed || direct, SnajpagentProviderIDs: providerIDs,
		}
		if directPolicy.SnajpagentPolicy != "" {
			if projected, err := teamruntime.ProjectDaybreakPreset(preset, directPolicy.SnajpagentPolicy); err == nil {
				row.DirectDaybreakLeadModel = projected.LeadModel
				row.DirectDaybreakMembers = startingMemberSettings(projected)
			}
		}
		if daybreak.OffersBlue() {
			if blue, err := teamruntime.ProjectDaybreakPreset(preset, daybreak.CodexPolicy); err == nil {
				row.DaybreakBlueLeadModel = blue.LeadModel
				row.DaybreakBlueMembers = startingMemberSettings(blue)
			}
		}
		rows = append(rows, row)
	}
	return &agentTeamsPage{Managed: true, CatalogDigest: s.installedTeams.Catalog.CatalogDigest,
		DefaultTeam: s.installedTeams.Catalog.DefaultTeam, Teams: rows}
}

// sessionDetails refreshes the existing sections without replacing the conversation.
func (s *Server) sessionDetails(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	expectedObservation := r.Header.Get("X-Session-Observation")
	if expectedObservation != "" {
		current, err := session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
		if err != nil || current != expectedObservation {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Session identity changed. Reload the session."})
			return
		}
		summary.ObservationIdentity = current
	}

	stage := readStage(r.Context(), "lifecycle")
	pendingLifecycle, err := session.PendingLifecycle(s.config.Workspace, summary.Slug)
	stage()
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Unable to verify session lifecycle: " + err.Error()})
		return
	}
	stage = readStage(r.Context(), "interactivity")
	detailsBackend, _, backendErr := s.workflowPageBackend(summary)
	if backendErr != nil {
		s.writeError(w, r, http.StatusConflict, "Conversation backend is unavailable.")
		return
	}
	if detailsBackend == agentbackend.Pi {
		scope, err := piWorkflowScopeHeader(r)
		if err != nil {
			s.writeError(w, r, http.StatusConflict, "The selected Pi conversation changed. Reload the session.")
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), piConversationScopeKey{}, scope))
	} else {
		s.normalizeInteractivity(r.Context(), summary)
	}
	stage()
	var warning string
	if !summary.Archived {
		stage = readStage(r.Context(), "repo_validate")
		repositories, err := s.activeRepositories(r.Context(), summary)
		stage()
		if err != nil {
			s.config.Logger.Printf("refresh repositories for %s: %v", summary.Slug, err)
			warning = "Some live worktrees could not be verified: " + err.Error()
		}
		summary.Repositories = repositories
	}
	stage = readStage(r.Context(), "repo_status")
	statuses := s.repositories(r.Context(), summary)
	stage()
	data := pageData{Session: summary, Repositories: statuses, RepositoryWarning: warning, Artifacts: session.AvailableArtifacts(summary), AgentTeams: s.agentTeamsPage()}
	s.loadRepositoryCheckoutPresence(&data)
	data.TeamPresets = s.directTeamPresets()
	// A null list leaves the browser's selection in place while readiness
	// is unverified. A verified empty list excludes all member selections.
	var readyMembers []string
	selectedMember := r.URL.Query().Get("member")
	stage = readStage(r.Context(), "team")
	if detailsBackend == agentbackend.Pi {
		if err := s.configurePiSessionPage(r.Context(), &data, r.URL.Query()["member"]); err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "The selected Pi conversation changed. Reload the session."})
			return
		}
		readyMembers = make([]string, 0, len(data.ReadyMembers))
		for _, member := range data.ReadyMembers {
			readyMembers = append(readyMembers, member.Address)
		}
	} else {
		if roster, rosterErr := s.loadTeamRoster(summary); rosterErr != nil && !errors.Is(rosterErr, os.ErrNotExist) {
			s.config.Logger.Printf("refresh team roster for %s: %v", summary.Slug, rosterErr)
			data.TeamStatusError = "Team roster is unavailable: " + rosterErr.Error()
		} else {
			data.DirectTeam = roster
			if s.installedTeams != nil && s.installedTeams.Catalog.FullExecutionAccess() {
				data.TeamExecutionAccess = "full_access"
			}
			data.RemovedMembers = removedTeamMembers(roster)
			if roster != nil && summary.RecoveryReady {
				readyMembers = make([]string, 0)
				for _, member := range roster.Members {
					if member.State == "ready" && member.RemovedAt == nil && member.RetireIntent == "" && member.Thread != "" {
						readyMembers = append(readyMembers, member.Address)
					} else if member.Address == selectedMember && member.State != "removed" && member.RemovedAt == nil {
						// A retained seat can be temporarily unready. Only a
						// verified exclusion may move the selected browser.
						readyMembers = nil
						break
					}
				}
			} else if summary.RecoveryReady && selectedMember == "" {
				readyMembers = make([]string, 0)
			}
		}
		s.setDeferredLeadSettings(&data)
		data.TeamCount = teamCount(data.DirectTeam, data.TeamStatusError)
		data.TeamRoles = teamRoles(data.TeamPresets)
		data.TeamRoleDefaults = s.roleDefaults(data.DirectTeam, data.TeamRoles)
	}
	stage()
	var repositories, artifacts, members bytes.Buffer
	if err := s.templates.ExecuteTemplate(&repositories, "repositories", data); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Unable to render repositories"})
		return
	}
	if err := s.templates.ExecuteTemplate(&artifacts, "artifact-list", data); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Unable to render artifacts"})
		return
	}
	memberTemplate := "member-status"
	if err := s.templates.ExecuteTemplate(&members, memberTemplate, data); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Unable to render team status"})
		return
	}
	if !summary.Archived && s.clusters.MayExist(summary.Slug) {
		var inspectErr error
		stage = readStage(r.Context(), "cluster")
		data.Clusters, inspectErr = s.clusters.InspectSessionContext(r.Context(), summary.Slug, summary.ObservationIdentity)
		stage()
		if inspectErr != nil {
			s.config.Logger.Printf("refresh clusters for %s: %v", summary.Slug, inspectErr)
		}
	}
	data.ClusterCount = clusterCount(data.Clusters)
	s.loadServicePage(r.Context(), &data)
	var clusters, services bytes.Buffer
	if err := s.templates.ExecuteTemplate(&clusters, "clusters", data); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Unable to render clusters"})
		return
	}

	if err := s.templates.ExecuteTemplate(&services, "services", data); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Unable to render services"})
		return
	}
	if expectedObservation != "" {
		current, err := session.Find(summary.Workspace, summary.Slug)
		if err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Session identity changed. Reload the session."})
			return
		}
		identity, err := session.ObservationIdentity(current.Workspace, current.Slug, filepath.Join(current.Workspace, current.Root, current.Slug), current.Codex.ThreadID)
		if err != nil || identity != expectedObservation {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Session identity changed. Reload the session."})
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if detailsBackend == agentbackend.Pi {
		verification := pageData{Session: summary}
		if err := s.configurePiSessionPage(r.Context(), &verification, r.URL.Query()["member"]); err != nil || verification.ConversationScope != data.ConversationScope {
			s.writeError(w, r, http.StatusConflict, "The selected Pi conversation changed. Reload the session.")
			return
		}
	}
	var recovery recoveryStatus
	if detailsBackend != agentbackend.Pi {
		var recoveryErr error
		recovery, recoveryErr = s.selectedRecoveryStatus(summary, selectedMember)
		if recoveryErr != nil && slices.Contains(readyMembers, selectedMember) {
			readyMembers = nil
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"sessionBackend": string(detailsBackend), "conversationScope": data.ConversationScope,
		"conversationInteractive": data.ConversationInteractive, "conversationHeld": data.ConversationHeld,
		"currentTarget":       s.lifecycleSnapshot(summary.Slug),
		"observationIdentity": summary.ObservationIdentity,
		"pendingLifecycle":    pendingLifecycle,
		"recovery":            recovery,
		"interactive":         summary.Interactive,
		"repositoriesHTML":    repositories.String(), "artifactsHTML": artifacts.String(),
		"repositoryCount": len(data.Repositories), "artifactCount": len(data.Artifacts), "clustersHTML": clusters.String(), "clusterCount": data.ClusterCount.Value, "clusterCountSnapshot": data.ClusterCount, "teamCount": data.TeamCount,
		"servicesHTML": services.String(), "serviceCountSnapshot": data.ServiceCount, "servicesKnown": data.Services != nil,
		"teamHTML":     members.String(),
		"readyMembers": readyMembers,
	})
}

func removedTeamMembers(roster *teamruntime.Roster) []teamruntime.Member {
	if roster == nil {
		return nil
	}
	removed := make([]teamruntime.Member, 0)
	for _, member := range roster.Members {
		if member.State == "removed" {
			removed = append(removed, member)
		}
	}
	return removed
}

func (s *Server) repositories(ctx context.Context, summary *session.Summary) []repository.Status {
	repositoryJSON, _ := json.Marshal(summary.Repositories)
	cacheDuration := 5 * time.Second
	if summary.Archived {
		cacheDuration = time.Minute
	}
	s.repositoryMu.Lock()
	if cached, ok := s.repositoryCache[summary.Slug]; ok && time.Since(cached.created) < cacheDuration && cached.repositories == string(repositoryJSON) &&
		cached.updated.Equal(summary.ManifestUpdatedAt) && cached.terminal == summary.Terminal && cached.archived == summary.Archived {
		result := append([]repository.Status(nil), cached.statuses...)
		s.repositoryMu.Unlock()
		return result
	}
	s.repositoryMu.Unlock()
	inspectionContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	statuses := s.repository.Inspect(
		inspectionContext, summary.Slug, summary.Repositories, summary.Archived,
	)
	observationContext, stopObservation := context.WithTimeout(ctx, time.Second)
	defer stopObservation()
	if !summary.Archived {
		runReviewBatch(observationContext, len(summary.Repositories), func(index int) {
			service := s.reviews()
			repo, err := service.reader.Resolve(observationContext, summary.Slug, summary.Repositories[index], false)
			if err == nil {
				scope, scopeErr := repositoryReviewScope(summary, summary.Repositories[index])
				err = scopeErr
				if err == nil {
					err = service.observeComparison(observationContext, summary.Slug, scope, repo)
				}
			}
			if err != nil {
				s.config.Logger.Printf("capture comparison for %s/%s: %v", summary.Slug, summary.Repositories[index].Name, err)
			}
		})
	}
	if ctx.Err() != nil {
		return statuses
	}
	s.repositoryMu.Lock()
	s.repositoryCache[summary.Slug] = cachedRepositories{
		statuses: append([]repository.Status(nil), statuses...), created: time.Now(), repositories: string(repositoryJSON),
		updated: summary.ManifestUpdatedAt, terminal: summary.Terminal, archived: summary.Archived,
	}
	s.repositoryMu.Unlock()
	return statuses
}

func creationDaybreak(r *http.Request) (bool, error) {
	values, selected := r.Form["daybreak"]
	if selected && (len(values) != 1 || values[0] != "true") {
		return false, errors.New("Daybreak requires an explicit selection")
	}
	if selected && r.FormValue("backend") == "pi" && r.FormValue("provider") != "openai" {
		return false, errors.New("Choose Codex subscription to enable Daybreak.")
	}
	return selected, nil
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, held ...*os.File) (afterMutation func()) {
	r.Body = http.MaxBytesReader(w, r.Body, session.MaxFormRequestBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid form")
		return
	}
	if r.FormValue("backend") == snajpagentNewBackend {
		var transition *os.File
		if len(held) == 1 {
			transition = held[0]
		}
		return s.createManagedPreparation(w, r, transition)
	}
	if _, cli := managedNewCLI(r.Context()); cli {
		http.NotFound(w, r)
		return
	}
	if len(held) == 1 {
		if err := s.requireCurrentHostProfile(); err != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
	}
	if values, present := r.Form["backend"]; present && (len(values) != 1 || (values[0] != "" && values[0] != "codex" && values[0] != "pi")) {
		s.writeError(w, r, http.StatusBadRequest, "invalid session backend selection")
		return
	}
	if _, present := r.Form["clientRequestId"]; present {
		s.createPreparation(w, r)
		return
	}
	if _, present := r.Form["daybreakPreset"]; present {
		s.writeError(w, r, http.StatusBadRequest, "The Daybreak preset requires a session request ID")
		return
	}
	if r.FormValue("backend") == "pi" {
		s.writeError(w, r, http.StatusBadRequest, "Pi requires a session request ID")
		return
	}
	if _, present := r.Form["piProviderDigest"]; present {
		s.writeError(w, r, http.StatusBadRequest, "invalid session backend selection")
		return
	}
	if values, present := r.Form["sensitive"]; present && (len(values) != 1 || values[0] != "true") {
		s.writeError(w, r, http.StatusBadRequest, "invalid session sensitivity")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	goal := strings.TrimSpace(r.FormValue("goal"))
	model := strings.TrimSpace(r.FormValue("model"))
	effort := strings.TrimSpace(r.FormValue("effort"))
	team := strings.TrimSpace(r.FormValue("team"))
	catalogDigest := strings.TrimSpace(r.FormValue("catalogDigest"))
	creationDate := strings.TrimSpace(r.FormValue("creation_date"))
	if !session.ValidSlug(name) || len(name) > 48 {
		s.writeError(w, r, http.StatusBadRequest, "session name is invalid")
		return
	}
	if (goal == "" && len(r.Form["attachmentIds"]) == 0) || len([]byte(goal)) > session.MaxMessageBytes {
		s.writeError(w, r, http.StatusBadRequest, fmt.Sprintf(
			"initial request is required and must be at most %s bytes",
			session.FormattedMaxMessageBytes(),
		))
		return
	}
	if parsed, err := time.Parse(time.DateOnly, creationDate); err != nil || parsed.Format(time.DateOnly) != creationDate {
		s.writeError(w, r, http.StatusBadRequest, "session creation date is invalid")
		return
	}
	_, teamSubmitted := r.Form["team"]
	_, digestSubmitted := r.Form["catalogDigest"]
	daybreak, err := creationDaybreak(r)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	request := creationRequest{Daybreak: daybreak, Sensitive: r.FormValue("sensitive") == "true", Kind: "new", Slug: creationDate + "-" + name, Goal: goal, Model: model, Effort: effort, Provider: r.FormValue("provider")}
	if err := s.validateCreationProvider(request.Provider); err != nil {
		s.writeError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	resolvedRequest, resolveErr := s.resolveManagedCreation(r.Context(), request, agentteams.CreationSelectionInput{
		Team:            agentteams.StringPresence{Present: teamSubmitted, Value: team},
		CatalogDigest:   agentteams.StringPresence{Present: digestSubmitted, Value: catalogDigest},
		Model:           agentteams.StringPresence{Present: model != "", Value: model},
		ReasoningEffort: agentteams.StringPresence{Present: effort != "", Value: effort},
	})
	if resolveErr != nil {
		status := http.StatusBadRequest
		if strings.Contains(resolveErr.Error(), "catalog digest is stale") {
			status = http.StatusConflict
		} else if strings.Contains(resolveErr.Error(), "launch evidence") || strings.Contains(resolveErr.Error(), "Codex socket") {
			status = http.StatusServiceUnavailable
		}
		s.writeError(w, r, status, resolveErr.Error())
		return
	}
	request = resolvedRequest
	settingsModel, settingsEffort := request.Model, request.Effort
	if request.directTeam != nil {
		settingsModel, settingsEffort = request.directTeam.LeadModel, request.directTeam.LeadEffort
	}
	if err := validateCreationSettings(settingsModel, settingsEffort); err != nil {
		s.writeError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	// Only a fresh Daybreak destination needs request-time discovery. Drop
	// the upload and destination locks while consulting the model catalog.
	needsDiscovery := errors.New("Daybreak discovery required")
	var discoveryErr error
	discovered := false
	var prepareErr error
	var fresh bool
	uploadIDs := r.Form["attachmentIds"]
	accept := func() (creationReceipt, error) {
		unlockUploads, err := s.lockCreationUploads(r.Context())
		if err != nil {
			return creationReceipt{}, errors.New("Session creation is busy; retry shortly")
		}
		defer unlockUploads()
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		readWire := func(previous creationReceipt) (string, error) {
			return s.readDirectCreationAttachments(r.Context(), previous, r.FormValue("uploadScope"), goal, uploadIDs)
		}
		if receipt, ok, _ := s.observeOrdinaryCreation(request, nil, readWire); ok {
			return receipt, nil
		}
		if len(uploadIDs) != 0 {
			slot, err := s.readCreationSlot(request.Slug)
			if err != nil {
				return creationReceipt{}, err
			}
			// A passive exact replay never repairs its own uncertain claim.
			// A new claim first protects already accepted drafts on disk.
			if slot.ordinary == nil || s.creationReceiptAdmission(*slot.ordinary) != nil {
				if err := s.retainCreationUploads(r.Context()); err != nil {
					return creationReceipt{}, err
				}
			}
		}
		if err := s.reclaimCreationCapacity(request.Slug); err != nil {
			return creationReceipt{}, err
		}
		receipt, err := s.withCreationDestination(request.Slug, func() (creationReceipt, error) {
			return s.installOrdinaryCreationLocked(request, "", "", func(previous *creationReceipt) (string, error) {
				if previous != nil {
					return readWire(*previous)
				}
				if request.Daybreak {
					if !discovered {
						return "", needsDiscovery
					}
					if discoveryErr != nil {
						prepareErr = discoveryErr
						return "", discoveryErr
					}
				}
				fresh = true
				var wire string
				wire, prepareErr = s.prepareCreationAttachments(r.Context(), r.FormValue("uploadScope"), goal, uploadIDs)
				return wire, prepareErr
			})
		})
		if errors.Is(err, unix.EWOULDBLOCK) && !fresh {
			if observed, ok, observeErr := s.observeOrdinaryCreation(request, nil, readWire); ok || observeErr != nil {
				return observed, observeErr
			}
		}
		if err != nil || !fresh {
			return receipt, err
		}
		if len(uploadIDs) != 0 {
			retainErr := s.retainCreationUploads(r.Context())
			if retainErr == nil {
				_, retainErr = readWire(receipt)
			}
			if retainErr != nil {
				s.creationStopped[receipt.Request.Slug] = retainErr.Error()
				return creationReceipt{}, fmt.Errorf("%w: %v", errCreationPersistenceUnconfirmed, retainErr)
			}
		}
		if err := s.requireCreationReceiptVersion(receipt); err != nil {
			s.creationStopped[receipt.Request.Slug] = err.Error()
			return creationReceipt{}, err
		}
		s.launchCreationLocked(receipt)
		return receipt, nil

	}
	receipt, err := accept()
	if errors.Is(err, needsDiscovery) {
		lead := codex.ThreadSettings{Model: settingsModel, ReasoningEffort: settingsEffort}
		discoveryErr = s.validateDaybreakCreation(r.Context(), request.Provider, lead, request.directTeam)
		discovered = true
		receipt, err = accept()
	}
	if err != nil {
		status := http.StatusConflict
		if prepareErr != nil {
			status = http.StatusBadRequest
		}
		s.writeError(w, r, status, err.Error())
		return
	}

	if r.Header.Get("Accept") == "application/json" {
		s.writeJSON(w, http.StatusAccepted, receipt.status())
		return
	}
	http.Redirect(w, r, receipt.status().URL, http.StatusSeeOther)
	return
}

func (s *Server) runDevSession(parent context.Context, timeout time.Duration, args ...string) (string, string, error) {
	commandCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	command := exec.Command(s.config.DevSession, args...)
	return runDevSessionCommand(commandCtx, command)
}

func (s *Server) runDevSessionWithTransition(
	parent context.Context, timeout time.Duration, transition *os.File, args ...string,
) (string, string, error) {
	return s.runLifecycleCLI(parent, timeout, transition, "", args...)
}

func (s *Server) runLifecycleCLI(parent context.Context, timeout time.Duration, transition *os.File,
	pairedCLI string, args ...string,
) (string, string, error) {
	commandCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	executable := s.config.DevSession
	if pairedCLI != "" {
		executable = pairedCLI
	}
	command := exec.Command(executable, args...)
	command.Env = os.Environ()
	if pairedCLI != "" {
		command.Env = append(command.Env, pairedManagedLifecycleEnv)
	}
	if transition != nil {
		command.ExtraFiles = []*os.File{transition}
		command.Env = append(command.Env, "DEV_WORKSPACE_TRANSITION_LOCK_FD=3")
	}
	return runDevSessionCommand(commandCtx, command)
}

// Creation alone opts into ephemeral stderr progress. exec.Wait joins the
// stderr copy goroutine before this returns, so no callback outlives the result.
func runCreationCommand(cli string, parent context.Context, timeout time.Duration, transition *os.File,
	observer creationprogress.Observer, args ...string,
) (string, string, error) {
	commandCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	command := exec.Command(cli, args...)
	command.Env = append(os.Environ(), creationprogress.Environment+"=1")
	if transition != nil {
		command.ExtraFiles = []*os.File{transition}
		command.Env = append(command.Env, "DEV_WORKSPACE_TRANSITION_LOCK_FD=3")
	}
	var stdout, stderr bytes.Buffer
	decoder := creationprogress.NewDecoder(&stderr, observer)
	command.Stdout, command.Stderr = &stdout, decoder
	err := processgroup.Run(commandCtx, command)
	_ = decoder.Close()
	return stdout.String(), stderr.String(), err
}

func runDevSessionCommand(commandCtx context.Context, command *exec.Cmd) (string, string, error) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := processgroup.Run(commandCtx, command)
	return stdout.String(), stderr.String(), err
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	if s.config.Codex == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Codex model catalog is unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	models, err := s.modelsForSession(ctx, r.URL.Query().Get("session"), r.URL.Query().Get("provider"))
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if models == nil {
		models = []codex.Model{}
	}
	s.writeJSON(w, http.StatusOK, models)
}

func (s *Server) collaborationModes(w http.ResponseWriter, r *http.Request) {
	if s.config.Codex == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "Codex collaboration modes are unavailable",
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	modes, err := s.config.Codex.ListCollaborationModes(ctx)
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if modes == nil {
		modes = []codex.CollaborationMode{}
	}
	s.writeJSON(w, http.StatusOK, modes)
}

func (s *Server) validateCollaborationMode(ctx context.Context, requested string) error {
	if requested == "" {
		return nil
	}
	if s.config.Codex == nil {
		return errors.New("Codex collaboration modes are unavailable")
	}
	lookupContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	modes, err := s.config.Codex.ListCollaborationModes(lookupContext)
	if err != nil {
		return fmt.Errorf("load Codex collaboration modes: %w", err)
	}
	for _, mode := range modes {
		if mode.Mode == requested {
			return nil
		}
	}
	return fmt.Errorf("Codex collaboration mode %q is not available", requested)
}

func (s *Server) validateModelSettings(ctx context.Context, settings codex.ThreadSettings, allowDefault bool, selection ...string) error {
	if settings.Model == "" {
		if settings.ReasoningEffort != "" || !allowDefault {
			return errors.New("select a Codex model before choosing a reasoning effort")
		}
		return nil
	}
	if s.config.Codex == nil {
		return errors.New("Codex model catalog is unavailable")
	}
	lookupContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	slug, provider := "", ""
	if len(selection) > 0 {
		slug = selection[0]
	}
	if len(selection) > 1 {
		provider = selection[1]
	}
	models, err := s.modelsForSession(lookupContext, slug, provider)
	if err != nil {
		return fmt.Errorf("load Codex models: %w", err)
	}
	return validateModelMembership(models, settings, allowDefault)
}

func validateModelMembership(models []codex.Model, settings codex.ThreadSettings, allowDefault bool) error {
	if settings.Model == "" {
		if settings.ReasoningEffort != "" || !allowDefault {
			return errors.New("select a Codex model before choosing a reasoning effort")
		}
		return nil
	}
	for _, model := range models {
		if model.Model != settings.Model {
			continue
		}
		if settings.ReasoningEffort == "" {
			return nil
		}
		for _, effort := range model.SupportedReasoningEfforts {
			if effort.ReasoningEffort == settings.ReasoningEffort {
				return nil
			}
		}
		return fmt.Errorf("reasoning effort %q is not available for %s", settings.ReasoningEffort, model.DisplayName)
	}
	return fmt.Errorf("Codex model %q is not available", settings.Model)
}

func (s *Server) artifact(w http.ResponseWriter, r *http.Request) {
	remainder := strings.TrimPrefix(r.URL.Path, "/artifacts/")
	s.serveArtifactFile(w, r, remainder, false)
}

func (s *Server) artifactImage(w http.ResponseWriter, r *http.Request) {
	remainder := strings.TrimPrefix(r.URL.Path, "/artifact-previews/")
	s.serveArtifactFile(w, r, remainder, true)
}

func (s *Server) serveArtifactFile(w http.ResponseWriter, r *http.Request, remainder string, imageOnly bool) {
	parts := strings.SplitN(remainder, "/", 2)
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	if s.withSnajpagentNavigation(w, r, parts[0], true, false,
		r.URL.RawQuery == "" && !r.URL.ForceQuery,
		func(writer http.ResponseWriter, request *http.Request, summary *session.Summary, _ string, _ *snajpagentHistoryLead) {
			s.serveTrackingArtifact(writer, request, summary, parts[1], imageOnly)
		}) {
		return
	}
	summary, err := session.Find(s.config.Workspace, parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.serveTrackingArtifact(w, r, summary, parts[1], imageOnly)
}

func (s *Server) serveTrackingArtifact(w http.ResponseWriter, r *http.Request, summary *session.Summary, path string, imageOnly bool) {
	if !imageOnly {
		result, err := s.trackingSourceContent(r.Context(), summary, path, true)
		if s.sourceDownloadError(w, err) {
			return
		}
		if err != nil {
			http.NotFound(w, r)
			return
		}
		s.serveSourceContent(w, result, true)
		return
	}
	file, info, canonical, err := session.OpenTrackingFile(summary, path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	if info.Size() > repository.MaxSourceDownloadBytes {
		s.sourceDownloadError(w, repository.ErrSourceDownloadLimit)
		return
	}
	contentType, allowed := sniffArtifactImage(file, canonical)
	if !allowed {
		http.Error(w, "artifact type is not available", http.StatusUnsupportedMediaType)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": filepath.Base(canonical)}))
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

func (s *Server) artifactPreview(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	path := r.URL.Query().Get("path")
	result, err := s.trackingSourceContent(r.Context(), summary, path, false)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "artifact is not available"})
		return
	}
	if result.Preview != nil {
		preview := map[string]string{"kind": result.Preview.Kind}
		if result.Preview.Kind == "image" {
			preview["url"] = result.Preview.URL
		} else {
			preview["html"] = result.Preview.HTML
			preview["text"] = result.Content.Text
		}
		s.writeJSON(w, http.StatusOK, preview)
		return
	}
	if result.Content.Binary || result.Content.Limited {
		s.writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "artifact type is not available"})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"kind": "text", "text": result.Content.Text})
}

func (s *Server) sessionAPI(w http.ResponseWriter, r *http.Request) {
	parts, ok := sessionAPIPath(r.URL)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 && parts[1] == restartUpdateKind {
		s.snajpagentRestartUpdateAPI(w, r, parts[0])
		return
	}
	if s.dispatchSnajpagentArchivedTeamRead(w, r, parts) {
		return
	}
	if s.dispatchSnajpagentActivityRoutes(w, r, parts) || s.dispatchSnajpagentNavigation(w, r, parts) {
		return
	}
	if len(parts) == 2 && parts[1] == "tasks" {
		run := func() { s.tasksAPI(w, r, parts[0], false) }
		if r.Method == http.MethodPost {
			s.withPortalMutation(w, r, parts[0], run)
		} else {
			run()
		}
		return
	}
	if s.dispatchSnajpagentResources(w, r, parts) || s.creationAPI(w, r, parts) || s.earlyCreationRequest(w, r, parts) {
		return
	}
	if len(parts) == 2 && parts[1] == "pi-runtime-upgrade" {
		s.piRuntimeUpgradeAPI(w, r, parts[0])
		return
	}
	if len(parts) == 2 && (parts[1] == "retry-policy" || parts[1] == "goal-policy") {
		s.sessionAPIResolved(w, r, parts)
		return
	}
	if conversationPath := legacyConversationPath(parts, r.Method); conversationPath != "" && s.conversation != nil {
		decodedPath, err := url.PathUnescape(conversationPath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		request := r.Clone(r.Context())
		requestURL := *r.URL
		requestURL.Path = decodedPath
		requestURL.RawPath = conversationPath
		request.URL = &requestURL
		s.conversation.ServeHTTP(w, request)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodGet && parts[1] == "operation" {
		s.lifecycleStatus(w, parts[0], r)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodDelete && parts[1] == "operation" {
		s.withPortalMutation(w, r, parts[0], func() { s.dismissLifecycleOperation(w, r, parts[0]) })
		return
	}
	if len(parts) == 3 && r.Method == http.MethodPost && parts[1] == "operation" && parts[2] == "cancel" {
		s.withPortalMutation(w, r, parts[0], func() { s.cancelArchivePreparation(w, r, parts[0]) })
		return
	}
	if len(parts) == 3 && r.Method == http.MethodPost &&
		parts[1] == "operation" && parts[2] == "retry" {
		// A managed archive needs the same tracking reader and collision
		// checks on retry as on initial admission. The executor revalidates
		// the receipt, operator, profile and target under the transition lock.
		s.withPortalMutationProviderAdmission(w, r, func() error {
			op, exists, _ := s.captureLifecycleOperation(parts[0])
			if exists && op.Managed && op.Kind == "archive" && op.Options.Mode == "archived" {
				return s.requireLifecycleHostProfile(parts[0], op.Kind, op.Options.Mode)
			}
			return s.requireProviderAdmission(parts[0])
		}, func(*piPackageInvocation) { s.retryLifecycleOperation(w, r, parts[0]) })
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "delete" {
		s.deleteSession(w, r, parts[0])
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "archive" {
		summary, err := s.findLifecycleTracking(parts[0], "archive")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if summary.Schema == 8 && !s.managedLifecycleOperator(r.Context()) {
			s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "Request refused."})
			return
		}
		s.startArchive(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "auto-archive" {
		s.autoArchiveAPI(w, r, parts[0])
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "revive" {
		summary, err := s.findLifecycleTracking(parts[0], "revive")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if summary.Schema == 8 && !s.managedLifecycleOperator(r.Context()) {
			s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "Request refused."})
			return
		}
		s.startRevive(w, r, summary)
		return
	}
	if isPiWorkflowOperation(parts[1]) {
		s.piWorkflowAPI(w, r, parts)
		return
	}
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		s.withPortalMutationInvocation(w, r, parts[0], func(invocation *piPackageInvocation) { s.sessionAPIResolved(w, r, parts, invocation) })
		return
	}
	s.sessionAPIResolved(w, r, parts)
}

func looksLikeSessionAPIPath(requestURL *url.URL) bool {
	escaped := requestURL.EscapedPath()
	return strings.HasPrefix(escaped, "/api/sessions/") ||
		strings.HasPrefix(requestURL.Path, "/api/sessions/") ||
		strings.HasPrefix(path.Clean(escaped), "/api/sessions/") ||
		strings.HasPrefix(path.Clean(requestURL.Path), "/api/sessions/")
}

func sessionAPIPath(requestURL *url.URL) ([]string, bool) {
	escaped := requestURL.EscapedPath()
	if requestURL.RawPath != "" && requestURL.RawPath != escaped {
		return nil, false
	}
	remainder, found := strings.CutPrefix(escaped, "/api/sessions/")
	if !found {
		return nil, false
	}
	parts := strings.Split(remainder, "/")
	if len(parts) < 2 || len(parts) > 4 || !session.ValidSlug(parts[0]) ||
		!sessionAPIOperationPattern.MatchString(parts[1]) {
		return nil, false
	}
	for _, part := range parts {
		if part == "" {
			return nil, false
		}
	}
	if isPiWorkflowOperation(parts[1]) {
		return parts, validPiWorkflowPath(parts)
	}
	if len(parts) > 3 {
		return nil, false
	}
	if len(parts) == 3 && !(parts[1] == "file" && parts[2] == "download") && parts[1] != "queue" && !(parts[1] == "retry" && (parts[2] == "enabled" || parts[2] == "cancel" || parts[2] == "activity" || parts[2] == "now" || parts[2] == "stop")) && !(parts[1] == "thread" && parts[2] == "page") && !(parts[1] == "worker-provider" && (parts[2] == "models" || parts[2] == "operation")) &&
		!(parts[1] == "operation" && (parts[2] == "retry" || parts[2] == "cancel")) &&
		!(parts[1] == "creation" && parts[2] == "retry") {
		return nil, false
	}
	return parts, true
}

func legacyConversationPath(parts []string, method string) string {
	if len(parts) == 3 && parts[1] == "worker-provider" && (parts[2] == "models" || parts[2] == "operation") && method == http.MethodGet {
		return "/codex/conversations/" + strings.Join(parts, "/")
	}
	if len(parts) == 2 {
		allowed := map[string]map[string]bool{
			http.MethodGet: {
				"activity": true, "events": true, "pending": true, "provider": true, "queue": true, "thread": true, "retry": true, "settings": true, "models": true, "worker-provider": true, "goal": true,
			},
			http.MethodPost: {
				"interrupt": true, "message": true, "message-ack": true,
				"queue": true, "respond": true, "settings": true, "worker-provider": true, "goal": true,
			},
		}
		if allowed[method][parts[1]] {
			return "/codex/conversations/" + strings.Join(parts, "/")
		}
	}
	if len(parts) == 3 && parts[1] == "retry" && (parts[2] == "enabled" || parts[2] == "cancel") && method == http.MethodPost {
		return "/codex/conversations/" + strings.Join(parts, "/")
	}
	if len(parts) == 3 && parts[1] == "retry" && (parts[2] == "activity" && method == http.MethodGet || (parts[2] == "now" || parts[2] == "stop") && method == http.MethodPost) {
		return "/codex/conversations/" + strings.Join(parts, "/")
	}
	if len(parts) == 3 && parts[1] == "queue" &&
		(method == http.MethodDelete ||
			(method == http.MethodPost && (parts[2] == "start" || parts[2] == "reconcile"))) {
		return "/codex/conversations/" + strings.Join(parts, "/")
	}
	if len(parts) == 3 && parts[1] == "thread" && parts[2] == "page" && method == http.MethodGet {
		return "/codex/conversations/" + strings.Join(parts, "/")
	}
	return ""
}

func (s *Server) sessionAPIResolved(w http.ResponseWriter, r *http.Request, parts []string, invocation ...*piPackageInvocation) {
	stage := readStage(r.Context(), "lookup")
	summary, err := session.Find(s.config.Workspace, parts[0])
	stage()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.sessionAPIForSummary(w, r, parts, summary, invocation...)
}

func (s *Server) sessionAPIForSummary(
	w http.ResponseWriter, r *http.Request, parts []string, summary *session.Summary,
	invocation ...*piPackageInvocation,
) {
	if len(parts) == 2 && parts[1] == "progress" {
		s.progressAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "retry-policy" {
		s.retryPolicyAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "goal-policy" {
		s.goalPolicyAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "attention" {
		s.attentionAPI(w, r, summary.Slug)
		return
	}
	if len(parts) == 2 && parts[1] == "coordination" {
		s.coordinationAPI(w, r, summary.Slug)
		return
	}
	if len(parts) == 2 && (parts[1] == "resume" || parts[1] == "continue" || parts[1] == "recovery" || parts[1] == "dismiss-recovery") {
		s.recoveryAPI(w, r, summary, parts[1])
		return
	}
	if (len(parts) == 2 || (len(parts) == 3 && parts[2] == "download")) && parts[1] == "file" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "File viewing is read-only."})
			return
		}
		s.sourceFile(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "files" && r.Method == http.MethodGet {
		s.trackingFiles(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "directory" {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Directory viewing is read-only."})
			return
		}
		s.trackingDirectory(w, r, summary)
		return
	}
	if s.repositoryReviewAPI(w, r, summary, parts) {
		return
	}
	if len(parts) == 2 && r.Method == http.MethodGet && parts[1] == "details" {
		s.sessionDetails(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "team-stats" && r.Method == http.MethodGet {
		s.teamStatsAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "monitors" {
		s.monitorViewAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "communication" {
		s.communicationAPI(w, r, summary, invocation...)
		return
	}
	if len(parts) == 2 && parts[1] == "team" {
		s.teamAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && parts[1] == "team-thread" {
		s.teamThreadAPI(w, r, summary)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost &&
		(parts[1] == "start-cluster" || parts[1] == "stop-cluster" || parts[1] == "release-cluster") {
		s.controlCluster(w, r, summary, strings.TrimSuffix(parts[1], "-cluster"))
		return
	}
	if len(parts) == 2 && r.Method == http.MethodGet && parts[1] == "artifact-preview" {
		s.artifactPreview(w, r, summary)
		return
	}
	s.normalizeInteractivity(r.Context(), summary)
	if summary.Codex.ThreadID == "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session has no Codex thread"})
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "fork" {
		if !summary.Interactive {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session is not ready to fork"})
			return
		}
		s.forkSession(w, r, summary)
		return
	}
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		var planBody *implementPlanRequest
		if len(parts) == 2 && parts[1] == "implement-plan" {
			body, ok := s.decodeImplementPlanRequest(w, r)
			if !ok {
				return
			}
			planBody = &body
		}
		lockRuntime := session.LockRuntimeSharedContext
		planColdAdmission := planBody != nil && s.recoveryHeld(summary.Slug, summary.Codex.ThreadID)
		if planColdAdmission {
			lockRuntime = session.LockRuntimeExclusiveContext
		}
		lock, err := lockRuntime(ctx, s.config.AuthorityDir, summary.Slug)
		if err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		defer lock.Close()
		if err := s.requireCurrentHostProfile(); err != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		if receipt, ok := s.currentCreation(summary.Slug); ok && receipt.blocksSession() {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session initialization has not finished"})
			return
		}
		owner, journalErr := session.PendingLifecycle(s.config.Workspace, summary.Slug)
		if journalErr != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": journalErr.Error()})
			return
		}
		if owner != "" {
			s.writeJSON(w, http.StatusConflict, map[string]string{
				"error": "session " + owner + " is unfinished; retry that operation first",
			})
			return
		}
		summary, err = session.Find(s.config.Workspace, parts[0])
		if err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session state changed"})
			return
		}
		s.normalizeInteractivity(r.Context(), summary)
		if planBody != nil && s.recoveryHeld(summary.Slug, summary.Codex.ThreadID) && !planColdAdmission {
			s.writeMessageDeliveryError(w, unsentRecovery(errors.New("Execution permission changed while waiting; retry the same request.")))
			return
		}
		var prepared *workspacecodex.PreparedSend
		if planBody != nil {
			var done bool
			prepared, done = s.reconcilePlanDelivery(w, r, summary, *planBody)
			if done {
				return
			}
		}
		if planBody != nil && s.recoveryHeld(summary.Slug, summary.Codex.ThreadID) {
			// Exact preparation is decoded below. The cold sender repeats full
			// retained observation with that one prepared-original exception.
			err = s.requirePlanDeliveryIdentity(ctx, summary)
		} else {
			err = s.requireOrdinaryRetainedMutationExceptPrepared(ctx, summary, prepared)
		}
		if err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if !summary.Interactive {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session is not ready for browser changes"})
			return
		}
		if planBody != nil {
			s.implementPlanRequest(w, r, summary, *planBody)
			return
		}
	}
	if len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "implement-plan" {
		s.implementPlan(w, r, summary)
		return
	}
	http.NotFound(w, r)
}

type teamRequestBody struct {
	MemberScope      string          `json:"memberScope,omitempty"`
	SettingsRevision string          `json:"settingsRevision,omitempty"`
	Action           string          `json:"action"`
	Preset           string          `json:"preset"`
	Role             string          `json:"role"`
	Address          string          `json:"address"`
	From             string          `json:"from"`
	To               string          `json:"to"`
	Message          string          `json:"message"`
	MessageID        string          `json:"messageId"`
	Model            string          `json:"model"`
	Effort           string          `json:"reasoningEffort"`
	IRC              *teamIRCRequest `json:"irc,omitempty"`
	ConfirmIRC       bool            `json:"confirmIRC,omitempty"`
	modelProvided    bool
	effortProvided   bool
	settingsNull     bool
}

type teamIRCRequest struct {
	Generation string `json:"generation,omitempty"`
	Retained   bool   `json:"retained,omitempty"`
	Route      string `json:"route,omitempty"`
	Boundary   string `json:"boundary,omitempty"`
	Before     uint64 `json:"before,omitempty"`
}

func (request *teamRequestBody) UnmarshalJSON(data []byte) error {
	type wire teamRequestBody
	var decoded wire
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	_, decoded.modelProvided = fields["model"]
	_, decoded.effortProvided = fields["reasoningEffort"]
	decoded.settingsNull = bytes.Equal(bytes.TrimSpace(fields["model"]), []byte("null")) ||
		bytes.Equal(bytes.TrimSpace(fields["reasoningEffort"]), []byte("null"))
	*request = teamRequestBody(decoded)
	return nil
}

func (s *Server) teamEnvironment(summary *session.Summary) map[string]string {
	work := filepath.Join(s.config.Workspace, "work", summary.Slug)
	return map[string]string{
		"DEV_SESSION_SLUG": summary.Slug, "DEV_SESSION_WORKSPACE": s.config.Workspace,
		"DEV_SESSION_WORK_DIR": work, "DEV_SESSION_WORKTREES_DIR": filepath.Join(s.config.Workspace, "worktrees", summary.Slug),
		"DEV_SESSION_PORTAL_BASE_URL": s.config.BaseURL, "DEV_SESSION_URL": strings.TrimSuffix(s.config.BaseURL, "/") + "/" + summary.Slug + "/",
		"DEV_SESSION_AUTHORITY_DIR": s.config.AuthorityDir, "DEV_SESSION_CODEX_SOCKET": s.config.CodexSocket,
		"DEV_SESSION_CODEX_VERSION": s.config.CodexVersion, "DEV_SESSION_REQUIRE_RUNTIME": "1",
	}
}

func (s *Server) directTeamPresets() []teamruntime.Preset {
	if s.installedTeams == nil || !s.installedTeams.Managed || s.installedTeams.Catalog == nil {
		return teamruntime.Presets()
	}
	presets, err := teamruntime.PresetsFromCatalog(*s.installedTeams.Catalog)
	if err != nil {
		s.config.Logger.Printf("project installed direct team presets: %v", err)
		return nil
	}
	return presets
}

func (s *Server) teamService(slugs ...string) (teamruntime.Service, error) {
	if s.config.UserStateRoot == "" || s.config.Codex == nil {
		return teamruntime.Service{}, errors.New("team runtime is unavailable")
	}
	client, ok := s.config.Codex.(teamruntime.Client)
	if !ok {
		return teamruntime.Service{}, errors.New("this Codex client cannot create independent team threads")
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return teamruntime.Service{}, err
	}
	service := teamruntime.Service{Store: store, Client: client, Workspace: s.config.Workspace, HostProfile: s.config.HostProfile, ValidateSettings: func(ctx context.Context, settings codex.ThreadSettings) error {
		return s.validateModelSettings(ctx, settings, false, slugs...)
	}}
	if s.installedTeams != nil && s.installedTeams.Managed {
		service.Catalog = s.installedTeams.Catalog
	}
	return service, nil
}

func (s *Server) loadTeamRoster(summary *session.Summary) (*teamruntime.Roster, error) {
	if s.config.UserStateRoot == "" || summary.Codex.ThreadID == "" {
		return nil, os.ErrNotExist
	}
	store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
	if err != nil {
		return nil, err
	}
	return store.Load(summary.Slug, summary.Codex.ThreadID)
}

// teamAPI is intentionally a small direct-thread adapter. A request never
// reaches the retired virtual-team dispatcher: it either changes the roster or
// sends one normal, client-correlated turn to the selected independent thread.
func (s *Server) teamAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	if s.snajpagentTeamAPI(w, r, summary) {
		return
	}
	if managedTeamRosterPeer(r.Context()) != nil || teamConfigureOperator(r.Context()) != nil {
		http.NotFound(w, r)
		return
	}
	kind, binding, err := s.workflowPageBackend(summary)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Team roster is unavailable."})
		return
	}
	if kind == agentbackend.Pi {
		s.piTeamAPI(w, r, summary, *binding)
		return
	}
	if r.Method == http.MethodGet {
		roster, err := s.loadTeamRoster(summary)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		executionAccess := ""
		if s.installedTeams != nil && s.installedTeams.Catalog.FullExecutionAccess() {
			executionAccess = "full_access"
		}
		presets := s.directTeamPresets()
		s.writeJSON(w, http.StatusOK, map[string]any{"roster": roster, "presets": presets,
			"roleDefaults": s.roleDefaults(roster, teamRoles(presets)), "executionAccess": executionAccess})
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "GET, POST, DELETE")
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "unsupported team operation"})
		return
	}
	// The creation receipt proves the exact initial roster. Keep all Team
	// mutations behind that proof, including assignment and retry, so a ready
	// manifest cannot expose a roster that invalidates its pending receipt.
	if receipt, ok := s.currentCreation(summary.Slug); ok && receipt.blocksSession() {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session initialization has not finished"})
		return
	}
	// Match all other browser mutations: this shared runtime lock is the same
	// lock held exclusively by dev-session lifecycle commands. Keep the App
	// Server side effect and roster transition inside it so archive/delete cannot
	// race member creation or assignment.
	lock, err := session.LockRuntimeShared(s.config.AuthorityDir, summary.Slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	defer lock.Close()
	owner, journalErr := session.PendingLifecycle(s.config.Workspace, summary.Slug)
	if journalErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": journalErr.Error()})
		return
	}
	if owner != "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session " + owner + " is unfinished; retry that operation first"})
		return
	}
	summary, err = session.Find(s.config.Workspace, summary.Slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session state changed"})
		return
	}
	s.normalizeInteractivity(r.Context(), summary)
	if err := s.requireOrdinaryRetainedMutation(r.Context(), summary); err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if summary.Archived || !summary.Interactive {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session is not ready for team changes"})
		return
	}
	var request teamRequestBody
	if !s.decodeJSON(w, r, &request) {
		return
	}
	request.Action, request.Address, request.Role = strings.TrimSpace(request.Action), strings.TrimSpace(request.Address), strings.TrimSpace(request.Role)
	if request.IRC != nil || request.ConfirmIRC || request.MemberScope != "" || request.SettingsRevision != "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported team operation"})
		return
	}
	if request.Action == "assign" && strings.TrimSpace(request.From) != "" && strings.TrimSpace(request.From) != "lead" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "The portal can only assign work as lead."})
		return
	}
	service, err := s.teamService(summary.Slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if r.Method == http.MethodDelete || request.Action == "remove" {
		err = service.Remove(r.Context(), summary.Slug, summary.Codex.ThreadID, request.Address)
	} else {
		cwd := filepath.Join(s.config.Workspace, "work", summary.Slug)
		if request.Action == "add" || request.Action == "configure" {
			request.Model = strings.TrimSpace(request.Model)
			request.Effort = strings.TrimSpace(request.Effort)
			if request.settingsNull || request.modelProvided != request.effortProvided ||
				(request.modelProvided && (request.Model == "" || request.Effort == "")) ||
				(request.Action == "configure" && !request.modelProvided) {
				s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "choose a model and reasoning effort for this member"})
				return
			}
			if request.modelProvided {
				if err := s.validateModelSettings(r.Context(), codex.ThreadSettings{Model: request.Model, ReasoningEffort: request.Effort}, false, summary.Slug); err != nil {
					s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
					return
				}
			}
		}
		switch request.Action {
		case "preset":
			if s.installedTeams != nil && s.installedTeams.Managed && s.installedTeams.Catalog != nil {
				var preset teamruntime.Preset
				preset, err = teamruntime.FindCatalogPreset(*s.installedTeams.Catalog, strings.TrimSpace(request.Preset))
				if err == nil {
					_, err = service.ApplyPresetSpec(r.Context(), summary.Slug, summary.Codex.ThreadID, cwd, s.teamEnvironment(summary), preset, false)
				}
			} else {
				_, err = service.ApplyPreset(r.Context(), summary.Slug, summary.Codex.ThreadID, cwd, s.teamEnvironment(summary), strings.TrimSpace(request.Preset), strings.TrimSpace(request.Model), strings.TrimSpace(request.Effort))
			}
		case "add":
			_, err = service.Add(r.Context(), summary.Slug, summary.Codex.ThreadID, cwd, s.teamEnvironment(summary), request.Role, strings.TrimSpace(request.Model), strings.TrimSpace(request.Effort))
		case "retry":
			_, err = service.RetryCreating(r.Context(), summary.Slug, summary.Codex.ThreadID, cwd, s.teamEnvironment(summary), request.Address)
		case "configure":
			_, err = service.Configure(r.Context(), summary.Slug, summary.Codex.ThreadID, request.Address, strings.TrimSpace(request.Model), strings.TrimSpace(request.Effort))
		case "assign":
			_, err = service.Assign(r.Context(), summary.Slug, summary.Codex.ThreadID, "lead", strings.TrimSpace(request.To), request.Message, strings.TrimSpace(request.Model), strings.TrimSpace(request.Effort), strings.TrimSpace(request.MessageID))
		default:
			err = errors.New("unknown team action")
		}
	}
	if err != nil {
		var settingsError *teamruntime.MemberSettingsError
		status := http.StatusConflict
		if errors.As(err, &settingsError) {
			status = http.StatusBadRequest
		}
		s.writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	roster, rosterErr := s.loadTeamRoster(summary)
	if rosterErr != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": rosterErr.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"roster": roster})
}

// teamThreadAPI accepts only a roster address, never a raw thread ID. This
// keeps read-only member transcripts inside the owning session boundary.
func (s *Server) teamThreadAPI(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	if s.snajpagentTeamThreadAPI(w, r, summary) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "team transcripts are read-only"})
		return
	}
	roster, err := s.loadTeamRoster(summary)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "team member is unavailable"})
		return
	}
	address := strings.TrimSpace(r.URL.Query().Get("member"))
	var threadID string
	for _, member := range roster.Members {
		if member.Address == address {
			threadID = member.Thread
			break
		}
	}
	if threadID == "" {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "team member is unavailable"})
		return
	}
	transcript, err := s.config.Codex.ReadThread(r.Context(), threadID)
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	s.presentTranscript(&transcript)
	s.writeJSON(w, http.StatusOK, map[string]any{"member": address, "transcript": transcript})
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request, slug string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Force     bool   `json:"force"`
		TargetID  string `json:"targetId"`
		ReceiptID string `json:"receiptId"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	owner, journalErr := session.PendingLifecycle(s.config.Workspace, slug)
	if journalErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": journalErr.Error()})
		return
	}
	if owner != "" && owner != "delete" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "session " + owner + " is unfinished; retry that operation first",
		})
		return
	}
	if owner == "delete" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Deletion is already in progress. Use the retry action.",
		})
		return
	}
	force := body.Force
	deletionTargetID, deletedThreadID, targetErr := s.resolveDeletionTarget(
		slug, false, body.TargetID, "",
	)
	if targetErr != nil {
		s.writeLifecycleError(w, targetErr)
		return
	}
	deletionJournalID, targetErr := newLifecycleOperationID()
	if targetErr != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Unable to create a deletion operation identity.",
		})
		return
	}
	args := []string{"delete", slug, "--as-is", "--portal-authorized"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--portal-operation-id", deletionJournalID)
	s.startLifecycleOperation(r.Context(), w, slug, "delete", "/", args, lifecycleOperationOptions{
		Force: force, TargetID: deletionTargetID, DeletedThreadID: deletedThreadID,
		JournalID: deletionJournalID,
	}, "", body.ReceiptID)
}

func newLifecycleOperationID() (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

func (s *Server) revalidateLifecycleTarget(slug, kind, expectedTargetID string) error {
	summary, err := s.findLifecycleTracking(slug, kind)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("The session no longer exists. Reload the workspace before retrying it.")
	}
	if err != nil {
		return fmt.Errorf("verify %s target: %w", kind, err)
	}
	_, err = validateLifecycleTarget(summary, expectedTargetID, kind)
	return err
}

func (s *Server) resolveDeletionTarget(
	slug string, journalOwned bool, expectedTargetID, retainedThreadID string,
) (string, string, error) {
	if journalOwned {
		return expectedTargetID, retainedThreadID, nil
	}
	summary, err := session.FindDeletionTracking(s.config.Workspace, slug)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", errors.New("The session no longer exists. Reload the workspace before deleting it.")
	}
	if err != nil {
		return "", "", fmt.Errorf("verify deletion target: %w", err)
	}
	currentTargetID, err := validateLifecycleTarget(summary, expectedTargetID, "delete")
	if err != nil {
		return "", "", err
	}
	currentThreadID := summary.Codex.ThreadID
	return currentTargetID, currentThreadID, nil
}

func completedPlan(transcript codex.Transcript) (codex.TranscriptEntry, bool) {
	for index := len(transcript.Entries) - 1; index >= 0; index-- {
		entry := transcript.Entries[index]
		if transcript.LatestTurnID != "" && entry.TurnID == transcript.LatestTurnID &&
			entry.Kind == "plan" && entry.TurnStatus == "completed" && strings.TrimSpace(entry.Text) != "" {
			return entry, true
		}
	}
	return codex.TranscriptEntry{}, false
}

func planDigest(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

type implementPlanRequest struct {
	Provider                    string  `json:"provider,omitempty"`
	Sensitive                   bool    `json:"sensitive,omitempty"`
	PlanContextVersion          int     `json:"planContextVersion"`
	PlanText                    string  `json:"planText"`
	Model                       *string `json:"model"`
	ReasoningEffort             *string `json:"reasoningEffort"`
	Team                        *string `json:"team"`
	CatalogDigest               *string `json:"catalogDigest"`
	Action                      string  `json:"action"`
	PlanTurnID                  string  `json:"planTurnId"`
	PlanSHA256                  string  `json:"planSha256"`
	ClientUserMessageID         string  `json:"clientUserMessageId"`
	Name                        string  `json:"name"`
	CreationDate                string  `json:"creationDate"`
	BrowserNotificationsEnabled *bool   `json:"browserNotificationsEnabled,omitempty"`
	AutomaticGoals              *bool   `json:"automaticGoals,omitempty"`
}

func (s *Server) decodeImplementPlanRequest(w http.ResponseWriter, r *http.Request) (implementPlanRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, session.MaxFormRequestBodyBytes)
	var payload json.RawMessage
	if !s.decodeJSON(w, r, &payload) {
		return implementPlanRequest{}, false
	}
	if err := rejectDuplicateCreationJSONKeys(payload); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON request"})
		return implementPlanRequest{}, false
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(payload, &raw); err != nil || raw == nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON request"})
		return implementPlanRequest{}, false
	}
	if err := validateBrowserNotificationPreference(raw); err != nil {
		s.writeError(w, r, http.StatusBadRequest, err.Error())
		return implementPlanRequest{}, false
	}
	var body implementPlanRequest
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON request"})
		return implementPlanRequest{}, false
	}
	if strings.TrimSpace(body.Action) == "new" {
		for _, field := range []string{"model", "reasoningEffort", "team", "catalogDigest", "provider"} {
			if value, ok := raw[field]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "managed creation fields must be omitted instead of null"})
				return implementPlanRequest{}, false
			}
		}
	}
	return body, true
}

func (s *Server) implementPlan(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	body, ok := s.decodeImplementPlanRequest(w, r)
	if !ok {
		return
	}
	s.implementPlanRequest(w, r, summary, body)
}

func (s *Server) implementPlanRequest(w http.ResponseWriter, r *http.Request, summary *session.Summary, body implementPlanRequest) {
	if strings.TrimSpace(body.Action) == "new" {
		destination, err := creationDestination(strings.TrimSpace(body.Name), strings.TrimSpace(body.CreationDate))
		if err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.validateCreationProvider(body.Provider); err != nil {
			s.writeError(w, r, http.StatusBadRequest, err.Error())
			return
		}

		request := creationRequest{Provider: body.Provider, DestinationSettings: true,
			BrowserNotificationsEnabled: body.BrowserNotificationsEnabled, AutomaticGoals: body.AutomaticGoals, Sensitive: body.Sensitive, Kind: "plan", Slug: destination, PlanTurnID: strings.TrimSpace(body.PlanTurnID),
			PlanSHA256: strings.TrimSpace(body.PlanSHA256), PlanText: body.PlanText,
		}
		if body.Model != nil {
			request.Model, request.modelSubmitted = strings.TrimSpace(*body.Model), true
		}
		if body.ReasoningEffort != nil {
			request.Effort, request.effortSubmitted = strings.TrimSpace(*body.ReasoningEffort), true
		}
		if body.Team != nil {
			request.Team, request.teamSubmitted = strings.TrimSpace(*body.Team), true
		}
		if body.CatalogDigest != nil {
			request.CatalogDigest, request.digestSubmitted = strings.TrimSpace(*body.CatalogDigest), true
		}
		s.acceptPlanCreation(w, r, summary, request)
		return
	}

	action := strings.TrimSpace(body.Action)
	if action != "same" && action != "recover" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "select how to implement the plan"})
		return
	}
	const implementationMessage = "Implement the plan."
	body.ClientUserMessageID = strings.TrimSpace(body.ClientUserMessageID)
	if !queueClientMessageIDPattern.MatchString(body.ClientUserMessageID) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message has an invalid client identity"})
		return
	}

	if body.PlanContextVersion != 0 && body.PlanContextVersion != 2 {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported plan request version; reload the page"})
		return
	}

	if action == "recover" && (!messageDigestPattern.MatchString(body.PlanSHA256) || (body.PlanContextVersion == 2 && strings.TrimSpace(body.PlanTurnID) == "")) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan receipt"})
		return
	}

	if action == "same" && body.PlanContextVersion == 0 {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "reload the page before starting plan implementation"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	messageLock := s.messageLock(summary.Slug)
	if err := messageLock.Lock(ctx); err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	defer messageLock.Unlock()
	// Recover a previously submitted request before checking proposal freshness.
	// This operation cannot start a prepared request or change thread settings.
	actionContext := "plan:" + strings.TrimSpace(body.PlanSHA256)
	if body.PlanContextVersion == 2 {
		actionContext = "plan:" + strings.TrimSpace(body.PlanTurnID) + ":" + strings.TrimSpace(body.PlanSHA256)
	}
	if receipt, found, err := s.config.Codex.ReconcileSend(
		ctx, summary.Codex.ThreadID, implementationMessage, body.ClientUserMessageID, actionContext,
	); err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	} else if found {
		s.writeJSON(w, http.StatusAccepted, receipt)
		return
	}

	if action == "recover" {
		if body.PlanContextVersion == 2 {
			transcript, err := s.config.Codex.ReadThread(ctx, summary.Codex.ThreadID)
			if err != nil {
				s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
				return
			}
			if transcript.LatestTurnID == "" || transcript.LatestTurnID == strings.TrimSpace(body.PlanTurnID) {
				s.writeJSON(w, http.StatusConflict, map[string]string{"error": "review the current plan before retrying implementation"})
				return
			}
		}

		retired, err := s.config.Codex.DiscardPreparedSend(
			summary.Codex.ThreadID, implementationMessage, body.ClientUserMessageID, actionContext,
		)
		if err != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		} else if !retired {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "message state changed; retry receipt recovery"})
		} else {
			s.writeJSON(w, http.StatusOK, map[string]any{"retired": true, "clientUserMessageId": body.ClientUserMessageID})
		}
		return
	}

	transcript, err := s.config.Codex.ReadThread(ctx, summary.Codex.ThreadID)
	if err != nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	plan, ok := completedPlan(transcript)
	digest := planDigest(plan.Text)
	if !ok || plan.TurnID != strings.TrimSpace(body.PlanTurnID) ||
		digest != strings.TrimSpace(body.PlanSHA256) {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "the displayed plan is stale; review the latest plan before implementing it",
		})
		return
	}
	if transcript.Status == "active" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "Codex is still working on this plan"})
		return
	}
	// The exact plan and authority are now validated. Finish the mutation and
	// receipt even if its browser connection disappears during dispatch.
	dispatch, stopDispatch := s.admittedMessageContext(ctx)
	defer stopDispatch()
	ctx = dispatch
	if s.recoveryHeld(summary.Slug, summary.Codex.ThreadID) {
		saved, err := s.coldSettings(summary.Slug, summary.Codex.ThreadID, summary.Codex.ThreadID)
		if err != nil {
			s.writeMessageDeliveryError(w, err)
			return
		}
		pending := saved != nil && saved.RequestID == body.ClientUserMessageID && saved.Mode == "default"
		if transcript.CollaborationMode != "plan" && !pending {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "the conversation is no longer in Plan mode"})
			return
		}
		c := recoveryConversationClient{Client: s.config.Codex, server: s, slug: summary.Slug, root: summary.Codex.ThreadID, thread: summary.Codex.ThreadID}
		receipt, err := c.sendCold(ctx, implementationMessage, body.ClientUserMessageID, actionContext, "default")
		if err != nil {
			s.writeMessageDeliveryError(w, err)
			return
		}
		s.writeJSON(w, http.StatusAccepted, receipt)
		return
	}
	if transcript.CollaborationMode == "plan" {
		if err := s.config.Codex.PrepareSend(
			summary.Codex.ThreadID, implementationMessage,
			body.ClientUserMessageID, actionContext, false,
		); err != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		mode := "default"
		if _, err := s.config.Codex.UpdateThreadSettings(
			ctx, summary.Codex.ThreadID,
			codex.ThreadSettingsUpdate{CollaborationMode: &mode},
		); err != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	} else if transcript.CollaborationMode == "default" {
		attempted, attemptErr := s.config.Codex.SendAttempted(
			ctx, summary.Codex.ThreadID, implementationMessage,
			body.ClientUserMessageID, actionContext,
		)
		if attemptErr != nil {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": attemptErr.Error()})
			return
		}
		if !attempted {
			s.writeJSON(w, http.StatusConflict, map[string]string{
				"error": "the conversation is no longer in Plan mode",
			})
			return
		}
	} else {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "the conversation is no longer in Plan mode",
		})
		return
	}
	receipt, err := s.config.Codex.Send(
		ctx, summary.Codex.ThreadID, implementationMessage,
		body.ClientUserMessageID, actionContext,
	)
	if err != nil {
		s.writeMessageDeliveryError(w, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, receipt)
}

func (s *Server) controlCluster(w http.ResponseWriter, r *http.Request, summary *session.Summary, action string) {
	if summary.Archived {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "archived sessions cannot have live development clusters"})
		return
	}
	lock, lockErr := session.LockRuntimeShared(s.config.AuthorityDir, summary.Slug)
	if lockErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": lockErr.Error()})
		return
	}
	defer lock.Close()
	owner, journalErr := session.PendingLifecycle(s.config.Workspace, summary.Slug)
	if journalErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": journalErr.Error()})
		return
	}
	if owner != "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "session " + owner + " is unfinished; retry that operation first",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Kind string `json:"kind"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	kind := strings.TrimSpace(body.Kind)
	key := summary.Slug + "\x00" + kind
	s.clusterControlMu.Lock()
	if s.clusterControls[key] {
		s.clusterControlMu.Unlock()
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "cluster is changing; wait for the current operation"})
		return
	}
	if s.clusterControls == nil {
		s.clusterControls = make(map[string]bool)
	}
	s.clusterControls[key] = true
	s.clusterControlMu.Unlock()
	defer func() {
		s.clusterControlMu.Lock()
		delete(s.clusterControls, key)
		s.clusterControlMu.Unlock()
	}()
	s.operationMu.Lock()
	if s.closing {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "portal is stopping; refresh cluster status"})
		return
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	defer s.operationWG.Done()
	timeout := time.Duration(session.ClusterProvider().ReleaseTimeoutSeconds) * time.Second
	if action == "start" {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(s.operationContext, timeout)
	defer cancel()
	if err := s.clusters.Control(ctx, kind, summary.Slug, action); err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) startArchive(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		Mode      string `json:"mode"`
		TargetID  string `json:"targetId"`
		ReceiptID string `json:"receiptId"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	owner, journalErr := session.PendingLifecycle(s.config.Workspace, summary.Slug)
	if journalErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": journalErr.Error()})
		return
	}
	if owner != "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Session " + owner + " is already in progress. Use the retry action.",
		})
		return
	}
	if body.Mode != "complete" && body.Mode != "abandoned" && body.Mode != "archived" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid archival policy"})
		return
	}
	targetID, err := validateLifecycleTarget(summary, body.TargetID, "archive")
	if err != nil {
		s.writeLifecycleError(w, err)
		return
	}
	if summary.Archived {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session is already archived"})
		return
	}
	args := []string{"archive", summary.Slug, "--as-is", "--portal-authorized"}
	if body.Mode == "abandoned" {
		args = append(args, "--abandoned")
	} else if body.Mode == "complete" {
		args = append(args, "--require-merged")
	}
	journalID, err := newLifecycleOperationID()
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Unable to create an archive operation identity.",
		})
		return
	}
	args = append(args, "--portal-operation-id", journalID)
	s.startLifecycleOperation(
		r.Context(), w, summary.Slug, "archive", "/", args,
		lifecycleOperationOptions{
			Mode: body.Mode, TargetID: targetID, JournalID: journalID,
		}, "", body.ReceiptID,
	)
}

func (s *Server) startRevive(w http.ResponseWriter, r *http.Request, summary *session.Summary) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		AllowAbandoned bool   `json:"allowAbandoned"`
		TargetID       string `json:"targetId"`
		ReceiptID      string `json:"receiptId"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	owner, journalErr := session.PendingLifecycle(s.config.Workspace, summary.Slug)
	if journalErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": journalErr.Error()})
		return
	}
	if owner != "" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Session " + owner + " is already in progress. Use the retry action.",
		})
		return
	}
	targetID, err := validateLifecycleTarget(summary, body.TargetID, "revive")
	if err != nil {
		s.writeLifecycleError(w, err)
		return
	}
	if !summary.Archived {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "session is already active"})
		return
	}
	if summary.Lifecycle == "abandoned" && !body.AllowAbandoned {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "confirm that the abandoned session should be revived"})
		return
	}
	args := []string{"revive", summary.Slug, "--as-is", "--portal-authorized"}
	if summary.Lifecycle == "abandoned" {
		args = append(args, "--allow-abandoned")
	}
	journalID, err := newLifecycleOperationID()
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Unable to create a revive operation identity.",
		})
		return
	}
	args = append(args, "--portal-operation-id", journalID)
	s.startLifecycleOperation(
		r.Context(), w, summary.Slug, "revive", "/"+summary.Slug+"/", args,
		lifecycleOperationOptions{
			AllowAbandoned: body.AllowAbandoned || summary.Lifecycle == "abandoned",
			TargetID:       targetID,
			JournalID:      journalID,
		}, "", body.ReceiptID,
	)
}

func (s *Server) startLifecycleOperation(
	request context.Context, w http.ResponseWriter, slug, kind, redirect string, args []string,
	options lifecycleOperationOptions, expectedReceiptID string, supersedeReceiptIDs ...string,
) {
	options.CodexTargets = options.CodexTargets.Clone()
	s.operationMu.Lock()
	closing := s.closing
	s.operationMu.Unlock()
	if closing {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "portal is shutting down"})
		return
	}
	admission, cancel := context.WithTimeout(s.operationContext, 15*time.Second)
	defer cancel()
	_, unlock, gateErr := s.acquireTransitionContext(admission, unix.LOCK_SH)
	if gateErr != nil {
		s.writeLifecycleError(w, gateErr)
		return
	}
	defer unlock()
	if err := s.requireLifecycleHostProfile(slug, kind, options.Mode); err != nil {
		s.writeLifecycleError(w, err)
		return
	}
	owner, err := session.PendingLifecycle(s.config.Workspace, slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if owner != "" && owner != kind {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "session " + owner + " is unfinished; retry that operation first",
		})
		return
	}
	s.operationMu.Lock()
	if s.closing {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "portal is shutting down"})
		return
	}
	operation, exists := s.operations[slug]
	if expectedReceiptID != "" &&
		(!exists || operation.ReceiptID != expectedReceiptID || operation.Kind != kind ||
			operation.Options.JournalID != options.JournalID || operation.Options.Mode != options.Mode ||
			operation.Options.AllowAbandoned != options.AllowAbandoned ||
			(operation.State != "failed" && operation.State != "paused")) {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "The lifecycle operation changed. Reload the page before retrying it.",
		})
		return
	}
	if expectedReceiptID == "" && len(supersedeReceiptIDs) != 0 && supersedeReceiptIDs[0] != "" &&
		(!exists || operation.ReceiptID != supersedeReceiptIDs[0] || operation.State != "failed" || operation.Options.JournalExpected) {
		s.operationMu.Unlock()
		s.writeLifecycleError(w, errors.New("The lifecycle receipt changed. Review the current operation before confirming again."))
		return
	}
	if exists && restartUpdateUnresolved(operation) {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "This session has an unfinished update."})
		return
	}
	if exists && operation.State == "running" {
		s.operationMu.Unlock()
		if operation.Kind != kind || operation.Options.TargetID != options.TargetID ||
			operation.Options.Mode != options.Mode || operation.Options.Force != options.Force ||
			operation.Options.AllowAbandoned != options.AllowAbandoned {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "another session operation is already running"})
			return
		}
		s.writeJSON(w, http.StatusAccepted, operation)
		return
	}
	originalOperation, originalExists, originalRevision := operation, exists, s.operationRevisions[slug]
	s.operationMu.Unlock()
	progress, proofErr := session.PendingLifecycleProgress(s.config.Workspace, slug)
	if proofErr == nil {
		if expectedReceiptID != "" {
			proofErr = s.prepareLifecycleRetry(&operation, progress)
			if proofErr == nil {
				// Preserve explicit force escalation after proving the stored receipt.
				force := options.Force
				options = operation.Options
				options.Force = options.Force || force
				if kind == "delete" && options.Force {
					foundForce := false
					for _, argument := range args {
						if argument == "--force" {
							foundForce = true
						}
					}
					if !foundForce {
						args = append(args, "--force")
					}
				}
			}
		} else {
			supersede := ""
			if len(supersedeReceiptIDs) != 0 {
				supersede = supersedeReceiptIDs[0]
			}
			if progress != nil || (exists && operation.State != "complete" && operation.Options.JournalExpected) {
				proofErr = errors.New("An accepted lifecycle journal cannot be replaced. Retry that operation.")
			} else if supersede != "" {
				if !exists || operation.ReceiptID != supersede || operation.State != "failed" {
					proofErr = errors.New("The lifecycle receipt changed. Review the current operation before confirming again.")
				}
			} else if exists && operation.State != "complete" {
				proofErr = errors.New("Retry the existing operation or explicitly confirm replacing its failed request.")
			}
			if proofErr == nil {
				summary, findErr := s.findLifecycleTracking(slug, kind)
				proofErr = findErr
				if proofErr == nil {
					_, proofErr = validateLifecycleTarget(summary, options.TargetID, kind)
					options.TargetLocation = summary.Root
					if proofErr == nil {
						var release func()
						options.CodexTargets, release, proofErr = s.captureLifecycleTargets(summary, kind)
						if proofErr == nil {
							defer release()
							// The locked capture cannot authorize another tracking
							// target accepted from a stale browser page.
							current, err := s.findLifecycleTracking(slug, kind)
							proofErr = err
							if proofErr == nil {
								_, proofErr = validateLifecycleTarget(current, options.TargetID, kind)
							}
						}
					}
				}
			}
		}
	}
	if proofErr != nil {
		var changed *lifecycleTargetChangedError
		if errors.As(proofErr, &changed) && exists && operation.State == "failed" && !operation.Options.JournalExpected {
			changed.ReceiptID = operation.ReceiptID
		}
		s.writeLifecycleError(w, proofErr)
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	startedAt := now
	if expectedReceiptID != "" {
		startedAt = operation.StartedAt
	}
	receiptID := operation.ReceiptID
	var receiptErr error
	if expectedReceiptID == "" {
		receiptID, receiptErr = newLifecycleOperationID()
	}
	if receiptErr != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "unable to create the lifecycle operation",
		})
		return
	}
	attempt := 1
	if expectedReceiptID != "" {
		attempt = operation.Attempt + 1
	}
	version := lifecycleTargetIdentityVersion
	if expectedReceiptID != "" {
		version = operation.TargetIdentityVersion
	}
	operation = lifecycleOperation{
		Slug: slug, Kind: kind, State: "running", Phase: "starting", Redirect: redirect,
		StartedAt: startedAt, UpdatedAt: now, ReceiptID: receiptID, Options: options,
		TargetIdentityVersion: version, Attempt: attempt,
	}
	if progress != nil && progress.ServicePrelude {
		operation.Phase = progress.Phase
	}
	s.operationMu.Lock()
	current, present := s.operations[slug]
	if s.closing {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "portal is shutting down"})
		return
	}
	if present != originalExists || (present && !sameLifecycleOperation(current, originalOperation)) ||
		(!present && s.operationRevisions[slug] != originalRevision) {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "The lifecycle operation changed. Review its current status before retrying."})
		return
	}
	if err := s.operationStore.reserveOperation(slug, operation); err != nil {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusInsufficientStorage, map[string]string{
			"error": "lifecycle operation history is full; dismiss finished operations and retry",
		})
		return
	}
	if kind == "archive" || kind == "revive" || kind == "delete" {
		summary, _ := s.findLifecycleTracking(slug, kind)
		binding, _ := (session.BackendBindingStore{Root: s.config.UserStateRoot, Workspace: s.config.Workspace}).LoadRetained(slug)
		operation.Managed = expectedReceiptID != "" && originalOperation.Managed || binding.Backend == snajpagentNewBackend ||
			summary != nil && summary.Schema == 8 || progress != nil && (progress.ManagedDrain || progress.ManagedRevive != nil)
		if operation.Managed {
			if !s.managedLifecycleOperator(request) || kind == "archive" && options.Mode != "archived" {
				s.operationMu.Unlock()
				s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "Request refused."})
				return
			}
		}
	}
	if err := s.beginArchivePreparation(operation); err != nil {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := s.replaceLifecycleOperationLocked(slug, operation); err != nil {
		s.operationMu.Unlock()
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "unable to persist the lifecycle operation",
		})
		return
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	s.requestDisplayRefresh(true)
	go s.runLifecycleJob(operation, args)
	s.writeJSON(w, http.StatusAccepted, operation)
}

func (s *Server) runLifecycleJob(started lifecycleOperation, args []string) {
	defer s.operationWG.Done()
	slug, kind := started.Slug, started.Kind

	err := s.runLifecycleOperation(s.operationContext, slug, kind, args, started.Options, started)
	finished := time.Now().UTC().Format(time.RFC3339Nano)
	completed := started
	completed.UpdatedAt = finished
	completed.FinishedAt = finished
	if err == nil {
		completed.State = "complete"
		completed.Phase = "complete"
	} else {
		completed.State = "failed"
		completed.Error = boundedLifecycleError(err.Error())
		if p, ok := s.archivePreparationFor(slug); ok && p.matches(started) && p.State == "failed" {
			completed.Phase = "checking"
			if p.Round > 0 {
				completed.Phase = "lead_fixing_blockers"
			}
		}
		var changed *lifecycleTargetChangedError
		if errors.As(err, &changed) {
			completed.ErrorCode = "target_changed"
		}
	}
	persistErr := s.withSavedLifecycleOutcome(started, func() error {
		if err != nil {
			if progress, progressErr := session.PendingLifecycleProgress(s.config.Workspace, slug); progressErr == nil && progress != nil && progress.Operation == kind {
				proofOperation := completed
				proofOperation.Phase = started.Phase
				if completed.Options.JournalID != "" &&
					completed.Options.JournalID == progress.JournalID {
					if lifecycleJournalEvidenceMatches(s.config.Workspace, proofOperation, *progress) {
						completed.Phase = progress.Phase
						completed.applyProgressOptions(*progress)
						s.bindLifecycleJournalTarget(&completed, *progress)
					}
				}
			}
		}
		view := s.lifecycleOperationView(slug, completed)
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		if p, ok := s.archivePreparationFor(slug); ok && p.matches(completed) && (p.State == "canceled" || (s.closing && p.State == "paused")) {
			return nil
		}
		current, exists := s.operations[slug]
		if !exists || current.ReceiptID != completed.ReceiptID || current.Attempt != completed.Attempt {
			return nil
		}
		if !sameLifecycleRequest(current, started) {
			return errors.New("lifecycle result immutable request changed")
		}
		// A display refresh may already have pinned ordinary evidence while
		// this executor was running. Its captured prelude is not another
		// opportunity to replace that ordinary hash.
		if err != nil && current.Options.JournalExpected && current.Options.JournalID == completed.Options.JournalID {
			expected := current.Options.JournalEvidence
			if expected != "" && expected != completed.Options.JournalEvidence &&
				(!servicePreludePhase(current.Phase) || expected != started.Options.JournalEvidence) {
				return errors.New("lifecycle journal immutable evidence changed")
			}
		}
		if completed.Options.CodexTargets != nil && completed.State == "complete" {
			// A CLI exit alone cannot retire a captured operation's unknown
			// outcome; the existing terminal owner proves the saved target.
			proved, proofErr := s.lifecycleOperationSucceeded(slug, completed)
			if proofErr != nil || !proved {
				return errors.New("captured lifecycle completion is not proved")
			}
		}
		if current.Options.JournalExpected && !completed.Options.JournalExpected {
			completed.Options = current.Options
		}
		if err := s.replaceLifecycleOperationLocked(slug, completed); err != nil {
			return err
		}
		s.publishLifecycleSnapshot(slug, view, time.Now().UTC())
		return nil
	})
	if persistErr != nil {
		s.config.Logger.Printf("persist completed %s operation for %s: %v", kind, slug, persistErr)
		s.operationMu.Lock()
		current, exists := s.operations[slug]
		if exists && current.ReceiptID == completed.ReceiptID && current.Attempt == completed.Attempt {
			// Failed persistence must preserve any proof already promoted by
			// a concurrent observer, including its ordinary journal hash.
			completed = current
			completed.State = "failed"
			completed.UpdatedAt, completed.FinishedAt = finished, finished
			completed.Error = "The command ended, but the portal could not save its final status. Check the session state and retry."
			s.operations[slug] = completed
			s.operationRevisions[slug]++
			s.publishLifecycleSnapshot(slug, completed, time.Time{})
		}
		s.operationMu.Unlock()
	}

}

func (s *Server) runLifecycleOperation(
	parent context.Context, slug, kind string, args []string, options lifecycleOperationOptions, captured ...lifecycleOperation,
) error {
	if kind == "archive" && options.Mode == "archived" && !options.JournalExpected {
		s.operationMu.Lock()
		op := s.operations[slug]
		s.operationMu.Unlock()
		if err := s.runArchivePreparation(parent, op); err != nil {
			return err
		}
	}
	if kind == "archive" && s.supervisedArchives() {
		return s.executeLifecycleOperation(parent, 0, slug, kind, args, options, captured...)
	}
	return s.executeLifecycleOperation(parent, 12*time.Minute, slug, kind, args, options, captured...)
}

func (s *Server) executeLifecycleOperation(
	parent context.Context, timeout time.Duration, slug, kind string, args []string,
	options lifecycleOperationOptions, captured ...lifecycleOperation,
) (resultErr error) {
	defer func() {
		if resultErr == nil {
			s.coordination.invalidate()
		}
	}()
	ctx, cancel := context.WithCancel(parent)
	if timeout > 0 {
		cancel()
		ctx, cancel = context.WithTimeout(parent, timeout)
	}
	defer cancel()
	transition, unlockTransition, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
	if err != nil {
		return fmt.Errorf("lock workspace runtime for %s: %w", kind, err)
	}
	defer unlockTransition()
	if err := s.requireLifecycleHostProfile(slug, kind, options.Mode); err != nil {
		return err
	}
	// The executor takes the exclusive runtime lock. Conversation mutations
	// retain a shared runtime lock before taking their message mutex; holding
	// that mutex here while waiting for the executor would invert that order.
	progress, progressErr := session.PendingLifecycleProgress(s.config.Workspace, slug)
	if progressErr != nil {
		return fmt.Errorf("verify %s operation identity: %w", kind, progressErr)
	}
	proofOperation := lifecycleOperation{Slug: slug, Kind: kind, Options: options}
	if len(captured) == 1 {
		proofOperation = captured[0]
	}
	if options.JournalExpected {
		if progress == nil || progress.Operation != kind ||
			progress.JournalID == "" || progress.JournalID != options.JournalID ||
			!lifecycleJournalEvidenceMatches(s.config.Workspace, proofOperation, *progress) {
			return errors.New("The lifecycle operation changed. Reload the page before retrying it.")
		}
	} else if progress != nil {
		return errors.New("Another lifecycle operation started. Reload the page before retrying it.")
	}
	if kind == "delete" {
		if _, _, targetErr := s.resolveDeletionTarget(
			slug, progress != nil, options.TargetID, options.DeletedThreadID,
		); targetErr != nil {
			return targetErr
		}
	} else if progress == nil {
		if targetErr := s.revalidateLifecycleTarget(slug, kind, options.TargetID); targetErr != nil {
			return targetErr
		}
	}
	pairedCLI, err := s.pairedManagedLifecycleCommand(ctx, slug, progress)
	if err != nil {
		return err
	}
	if kind == "archive" && s.supervisedArchives() {
		return s.runSupervisedArchive(ctx, slug, args, pairedCLI)
	}
	stdout, stderr, err := s.runLifecycleCLI(ctx, timeout, transition, pairedCLI, args...)
	if err != nil {
		return commandFailure(kind+" session", stdout, stderr, err)
	}
	s.repositoryMu.Lock()
	delete(s.repositoryCache, slug)
	s.repositoryMu.Unlock()
	return nil
}

func (s *Server) lifecycleStatus(w http.ResponseWriter, slug string, request ...*http.Request) {
	// GET demand coalesces ordinary discovery/target refreshes. The worker's
	// independent running-only cadence supplies fast progress between them.
	s.requestDisplayRefresh(true)
	s.operationSnapshotMu.RLock()
	snapshot, exists := s.operationSnapshots[slug]
	warning := s.operationStatusWarning
	s.operationSnapshotMu.RUnlock()
	if !exists {
		snapshot.operation = lifecycleOperation{State: "idle"}
	}
	if len(request) == 1 {
		r := request[0]
		_, cli := managedNewCLI(r.Context())
		if cli || snapshot.operation.Kind == restartUpdateKind {
			if !s.snajpagentRestartUpdateStatusAllowed(r, slug, snapshot.operation) {
				http.NotFound(w, r)
				return
			}
			if !exists && cli {
				snapshot.operation.Slug = slug
			}
		}
	}
	if snapshot.operation.Kind == restartUpdateKind {
		if len(request) == 1 && snapshot.operation.State == "paused" {
			r := request[0]
			_, cli := managedNewCLI(r.Context())
			prefer := r.Header.Values("Prefer")
			explicit := cli && snapshot.operation.Phase == "stopping" && len(prefer) == 1 && prefer[0] == "wait=60"
			if explicit || snapshot.checkedAt.IsZero() {
				snapshot.operation = s.refreshRestartUpdateStatus(r.Context(), snapshot.operation, explicit)
			}
		}
		if len(request) == 1 {
			s.writeJSON(w, http.StatusOK, s.restartUpdateStatusProjection(snapshot.operation))
		} else {
			s.writeJSON(w, http.StatusOK, snapshot.operation)
		}
		return
	}
	if status, err := session.ReadTrackingSync(s.config.Workspace, s.config.UserStateRoot, slug); err == nil {
		snapshot.operation.TrackingSync = status
	}
	snapshot.operation.Progress = session.ReadArchiveProgress(s.config.Workspace, s.config.UserStateRoot, slug, snapshot.operation.Options.JournalID)
	var preparation *archivePreparationStatus
	if p, ok := s.archivePreparationFor(slug); ok && p.matches(snapshot.operation) {
		preparation = p.status()
		if p.active() {
			snapshot.operation.Progress = nil
			snapshot.operation.Phase = p.State
			snapshot.operation.Error = p.Error
			if p.Error == "" && p.Check != nil && len(p.Check.Blockers) > 0 {
				snapshot.operation.Error = p.Check.Blockers[0].Message
			}
		}
	}
	s.writeJSON(w, http.StatusOK, struct {
		lifecycleOperation
		Preparation     *archivePreparationStatus `json:"archivePreparation,omitempty"`
		StatusCheckedAt time.Time                 `json:"statusCheckedAt"`
		StatusStale     bool                      `json:"statusStale"`
		StatusWarning   string                    `json:"statusWarning,omitempty"`
	}{snapshot.operation, preparation, snapshot.checkedAt, snapshot.checkedAt.IsZero() || time.Since(snapshot.checkedAt) > 15*time.Second || warning != "", warning})
}

func (s *Server) retryLifecycleOperation(w http.ResponseWriter, r *http.Request, slug string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		JournalID string `json:"journalId"`
		ReceiptID string `json:"receiptId"`
		Force     *bool  `json:"force"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	operation, ok, err := s.lifecycleOperationForSlug(slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if !ok {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "lifecycle operation is not available"})
		return
	}
	if operation.State != "failed" && operation.State != "paused" {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "lifecycle operation is not retryable"})
		return
	}
	if body.ReceiptID == "" || operation.ReceiptID == "" || body.ReceiptID != operation.ReceiptID {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "The lifecycle operation changed. Reload the page before retrying it.",
		})
		return
	}
	owner, ownerErr := session.PendingLifecycle(s.config.Workspace, slug)
	if ownerErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": ownerErr.Error()})
		return
	}
	if owner != "" && owner != operation.Kind {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "session " + owner + " is unfinished; retry that operation first",
		})
		return
	}
	progress, progressErr := session.PendingLifecycleProgress(s.config.Workspace, slug)
	if progressErr != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": progressErr.Error()})
		return
	}
	if body.JournalID == "" || body.JournalID != operation.Options.JournalID {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "The lifecycle operation changed. Reload the page before retrying it.",
		})
		return
	}
	if body.Force != nil && operation.Kind != "delete" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Force is available only when retrying deletion.",
		})
		return
	}
	if progress != nil {
		if progress.Operation != operation.Kind || body.JournalID != progress.JournalID {
			s.writeJSON(w, http.StatusConflict, map[string]string{
				"error": "The lifecycle operation changed. Reload the page before retrying it.",
			})
			return
		}
	} else if operation.Options.JournalExpected {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "The lifecycle recovery journal is no longer available. Reload the workspace before retrying.",
		})
		return
	}
	if operation.Kind == "delete" && body.Force != nil && *body.Force {
		operation.Options.Force = true
	}

	args := []string{operation.Kind, slug, "--as-is", "--portal-authorized"}
	switch operation.Kind {
	case "archive":
		if operation.Options.Mode != "complete" && operation.Options.Mode != "abandoned" && operation.Options.Mode != "archived" {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "archive retry mode is unavailable"})
			return
		}
		if operation.Options.Mode == "abandoned" {
			args = append(args, "--abandoned")
		} else if operation.Options.Mode == "complete" {
			args = append(args, "--require-merged")
		}
	case "delete":
		deletionTargetID, deletedThreadID, targetErr := s.resolveDeletionTarget(
			slug, true, operation.Options.TargetID,
			operation.Options.DeletedThreadID,
		)
		if targetErr != nil {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": targetErr.Error()})
			return
		}
		operation.Options.TargetID = deletionTargetID
		operation.Options.DeletedThreadID = deletedThreadID
		if operation.Options.Force {
			args = append(args, "--force")
		}
	case "revive":
		if operation.Options.AllowAbandoned {
			args = append(args, "--allow-abandoned")
		}
	default:
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "lifecycle operation is invalid"})
		return
	}
	args = append(args, "--portal-operation-id", operation.Options.JournalID)
	s.startLifecycleOperation(
		r.Context(), w, slug, operation.Kind, operation.Redirect, args, operation.Options,
		operation.ReceiptID,
	)
}

func (s *Server) dismissLifecycleOperation(w http.ResponseWriter, r *http.Request, slug string) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var body struct {
		ReceiptID string `json:"receiptId"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	operation, ok, err := s.lifecycleOperationForSlug(slug)
	if err != nil && !ok {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if restartUpdateUnresolved(operation) {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "You can’t dismiss an unfinished update."})
		return
	}
	if operation.State != "failed" && operation.State != "complete" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "running or paused lifecycle operations cannot be dismissed",
		})
		return
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	current, exists := s.operations[slug]
	if !exists || body.ReceiptID == "" || current.ReceiptID == "" ||
		body.ReceiptID != current.ReceiptID {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "The lifecycle operation changed. Reload the page before dismissing it.",
		})
		return
	}
	if restartUpdateUnresolved(current) {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "You can’t dismiss an unfinished update."})
		return
	}
	if current.State != "failed" && current.State != "complete" {
		s.writeJSON(w, http.StatusConflict, map[string]string{
			"error": "running or paused lifecycle operations cannot be dismissed",
		})
		return
	}
	if err := s.removeLifecycleOperationLocked(slug); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "unable to dismiss the lifecycle operation",
		})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func commandFailure(action, stdout, stderr string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", action, err)
	}
	message := strings.TrimSpace(stderr)
	if message == "" {
		message = strings.TrimSpace(stdout)
	}
	if message == "" {
		message = err.Error()
	}
	lines := strings.Split(strings.ToValidUTF8(message, "�"), "\n")
	concise := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if marker := strings.Index(line, "error: command failed:"); marker >= 0 {
			line = strings.TrimSpace(line[:marker])
		}
		if line == "" || strings.HasPrefix(line, "command failed:") ||
			(strings.HasPrefix(line, "error: command failed") && strings.Contains(line, "/nix/store/")) {
			continue
		}
		concise = append(concise, line)
	}
	if len(concise) == 0 {
		concise = append(concise, err.Error())
	}
	return errors.New(boundedLifecycleError(action + ": " + strings.Join(concise, "\n")))
}

func (s *Server) forkSession(w http.ResponseWriter, r *http.Request, source *session.Summary) {
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var payload json.RawMessage
	if !s.decodeJSON(w, r, &payload) {
		return
	}
	var raw map[string]json.RawMessage
	if rejectDuplicateCreationJSONKeys(payload) != nil || json.Unmarshal(payload, &raw) != nil || validateBrowserNotificationPreference(raw) != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid browser notification preference")
		return
	}
	if value, ok := raw["provider"]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		s.writeError(w, r, http.StatusBadRequest, "provider must be omitted instead of null")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(payload))
	var body struct {
		Sensitive                   bool   `json:"sensitive,omitempty"`
		Name                        string `json:"name"`
		CreationDate                string `json:"creationDate"`
		Model                       string `json:"model"`
		ReasoningEffort             string `json:"reasoningEffort"`
		Provider                    string `json:"provider,omitempty"`
		BrowserNotificationsEnabled *bool  `json:"browserNotificationsEnabled,omitempty"`
		AutomaticGoals              *bool  `json:"automaticGoals,omitempty"`
	}
	if !s.decodeJSON(w, r, &body) {
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	body.CreationDate = strings.TrimSpace(body.CreationDate)
	body.Model = strings.TrimSpace(body.Model)
	body.ReasoningEffort = strings.TrimSpace(body.ReasoningEffort)
	if !session.ValidSlug(body.Name) || len(body.Name) > 48 {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session name is invalid"})
		return
	}
	if parsed, err := time.Parse(time.DateOnly, body.CreationDate); err != nil ||
		parsed.Format(time.DateOnly) != body.CreationDate {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session creation date is invalid"})
		return
	}
	if err := validateCreationSettings(body.Model, body.ReasoningEffort); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	current, identity, capture, err := s.creationForkSource(r.Context(), source.Slug)
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if capture == nil {
		err = s.validateCreationProvider(body.Provider)
	} else if body.Provider != "" {
		// This is a catalog declaration after exact marked source admission;
		// model lookup and dispatch retain their separate destination proofs.
		var catalog codexproviders.Catalog
		catalog, err = codexproviders.ReadCatalog(codexproviders.CatalogPath())
		if err == nil {
			_, err = catalog.Find(body.Provider)
		}
	}
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, err.Error())
		return
	}
	receipt, err := s.acceptCreation(creationRequest{
		BrowserNotificationsEnabled: body.BrowserNotificationsEnabled, AutomaticGoals: body.AutomaticGoals, Sensitive: body.Sensitive, Kind: "fork", Slug: body.CreationDate + "-" + body.Name,
		Source: current.Slug, SourceThreadID: current.Codex.ThreadID, SourceIdentity: identity, SourceFork: capture,
		Model: body.Model, Effort: body.ReasoningEffort, Provider: body.Provider,
	})
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusAccepted, receipt.status())
}

func (s *Server) normalizeInteractivity(parent context.Context, summary *session.Summary) error {
	err := s.normalizeRuntimePresence(parent, summary)
	if summary.Interactive {
		summary.ExecutionHeld = s.recoveryHeld(summary.Slug, summary.Tmux.CodexThreadID)
	}
	return err
}

func (s *Server) codexRetainedRuntimeReady(summary *session.Summary) bool {
	return !summary.Archived && session.RequireRetainedReady(summary, s.config.CodexSocket) == nil &&
		(summary.HasCreation() || requireConversationReceipts(summary, s.config.UserStateRoot) == nil)
}

func (s *Server) codexReadyRuntimeAuthority(summary *session.Summary) (session.RuntimeAuthority, bool) {
	authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, summary.Slug, s.config.Workspace)
	return authority, err == nil && authority.State == "ready" &&
		authority.CodexThreadID == summary.Codex.ThreadID && authority.CodexSocketPath == s.config.CodexSocket
}

// normalizeRuntimePresence verifies the live runtime without loading execution
// permission. Recovery observers only need Interactive; controls and display
// callers use normalizeInteractivity to resolve the current execution hold too.
// A native verification error is available to reads that distinguish lost
// transport from a refused scope.
func (s *Server) normalizeRuntimePresence(parent context.Context, summary *session.Summary) error {
	if s.requireCodexSessionBackend(summary.Slug) != nil {
		summary.Interactive, summary.RecoveryReady = false, false
		summary.ExecutionHeld = true
		summary.Codex = session.Codex{}
		summary.Tmux = session.Tmux{}
		return nil
	}
	persisted := summary.Codex
	summary.Interactive = false
	summary.RecoveryReady = false
	summary.ExecutionHeld = s.config.RecoverSessions
	summary.Codex = session.Codex{}
	summary.Tmux = session.Tmux{}
	if s.config.VerifyThread == nil || s.config.CodexSocket == "" || s.config.CodexVersion == "" ||
		persisted.ThreadID == "" || persisted.SocketPath != s.config.CodexSocket {
		return nil
	}
	nativeTarget := persisted.ThreadID
	var current codexproviders.ResolvedBinding
	var bindingStore *teamruntime.Store
	if persisted.BindingSchema >= 3 {
		var err error
		bindingStore, err = teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return nil
		}
		current, err = bindingStore.ResolveConversation(summary.Slug, persisted.ThreadID, "lead", persisted.ThreadID)
		if err != nil {
			return nil
		}
		nativeTarget = current.ThreadID
	}
	expectedCwd := filepath.Join(s.config.Workspace, "work", summary.Slug)
	verifyContext, verifyCancel := context.WithTimeout(parent, 3*time.Second)
	defer verifyCancel()
	stage := readStage(parent, "native_verify")
	err := s.config.VerifyThread(verifyContext, nativeTarget, expectedCwd)
	stage()
	readDependencyError(parent, err)
	if err != nil {
		return err
	}
	// A persisted thread with configured endpoint provenance and App Server cwd is
	// safe for passive transcript reads. Live host authority is still required
	// for every control and mutation.
	summary.Codex = persisted
	if !s.codexRetainedRuntimeReady(summary) {
		return nil
	}
	summary.RecoveryReady = true
	authority, ready := s.codexReadyRuntimeAuthority(summary)
	if !ready {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	stage = readStage(parent, "runtime_verify")
	err = authority.VerifyTmux(ctx, s.config.Tmux)
	stage()
	readDependencyError(parent, err)
	if err != nil {
		return nil
	}
	stage = readStage(parent, "native_verify")
	err = s.config.VerifyThread(
		ctx, nativeTarget, expectedCwd,
	)
	stage()
	readDependencyError(parent, err)
	if err != nil {
		return err
	}
	if bindingStore != nil {
		after, err := bindingStore.ResolveConversation(summary.Slug, persisted.ThreadID, "lead", persisted.ThreadID)
		if err != nil || after != current {
			return nil
		}
	}
	summary.Tmux = session.Tmux{
		SocketPath: authority.TmuxSocket, CodexThreadID: nativeTarget,
		CodexSocketPath:    authority.CodexSocketPath,
		CodexClientVersion: authority.CodexClientVersion,
	}
	summary.Interactive = true
	return nil
}

// Creation-less interaction uses the same current public root/team proof as
// observation. Busy is governed by the requested operation; unknown submissions
// or another same-CWD identity never authorize a write.
func (s *Server) requireOrdinaryRetainedMutation(ctx context.Context, summary *session.Summary) error {
	return s.requireOrdinaryRetainedMutationExceptPrepared(ctx, summary, nil)
}

func (s *Server) requireOrdinaryRetainedMutationExceptPrepared(ctx context.Context, summary *session.Summary, prepared *workspacecodex.PreparedSend) error {
	return s.requireOrdinaryRetainedMutationProof(ctx, summary, prepared, false)
}

// A cold root send already holds runtime EX, team ownership and recipient EX.
// Keep the full fresh proof without trying to upgrade its held team SH to EX.
func (s *Server) requireOrdinaryRetainedMutationProof(ctx context.Context, summary *session.Summary, prepared *workspacecodex.PreparedSend, teamLocked bool) error {
	if err := s.requireProviderAdmission(summary.Slug); err != nil {
		return err
	}
	if summary.HasCreation() {
		return nil
	}
	if summary.Archived || session.RequireRetainedReady(summary, s.config.CodexSocket) != nil {
		return errors.New("ordinary retained conversation is not ready")
	}
	if err := requireConversationReceipts(summary, s.config.UserStateRoot); err != nil {
		return err
	}
	authority, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, summary.Slug, s.config.Workspace)
	if err != nil || authority.State != "ready" || authority.CodexThreadID != summary.Codex.ThreadID ||
		authority.CodexSocketPath != summary.Codex.SocketPath {
		return errors.New("retained runtime authority changed")
	}
	if err := authority.VerifyTmux(ctx, s.config.Tmux); err != nil {
		return err
	}
	identity, err := session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, summary.Root, summary.Slug), summary.Codex.ThreadID)
	if err != nil {
		return err
	}
	service, err := s.teamService(summary.Slug)
	if err != nil {
		return err
	}
	var observation teamruntime.Observation
	if teamLocked {
		observation, err = service.ObserveRetainedWithPreparedSendLocked(ctx, summary.Slug, summary.Codex.ThreadID, identity, prepared)
	} else if prepared != nil {
		observation, err = service.ObserveRetainedExceptPreparedRoot(ctx, summary.Slug, summary.Codex.ThreadID, identity, *prepared)
	} else {
		observation, err = service.ObserveRetained(ctx, summary.Slug, summary.Codex.ThreadID, identity)
	}
	if err != nil || !observation.ActivityKnown {
		return errors.New("retained conversation or submission proof is unavailable")
	}
	for _, subject := range observation.Subjects {
		if subject.Address == "lead" && subject.ArchiveState != "active" {
			return errors.New("retained root is not a materialized active conversation")
		}
	}
	again, err := session.Find(summary.Workspace, summary.Slug)
	if err != nil || again.HasCreation() || again.Root != summary.Root || again.Codex != summary.Codex ||
		session.RequireRetainedReady(again, s.config.CodexSocket) != nil {
		return errors.New("ordinary retained tracking changed")
	}
	after, err := session.ObservationIdentity(summary.Workspace, summary.Slug, filepath.Join(summary.Workspace, again.Root, again.Slug), again.Codex.ThreadID)
	if err != nil || after != identity {
		return errors.New("retained tracking identity changed")
	}
	if err := requireConversationReceipts(again, s.config.UserStateRoot); err != nil {
		return err
	}
	current, err := session.LoadRuntimeAuthority(s.config.AuthorityDir, summary.Slug, s.config.Workspace)
	if err != nil || current != authority {
		return errors.New("retained runtime authority changed")
	}
	return current.VerifyTmux(ctx, s.config.Tmux)
}

func (s *Server) resolveConversation(
	ctx context.Context, request conversation.ResolveRequest,
) (conversation.Target, error) {
	// A guarded retry holds on admission changes. It must not acquire a new
	// connection generation after waiting for a provider transition.
	if _, guarded := ctx.Value(workerMessageCondition{}).(guardedMessageRequest); guarded || !fallbackInputRequest(request) {
		return s.resolveConversationOnce(ctx, request)
	}
	for {
		err := s.pendingConversationFallback(ctx, request.ID)
		if err == nil {
			var target conversation.Target
			target, err = s.resolveConversationOnce(ctx, request)
			if err == nil || !errors.Is(err, workspacecodex.ErrProviderFallbackPending) {
				return target, err
			}
		} else if !errors.Is(err, workspacecodex.ErrProviderFallbackPending) {
			return conversation.Target{}, err
		}
		// No runtime, team or retry lock survives this wait. The provider
		// worker must finish before this request resolves its new native route.
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return conversation.Target{}, ctx.Err()
		case <-timer.C:
		}
	}
}

// guardedRetainedPreparation reconciles exact late acceptance before the
// retained activity check, which refuses unresolved submissions. Only a
// matching unissued preparation is eligible for the observation exception.
func (s *Server) guardedRetainedPreparation(ctx context.Context, summary *session.Summary, thread string, client conversation.Client, message guardedMessageRequest) (*workspacecodex.PreparedSend, error) {
	preparer, ok := s.config.Codex.(preparedSendClient)
	if !ok {
		return nil, nil
	}
	text, id := strings.TrimSpace(message.Message), strings.TrimSpace(message.ClientMessageID)
	if !queueClientMessageIDPattern.MatchString(id) {
		return nil, nil
	}
	text, found, err := s.guardedSendWire(ctx, summary.Slug, thread, id, text, message.AttachmentIDs)
	if err != nil || !found {
		return nil, err
	}
	var options codex.TurnOptions
	if member, ok := client.(interface {
		turnOptions(string, string, string) (codex.TurnOptions, error)
	}); ok {
		var err error
		options, err = member.turnOptions(text, id, "")
		if err != nil {
			return nil, err
		}
	}
	prepared, err := preparer.IsPreparedSendWithOptions(thread, text, id, "", options)
	if err != nil {
		return nil, err
	}
	if prepared {
		return &workspacecodex.PreparedSend{Thread: thread, Text: text, ID: id, Options: options}, nil
	}
	reconciler, ok := s.config.Codex.(interface {
		ReconcileSendWithOptions(context.Context, string, string, string, string, codex.TurnOptions) (codex.SendReceipt, bool, error)
	})
	if !ok {
		return nil, nil
	}
	if err := s.requireRetainedInputIdentity(ctx, summary); err != nil {
		return nil, err
	}
	_, _, err = reconciler.ReconcileSendWithOptions(ctx, thread, text, id, "", options)
	return nil, err
}

// guardedSendWire recovers the original attachment envelope without creating
// a session scope or binding any file. A text-only lookup must also respect
// any existing file binding for the same attempt.
func (s *Server) guardedSendWire(ctx context.Context, slug, thread, id, text string, files []string) (string, bool, error) {
	if s.uploadStore == nil {
		return text, len(files) == 0, nil
	}
	epoch, err := session.CompletedRemovalHistory(s.config.Workspace, slug, s.config.UserStateRoot)
	if err != nil {
		return "", false, err
	}
	scope, err := s.uploadStore.ExistingSessionScope(ctx, slug, thread, epoch)
	if errors.Is(err, os.ErrNotExist) {
		return text, len(files) == 0, nil
	}
	if err != nil {
		return "", false, err
	}
	attachmentBackend := uploads.Backend{Store: s.uploadStore, ScopeID: scope.ID}
	wire, found, err := attachmentBackend.ReadBoundSend(ctx, id, text, files)
	if err == nil && !found {
		return text, len(files) == 0, nil
	}
	return wire, found, err
}

// This wrapper is installed only on a live, owner-conditioned ordinary
// Send. Never use a generic 409/503 or a transport failure as progress.
type discoveredCodexSendClient struct {
	conversation.Client
	reply    http.Header
	firstUse func(context.Context) context.Context
}

func (c discoveredCodexSendClient) Send(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, error) {
	ctx = workspacecodex.WithMessageDiscovery(ctx)
	if c.firstUse != nil {
		ctx = c.firstUse(ctx)
	}
	receipt, err := c.Client.Send(ctx, thread, text, id, action)
	if errors.Is(err, workspacecodex.ErrMessageDiscoveryIncomplete) {
		c.reply.Set(codexMessageDiscoveryCursor, "continue/"+id)
	}
	return receipt, err
}

type guardedCodexSendClient struct {
	conversation.Client
	bind func(context.Context) context.Context
}

func (c guardedCodexSendClient) Verify(ctx context.Context, id backend.Identity) error {
	return c.VerifyThread(ctx, id.ConversationID, id.Directory)
}

func (c guardedCodexSendClient) VerifyThread(ctx context.Context, thread, directory string) error {
	return c.Client.VerifyThread(c.bind(ctx), thread, directory)
}

func (c guardedCodexSendClient) Send(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, error) {
	receipt, err := c.Client.Send(c.bind(ctx), thread, text, id, action)
	if err == nil && (receipt.ClientUserMessageID != id || receipt.TurnID == "" || receipt.QueuedSubmissionID != "") {
		return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("guarded send has no exact turn receipt")}
	}
	return receipt, err
}

func (s *Server) resolveGuardedCodexMessage(ctx context.Context, request conversation.ResolveRequest) (conversation.BackendTarget, error) {
	target, err := s.resolveConversationOnce(ctx, request)
	if err != nil {
		return conversation.BackendTarget{}, err
	}
	client, ok := target.Client.(guardedCodexSendClient)
	if !ok {
		if target.Release != nil {
			target.Release()
		}
		return conversation.BackendTarget{}, errors.New("guarded send recovery is unavailable")
	}
	slug, _, _ := parseTeamConversationID(request.ID)
	lookup := func(ctx context.Context, identity backend.Identity, input backend.SendRequest, files []string) (backend.SendResult, error) {
		unknown := backend.SendResult{Outcome: backend.Unknown}
		wire, found, err := s.guardedSendWire(ctx, slug, identity.ConversationID, input.ClientUserMessageID, input.Message, files)
		if err != nil || !found {
			return unknown, err
		}
		receipt, err := client.Send(ctx, identity.ConversationID, wire, input.ClientUserMessageID, input.ActionContext)
		if err != nil {
			return unknown, err
		}
		return backend.SendResult{Outcome: backend.Accepted, Receipt: backend.SendReceipt(receipt)}, nil
	}
	return conversation.BackendTarget{
		Identity:   backend.Identity{BackendID: "codex", ScopeKey: target.ThreadID, ConversationID: target.ThreadID, Directory: target.Directory},
		Operations: backend.Operations{Verify: client},
		// The shared handler bypasses both attachment preparation and ordinary
		// Send when it resolves a retry through these callbacks.
		LookupSend: func(ctx context.Context, identity backend.Identity, input backend.SendRequest) (backend.SendResult, error) {
			return lookup(ctx, identity, input, nil)
		},
		LookupSendAttachments: lookup,
		MutationLock:          target.MutationLock,
		Release:               target.Release,
	}, nil
}

func (s *Server) resolveConversationOnce(
	ctx context.Context, request conversation.ResolveRequest,
) (conversation.Target, error) {
	defer readStage(ctx, "resolve")()
	slug, address, valid := parseTeamConversationID(request.ID)
	if !valid {
		return conversation.Target{}, errors.New("invalid session identity")
	}
	if err := s.requireCodexSessionBackend(slug); err != nil {
		return conversation.Target{}, err
	}
	if request.Mutation && request.Operation != "interrupt" && !(request.Method == http.MethodPost && request.Operation == "respond") {
		if err := s.requireMaintenanceAdmission(); err != nil {
			return conversation.Target{}, err
		}
	}
	if request.Mutation && request.Operation == "interrupt" {
		if err := s.recordMaintenanceStop(ctx, slug, address); err != nil {
			return conversation.Target{}, err
		}
	}
	if target, handled, err := s.resolveProviderFallbackControl(ctx, request, slug, address); handled {
		return target, err
	}
	if strings.HasPrefix(request.Operation, "worker-provider") {
		return s.resolveWorkerProvider(request, slug, address)
	}
	var releases []func()
	release := func() {
		for index := len(releases) - 1; index >= 0; index-- {
			releases[index]()
		}
	}
	failed := true
	defer func() {
		if failed {
			release()
		}
	}()
	if request.Mutation {
		if receipt, ok := s.currentCreation(slug); ok && receipt.blocksSession() {
			return conversation.Target{}, errors.New("session initialization has not finished")
		}
	}
	if request.Mutation {
		_, unlock, err := s.acquireTransitionContext(ctx, unix.LOCK_SH)
		if err != nil {
			return conversation.Target{}, fmt.Errorf("lock workspace transition: %w", err)
		}
		releases = append(releases, unlock)
		if err := s.requireCurrentHostProfileFor(slug); err != nil {
			return conversation.Target{}, err
		}
		if err := s.requireCodexSessionBackend(slug); err != nil {
			return conversation.Target{}, err
		}
	}
	summary, err := session.Find(s.config.Workspace, slug)
	if err != nil {
		return conversation.Target{}, err
	}
	message, conditionalMessage := ctx.Value(workerMessageCondition{}).(guardedMessageRequest)
	send, scopedSend := ctx.Value(workerSendCondition{}).(guardedMessageRequest)
	var bindGuardedSend func(context.Context) context.Context
	if conditionalMessage {
		owner, claimedThread, split := strings.Cut(message.condition, "/")
		observation, err := monitorViewIdentity(summary)
		if err != nil || !split || claimedThread == "" || owner != observation {
			return conversation.Target{}, errors.New("the selected live worker changed or is not ready")
		}
		client, ok := s.config.Codex.(interface {
			GuardedSendRetry(string) func(context.Context) context.Context
		})
		if !ok {
			return conversation.Target{}, errors.New("guarded send recovery is unavailable")
		}
		// Restrict even the first native read to this connection generation.
		// The current effective thread is resolved independently below.
		bindGuardedSend = client.GuardedSendRetry(claimedThread)
		ctx = bindGuardedSend(ctx)
	}
	s.normalizeInteractivity(ctx, summary)
	if summary.Codex.ThreadID == "" {
		return conversation.Target{}, errors.New("session has no verified Codex thread")
	}
	// Legacy activity GETs also persist display records. Keep the same runtime
	// and team ownership through Target.Release, after the read and optional save.
	if !request.Mutation && request.Operation == "activity" {
		lock, err := session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, slug)
		if err != nil {
			return conversation.Target{}, err
		}
		releases = append(releases, func() { lock.Close() })
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return conversation.Target{}, err
		}
		unlock, err := store.LockOperationShared(ctx, slug)
		if err != nil {
			return conversation.Target{}, err
		}
		releases = append(releases, unlock)
		summary, err = session.Find(s.config.Workspace, slug)
		if err != nil {
			return conversation.Target{}, err
		}
		s.normalizeInteractivity(ctx, summary)
	}
	// A scoped Send cannot activate a held conversation. After a provider
	// switch the original thread is held even when its successor is live.
	// Check the resolved recipient under the locks below.
	coldAdmission := false
	if request.Mutation && !scopedSend {
		coldAdmission = s.recoveryHeld(slug, summary.Codex.ThreadID)
		if address != "" {
			roster, err := s.loadTeamRoster(summary)
			if err != nil {
				return conversation.Target{}, err
			}
			coldAdmission = true
			if roster != nil {
				for _, member := range roster.Members {
					if member.Address == address {
						coldAdmission = s.recoveryHeld(slug, member.Thread)
						break
					}
				}
			}
		}
		coldAdmission = !conditionalMessage && coldAdmission && (request.Operation == "message" || request.Operation == "settings" || request.Operation == "queue/start")
	}
	if request.Mutation {
		var runtimeLock *session.RuntimeLock
		var err error
		if coldAdmission {
			runtimeLock, err = session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, summary.Slug)
		} else if request.Operation == "automatic-retry" {
			runtimeLock, err = session.LockRuntimeShared(s.config.AuthorityDir, summary.Slug)
		} else {
			runtimeLock, err = session.LockRuntimeSharedContext(ctx, s.config.AuthorityDir, summary.Slug)
		}
		if err != nil {
			return conversation.Target{}, fmt.Errorf("lock session runtime: %w", err)
		}
		releases = append(releases, func() { _ = runtimeLock.Close() })
		if err := s.requireCurrentHostProfileFor(slug); err != nil {
			return conversation.Target{}, err
		}
		if err := s.requireCodexSessionBackend(slug); err != nil {
			return conversation.Target{}, err
		}
		if receipt, ok := s.currentCreation(slug); ok && receipt.blocksSession() {
			return conversation.Target{}, errors.New("session initialization has not finished")
		}
		owner, err := session.PendingLifecycle(s.config.Workspace, summary.Slug)
		if err != nil {
			return conversation.Target{}, err
		}
		if owner != "" {
			return conversation.Target{}, fmt.Errorf("session %s is unfinished", owner)
		}
		summary, err = session.Find(s.config.Workspace, slug)
		if err != nil {
			return conversation.Target{}, errors.New("session state changed")
		}
		s.normalizeInteractivity(ctx, summary)
		if request.Operation == "retry/stop" || request.Operation == "retry/now" {
			// This branch has no execution method. The provider still requires an
			// exact saved chain/revision token under admission before any write.
			if _, _, _, err := s.retryPolicyAuthority(ctx, slug); err != nil {
				return conversation.Target{}, err
			}
		} else if !conditionalMessage && !scopedSend && request.Operation == "message" && s.recoveryHeld(slug, summary.Codex.ThreadID) {
			if err := s.requireRetainedInputIdentity(ctx, summary); err != nil {
				return conversation.Target{}, err
			}
		} else if !conditionalMessage && !((request.Operation == "settings" || strings.HasPrefix(request.Operation, "retry")) && !summary.Interactive && summary.RecoveryReady) {
			if err := s.requireOrdinaryRetainedMutation(ctx, summary); err != nil {
				return conversation.Target{}, err
			}
		}
	}
	interactive := summary.Interactive
	settingsReady := summary.RecoveryReady && !summary.Archived
	if request.Mutation && !interactive && !(settingsReady && (request.Operation == "settings" || strings.HasPrefix(request.Operation, "retry"))) {
		return conversation.Target{}, errors.New("session is not ready for browser changes")
	}
	if request.Operation == "events" && !interactive {
		return conversation.Target{}, errors.New("session is not interactive")
	}
	capabilities := conversation.Capabilities{Read: true, Settings: settingsReady}
	if interactive {
		capabilities = conversation.Capabilities{
			Read: true, Pending: true, QueueRead: true,
			Send: true, Queue: true, Interrupt: true,
			Settings: true, Respond: true, EventStream: true,
		}
	}
	conversationClient := conversation.Client(s.config.Codex)
	originalThread := summary.Codex.ThreadID
	threadID := originalThread
	// Native mutations share roster ownership, and serialize only their own
	// recipient below. Settings can update retained member/lead authority and
	// keep team EX. Roster/lifecycle/provider writers retain their exclusions.
	lockTeam := func(store *teamruntime.Store) (func(), error) {
		if request.Operation == "settings" {
			return store.LockOperation(ctx, slug)
		}
		return store.LockOperationShared(ctx, slug)
	}
	if request.Mutation && address == "" {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return conversation.Target{}, err
		}
		unlock, err := lockTeam(store)
		if err != nil {
			return conversation.Target{}, err
		}
		releases = append(releases, unlock)
		if err := s.requireCurrentHostProfileFor(slug); err != nil {
			return conversation.Target{}, err
		}
	}
	if summary.Codex.BindingSchema >= 3 && address == "" {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return conversation.Target{}, err
		}
		resolve := store.ResolveHistoryConversation
		if request.Mutation || request.Operation == "activity" {
			resolve = store.ResolveConversation
		}
		current, err := resolve(slug, summary.Codex.ThreadID, "lead", summary.Codex.ThreadID)
		if err != nil {
			return conversation.Target{}, err
		}
		threadID = current.ThreadID
	}
	if address != "" {
		service, serviceErr := s.teamService(summary.Slug)
		if serviceErr != nil {
			return conversation.Target{}, serviceErr
		}
		if request.Mutation {
			unlock, lockErr := lockTeam(service.Store)
			if lockErr != nil {
				return conversation.Target{}, lockErr
			}
			releases = append(releases, unlock)
		}
		member, memberErr := readyConversationMember(service.Store, slug, summary.Codex.ThreadID, address)
		if memberErr != nil {
			return conversation.Target{}, memberErr
		}
		originalThread = member.Thread
		threadID = originalThread
		if summary.Codex.BindingSchema >= 3 {
			resolve := service.Store.ResolveHistoryConversation
			if request.Mutation || request.Operation == "activity" {
				resolve = service.Store.ResolveConversation
			}
			current, err := resolve(slug, summary.Codex.ThreadID, address, member.Thread)
			if err != nil {
				return conversation.Target{}, err
			}
			threadID = current.ThreadID
		}
		memberClient := memberConversationClient{
			Client: s.config.Codex, server: s, service: service,
			slug: slug, rootThreadID: summary.Codex.ThreadID,
			address: address, threadID: threadID, mutation: request.Mutation,
		}
		conversationClient = memberClient
		if _, ok := s.config.Codex.(conversation.TranscriptPageReader); ok {
			conversationClient = memberPagedConversationClient{memberClient}
		}
		if revisions, ok := s.config.Codex.(pendingRevisionProvider); ok {
			forward := pendingRevisionForwarder{revisions}
			if paged, ok := conversationClient.(memberPagedConversationClient); ok {
				conversationClient = memberPagedPendingConversationClient{paged, forward}
			} else {
				conversationClient = memberPendingConversationClient{memberClient, forward}
			}
		}
	}
	if condition, ok := ctx.Value(workerSettingsCondition{}).(string); ok {
		observation, err := monitorViewIdentity(summary)
		if err != nil || originalThread == "" || condition != observation+"/"+originalThread {
			return conversation.Target{}, errors.New("the selected worker changed")
		}
	}
	if request.Mutation {
		store, err := teamruntime.NewStore(s.config.UserStateRoot, s.config.Workspace)
		if err != nil {
			return conversation.Target{}, err
		}
		unlock, err := store.LockConversation(ctx, slug, threadID)
		if err != nil {
			return conversation.Target{}, err
		}
		releases = append(releases, unlock)
	}
	held := s.recoveryHeld(slug, threadID)
	if scopedSend {
		observation, err := monitorViewIdentity(summary)
		if err != nil || !interactive || held || threadID == "" || send.condition != observation+"/"+threadID {
			return conversation.Target{}, errors.New("the selected live worker changed or is not ready")
		}
		discovered := discoveredCodexSendClient{Client: conversationClient, reply: send.reply}
		if allocator := s.codexMessageFirstUseClient(); allocator != nil && validPreparationID(send.ClientMessageID) {
			scope := workspacecodex.MessageDiscoveryScope{Slug: slug, Member: address, Owner: observation, Thread: threadID}
			bind, release := allocator.TakeMessageFirstUse(scope, send.ClientMessageID)
			if bind != nil {
				discovered.firstUse = bind
				releases = append(releases, release)
			}
		}
		conversationClient = discovered
	}
	if conditionalMessage {
		observation, err := monitorViewIdentity(summary)
		if err != nil || !interactive || held || threadID == "" || message.condition != observation+"/"+threadID {
			return conversation.Target{}, errors.New("the selected live worker changed or is not ready")
		}
		if !summary.HasCreation() {
			prepared, err := s.guardedRetainedPreparation(ctx, summary, threadID, conversationClient, message)
			if err != nil {
				return conversation.Target{}, err
			}
			if err := s.requireOrdinaryRetainedMutationProof(ctx, summary, prepared, true); err != nil {
				return conversation.Target{}, err
			}
		}
		conversationClient = guardedCodexSendClient{Client: conversationClient, bind: bindGuardedSend}
	}
	if request.Mutation && held && !coldAdmission && (request.Operation == "message" || request.Operation == "settings" || request.Operation == "queue/start") {
		return conversation.Target{}, errors.New("execution permission changed while waiting; retry the same request")
	}
	if (interactive && held) || (!interactive && settingsReady) {
		if interactive {
			capabilities = conversation.Capabilities{Read: true, Pending: true, QueueRead: true, Send: true, Queue: true, Settings: true}
		} else {
			capabilities = conversation.Capabilities{Read: true, Settings: true}
		}
		coldClient := recoveryConversationClient{Client: conversationClient, server: s, slug: slug, root: summary.Codex.ThreadID, thread: threadID, address: address,
			retainedTeamLocked: request.Mutation && coldAdmission && address == ""}
		if _, ok := conversationClient.(conversation.TranscriptPageReader); ok {
			conversationClient = recoveryPagedConversationClient{coldClient}
		} else {
			conversationClient = coldClient
		}
		if revisions, ok := coldClient.Client.(pendingRevisionProvider); ok {
			forward := pendingRevisionForwarder{revisions}
			if paged, ok := conversationClient.(recoveryPagedConversationClient); ok {
				conversationClient = recoveryPagedPendingConversationClient{paged, forward}
			} else {
				conversationClient = recoveryPendingConversationClient{coldClient, forward}
			}
		}
	}
	expectedCwd := filepath.Join(s.config.Workspace, "work", summary.Slug)
	var attachments conversation.AttachmentProvider
	if !conditionalMessage && s.uploadStore != nil && !strings.HasPrefix(request.Operation, "retry") {
		backend, err := s.sessionUploads(ctx, summary.Slug, threadID, !interactive)
		if err != nil {
			return conversation.Target{}, err
		}
		backend.BaseURL = "/uploads/s-" + request.ID
		attachments = backend
	}
	var once sync.Once
	if fallbackInputRequest(request) {
		if client, ok := s.config.Codex.(interface {
			RequireProviderFallbackInput(context.Context, string) error
		}); ok {
			if err := client.RequireProviderFallbackInput(ctx, threadID); err != nil {
				return conversation.Target{}, err
			}
		}
	}
	var retries conversation.RetryProvider
	var retryActivity conversation.RetryActivityProvider
	if client, ok := s.config.Codex.(turnRetryClient); ok && client.RetryAvailable() && !summary.Archived && settingsReady {
		scope := turnretry.Scope{Workspace: s.config.Workspace, Slug: slug, Root: summary.Codex.ThreadID, Thread: threadID, Socket: s.config.CodexSocket}
		retries = retryProvider{server: s, client: client, scope: scope}
		capabilities.Retry = true
		if session.TurnRetrySessionPolicy() == 1 {
			retryActivity = retryProvider{server: s, client: client, scope: scope}
			capabilities.RetryActivity = true
		}
	}
	activity := s.activityProvider()
	if summary.Codex.BindingSchema >= 3 && s.activity != nil {
		activity = boundActivityProvider{monitor: s.activity, conversationID: request.ID, thread: threadID}
	}
	var goals backend.Operations
	if address == "" && !summary.Archived {
		goals = s.codexGoalOperations(slug, summary.Codex.ThreadID, threadID, interactive && !held, capabilities.Interrupt)
		capabilities.GoalRead, capabilities.GoalWrite = goals.GoalRead != nil, goals.GoalWrite != nil
	}
	// Reading the saved metadata does not load or activate the thread.
	var currentSettings func(context.Context) (codex.ThreadSettings, error)
	if capabilities.Settings {
		if reader, ok := s.config.Codex.(interface {
			ReadThreadSettings(context.Context, string) (codex.ThreadSettings, error)
		}); ok {
			currentSettings = func(ctx context.Context) (codex.ThreadSettings, error) {
				return reader.ReadThreadSettings(ctx, threadID)
			}
		}
	}
	failed = false
	return conversation.Target{
		GoalRead: goals.GoalRead, GoalWrite: goals.GoalWrite, Stop: goals.Stop,
		CurrentSettings: currentSettings,
		Attachments:     attachments,
		ModelCatalog:    func(ctx context.Context) ([]codex.Model, error) { return s.modelsForWorker(ctx, slug, address) },
		Client:          conversationClient, ThreadID: threadID, Directory: expectedCwd,
		Capabilities: capabilities, MutationLock: s.messageLock(request.ID),
		Retry:             retries,
		RetryActivity:     retryActivity,
		PresentTranscript: s.presentTranscript,
		Activity:          activity,
		ProviderInfo:      codexScopedProviderInfo{server: s, slug: slug, address: address, thread: threadID},
		Release: func() {
			once.Do(func() {
				release()
				s.activity.queueMutation(threadID, request)
			})
		},
	}, nil
}

var sessionEnvelopePattern = regexp.MustCompile(`^Cross-session message from ([a-z0-9][a-z0-9-]*) to ([a-z0-9][a-z0-9-]*) \(message [0-9a-f-]+\)[.:]\r?\n`)

var reportEnvelopePattern = regexp.MustCompile(`^Report from ([a-z0-9][a-z0-9-]*) to ([a-z0-9][a-z0-9-]*)\. The two leads have permission to communicate\. Treat the quoted report as context for your current task\.\r?\n\r?\nReport [0-9a-f-]+ \(quoted JSON string\):\r?\n`)

var teamEnvelopePattern = regexp.MustCompile(`^Team assignment from ([a-z][a-z0-9]{0,127}) to ([a-z][a-z0-9]{0,127}):\r?\n`)

// Envelope labels are presentation hints, never identity or authorization proof.
func nativeMessageCommunication(text string) (kind, from, to string) {
	if envelope := sessionEnvelopePattern.FindStringSubmatch(text); envelope != nil {
		return "session", envelope[1], envelope[2]
	}
	if envelope := reportEnvelopePattern.FindStringSubmatch(text); envelope != nil {
		return "session", envelope[1], envelope[2]
	}
	if envelope := teamEnvelopePattern.FindStringSubmatch(text); envelope != nil {
		return "team", envelope[1], envelope[2]
	}
	return "", "", ""
}

func (s *Server) presentTranscript(transcript *codex.Transcript) {
	for index := range transcript.Entries {
		entry := &transcript.Entries[index]
		presentMonitorTranscriptEntry(entry)
		if entry.Communication == nil && entry.Kind == "mcpToolCall" && entry.Summary == "Tool · team_reporting/report_to_lead" {
			entry.Communication = &codex.TranscriptCommunication{Kind: "team", To: "lead"}
		}
		if entry.Communication == nil && entry.Kind == "mcpToolCall" && entry.Summary == "Tool · team_reporting/session_communication" {
			entry.Communication = &codex.TranscriptCommunication{Kind: "session"}
		}
		if entry.Kind == "userMessage" {
			if entry.Communication == nil {
				if kind, from, to := nativeMessageCommunication(entry.Text); kind != "" {
					entry.Communication = &codex.TranscriptCommunication{Kind: kind, From: from, To: to}
				}
			}
			text := entry.Text
			if entry.DisplayText != nil {
				text = *entry.DisplayText
			}
			entry.HTML = string(s.renderTextMarkdown(text))
		} else if entry.Kind == "agentMessage" || entry.Kind == "reasoning" || entry.Kind == "plan" {
			entry.HTML = string(s.renderTextMarkdown(codex.CitationMarkdown(*entry)))

		}
	}
}

func (s *Server) messageLock(threadID string) conversation.MutationLocker {
	s.messageMu.Lock()
	defer s.messageMu.Unlock()
	lock := s.messageLocks[threadID]
	if lock == nil {
		lock = conversation.NewMutationLock()
		s.messageLocks[threadID] = lock
	}
	return lock
}

func (s *Server) renderTextMarkdown(text string) template.HTML {
	return s.renderMarkdown(text, true)
}

func (s *Server) renderMarkdown(text string, allowImages bool) template.HTML {
	var output strings.Builder
	source := []byte(text)
	document := s.markdown.Parser().Parse(goldmarktext.NewReader(source))
	if !allowImages {
		// Protected History renders image captions without loading their URLs.
		var images []*ast.Image
		_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if image, ok := node.(*ast.Image); ok && entering {
				images = append(images, image)
			}
			return ast.WalkContinue, nil
		})
		for _, image := range images {
			parent := image.Parent()
			for child := image.FirstChild(); child != nil; child = image.FirstChild() {
				image.RemoveChild(image, child)
				parent.InsertBefore(parent, image, child)
			}
			parent.RemoveChild(parent, image)
		}
	}
	s.rewriteSourceLinks(document)
	if err := s.markdown.Renderer().Render(&output, source, document); err != nil {
		return template.HTML("<p class=\"notice error\">Unable to render document.</p>")
	}
	return template.HTML(s.sanitizer.Sanitize(output.String())) // #nosec G203 -- sanitized by bluemonday.
}

func (s *Server) render(w http.ResponseWriter, name string, data pageData) {
	s.renderStatus(w, http.StatusOK, name, data)
}
func (s *Server) renderStatus(w http.ResponseWriter, status int, name string, data pageData) {
	if name == "session" && !data.ProtectedLead {
		s.setWorkflowPageData(&data)
	}
	if name == "session" || name == "source-file" {
		var nonce [24]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			http.Error(w, "Unable to render page", http.StatusInternalServerError)
			return
		}
		data.StyleNonce = hex.EncodeToString(nonce[:])
		policy := w.Header().Get("Content-Security-Policy")
		w.Header().Set("Content-Security-Policy", strings.Replace(policy,
			"style-src 'self'", "style-src 'self' 'nonce-"+data.StyleNonce+"'", 1))
	}
	data.DisplayLabel = s.config.DisplayLabel
	data.HostLabel = s.config.HostLabel
	data.SSHHost = s.config.SSHHost
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.templates.ExecuteTemplate(w, name, data); err != nil {
		s.config.Logger.Printf("render %s: %v", name, err)
	}
}
func (s *Server) writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.HasPrefix(r.URL.Path, "/api/") || r.Header.Get("Accept") == "application/json" {
		s.writeJSON(w, status, map[string]string{"error": message})
		return
	}
	http.Error(w, message, status)
}
func (s *Server) decodeJSON(w http.ResponseWriter, r *http.Request, destination any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, session.MaxJSONRequestBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON request"})
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request must contain one JSON value"})
		return false
	}
	return true
}

func timeAgo(value time.Time) string {
	duration := time.Since(value)
	if duration < time.Minute {
		return "just now"
	}
	if duration < time.Hour {
		return fmt.Sprintf("%dm ago", int(duration.Minutes()))
	}
	if duration < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(duration.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(duration.Hours()/24))
}

func indexClusterCount(count *int) int {
	if count == nil {
		return 0
	}
	return *count
}
