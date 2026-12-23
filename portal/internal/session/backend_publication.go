package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/piruntime"
	"golang.org/x/sys/unix"
)

func (s BackendBindingStore) publicationDirectory(slug string) (string, error) {
	if !backendCanonicalPath(s.Root) || !backendCanonicalPath(s.Workspace) || !backendSlug(slug) {
		return "", errors.New("invalid backend publication scope")
	}
	digest := sha256.Sum256([]byte(s.Workspace))
	return filepath.Join(s.Root, "session-backends", hex.EncodeToString(digest[:])), nil
}

// Create reserves a new explicit Pi binding under the caller's creation/runtime
// ownership. It never adopts legacy evidence or supplies native identity. Exact
// replay returns the original record; different creation identities conflict.
func (s BackendBindingStore) Create(ctx context.Context, binding BackendBinding) (BackendBinding, error) {
	if err := binding.Validate(s.Workspace, binding.Slug); err != nil {
		return BackendBinding{}, err
	}
	if err := validateBindingReservation(binding); err != nil {
		return BackendBinding{}, err
	}
	return s.publish(ctx, binding.Slug, func(current *BackendBinding) (BackendBinding, error) {
		if current != nil && !reflect.DeepEqual(*current, binding) {
			return BackendBinding{}, agentbackend.ErrBindingConflict
		}
		return binding, nil
	})
}

func validateBindingReservation(binding BackendBinding) error {
	if binding.Revision != 1 || binding.State != "creating" {
		return agentbackend.ErrBindingConflict
	}
	for _, conversation := range binding.Conversations {
		if conversation.State != "creating" || conversation.NativeID != "" {
			return agentbackend.ErrBindingConflict
		}
	}
	return nil
}

// CompareAndSwap only advances the reserved Pi conversations toward ready. The
// host owns native-history/admission proof and runtime/team locks; this short
// store lock protects file publication and never spans an external operation.
func (s BackendBindingStore) CompareAndSwap(ctx context.Context, expected uint64, next BackendBinding) (BackendBinding, error) {
	if err := next.Validate(s.Workspace, next.Slug); err != nil {
		return BackendBinding{}, err
	}
	return s.publish(ctx, next.Slug, func(current *BackendBinding) (BackendBinding, error) {
		return next, validateBindingAdvance(current, expected, next)
	})
}

func validateBindingAdvance(current *BackendBinding, expected uint64, next BackendBinding) error {
	if current == nil || expected == 0 || expected == math.MaxUint64 || current.Revision != expected || next.Revision != expected+1 ||
		!current.sameBindingOwner(next) || len(current.Conversations) != len(next.Conversations) ||
		(current.State == "ready" && next.State != "ready") {
		return agentbackend.ErrBindingConflict
	}
	for index, previous := range current.Conversations {
		updated := next.Conversations[index]
		if previous.Address != updated.Address || previous.Incarnation != updated.Incarnation ||
			(previous.NativeID != "" && previous.NativeID != updated.NativeID) ||
			(previous.State == "ready" && updated != previous) {
			return agentbackend.ErrBindingConflict
		}
	}
	return nil
}

// AppendReserved is an explicit Add CAS. Existing conversations are immutable;
// the owning portal joins the appended tuple with its schema-3 roster intent.
func (s BackendBindingStore) AppendReserved(ctx context.Context, expected uint64, next BackendBinding) (BackendBinding, error) {
	if err := next.Validate(s.Workspace, next.Slug); err != nil {
		return BackendBinding{}, err
	}
	return s.publish(ctx, next.Slug, func(current *BackendBinding) (BackendBinding, error) {
		if current == nil || expected == 0 || expected == math.MaxUint64 || current.Revision != expected || next.Revision != expected+1 ||
			!current.sameBindingOwner(next) || current.State != "ready" || next.State != "ready" ||
			len(next.Conversations) != len(current.Conversations)+1 || !reflect.DeepEqual(current.Conversations, next.Conversations[:len(current.Conversations)]) {
			return BackendBinding{}, agentbackend.ErrBindingConflict
		}
		last := next.Conversations[len(next.Conversations)-1]
		if last.Address == "lead" || last.State != "creating" || last.NativeID != "" {
			return BackendBinding{}, agentbackend.ErrBindingConflict
		}
		return next, nil
	})
}

func (b BackendBinding) sameBindingOwner(other BackendBinding) bool {
	return b.Backend == other.Backend && b.BackendContract == other.BackendContract &&
		b.SessionIncarnation == other.SessionIncarnation && b.CreationReceiptID == other.CreationReceiptID
}

// SnajpagentBindingAdmission rechecks the exact registration and creation
// receipt under locks already held by the calling controller. The controller
// owns transition SH, destination creation EX and destination runtime EX for
// the whole call, including after waits and on cold retry. The callback
// reports verified evidence and does not provide or acquire those locks.
type SnajpagentBindingAdmission func(context.Context, agentbackend.SessionRef, string) error

// SnajpagentBindingSnapshot captures the validated binding and its file
// identity at publication or replay. It carries no native invocation proof.
type SnajpagentBindingSnapshot struct {
	binding BackendBinding
	file    bindingFileIdentity
}

func (s SnajpagentBindingSnapshot) Binding() BackendBinding {
	binding := s.binding
	binding.Conversations = slices.Clone(binding.Conversations)
	return binding
}

// LoadSnajpagentBindingSnapshot reads the exact binding and file identity for
// a Team CAS. The caller must independently verify the original lead and any
// current Team suffix while holding the runtime and Team locks.
func (s BackendBindingStore) LoadSnajpagentBindingSnapshot(slug string) (SnajpagentBindingSnapshot, error) {
	var file bindingFileIdentity
	binding, err := s.load(slug, true, &file)
	if err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	if err := s.validateSnajpagentPublication(binding); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	return SnajpagentBindingSnapshot{binding, file}, nil
}

// ReserveSnajpagent reserves the immutable creation receipt and its ordered
// member slots. An exact replay returns the current binding, even if the
// original owner already advanced it. Replay does not create a new revision.
func (s BackendBindingStore) ReserveSnajpagent(ctx context.Context, binding BackendBinding, admit SnajpagentBindingAdmission) (SnajpagentBindingSnapshot, error) {
	if err := s.validateSnajpagentPublication(binding); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	if err := validateBindingReservation(binding); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	if err := recheckSnajpagentAdmission(ctx, binding, admit); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	var file bindingFileIdentity
	stored, err := s.publishBinding(ctx, binding.Slug, true, &file, func(current *BackendBinding, _ bindingFileIdentity) (BackendBinding, error) {
		if current == nil {
			binding.Conversations = slices.Clone(binding.Conversations)
			return binding, nil
		}
		if !current.sameBindingOwner(binding) || !slices.EqualFunc(current.Conversations, binding.Conversations, func(a, b BackendConversation) bool {
			return a.Address == b.Address && a.Incarnation == b.Incarnation
		}) {
			return BackendBinding{}, agentbackend.ErrBindingConflict
		}
		return *current, nil
	})
	return SnajpagentBindingSnapshot{stored, file}, err
}

// CompareAndSwapSnajpagent advances an exact snapshot of a reserved binding.
// The controller must establish native ownership before assigning a native ID.
// After an uncertain write, replay ReserveSnajpagent with the original receipt
// and compare the returned binding before deciding whether to advance it.
func (s BackendBindingStore) CompareAndSwapSnajpagent(ctx context.Context, expected SnajpagentBindingSnapshot, next BackendBinding, admit SnajpagentBindingAdmission) (SnajpagentBindingSnapshot, error) {
	if err := s.validateSnajpagentPublication(next); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	if expected.binding.Workspace != next.Workspace || expected.binding.Slug != next.Slug {
		return SnajpagentBindingSnapshot{}, agentbackend.ErrBindingConflict
	}
	if err := validateBindingAdvance(&expected.binding, expected.binding.Revision, next); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	return s.replaceSnajpagentBinding(ctx, expected, next, admit)
}

// AppendSnajpagentMember appends the single creating member already reserved in
// the Team roster. The caller owns the roster-first Add and its exact authority.
// The original lead and every existing member remain byte-for-byte identical.
func (s BackendBindingStore) AppendSnajpagentMember(ctx context.Context, expected SnajpagentBindingSnapshot, member BackendConversation, admit SnajpagentBindingAdmission) (SnajpagentBindingSnapshot, error) {
	next := expected.Binding()
	if next.Revision < 3 || next.Revision == math.MaxUint64 || next.State != "ready" ||
		member.Address == "lead" || member.State != "creating" || member.NativeID != "" {
		return SnajpagentBindingSnapshot{}, agentbackend.ErrBindingConflict
	}
	for _, current := range next.Conversations {
		if member.Incarnation == current.Incarnation {
			return SnajpagentBindingSnapshot{}, agentbackend.ErrBindingConflict
		}
	}
	next.Revision++
	next.Conversations = append(next.Conversations, member)
	if err := s.validateSnajpagentPublication(next); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	return s.replaceSnajpagentBinding(ctx, expected, next, admit)
}

func (s BackendBindingStore) replaceSnajpagentBinding(ctx context.Context, expected SnajpagentBindingSnapshot, next BackendBinding, admit SnajpagentBindingAdmission) (SnajpagentBindingSnapshot, error) {
	if err := recheckSnajpagentAdmission(ctx, next, admit); err != nil {
		return SnajpagentBindingSnapshot{}, err
	}
	var file bindingFileIdentity
	stored, err := s.publishBinding(ctx, next.Slug, true, &file, func(current *BackendBinding, identity bindingFileIdentity) (BackendBinding, error) {
		if current == nil || identity != expected.file || !reflect.DeepEqual(*current, expected.binding) {
			return BackendBinding{}, agentbackend.ErrBindingConflict
		}
		next.Conversations = slices.Clone(next.Conversations)
		return next, nil
	})
	return SnajpagentBindingSnapshot{stored, file}, err
}

func (s BackendBindingStore) validateSnajpagentPublication(binding BackendBinding) error {
	if binding.Backend != snajpagentBindingKind {
		return agentbackend.ErrUnsupportedBinding
	}
	if err := binding.validate(s.Workspace, binding.Slug, true); err != nil {
		return err
	}
	if !isLowerHex(binding.CreationReceiptID, 64) {
		return errors.New("snajpagent binding requires an exact creation receipt ID")
	}
	return nil
}

func recheckSnajpagentAdmission(ctx context.Context, binding BackendBinding, admit SnajpagentBindingAdmission) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if admit == nil {
		return errors.New("snajpagent binding requires verified workspace creation admission")
	}
	return admit(ctx, agentbackend.SessionRef{
		Workspace: binding.Workspace, Slug: binding.Slug, Incarnation: binding.SessionIncarnation,
	}, binding.CreationReceiptID)
}

func (s BackendBindingStore) publish(ctx context.Context, slug string, change func(*BackendBinding) (BackendBinding, error)) (BackendBinding, error) {
	return s.publishBinding(ctx, slug, false, nil, func(current *BackendBinding, _ bindingFileIdentity) (BackendBinding, error) {
		return change(current)
	})
}

func (s BackendBindingStore) publishBinding(ctx context.Context, slug string, retained bool, published *bindingFileIdentity, change func(*BackendBinding, bindingFileIdentity) (BackendBinding, error)) (BackendBinding, error) {
	if err := ctx.Err(); err != nil {
		return BackendBinding{}, err
	}
	directory, err := s.publicationDirectory(slug)
	if err != nil {
		return BackendBinding{}, err
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return BackendBinding{}, err
	}
	lock, err := lockRuntimeContext(ctx, directory, slug, ".binding.lock", unix.LOCK_EX)
	if err != nil {
		return BackendBinding{}, err
	}
	defer lock.Close()
	var current *BackendBinding
	var identity bindingFileIdentity
	var observed *bindingFileIdentity
	if published != nil {
		observed = &identity
	}
	loaded, err := s.load(slug, retained, observed)
	if err == nil {
		current = &loaded
	} else if !errors.Is(err, agentbackend.ErrNotBound) {
		return BackendBinding{}, err
	}
	next, err := change(current, identity)
	if err != nil {
		return BackendBinding{}, err
	}
	if current != nil && reflect.DeepEqual(*current, next) {
		if published != nil {
			*published = identity
		}
		return *current, nil
	}
	if err := ctx.Err(); err != nil {
		return BackendBinding{}, err
	}
	if err := writeBackendRecordIdentity(directory, slug+".json", next, published); err != nil {
		return BackendBinding{}, err
	}
	return next, nil
}

// PublishPiRuntimeAuthority writes only a same-generation projection. Runtime
// replacement is P3-owned and needs separate proof. Call with runtime EX held,
// after the binding CAS; a failed write leaves the binding for reconciliation.
func PublishPiRuntimeAuthority(directory string, binding BackendBinding, next PiRuntimeAuthority) error {
	if err := next.ValidateBinding(binding); err != nil {
		return err
	}
	if !backendCanonicalPath(directory) {
		return errors.New("invalid Pi authority directory")
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	current, err := LoadPiRuntimeAuthority(directory, next.Slug, next.Workspace)
	if err != nil && !errors.Is(err, agentbackend.ErrNotBound) {
		return fmt.Errorf("%w: %w", agentbackend.ErrBindingConflict, err)
	}
	if err == nil {
		if current.SessionIncarnation != next.SessionIncarnation || current.Generation != next.Generation ||
			current.BindingRevision > next.BindingRevision || (current.State == "ready" && next.State != "ready") {
			return agentbackend.ErrBindingConflict
		}
		if current == next {
			return nil
		}
	}
	return writeBackendRecord(directory, next.Slug+".json", next)
}

// PublishPiRuntimeUpgradeAuthority is the ready-session replacement CAS. Its
// caller retains transition SH and session runtime EX through the completed
// Manager proof and this publication. The ordinary publisher remains unchanged.
func PublishPiRuntimeUpgradeAuthority(directory string, binding BackendBinding, expected PiRuntimeAuthority, proof piruntime.UpgradeProof, projections ...PiRuntimeUpgradeProjection) (PiRuntimeAuthority, error) {
	expectedMembers := len(binding.Conversations)
	if len(projections) > 1 {
		return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
	}
	if len(projections) == 1 {
		p := projections[0]
		if p.revision == 0 || !reflect.DeepEqual(p.binding, binding) {
			return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
		}
		expectedMembers = len(p.active)
	}
	transition, err := proof.Transition()
	if err != nil || !backendCanonicalPath(directory) || binding.State != "ready" || expected.State != "ready" || expected.ValidateBinding(binding) != nil || transition.BindingRevision != binding.Revision || transition.Previous.Session != transition.Current.Session || transition.Previous.InstanceID != transition.Current.InstanceID || transition.Previous.Generation == transition.Current.Generation || len(transition.Members) != expectedMembers {
		return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
	}
	if len(projections) == 0 && len(transition.RetainedEmpty) != 0 {
		return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
	}
	if len(projections) == 1 {
		p := projections[0]
		if len(p.retainedCreating) != len(transition.RetainedEmpty) {
			return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
		}
		for i, empty := range transition.RetainedEmpty {
			b := p.retainedCreating[i]
			if empty.Session != transition.Current.Session || empty.Backend != agentbackend.Pi || empty.Member != b.Address || empty.Incarnation != b.Incarnation || empty.NativeID == "" || b.NativeID != "" || b.State != "creating" {
				return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
			}
		}
	}
	seen := make(map[string]bool)
	for _, ref := range transition.Members {
		bound, err := binding.Resolve(ref.Member)
		if err != nil || bound != ref || seen[ref.Member] || ref.Session != transition.Current.Session {
			return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
		}
		seen[ref.Member] = true
	}
	if len(projections) == 1 && !reflect.DeepEqual(transition.Members, projections[0].active) {
		return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
	}
	next := expected
	next.Generation = transition.Current.Generation
	if next.ValidateBinding(binding) != nil || next.Workspace != transition.Current.Session.Workspace || next.Slug != transition.Current.Session.Slug || next.SessionIncarnation != transition.Current.Session.Incarnation {
		return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
	}
	current, err := LoadPiRuntimeAuthority(directory, binding.Slug, binding.Workspace)
	if err != nil {
		return PiRuntimeAuthority{}, err
	}
	if current == next {
		return current, nil
	}
	if current != expected || expected.Generation != transition.Previous.Generation {
		return PiRuntimeAuthority{}, agentbackend.ErrBindingConflict
	}
	if err := writeBackendRecord(directory, binding.Slug+".json", next); err != nil {
		return PiRuntimeAuthority{}, err
	}
	return next, nil
}

func writeBackendRecord(directory, name string, record any) error {
	return writeBackendRecordIdentity(directory, name, record, nil)
}

func writeBackendRecordIdentity(directory, name string, record any, identity *bindingFileIdentity) error {
	fd, err := openAuthorityDirectory(directory)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(data)+1 > authorityMaxSize {
		return errors.New("backend publication exceeds 64 KiB")
	}
	file, err := os.CreateTemp(directory, ".backend-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(append(data, '\n')); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if identity != nil {
		var stat unix.Stat_t
		if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
			return err
		}
		*identity = bindingFileIdentity{device: uint64(stat.Dev), inode: uint64(stat.Ino)}
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(directory, name)); err != nil {
		return err
	}
	return unix.Fsync(fd)
}

// PiRuntimeUpgradeMember is the complete current roster projection, not a
// caller-selected subset of native histories. The portal validates its source
// roster under runtime EX and rechecks its revision before publication.
type PiRuntimeUpgradeMember struct {
	Address, Incarnation, State, InitialInputID string
	Fork                                        bool
}
type PiRuntimeUpgradeProjection struct {
	binding          BackendBinding
	revision         uint64
	active           []agentbackend.ConversationRef
	retainedCreating []BackendConversation
}

func ProjectPiRuntimeUpgrade(binding BackendBinding, schema int, revision uint64, members []PiRuntimeUpgradeMember) (PiRuntimeUpgradeProjection, error) {
	return projectPiRuntimeUpgrade(binding, schema, revision, members, false)
}

// Recovery projection keeps reserved creating slots separate. Only the completed
// manager proof can supply their retained native identity at publication.
func ProjectPiRuntimeTeamConflictUpgrade(binding BackendBinding, schema int, revision uint64, members []PiRuntimeUpgradeMember) (PiRuntimeUpgradeProjection, error) {
	return projectPiRuntimeUpgrade(binding, schema, revision, members, true)
}
func projectPiRuntimeUpgrade(binding BackendBinding, schema int, revision uint64, members []PiRuntimeUpgradeMember, recovery bool) (PiRuntimeUpgradeProjection, error) {
	p := PiRuntimeUpgradeProjection{binding: binding, revision: revision}
	if revision == 0 || schema < 2 || schema > 5 || len(members)+1 != len(binding.Conversations) {
		return p, agentbackend.ErrBindingConflict
	}
	lead, e := binding.Resolve("lead")
	if e != nil {
		return p, e
	}
	p.active = append(p.active, lead)
	for n, m := range members {
		b := binding.Conversations[n+1]
		if b.Address != m.Address || b.Incarnation != m.Incarnation {
			return p, agentbackend.ErrBindingConflict
		}
		switch m.State {
		case "ready":
			ref, e := binding.Resolve(m.Address)
			if e != nil {
				return p, e
			}
			p.active = append(p.active, ref)
		case "removed":
			// Older valid rosters and fork copies can already retain removed
			// metadata. Only the explicit removal writer introduces schema 5.
		case "creating":
			if recovery && m.InitialInputID != "" && !m.Fork && b.NativeID == "" && b.State == "creating" {
				p.retainedCreating = append(p.retainedCreating, b)
				continue
			}
			if m.InitialInputID != "" || m.Fork || b.NativeID != "" || b.State != "creating" {
				return p, agentbackend.ErrConversationNotReady
			}
		default:
			return p, agentbackend.ErrConversationNotReady
		}
	}
	p.binding.Conversations = append([]BackendConversation{}, binding.Conversations...)
	return p, nil
}
func (p PiRuntimeUpgradeProjection) Members() []agentbackend.ConversationRef {
	return append([]agentbackend.ConversationRef{}, p.active...)
}
