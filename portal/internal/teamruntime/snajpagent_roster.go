package teamruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const snajpagentRosterSchema = 6

var snajpagentNativeID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var errSnajpagentRosterConflict = errors.New("managed Team roster conflicts with its retained authority")

// SnajpagentRoster uses the shared Team slot. The original New receipt and
// lead are immutable. Each member has one Add and at most one Ready event.
type SnajpagentRoster struct {
	Schema             int                      `json:"schema"`
	Backend            agentbackend.Kind        `json:"backend"`
	BackendContract    int                      `json:"backendContract"`
	Workspace          string                   `json:"workspace"`
	Slug               string                   `json:"slug"`
	RootCreationID     string                   `json:"rootCreationId"`
	SessionIncarnation string                   `json:"sessionIncarnation"`
	LeadIncarnation    string                   `json:"leadIncarnation"`
	Revision           uint64                   `json:"revision"`
	Members            []SnajpagentRosterMember `json:"members"`
	IRC                *SnajpagentIRCGrant      `json:"irc,omitempty"`
	RoomIRC            *SnajpagentIRCRoom       `json:"roomIrc,omitempty"`
}

func NewSnajpagentRoster(original session.BackendBinding) SnajpagentRoster {
	return SnajpagentRoster{Schema: snajpagentRosterSchema, Backend: original.Backend, BackendContract: original.BackendContract,
		Workspace: original.Workspace, Slug: original.Slug, RootCreationID: original.CreationReceiptID,
		SessionIncarnation: original.SessionIncarnation, LeadIncarnation: original.Conversations[0].Incarnation}
}

// BeforeLastAdd can recover one roster-first publication by its exact Add.
// The caller must still verify the predecessor binding and current grant.
func (r SnajpagentRoster) BeforeLastAdd(addID string) (*SnajpagentRoster, bool) {
	if r.Validate() != nil {
		return nil, false
	}
	last := r.Members[len(r.Members)-1]
	if last.Ready != nil || last.PriorRosterRevision+1 != r.Revision || last.AddID != addID {
		return nil, false
	}
	if last.PriorRosterRevision == 0 {
		return nil, true
	}
	r.Members = r.Members[:len(r.Members)-1]
	r.Revision = last.PriorRosterRevision
	return &r, r.Validate() == nil
}

// BeforeRoomPublication lets the protected Team page show the committed
// prefix when an append stopped between roster and binding publication.
// The caller must verify this projection against the full saved binding.
func (r SnajpagentRoster) BeforeRoomPublication(bindingRevision uint64) (*SnajpagentRoster, bool) {
	if r.RoomIRC == nil || r.RoomIRC.State != "enabled" || len(r.Members) < 2 || r.Revision+2 != bindingRevision {
		return nil, false
	}
	last := r.Members[len(r.Members)-1]
	if last.Ready == nil {
		return r.BeforeLastAdd(last.AddID)
	}
	return r.BeforeLastPeerReady(last.Selection.Address, last.AddID)
}

// BeforeLastReady recovers the exact member/assignment that owns a partial
// publication. Its caller still verifies the committed delivery record.
func (r SnajpagentRoster) BeforeLastReady(address, messageID string) (*SnajpagentRoster, bool) {
	return r.beforeLastReady(address, messageID, false)
}

// BeforeLastPeerReady admits only the exact Add that owns a partial startup Ready.
func (r SnajpagentRoster) BeforeLastPeerReady(address, addID string) (*SnajpagentRoster, bool) {
	return r.beforeLastReady(address, addID, true)
}

func (r SnajpagentRoster) beforeLastReady(address, id string, peer bool) (*SnajpagentRoster, bool) {
	if r.Validate() != nil {
		return nil, false
	}
	for i, member := range r.Members {
		if member.Selection.Address == address && member.Ready != nil &&
			(!peer && member.Ready.Startup == nil && member.Ready.MessageID == id ||
				peer && member.Ready.Startup != nil && member.AddID == id) && member.Ready.RosterRevision == r.Revision {
			r.Members = append([]SnajpagentRosterMember(nil), r.Members...)
			r.Members[i].Ready = nil
			if r.RoomIRC != nil {
				if !peer || i != len(r.Members)-1 || r.RoomIRC.State != "enabled" {
					return nil, false
				}
				room := *r.RoomIRC
				room.Owners = room.Owners[:len(room.Owners)-1]
				room.RosterRevision = member.PriorRosterRevision
				r.RoomIRC = &room
			}
			r.Revision--
			return &r, r.Validate() == nil
		}
	}
	return nil, false
}

type SnajpagentRosterMember struct {
	Selection            MemberSpec             `json:"selection"`
	Index                uint64                 `json:"index"`
	AddID                string                 `json:"addId"`
	Incarnation          string                 `json:"incarnation"`
	AddedAt              time.Time              `json:"addedAt"`
	PriorRosterRevision  uint64                 `json:"priorRosterRevision"`
	PriorBindingRevision uint64                 `json:"priorBindingRevision"`
	GrantDigest          string                 `json:"grantDigest"`
	CatalogDigest        string                 `json:"catalogDigest"`
	PackageRoot          string                 `json:"packageRoot"`
	ExecutionAccess      string                 `json:"executionAccess"`
	ToolPolicyDigest     string                 `json:"toolPolicyDigest,omitempty"`
	HostContextSHA256    string                 `json:"hostContextSha256,omitempty"`
	ConfigDigest         string                 `json:"configDigest"`
	Ready                *SnajpagentRosterReady `json:"ready,omitempty"`
}

type SnajpagentRosterReady struct {
	RosterRevision  uint64                     `json:"rosterRevision"`
	BindingRevision uint64                     `json:"bindingRevision"`
	MessageID       string                     `json:"messageId,omitempty"`
	InputID         string                     `json:"inputId,omitempty"`
	Startup         *sessionview.StartupAnchor `json:"startup,omitempty"`
	SessionID       string                     `json:"sessionId"`
	InstanceID      string                     `json:"instanceId"`
}

func (r SnajpagentRoster) Scope() agentbackend.SessionRef {
	return agentbackend.SessionRef{Workspace: r.Workspace, Slug: r.Slug, Incarnation: r.SessionIncarnation}
}

func (r SnajpagentRoster) Validate() error {
	if r.Schema != snajpagentRosterSchema || r.Backend != "snajpagent" || r.BackendContract != 1 ||
		!filepath.IsAbs(r.Workspace) || filepath.Clean(r.Workspace) != r.Workspace || !session.ValidSlug(r.Slug) ||
		!digestPattern.MatchString(r.RootCreationID) || !digestPattern.MatchString(r.SessionIncarnation) ||
		!digestPattern.MatchString(r.LeadIncarnation) || len(r.Members) == 0 ||
		r.Revision < uint64(len(r.Members)) || r.Revision > 2*uint64(len(r.Members)) {
		return errSnajpagentRosterConflict
	}
	revisions := make([]bool, r.Revision+1)
	addresses, adds := map[string]bool{"lead": true}, map[string]bool{}
	incarnations := map[string]bool{r.LeadIncarnation: true}
	nativeSessions, nativeInstances := map[string]bool{}, map[string]bool{}
	var lastAdd uint64
	for _, m := range r.Members {
		role := m.Selection
		if role.Address != fmt.Sprintf("%s%d", role.Role, m.Index) || addresses[role.Address] ||
			!projectUUIDPattern.MatchString(m.AddID) || adds[m.AddID] || !digestPattern.MatchString(m.Incarnation) ||
			incarnations[m.Incarnation] || m.AddedAt.IsZero() || role.Model == "" || role.Effort == "" ||
			validateMemberPolicy(role.Role, role.Behavior, role.Purpose, role.Instructions, role.Access) != nil ||
			!digestPattern.MatchString(m.GrantDigest) || !digestPattern.MatchString(m.CatalogDigest) ||
			!m.validLaunchPolicy() || !digestPattern.MatchString(m.ConfigDigest) ||
			!filepath.IsAbs(m.PackageRoot) || filepath.Clean(m.PackageRoot) != m.PackageRoot ||
			(m.ExecutionAccess != "read_only" && m.ExecutionAccess != "workspace_write" && m.ExecutionAccess != "full_access") ||
			m.PriorRosterRevision >= r.Revision || m.PriorBindingRevision != m.PriorRosterRevision+3 {
			return errSnajpagentRosterConflict
		}
		add := m.PriorRosterRevision + 1
		if add <= lastAdd || revisions[add] {
			return errSnajpagentRosterConflict
		}
		lastAdd, revisions[add] = add, true
		addresses[role.Address], adds[m.AddID], incarnations[m.Incarnation] = true, true, true
		if ready := m.Ready; ready != nil {
			n := ready.RosterRevision
			if n <= add || n > r.Revision || revisions[n] || ready.BindingRevision != n+3 ||
				!m.validReadyOrigin() ||
				!snajpagentNativeID.MatchString(ready.SessionID) || !snajpagentNativeID.MatchString(ready.InstanceID) ||
				nativeSessions[ready.SessionID] || nativeInstances[ready.InstanceID] {
				return errSnajpagentRosterConflict
			}
			revisions[n], nativeSessions[ready.SessionID], nativeInstances[ready.InstanceID] = true, true, true
		}
	}
	// Each Add and Ready accounts for one distinct publication revision. A
	// missing row cannot be filled with a synthetic member or inferred Ready.
	for _, present := range revisions[1:] {
		if !present {
			return errSnajpagentRosterConflict
		}
	}
	if r.IRC != nil && !r.IRC.valid(r) {
		return errSnajpagentRosterConflict
	}
	if r.RoomIRC != nil && (r.IRC != nil || !r.RoomIRC.valid(r)) {
		return errSnajpagentRosterConflict
	}
	return nil
}

func (m SnajpagentRosterMember) validLaunchPolicy() bool {
	if m.HostContextSHA256 != "" {
		return m.ToolPolicyDigest == "" && digestPattern.MatchString(m.HostContextSHA256)
	}
	return digestPattern.MatchString(m.ToolPolicyDigest)
}

func (m SnajpagentRosterMember) validReadyOrigin() bool {
	r := m.Ready
	if m.HostContextSHA256 != "" {
		return r.MessageID == "" && r.InputID == "" && r.Startup != nil &&
			r.Startup.Valid() && r.Startup.ContextSHA256 == m.HostContextSHA256
	}
	return r.Startup == nil && messageIDPattern.MatchString(r.MessageID) && snajpagentNativeID.MatchString(r.InputID)
}

// VerifyBinding joins the full binding to the original r3 lead and ordered
// Add/Ready proof. The caller separately admits the retained roster and lead.
func (r SnajpagentRoster) VerifyBinding(original, current session.BackendBinding) error {
	projected, err := r.binding(original)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(projected, current) {
		return errSnajpagentRosterConflict
	}
	return nil
}

func (r SnajpagentRoster) binding(original session.BackendBinding) (session.BackendBinding, error) {
	if err := r.Validate(); err != nil {
		return session.BackendBinding{}, err
	}
	if original.Revision != 3 || original.State != "ready" || len(original.Conversations) != 1 ||
		original.Conversations[0].Address != "lead" || original.Conversations[0].State != "ready" ||
		original.Conversations[0].Incarnation != r.LeadIncarnation || !snajpagentNativeID.MatchString(original.Conversations[0].NativeID) ||
		original.Backend != r.Backend || original.BackendContract != r.BackendContract ||
		original.CreationReceiptID != r.RootCreationID || original.Workspace != r.Workspace || original.Slug != r.Slug ||
		original.SessionIncarnation != r.SessionIncarnation {
		return session.BackendBinding{}, errSnajpagentRosterConflict
	}
	expected := original
	expected.Revision = r.Revision + original.Revision
	expected.Conversations = make([]session.BackendConversation, 1, len(r.Members)+1)
	expected.Conversations[0] = original.Conversations[0]
	for _, m := range r.Members {
		row := session.BackendConversation{Address: m.Selection.Address, Incarnation: m.Incarnation, State: "creating"}
		if m.Ready != nil {
			if m.Ready.SessionID == original.Conversations[0].NativeID {
				return session.BackendBinding{}, errSnajpagentRosterConflict
			}
			row.State, row.NativeID = "ready", m.Ready.SessionID
		}
		expected.Conversations = append(expected.Conversations, row)
	}
	return expected, nil
}

func (s *Store) LoadSnajpagent(slug string) (SnajpagentRoster, error) {
	var r SnajpagentRoster
	if !session.ValidSlug(slug) {
		return r, errSnajpagentRosterConflict
	}
	if err := monitoroperation.ReadPiRecord(s.path(slug), &r, maxRosterBytes); err != nil {
		return SnajpagentRoster{}, err
	}
	if err := r.Validate(); err != nil {
		return SnajpagentRoster{}, err
	}
	if r.Workspace != s.workspace || r.Slug != slug {
		return SnajpagentRoster{}, errSnajpagentRosterConflict
	}
	return r, nil
}

// LoadSnajpagentRoomRecovery joins the private binding selected by the
// canonical roster. Callers hold the appropriate Team operation lock for use.
// Ordinary readers do not read this private state and retain canonical bytes.
func (s *Store) LoadSnajpagentRoomRecovery(slug string) (SnajpagentRoster, error) {
	return loadRoomRecovery(slug, s.LoadSnajpagent, s.projectSnajpagentRoomRecovery)
}

func loadRoomRecovery(slug string, load func(string) (SnajpagentRoster, error),
	project func(SnajpagentRoster) (SnajpagentRoster, error)) (SnajpagentRoster, error) {
	// Add and Ready can both publish between the two reads. In that case
	// neither sidecar slot describes the sampled roster. Resample once.
	for attempt := 0; ; attempt++ {
		roster, err := load(slug)
		if err != nil {
			return SnajpagentRoster{}, err
		}
		aware, err := project(roster)
		if attempt != 0 || !errors.Is(err, errSnajpagentRosterConflict) {
			return aware, err
		}
	}
}

// PublishSnajpagentRoster accepts one admitted Add or Ready under the caller's
// transition, runtime and Team EX locks. The short file lock protects the CAS.
// The verifier joins the current grant and Add or worker/input proof.
func (s *Store) PublishSnajpagentRoster(ctx context.Context, previous *SnajpagentRoster, next SnajpagentRoster, verify func(context.Context, SnajpagentRosterMember) error) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if next.Workspace != s.workspace || verify == nil {
		return errSnajpagentRosterConflict
	}
	changed, err := snajpagentRosterChange(previous, next)
	if err != nil {
		return err
	}
	if err := verify(ctx, changed); err != nil {
		return err
	}
	release, err := lockTeamFile(ctx, s.lockPath(next.Slug), unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer release()
	actual, err := s.LoadSnajpagent(next.Slug)
	if previous == nil {
		if !errors.Is(err, os.ErrNotExist) {
			return errSnajpagentRosterConflict
		}
	} else if err != nil || !reflect.DeepEqual(actual, *previous) {
		return errSnajpagentRosterConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if previous != nil && previous.RoomIRC != nil {
		aware, err := s.projectSnajpagentRoomRecovery(*previous)
		if err != nil {
			return err
		}
		if recovery := aware.RoomIRC.Recovery; recovery != nil {
			candidate := next
			room := *next.RoomIRC
			room.Recovery = recovery
			candidate.RoomIRC = &room
			if err := s.stageSnajpagentRoomRecovery(aware, candidate); err != nil {
				return err
			}
		} else if err := s.checkSnajpagentRoomLegacyWrite(*previous, next); err != nil {
			return err
		}
	}
	return monitoroperation.WritePiRecord(s.path(next.Slug), next, maxRosterBytes)
}

// CompleteSnajpagentRoster publishes one verified member change while its
// caller holds transition SH -> runtime EX -> Team EX. Only this exact Add or
// Ready can complete its half-written metadata. A later Add must start with
// a joined prior roster and binding.
func (s *Store) CompleteSnajpagentRoster(ctx context.Context, bindings session.BackendBindingStore, original session.BackendBinding,
	previous *SnajpagentRoster, next SnajpagentRoster, admit session.SnajpagentBindingAdmission,
	verify func(context.Context, SnajpagentRosterMember) error,
) error {
	if verify == nil || admit == nil || next.Workspace != s.workspace {
		return errSnajpagentRosterConflict
	}
	expected, err := next.binding(original)
	if err != nil {
		return err
	}
	changed, err := snajpagentRosterChange(previous, next)
	if err != nil {
		return err
	}
	before := original
	if previous != nil {
		before, err = previous.binding(original)
		if err != nil {
			return err
		}
	}
	current, err := bindings.LoadSnajpagentBindingSnapshot(next.Slug)
	if err != nil {
		return err
	}
	roster, loadErr := s.LoadSnajpagent(next.Slug)
	alreadySaved := loadErr == nil && reflect.DeepEqual(roster, next)
	if err := admit(ctx, next.Scope(), next.RootCreationID); err != nil {
		return err
	}
	if alreadySaved && reflect.DeepEqual(current.Binding(), expected) {
		return verify(ctx, changed)
	}
	if !reflect.DeepEqual(current.Binding(), before) {
		return errSnajpagentRosterConflict
	}
	if alreadySaved {
		if err := verify(ctx, changed); err != nil {
			return err
		}
	} else if err := s.PublishSnajpagentRoster(ctx, previous, next, verify); err != nil {
		return err
	}
	recheck := func(ctx context.Context, ref agentbackend.SessionRef, receipt string) error {
		if err := admit(ctx, ref, receipt); err != nil {
			return err
		}
		return verify(ctx, changed)
	}
	if changed.Ready == nil {
		_, err = bindings.AppendSnajpagentMember(ctx, current, expected.Conversations[len(expected.Conversations)-1], recheck)
	} else {
		_, err = bindings.CompareAndSwapSnajpagent(ctx, current, expected, recheck)
	}
	return err
}

func snajpagentRosterChange(previous *SnajpagentRoster, next SnajpagentRoster) (SnajpagentRosterMember, error) {
	var zero SnajpagentRosterMember
	if previous == nil {
		if next.Revision != 1 || len(next.Members) != 1 {
			return zero, errSnajpagentRosterConflict
		}
		return next.Members[0], nil
	}
	if previous.RoomIRC != nil {
		// A live room can grow by exactly one IRC peer. Neither phase
		// may replace an existing owner, generation or member.
		if previous.Validate() != nil || next.Validate() != nil || previous.RoomIRC.State != "enabled" || next.Revision != previous.Revision+1 {
			return zero, errSnajpagentRosterConflict
		}
		added := next.Members[len(next.Members)-1]
		if added.HostContextSHA256 == "" {
			return zero, errSnajpagentRosterConflict
		}
		var prior *SnajpagentRoster
		var ok bool
		if added.Ready == nil {
			prior, ok = next.BeforeLastAdd(added.AddID)
		} else {
			prior, ok = next.BeforeLastPeerReady(added.Selection.Address, added.AddID)
			owner := next.RoomIRC
			if owner == nil || owner.Owners[len(owner.Owners)-1].Instance != added.Ready.InstanceID {
				return zero, errSnajpagentRosterConflict
			}
		}
		if !ok || !reflect.DeepEqual(prior, previous) {
			return zero, errSnajpagentRosterConflict
		}
		return added, nil
	}
	root := next
	root.Members, root.Revision = previous.Members, previous.Revision
	if previous.Validate() != nil || next.Revision != previous.Revision+1 || !reflect.DeepEqual(root, *previous) {
		return zero, errSnajpagentRosterConflict
	}
	switch len(next.Members) - len(previous.Members) {
	case 1:
		added := next.Members[len(previous.Members)]
		if previous.RoomIRC == nil && (previous.IRC == nil || previous.IRC.State == "revoked") &&
			reflect.DeepEqual(next.Members[:len(previous.Members)], previous.Members) &&
			added.Ready == nil && added.PriorRosterRevision == previous.Revision {
			return added, nil
		}
	case 0:
		var changed SnajpagentRosterMember
		for i, old := range previous.Members {
			member := next.Members[i]
			if reflect.DeepEqual(old, member) {
				continue
			}
			withoutReady := member
			withoutReady.Ready = nil
			if changed.Ready != nil || old.Ready != nil || member.Ready == nil ||
				member.Ready.RosterRevision != next.Revision || !reflect.DeepEqual(old, withoutReady) {
				return zero, errSnajpagentRosterConflict
			}
			changed = member
		}
		if changed.Ready != nil {
			return changed, nil
		}
	}
	return zero, errSnajpagentRosterConflict
}

// ContinuesRoom accepts only Add/Ready extensions of the watched owners.
// The binding must commit the same roster or its immediate predecessor.
func (r SnajpagentRoster) ContinuesRoom(previous SnajpagentRoster, binding session.BackendBinding) bool {
	if previous.RoomIRC == nil || previous.RoomIRC.State != "enabled" || len(previous.RoomIRC.Owners) == 0 || r.RoomIRC == nil ||
		r.Revision < previous.Revision || len(binding.Conversations) == 0 || r.Validate() != nil {
		return false
	}
	original := binding
	original.Revision = 3
	original.Conversations = binding.Conversations[:1]
	if original.Conversations[0].NativeID != previous.RoomIRC.Owners[0].Session {
		return false
	}
	committed := r
	if prior, ok := r.BeforeRoomPublication(binding.Revision); ok {
		committed = *prior
	}
	if committed.VerifyBinding(original, binding) != nil {
		return false
	}
	for r.Revision > previous.Revision {
		prior, ok := r.BeforeRoomPublication(r.Revision + 2)
		if !ok || prior == nil {
			return false
		}
		r = *prior
	}
	return reflect.DeepEqual(r, previous)
}
