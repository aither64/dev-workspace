package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

const snajpagentNewReceiptSchema = 6
const snajpagentForkReceiptSchema = 7
const snajpagentPlanReceiptSchema = 8
const snajpagentTeamNewReceiptSchema = 9
const snajpagentNewBackend = "snajpagent"

var snajpagentNativeID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var snajpagentWorkspaceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// snajpagentCreationReceipt is the immutable New acceptance record. Progress
// and native observations belong to the controller's operation records.
type snajpagentCreationReceipt struct {
	Schema                int                        `json:"schema"`
	Workspace             string                     `json:"workspace"`
	WorkspaceName         string                     `json:"workspaceName"`
	ReceiptID             string                     `json:"receiptId"`
	DeletionHistorySHA256 string                     `json:"deletionHistorySha256"`
	AcceptedAt            string                     `json:"acceptedAt"`
	Request               snajpagentNewRequest       `json:"request"`
	Snajpagent            snajpagentCreationIdentity `json:"snajpagent"`
}

type snajpagentNewRequest struct {
	Kind                        string                      `json:"kind"`
	Backend                     string                      `json:"backend"`
	Slug                        string                      `json:"slug"`
	PreparationID               string                      `json:"preparationId,omitempty"`
	PreparationDigest           string                      `json:"preparationDigest,omitempty"`
	Sensitive                   bool                        `json:"sensitive"`
	BrowserNotificationsEnabled *bool                       `json:"browserNotificationsEnabled,omitempty"`
	AutomaticGoal               bool                        `json:"automaticGoal"`
	HostProvider                string                      `json:"hostProvider,omitempty"`
	Profile                     providerconfig.ProfileID    `json:"profile"`
	Model                       string                      `json:"model"`
	Effort                      string                      `json:"effort"`
	InitialInput                snajpagentInitialInput      `json:"initialInput,omitzero"`
	Fork                        *snajpagentForkRequest      `json:"fork,omitempty"`
	WholeFork                   *snajpagentWholeForkRequest `json:"wholeFork,omitempty"`
	Plan                        *snajpagentPlanRequest      `json:"plan,omitempty"`
	Team                        *snajpagentNewTeam          `json:"team,omitempty"`
}

// snajpagentForkRequest freezes the exact admitted source and inherited seed.
// It contains no executable input. The private receipt is the only durable
// owner of the source text before the child verifies its inert seq2 pair.
type snajpagentForkRequest struct {
	SourceSlug                  string               `json:"sourceSlug"`
	SourceReceiptID             string               `json:"sourceReceiptId"`
	SourceDeletionHistorySHA256 string               `json:"sourceDeletionHistorySha256"`
	SourceSessionIncarnation    string               `json:"sourceSessionIncarnation"`
	SourceLeadIncarnation       string               `json:"sourceLeadIncarnation"`
	SourceConfigDigest          string               `json:"sourceConfigDigest"`
	SourceOwner                 ownerlaunch.Owner    `json:"sourceOwner"`
	SnapshotSHA256              string               `json:"snapshotSha256"`
	Seed                        ownerlaunch.ForkSeed `json:"seed"`
}

func (f snajpagentForkRequest) valid(destination string) bool {
	_, err := f.Seed.SHA256()
	return err == nil && session.ValidSlug(f.SourceSlug) && f.SourceSlug != destination &&
		messageDigestPattern.MatchString(f.SourceReceiptID) &&
		messageDigestPattern.MatchString(f.SourceDeletionHistorySHA256) &&
		messageDigestPattern.MatchString(f.SourceSessionIncarnation) &&
		messageDigestPattern.MatchString(f.SourceLeadIncarnation) &&
		messageDigestPattern.MatchString(f.SourceConfigDigest) &&
		f.SnapshotSHA256 == history.ForkSnapshotSHA256(f.Seed.User, f.Seed.Assistant) &&
		f.SourceOwner.SessionID == f.Seed.Source && snajpagentNativeID.MatchString(f.SourceOwner.InstanceID) &&
		f.SourceOwner.PID > 0 && f.SourceOwner.StartTicks != 0 &&
		queueClientMessageIDPattern.MatchString(f.SourceOwner.BootID)
}

// snajpagentPlanRequest freezes the approved source separately from the input
// bearing destination. The source may be gone when the destination reopens.
type snajpagentPlanRequest struct {
	SourceSlug                  string                      `json:"sourceSlug"`
	SourceReceiptID             string                      `json:"sourceReceiptId"`
	SourceReceiptSHA256         string                      `json:"sourceReceiptSha256"`
	SourceDeletionHistorySHA256 string                      `json:"sourceDeletionHistorySha256"`
	SourceSessionIncarnation    string                      `json:"sourceSessionIncarnation"`
	SourceLeadIncarnation       string                      `json:"sourceLeadIncarnation"`
	SourceOwner                 ownerlaunch.Owner           `json:"sourceOwner"`
	SourceSelection             snajpagentFrontierSelection `json:"sourceSelection"`
	SourceSensitive             bool                        `json:"sourceSensitive"`
	Selector                    string                      `json:"selector"`
	Watermark                   ownerlaunch.ForkWatermark   `json:"watermark"`
	TurnID                      string                      `json:"turnId"`
	ResponseID                  string                      `json:"responseId"`
	ItemID                      string                      `json:"itemId"`
	RowID                       string                      `json:"rowId"`
	Text                        string                      `json:"text"`
	TextSHA256                  string                      `json:"textSha256"`
}

func (p snajpagentPlanRequest) valid(destination string) bool {
	selection, owner, cut := p.SourceSelection, p.SourceOwner, p.Watermark
	return session.ValidSlug(p.SourceSlug) && p.SourceSlug != destination &&
		messageDigestPattern.MatchString(p.SourceReceiptID) && messageDigestPattern.MatchString(p.SourceReceiptSHA256) &&
		messageDigestPattern.MatchString(p.SourceDeletionHistorySHA256) &&
		messageDigestPattern.MatchString(p.SourceSessionIncarnation) && messageDigestPattern.MatchString(p.SourceLeadIncarnation) &&
		snajpagentNativeID.MatchString(owner.SessionID) && snajpagentNativeID.MatchString(owner.InstanceID) &&
		owner.PID > 0 && owner.StartTicks != 0 && queueClientMessageIDPattern.MatchString(owner.BootID) &&
		validSnajpagentFrontierSelection(selection) && validSnajpagentCreationSetting(selection.Provider, 63) &&
		validSnajpagentCreationSetting(selection.Model, 255) && validSnajpagentCreationSetting(selection.Effort, 63) &&
		messageDigestPattern.MatchString(p.Selector) && cut.Sequence > 0 && cut.Sequence <= math.MaxInt64 &&
		cut.End > 0 && cut.End <= math.MaxInt64 && messageDigestPattern.MatchString(cut.SHA256) &&
		snajpagentNativeID.MatchString(p.TurnID) && snajpagentNativeID.MatchString(p.ResponseID) &&
		snajpagentNativeID.MatchString(p.ItemID) && validCreationOpaqueID(p.RowID, 128) && strings.HasPrefix(p.RowID, p.ResponseID+"/") &&
		strings.TrimSpace(p.Text) != "" && validCreationRequestText(p.Text, session.MaxMessageBytes) && p.TextSHA256 == planDigest(p.Text)
}

type snajpagentCreationIdentity struct {
	BackendContract        int    `json:"backendContract"`
	SessionIncarnation     string `json:"sessionIncarnation"`
	LeadIncarnation        string `json:"leadIncarnation"`
	HostInstanceID         string `json:"hostInstanceId"`
	HostRequestID          string `json:"hostRequestId"`
	WorkerRequestID        string `json:"workerRequestId"`
	ConfigDigest           string `json:"configDigest"`
	GoalPolicyV1           bool   `json:"goalPolicyV1,omitempty"`
	IRCControlVersion      uint8  `json:"ircControlVersion,omitempty"`
	NativeTeamFallback     bool   `json:"nativeTeamFallback,omitempty"`
	NativeDirect           bool   `json:"nativeDirect,omitempty"`
	PrimaryDaybreak        bool   `json:"primaryDaybreak,omitempty"`
	FixedPrimarySelection  bool   `json:"fixedPrimarySelection,omitempty"`
	OriginalEffortFallback bool   `json:"originalEffortFallback,omitempty"`
	DaybreakPreset         string `json:"daybreakPreset,omitempty"`
}

func (identity snajpagentCreationIdentity) authBound() bool {
	return identity.NativeTeamFallback || identity.NativeDirect
}

func (identity snajpagentCreationIdentity) matchesProvider(worker supervisor.WorkerRequest) bool {
	return identity.NativeTeamFallback == worker.NativeTeamFallback &&
		identity.NativeDirect == worker.NativeDirect && identity.PrimaryDaybreak == worker.PrimaryDaybreak
}

type snajpagentInitialInput struct {
	BrowserID          string   `json:"browserId"`
	OperationID        string   `json:"operationId"`
	Text               string   `json:"text"`
	AttachmentIDs      []string `json:"attachmentIds"`
	PayloadDigest      string   `json:"payloadDigest"`
	WireSHA256         string   `json:"wireSha256"`
	PrivateInputSHA256 string   `json:"privateInputSha256,omitempty"`
}

func (i snajpagentInitialInput) IsZero() bool {
	return i.BrowserID == "" && i.OperationID == "" && i.Text == "" && len(i.AttachmentIDs) == 0 &&
		i.PayloadDigest == "" && i.WireSHA256 == "" && i.PrivateInputSHA256 == ""
}

func (i snajpagentInitialInput) digest() string {
	return preparationDigest(struct {
		Version       int      `json:"version"`
		Text          string   `json:"text"`
		AttachmentIDs []string `json:"attachmentIds"`
	}{1, i.Text, i.AttachmentIDs})
}

func (i snajpagentInitialInput) valid() bool {
	if !queueClientMessageIDPattern.MatchString(i.BrowserID) || !snajpagentNativeID.MatchString(i.OperationID) ||
		(i.Text != "" && !validCreationRequestText(i.Text, session.MaxMessageBytes)) || normalizedCreationGoal(i.Text) != i.Text ||
		i.AttachmentIDs == nil || len(i.AttachmentIDs) > 100 || (i.Text == "" && len(i.AttachmentIDs) == 0) ||
		i.PayloadDigest != i.digest() || !messageDigestPattern.MatchString(i.WireSHA256) ||
		i.PrivateInputSHA256 != "" && (len(i.AttachmentIDs) == 0 || !messageDigestPattern.MatchString(i.PrivateInputSHA256)) {
		return false
	}
	seen := make(map[string]bool, len(i.AttachmentIDs))
	for _, id := range i.AttachmentIDs {
		if !queueClientMessageIDPattern.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func validSnajpagentCreationSetting(value string, limit int) bool {
	return validCreationOpaqueID(value, limit) && strings.TrimSpace(value) == value &&
		!strings.ContainsAny(value, `"'`) && !strings.ContainsFunc(value, unicode.IsControl) && value != "default"
}

func (r snajpagentCreationReceipt) validate(workspaceName, workspace, slug string) error {
	request, identity := r.Request, r.Snajpagent
	wholeFork := r.Schema == snajpagentWholeForkReceiptSchema
	if wholeFork != (request.WholeFork != nil) ||
		(!wholeFork && r.Schema != snajpagentNewReceiptSchema && r.Schema != snajpagentForkReceiptSchema && r.Schema != snajpagentPlanReceiptSchema && r.Schema != snajpagentTeamNewReceiptSchema) ||
		request.Backend != snajpagentNewBackend || identity.BackendContract != 1 {
		return agentbackend.ErrUnsupportedBinding
	}
	if r.Workspace != workspace || !validCreationOpaqueID(r.Workspace, 4096) ||
		!filepath.IsAbs(r.Workspace) || filepath.Clean(r.Workspace) != r.Workspace ||
		r.WorkspaceName != workspaceName || !snajpagentWorkspaceName.MatchString(r.WorkspaceName) ||
		request.Slug != slug || len(request.Slug) > 256 || !session.ValidSlug(request.Slug) ||
		!messageDigestPattern.MatchString(r.ReceiptID) || !messageDigestPattern.MatchString(r.DeletionHistorySHA256) {
		return errors.New("invalid snajpagent request identity")
	}
	if _, err := time.Parse(time.RFC3339Nano, r.AcceptedAt); err != nil {
		return errors.New("invalid snajpagent New acceptance time")
	}
	if !messageDigestPattern.MatchString(identity.SessionIncarnation) || !messageDigestPattern.MatchString(identity.LeadIncarnation) ||
		!queueClientMessageIDPattern.MatchString(identity.HostInstanceID) || !queueClientMessageIDPattern.MatchString(identity.HostRequestID) ||
		!queueClientMessageIDPattern.MatchString(identity.WorkerRequestID) || !messageDigestPattern.MatchString(identity.ConfigDigest) {
		return errors.New("invalid snajpagent New launch identity")
	}
	if identity.IRCControlVersion > 2 || wholeFork && identity.IRCControlVersion == 1 && !identity.NativeDirect ||
		identity.IRCControlVersion != 0 && (request.Fork != nil || request.Profile != providerconfig.Gateway && !identity.NativeDirect) {
		return errors.New("invalid snajpagent IRC launch identity")
	}
	if (request.Profile != providerconfig.Subscription && request.Profile != providerconfig.Gateway) ||
		(request.HostProvider != "" && !codexproviders.ValidID(request.HostProvider)) ||
		!validSnajpagentCreationSetting(request.Model, 255) || request.Model == "none" || strings.HasPrefix(request.Model, "gpt-daybreak-") ||
		!validSnajpagentCreationSetting(request.Effort, 63) {
		return errors.New("invalid snajpagent New provider selection")
	}
	if identity.DaybreakPreset != "" && (!teamruntime.ValidDirectPreset(identity.DaybreakPreset) || !identity.PrimaryDaybreak) ||
		identity.OriginalEffortFallback && (identity.NativeDirect || request.Profile != providerconfig.Gateway ||
			request.Kind != "new" && !wholeFork || request.Plan != nil || request.Fork != nil || request.Team != nil && !identity.NativeTeamFallback) ||
		identity.PrimaryDaybreak && !identity.NativeDirect ||
		identity.NativeDirect && (identity.NativeTeamFallback || request.Profile != providerconfig.Subscription ||
			request.HostProvider != "openai" || request.Kind != "new" && !wholeFork || request.Plan != nil || request.Fork != nil || identity.IRCControlVersion == 0) {
		return errors.New("invalid direct subscription launch identity")
	}
	if request.AutomaticGoal && !identity.GoalPolicyV1 {
		return errors.New("automatic goal policy requires a qualified managed owner")
	}
	if !wholeFork && (request.Team != nil) != (r.Schema == snajpagentTeamNewReceiptSchema) ||
		(identity.IRCControlVersion == 2) != (request.Team != nil) ||
		identity.NativeTeamFallback && request.Team == nil ||
		identity.FixedPrimarySelection && (request.Team == nil || !identity.authBound()) ||
		request.Team != nil && (request.Profile == providerconfig.Subscription) != identity.NativeDirect {
		return errors.New("invalid managed New team variant")
	}
	if request.Team != nil && !request.Team.valid(request) {
		return errors.New("invalid managed New team reservation")
	}
	switch {
	case r.hasInitialInput():
		if !validPreparationID(request.PreparationID) || !messageDigestPattern.MatchString(request.PreparationDigest) ||
			!request.InitialInput.valid() {
			return errors.New("invalid snajpagent New initial input")
		}
		if plan := request.Plan; plan != nil {
			input := request.InitialInput
			if request.Profile != providerconfig.Gateway || !plan.valid(slug) || plan.SourceSensitive && !request.Sensitive ||
				len(input.AttachmentIDs) != 0 || input.Text != planCreationGoal(plan.SourceSlug, plan.Text) || input.WireSHA256 != planDigest(input.Text) {
				return errors.New("invalid snajpagent approved plan")
			}
		}
	case r.Schema == snajpagentForkReceiptSchema && request.Kind == "fork" && request.Fork != nil && request.Plan == nil:
		if request.PreparationID != "" || request.PreparationDigest != "" ||
			!request.InitialInput.IsZero() || request.AutomaticGoal || !request.Fork.valid(request.Slug) ||
			request.Fork.Seed.Goals != "" && !identity.GoalPolicyV1 {
			return errors.New("invalid snajpagent Fork source")
		}
	case wholeFork && request.Kind == "fork" && request.Fork == nil && request.Plan == nil:
		if request.PreparationID != "" || request.PreparationDigest != "" || !request.InitialInput.IsZero() ||
			!request.WholeFork.valid(request, identity) {
			return errors.New("invalid snajpagent whole-session Fork source")
		}
	default:
		return errors.New("invalid snajpagent request kind")
	}
	return nil
}

func (r snajpagentCreationReceipt) hasInitialInput() bool {
	return r.Request.Fork == nil && ((r.Schema == snajpagentNewReceiptSchema || r.Schema == snajpagentTeamNewReceiptSchema) && r.Request.Kind == "new" && r.Request.Plan == nil ||
		r.Schema == snajpagentPlanReceiptSchema && r.Request.Kind == "plan" && r.Request.Plan != nil)
}

func (request snajpagentNewRequest) preparedProvider() string {
	if request.HostProvider != "" {
		return request.HostProvider
	}
	return string(request.Profile)
}

func (r snajpagentCreationReceipt) encode() ([]byte, error) {
	if err := r.validate(r.WorkspaceName, r.Workspace, r.Request.Slug); err != nil {
		return nil, err
	}
	data, err := json.Marshal(r)
	if err == nil && r.Schema == snajpagentWholeForkReceiptSchema && len(data) > maxCreationReceiptBytes {
		return nil, errors.New("snajpagent whole-session Fork exceeds the creation receipt limit")
	}
	return data, err
}

// The accepted record is compared with the caller's independent workspace and
// destination. The legacy receipt store keeps refusing this schema until
// the explicit snajpagent creation and recovery owners are wired.
func decodeSnajpagentCreationReceipt(data []byte, workspaceName, workspace, slug string) (snajpagentCreationReceipt, error) {
	var receipt snajpagentCreationReceipt
	if len(data) == 0 || len(data) > maxCreationReceiptBytes || !utf8.Valid(data) {
		return receipt, errors.New("invalid snajpagent New receipt size or encoding")
	}
	if err := rejectDuplicateCreationJSONKeys(data); err != nil {
		return receipt, err
	}
	raw, err := snajpagentReceiptFields(data, []string{"schema", "workspace", "workspaceName", "receiptId", "deletionHistorySha256", "acceptedAt", "request", "snajpagent"})
	if err != nil {
		return receipt, err
	}
	request, err := snajpagentReceiptFields(raw["request"], []string{
		"kind", "backend", "slug", "sensitive", "automaticGoal", "profile", "model", "effort",
	}, "browserNotificationsEnabled", "hostProvider", "preparationId", "preparationDigest", "initialInput", "fork", "wholeFork", "plan", "team")
	if err != nil {
		return receipt, err
	}
	identity, err := snajpagentReceiptFields(raw["snajpagent"], []string{
		"backendContract", "sessionIncarnation", "leadIncarnation", "hostInstanceId", "hostRequestId", "workerRequestId", "configDigest",
	}, "goalPolicyV1", "ircControlVersion", "nativeTeamFallback", "nativeDirect", "primaryDaybreak", "originalEffortFallback", "daybreakPreset", "fixedPrimarySelection")
	if err != nil {
		return receipt, err
	}
	if v, present := identity["goalPolicyV1"]; present && string(v) != "true" {
		return receipt, errors.New("invalid snajpagent goal policy launch marker")
	}
	for _, key := range []string{"nativeTeamFallback", "nativeDirect", "primaryDaybreak", "originalEffortFallback", "fixedPrimarySelection"} {
		if v, present := identity[key]; present && string(v) != "true" {
			return receipt, errors.New("invalid native provider launch flag")
		}
	}
	if v, present := identity["daybreakPreset"]; present {
		var marker string
		if json.Unmarshal(v, &marker) != nil || !teamruntime.ValidDirectPreset(marker) || string(v) != `"`+marker+`"` {
			return receipt, errors.New("invalid Daybreak starting preset")
		}
	}
	if v, present := identity["ircControlVersion"]; present && string(v) != "1" && string(v) != "2" {
		return receipt, errors.New("invalid snajpagent IRC launch marker")
	}
	if data, present := request["team"]; present {
		if _, err := snajpagentReceiptFields(data, []string{"preset", "addIds", "leadContextSha256"}); err != nil {
			return receipt, err
		}
	}
	var kind string
	if err := json.Unmarshal(request["kind"], &kind); err != nil {
		return receipt, err
	}
	switch kind {
	case "new", "plan":
		for _, key := range []string{"preparationId", "preparationDigest", "initialInput"} {
			if _, present := request[key]; !present {
				return receipt, fmt.Errorf("snajpagent New receipt lacks %q", key)
			}
		}
		if _, present := request["fork"]; present {
			return receipt, errors.New("snajpagent New receipt contains Fork state")
		}
		if _, err := snajpagentReceiptFields(request["initialInput"], []string{"browserId", "operationId", "text", "attachmentIds", "payloadDigest", "wireSha256"}, "privateInputSha256"); err != nil {
			return receipt, err
		}
		if kind == "plan" {
			plan, err := snajpagentReceiptFields(request["plan"], []string{
				"sourceSlug", "sourceReceiptId", "sourceReceiptSha256", "sourceDeletionHistorySha256",
				"sourceSessionIncarnation", "sourceLeadIncarnation", "sourceOwner", "sourceSelection", "sourceSensitive",
				"selector", "watermark", "turnId", "responseId", "itemId", "rowId", "text", "textSha256",
			})
			if err != nil {
				return receipt, err
			}
			if _, err := snajpagentReceiptFields(plan["sourceOwner"], []string{"SessionID", "InstanceID", "PID", "StartTicks", "BootID"}); err != nil {
				return receipt, err
			}
			if _, err := snajpagentReceiptFields(plan["sourceSelection"], []string{
				"HostProvider", "Provider", "Model", "Effort", "ConfigDigest", "AuthorityRevision", "CatalogRevision", "Selectable",
			}); err != nil {
				return receipt, err
			}
			if _, err := snajpagentReceiptFields(plan["watermark"], []string{"seq", "end", "sha256"}); err != nil {
				return receipt, err
			}
		}
	case "fork":
		for _, key := range []string{"preparationId", "preparationDigest", "initialInput"} {
			if _, present := request[key]; present {
				return receipt, fmt.Errorf("snajpagent Fork receipt contains %q", key)
			}
		}
		if whole, present := request["wholeFork"]; present {
			if _, err := snajpagentReceiptFields(whole, []string{
				"sourceSlug", "sourceReceiptId", "sourceReceiptSha256", "sourceDeletionHistorySha256", "sourceSessionIncarnation",
				"sourceBindingRevision", "sourceBindingSha256", "sourceApp", "sourceSensitive", "destinationApp", "roles",
			}, "sourceRosterSha256"); err != nil {
				return receipt, err
			}
			var fork snajpagentWholeForkRequest
			if err := decodeCreationJSON(whole, &fork); err != nil {
				return receipt, err
			}
			break
		}
		fork, err := snajpagentReceiptFields(request["fork"], []string{
			"sourceSlug", "sourceReceiptId", "sourceDeletionHistorySha256", "sourceSessionIncarnation",
			"sourceLeadIncarnation", "sourceConfigDigest", "sourceOwner", "snapshotSha256", "seed",
		})
		if err != nil {
			return receipt, err
		}
		if _, err := snajpagentReceiptFields(fork["sourceOwner"], []string{"SessionID", "InstanceID", "PID", "StartTicks", "BootID"}); err != nil {
			return receipt, err
		}
		seed, err := snajpagentReceiptFields(fork["seed"], []string{"child", "source", "watermark", "operation", "user", "assistant"}, "goal_set_revision", "goals")
		if err != nil {
			return receipt, err
		}
		_, hasRevision := seed["goal_set_revision"]
		_, hasGoals := seed["goals"]
		if hasRevision != hasGoals {
			return receipt, errors.New("incomplete snajpagent Fork goal seed")
		}
		if _, err := snajpagentReceiptFields(seed["watermark"], []string{"seq", "end", "sha256"}); err != nil {
			return receipt, err
		}
	default:
		return receipt, errors.New("invalid snajpagent receipt kind")
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		return snajpagentCreationReceipt{}, err
	}
	if team, present := request["team"]; present {
		if err := decodeCreationJSON(team, &receipt.Request.Team); err != nil {
			return snajpagentCreationReceipt{}, err
		}
	}
	if _, present := request["hostProvider"]; present && receipt.Request.HostProvider == "" {
		return snajpagentCreationReceipt{}, errors.New("empty snajpagent host provider")
	}
	if err := receipt.validate(workspaceName, workspace, slug); err != nil {
		return snajpagentCreationReceipt{}, err
	}
	return receipt, nil
}

// Distinguish an exact child miss from an unavailable directory.
var errSnajpagentReceiptSlotMissing = errors.New("snajpagent receipt slot missing")

func (s *Server) readSnajpagentCreationReceipt(slug string) (snajpagentCreationReceipt, []byte, error) {
	if !session.ValidSlug(slug) {
		return snajpagentCreationReceipt{}, nil, errors.New("invalid snajpagent New receipt slug")
	}
	directory, err := os.OpenFile(s.creationDirectory(), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return snajpagentCreationReceipt{}, nil, err
	}
	defer directory.Close()
	receipt, raw, err := readSnajpagentCreationReceiptAt(directory, s.config.WorkspaceName, s.config.Workspace, slug)
	if errors.Is(err, errSnajpagentReceiptSlotMissing) {
		err = &os.PathError{Op: "open", Path: s.creationPath(slug), Err: unix.ENOENT}
	}
	return receipt, raw, err
}

func readSnajpagentCreationReceiptAt(directory *os.File, workspaceName, workspace, slug string) (snajpagentCreationReceipt, []byte, error) {
	var receipt snajpagentCreationReceipt
	if !session.ValidSlug(slug) {
		return receipt, nil, errors.New("invalid snajpagent New receipt slug")
	}
	info, err := directory.Stat()
	if err != nil {
		return receipt, nil, err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != uint32(os.Geteuid()) || !info.IsDir() || info.Mode().Perm() != 0700 {
		return receipt, nil, errors.New("preparation directory must be private")
	}
	name := slug + ".json"
	fd, err := unix.Openat(int(directory.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = errSnajpagentReceiptSlotMissing
		}
		return receipt, nil, &os.PathError{Op: "open", Path: filepath.Join(directory.Name(), name), Err: err}
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return receipt, nil, err
	}
	stat, owned = info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() ||
		info.Mode().Perm() != 0600 || info.Size() > maxCreationReceiptBytes {
		return receipt, nil, errors.New("snajpagent New receipt must be bounded and private")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxCreationReceiptBytes+1))
	if err != nil {
		return receipt, nil, err
	}
	receipt, err = decodeSnajpagentCreationReceipt(data, workspaceName, workspace, slug)
	return receipt, data, err
}

func snajpagentReceiptFields(data json.RawMessage, required []string, optional ...string) (map[string]json.RawMessage, error) {
	object, err := rawCreationObject(data)
	if err != nil {
		return nil, err
	}
	for _, field := range required {
		if _, ok := object[field]; !ok {
			return nil, fmt.Errorf("snajpagent New receipt lacks %q", field)
		}
	}
	for key := range object {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) {
			return nil, fmt.Errorf("unknown snajpagent New receipt field %q", key)
		}
	}
	if err := rejectCreationNulls(object, required...); err != nil {
		return nil, err
	}
	return object, rejectCreationNulls(object, optional...)
}

func (r snajpagentCreationReceipt) sameRequest(other snajpagentCreationReceipt) bool {
	// AcceptedAt is presentation metadata. Every admitted identity and
	// preference must still match, including optional-field presence.
	r.AcceptedAt, other.AcceptedAt = "", ""
	return reflect.DeepEqual(r, other)
}

func (r snajpagentCreationReceipt) operationID() string {
	if r.Request.Fork != nil {
		return r.Request.Fork.Seed.Operation
	}
	if f := r.Request.WholeFork; f != nil && len(f.Roles) != 0 {
		return f.Roles[0].Ref.Operation
	}
	return r.Request.InitialInput.OperationID
}

func (r snajpagentCreationReceipt) managedCommitment() (string, error) {
	if r.Request.Fork != nil {
		return r.Request.Fork.Seed.SHA256()
	}
	if f := r.Request.WholeFork; f != nil && len(f.Roles) != 0 && f.Roles[0].Ref.Valid() {
		return f.Roles[0].Ref.SHA256, nil
	}
	if !r.Request.InitialInput.valid() {
		return "", sessionlaunch.ErrConflict
	}
	input := r.Request.InitialInput
	return planDigest(input.OperationID + input.WireSHA256 + input.PrivateInputSHA256), nil
}

type snajpagentInitialInputObservation struct {
	Target        agentbackend.ExecutionHandle
	BrowserID     string
	OperationID   string
	PayloadDigest string
	WireSHA256    string
}

// matchesInitialInput compares an observed input with the original accepted
// operation, the retained lead and the independently proved current owner.
// The caller still verifies the actual native admission and its disposition.
func (r snajpagentCreationReceipt) matchesInitialInput(binding session.BackendBinding, target agentbackend.ExecutionHandle, observed snajpagentInitialInputObservation) bool {
	if !r.hasInitialInput() {
		return false
	}
	identity, input := r.Snajpagent, r.Request.InitialInput
	if binding.Schema != 1 || binding.Backend != snajpagentNewBackend || binding.BackendContract != identity.BackendContract ||
		binding.Workspace != r.Workspace || binding.Slug != r.Request.Slug || binding.SessionIncarnation != identity.SessionIncarnation ||
		binding.CreationReceiptID != r.ReceiptID || len(binding.Conversations) != 1 {
		return false
	}
	// Revision 2 retains the proved lead while the session and slot are
	// creating. Revision 3 publishes that same lead after input admission.
	if !((binding.Revision == 2 && binding.State == "creating") || (binding.Revision == 3 && binding.State == "ready")) {
		return false
	}
	lead := binding.Conversations[0]
	if lead.Address != "lead" || lead.Incarnation != identity.LeadIncarnation || lead.State != binding.State ||
		!snajpagentNativeID.MatchString(lead.NativeID) || !snajpagentNativeID.MatchString(target.Generation) {
		return false
	}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: r.Workspace, Slug: r.Request.Slug, Incarnation: identity.SessionIncarnation},
		Backend: snajpagentNewBackend, Member: "lead", Incarnation: lead.Incarnation, NativeID: lead.NativeID,
	}
	return target.Conversation == ref &&
		observed == (snajpagentInitialInputObservation{Target: target, BrowserID: input.BrowserID,
			OperationID: input.OperationID, PayloadDigest: input.PayloadDigest, WireSHA256: input.WireSHA256})
}
