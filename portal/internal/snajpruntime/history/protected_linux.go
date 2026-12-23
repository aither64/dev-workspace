package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const (
	protectedMode        = "protected"
	protectedPolicy      = 1
	protectedDirectTurns = 2
	binaryHeaderBytes    = 96
	protectedBoundBytes  = 32 * 1024 * 1024
)

// ErrProtectedCoverage means the native helper withheld the entire page.
var ErrProtectedCoverage = errors.New("native protection does not cover this history page")

// ErrProtectedUnsupported identifies an empty, typed native coverage refusal.
var ErrProtectedUnsupported = fmt.Errorf("%w: unsupported", ErrProtectedCoverage)

// ProtectedAdmission identifies the original receipt-proved New input and an
// independently admitted live source. Keep the caller's authority and the pin
// through publication and recheck both under the publication fence.
type ProtectedAdmission struct {
	Conversation    agentbackend.ConversationRef
	Pin             *ownerlaunch.JournalPin
	PolicyRevision  string
	InitialSequence uint64
	InitialID       string
	Startup         sessionview.StartupAnchor
	Continuity      *ProtectedContinuity
	MemberDirect    *MemberDirectInputs
}

// MemberDirectInputs are committed plain input receipts independently joined
// to this peer's Startup and writer intervals by the caller.
type MemberDirectInputs map[uint64]MemberDirectInput

type MemberDirectInput struct {
	Request, Instance string
}

// ForkProtectedAdmission identifies one child source without fabricating an
// original Submit. The inherited seq2 pair is authenticated by ForkPageOrigin.
type ForkProtectedAdmission struct {
	Conversation   agentbackend.ConversationRef
	Pin            *ownerlaunch.JournalPin
	PolicyRevision string
	Continuity     *ProtectedContinuity
	Startup        sessionview.StartupAnchor
	MemberDirect   *MemberDirectInputs
}

// StoppedProtectedAdmission joins the frozen journal and original creation
// proof to one conversation and its independently admitted reader.
type StoppedProtectedAdmission struct {
	Conversation    agentbackend.ConversationRef
	Identity        backend.Identity
	Journal         ownerlaunch.StoppedJournalSnapshot
	PolicyRevision  string
	InitialSequence uint64
	InitialID       string
	Startup         sessionview.StartupAnchor
	Fork            *ForkPageOrigin
	Turns           bool
	Continuity      *ProtectedContinuity
	MemberDirect    *MemberDirectInputs
}

// StoppedProtectedReader owns one pin. Close after the bounded read and any
// publication, while the caller still retains lifecycle and read exclusion.
// A later request reopens the same scope with fresh stopped admission.
type StoppedProtectedReader struct {
	*Reader
	source *helperSource
	pin    *ownerlaunch.StoppedJournalPin
}

// OpenStoppedProtectedReader binds one exact stopped source. Check must
// reprove the supplied original scope and current read access while the
// caller holds lifecycle exclusion. The pager still verifies native coverage.
func (p *HelperPool) OpenStoppedProtectedReader(ctx context.Context, admission StoppedProtectedAdmission, key [32]byte, check func(context.Context, StoppedProtectedAdmission) error) (*StoppedProtectedReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if check == nil || admission.Journal.Lock.Inode == 0 {
		return nil, ErrSourceLost
	}
	scope := protectedScope{
		source: admission.Journal.JournalSnapshot, stoppedLock: admission.Journal.Lock, stoppedIdentity: admission.Identity,
		initial: protectedInitial{admission.InitialSequence, admission.InitialID}, startup: admission.Startup, paging: true, turns: admission.Turns,
	}
	if admission.Fork != nil {
		scope.fork = admission.Fork.protectedFork()
		if scope.initial != (protectedInitial{}) || !scope.fork.valid(admission.Conversation.NativeID) ||
			!admission.Fork.matchesRole(admission.Conversation, admission.Startup) {
			return nil, ErrSourceLost
		}
	}
	if err := scope.bindContinuity(admission.Continuity); err != nil {
		return nil, err
	}
	source, err := p.protectedSource(admission.Conversation, admission.PolicyRevision, scope)
	if err != nil {
		return nil, err
	}
	source.continuity = admission.Continuity
	source.memberDirect = admission.MemberDirect
	var roleSHA256 string
	if admission.Fork != nil {
		source.forkRole = admission.Fork.role
		roleSHA256 = admission.Fork.RoleRef().SHA256
	}
	protected := &ProtectedSource{source: source}
	reader, err := NewReader(View{
		Identity: admission.Identity, Conversation: admission.Conversation,
		Watermark: scope.watermark(), Status: "idle", ForkRoleSHA256: roleSHA256,
	}, protected, ProtectedPageCursorKey(key, admission.Fork, admission.Continuity))
	if err != nil {
		return nil, ErrSourceLost
	}
	// Keep the existing cursor encoding but exclude every live cursor, even
	// when its view and final watermark match the archived conversation.
	digest := sha256.New()
	digest.Write([]byte("snajpagent-history-stopped-v1\x00"))
	digest.Write(reader.scope[:])
	digest.Write([]byte(admission.PolicyRevision + "\x00" + admission.Identity.Directory + "\x00" + admission.Identity.Generation))
	if admission.Turns {
		digest.Write([]byte("\x00turns:1"))
	}
	copy(reader.scope[:], digest.Sum(nil))
	pin, err := ownerlaunch.OpenStoppedJournal(ctx, admission.Journal, func(ctx context.Context, _ ownerlaunch.StoppedJournalSnapshot) error {
		return check(ctx, admission)
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		source.retireDeniedStoppedAdmission()
		return nil, ErrSourceLost
	}
	source.checkPagingPin = pin.Recheck
	return &StoppedProtectedReader{Reader: reader, source: source, pin: pin}, nil
}

// A denied attempt may invalidate the exact warm state it could have reused.
// The latest lease's admission order protects a newer successful rejoin.
func (source *helperSource) retireDeniedStoppedAdmission() {
	p := source.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	slot := p.slots[source.member]
	if slot != nil && slot.key == source.key && slot.admissionOrder <= source.admissionOrder &&
		(source.slot == nil || source.slot == slot) {
		p.retireLocked(source.member, slot)
	}
}

// Recheck refreshes the same pin and admission for the caller's final use.
// Loss retires this helper lane and releases this call's pin.
func (r *StoppedProtectedReader) Recheck(ctx context.Context) error {
	if err := r.pin.Recheck(ctx); err != nil {
		r.close(true)
		if err := ctx.Err(); err != nil {
			return err
		}
		return ErrSourceLost
	}
	return nil
}

// Close releases the pin and leaves a healthy helper warm for the same scope.
func (r *StoppedProtectedReader) Close() {
	r.close(false)
}

func (r *StoppedProtectedReader) close(retire bool) {
	source := r.source
	p := source.pool
	p.mu.Lock()
	if !source.closed {
		source.closed = true
		if retire && source.slot != nil {
			p.retireLocked(source.member, source.slot)
		}
	}
	p.mu.Unlock()
	r.pin.Close()
}

type protectedInitial struct {
	Sequence uint64 `json:"seq"`
	ID       string `json:"id"`
}

type protectedScope struct {
	source           ownerlaunch.JournalSnapshot
	stoppedLock      ownerlaunch.JournalFileID
	stoppedIdentity  backend.Identity
	initial          protectedInitial
	startup          sessionview.StartupAnchor
	direct           uint64
	paging           bool
	turns            bool
	snapshot         uint8
	fork             protectedFork
	sealed           Watermark
	earlier          Watermark
	continuityDigest [32]byte
	intervalDigest   [32]byte
}

type protectedFork struct {
	Version        uint8           `json:"version,omitempty"`
	Source         string          `json:"source"`
	Watermark      helperWatermark `json:"watermark"`
	Operation      string          `json:"operation"`
	SnapshotSHA256 string          `json:"snapshot_sha256,omitempty"`
	SeedSHA256     string          `json:"seed_sha256,omitempty"`
	PairSHA256     string          `json:"-"`
}

func (fork protectedFork) valid(child string) bool {
	bound := Watermark(fork.Watermark)
	if !lowerHex(fork.Source, 32) || fork.Source == child || !bound.valid() || !lowerHex(fork.Operation, 32) {
		return false
	}
	if fork.Version == forkRoleVersion {
		return lowerHex(fork.SeedSHA256, 64) && fork.SnapshotSHA256 == "" && fork.PairSHA256 == ""
	}
	return fork.Version == 0 && (fork.SeedSHA256 == "" && lowerHex(fork.SnapshotSHA256, 64) && fork.PairSHA256 == "" ||
		fork.SnapshotSHA256 == "" && lowerHex(fork.SeedSHA256, 64) && lowerHex(fork.PairSHA256, 64))
}

func (fork protectedFork) pairSHA256() string {
	if fork.SeedSHA256 != "" {
		return fork.PairSHA256
	}
	return fork.SnapshotSHA256
}

func (scope protectedScope) watermark() Watermark {
	return Watermark{Sequence: scope.source.Sequence, End: scope.source.End, SHA256: scope.source.SHA256}
}

// ProtectedSource uses the native writer's proof for an admitted page. The
// caller keeps its independently admitted pin through use of the result.
type ProtectedSource struct {
	source *helperSource
	pin    liveJournalPin
}

type liveJournalPin interface {
	Snapshot() (ownerlaunch.JournalSnapshot, error)
	Recheck(context.Context) error
}

// ProtectedSource prepares an exact bound without starting a child. The caller
// owns the pin; it may reuse a child through a new pin only at the same scope.
func (p *HelperPool) ProtectedSource(admission ProtectedAdmission) (*ProtectedSource, error) {
	return p.newProtectedSource(admission, 0)
}

// Keep the direct operation private until the exact app/native pair is
// qualified for wider reads. The operation participates in the pool key.
func (p *HelperPool) newProtectedSource(admission ProtectedAdmission, direct uint64) (*ProtectedSource, error) {
	return p.openProtectedSource(admission, protectedScope{direct: direct})
}

// ProtectedPagingSource prepares a paged source from the current admitted pin.
// The caller retains the pin and its independent authority through publication.
func (p *HelperPool) ProtectedPagingSource(admission ProtectedAdmission) (*ProtectedSource, error) {
	return p.newProtectedPagingSource(admission)
}

// ProtectedTurnsSource opts into whole coding-turn groups. Callers must
// independently qualify the helper producer and use a distinct page scope.
func (p *HelperPool) ProtectedTurnsSource(admission ProtectedAdmission) (*ProtectedSource, error) {
	return p.openProtectedSource(admission, protectedScope{paging: true, turns: true})
}

// ProtectedLiveTurnsSource opts a qualified reader into closed-group paging
// at an active bound and at retained cursors from an earlier active bound.
// The caller authenticates the original input and keeps the supplied pin open.
func (p *HelperPool) ProtectedLiveTurnsSource(admission ProtectedAdmission, active *ownerlaunch.ActiveJournalPin, reader string) (*ProtectedSource, error) {
	return p.openLiveProtectedSource(admission, protectedScope{paging: true, turns: true}, active, reader)
}

// ProtectedSnapshotSource prepares the exact original pair at one closed
// parent frontier. The caller retains the pin and authority through transfer.
func (p *HelperPool) ProtectedSnapshotSource(admission ProtectedAdmission) (*ProtectedSource, error) {
	return p.openProtectedSource(admission, protectedScope{snapshot: 1})
}

func (p *HelperPool) ProtectedGoalSnapshotSource(admission ProtectedAdmission) (*ProtectedSource, error) {
	return p.openProtectedSource(admission, protectedScope{snapshot: 2})
}

// ForkPageOrigin is the immutable parent proof projected by the child's
// session_forked event and echoed on every protected page request.
type ForkPageOrigin struct {
	Source         string
	Watermark      Watermark
	Operation      string
	SnapshotSHA256 string
	SeedSHA256     string
	role           *forkRoleProof
}

// ProtectedForkPagingSource prepares the child's ordinary retained pager with
// its exact inherited origin replacing the original Submit projection.
func (p *HelperPool) ProtectedForkPagingSource(admission ForkProtectedAdmission, origin ForkPageOrigin) (*ProtectedSource, error) {
	return p.protectedForkPagingSource(admission, origin, false)
}

// ProtectedForkTurnsSource preserves the inherited seed in a separately
// qualified coding-turn pager.
func (p *HelperPool) ProtectedForkTurnsSource(admission ForkProtectedAdmission, origin ForkPageOrigin) (*ProtectedSource, error) {
	return p.protectedForkPagingSource(admission, origin, true)
}

func (p *HelperPool) ProtectedLiveForkTurnsSource(admission ForkProtectedAdmission, origin ForkPageOrigin, active *ownerlaunch.ActiveJournalPin, reader string) (*ProtectedSource, error) {
	fork := origin.protectedFork()
	if !fork.valid(admission.Conversation.NativeID) || !origin.matchesRole(admission.Conversation, admission.Startup) ||
		(fork.Version == forkRoleVersion && active != nil) {
		return nil, ErrSourceLost
	}
	source, err := p.openLiveProtectedSource(ProtectedAdmission{Conversation: admission.Conversation, Pin: admission.Pin,
		PolicyRevision: admission.PolicyRevision, Continuity: admission.Continuity,
		Startup: admission.Startup, MemberDirect: admission.MemberDirect},
		protectedScope{paging: true, turns: true, fork: fork}, active, reader)
	if err == nil {
		source.source.forkRole = origin.role
	}
	return source, err
}

func (p *HelperPool) protectedForkPagingSource(admission ForkProtectedAdmission, origin ForkPageOrigin, turns bool) (*ProtectedSource, error) {
	fork := origin.protectedFork()
	if !fork.valid(admission.Conversation.NativeID) || !origin.matchesRole(admission.Conversation, admission.Startup) {
		return nil, ErrSourceLost
	}
	source, err := p.openProtectedSource(ProtectedAdmission{Conversation: admission.Conversation, Pin: admission.Pin,
		PolicyRevision: admission.PolicyRevision, Continuity: admission.Continuity,
		Startup: admission.Startup, MemberDirect: admission.MemberDirect}, protectedScope{paging: true, turns: turns, fork: fork})
	if err == nil {
		source.source.forkRole = origin.role
	}
	return source, err
}

func (origin ForkPageOrigin) protectedFork() protectedFork {
	fork := protectedFork{
		Source: origin.Source, Watermark: helperWatermark(origin.Watermark), Operation: origin.Operation,
		SnapshotSHA256: origin.SnapshotSHA256,
	}
	if origin.role != nil {
		fork.Version, fork.SeedSHA256 = forkRoleVersion, origin.SeedSHA256
	} else if origin.SeedSHA256 != "" {
		fork.SeedSHA256, fork.PairSHA256, fork.SnapshotSHA256 = origin.SeedSHA256, origin.SnapshotSHA256, ""
	}
	return fork
}

func (p *HelperPool) newProtectedPagingSource(admission ProtectedAdmission) (*ProtectedSource, error) {
	return p.openProtectedSource(admission, protectedScope{paging: true})
}

func (p *HelperPool) openProtectedSource(admission ProtectedAdmission, scope protectedScope) (*ProtectedSource, error) {
	return p.openPinnedProtectedSource(admission, scope, admission.Pin, false, "")
}

func (p *HelperPool) openLiveProtectedSource(admission ProtectedAdmission, scope protectedScope, active *ownerlaunch.ActiveJournalPin, reader string) (*ProtectedSource, error) {
	if !canonicalPath(reader) || (admission.Pin == nil) == (active == nil) {
		return nil, ErrSourceLost
	}
	if active != nil {
		return p.openPinnedProtectedSource(admission, scope, active, true, reader)
	}
	return p.openPinnedProtectedSource(admission, scope, admission.Pin, false, reader)
}

func (p *HelperPool) openPinnedProtectedSource(admission ProtectedAdmission, scope protectedScope, pin liveJournalPin,
	active bool, reader string,
) (*ProtectedSource, error) {
	snapshot, err := pin.Snapshot()
	if err != nil {
		return nil, ErrSourceLost
	}
	scope.source = snapshot
	scope.startup = admission.Startup
	if scope.fork == (protectedFork{}) {
		scope.initial = protectedInitial{admission.InitialSequence, admission.InitialID}
	}
	if err := scope.bindContinuity(admission.Continuity); err != nil {
		return nil, err
	}
	source, err := p.admitProtectedSource(admission.Conversation, admission.PolicyRevision, scope, active, reader)
	if err != nil {
		return nil, err
	}
	if scope.paging {
		source.checkPagingPin = pin.Recheck
	}
	source.continuity = admission.Continuity
	source.memberDirect = admission.MemberDirect
	return &ProtectedSource{source: source, pin: pin}, nil
}

func (p *HelperPool) protectedSource(ref agentbackend.ConversationRef, revision string, scope protectedScope) (*helperSource, error) {
	return p.admitProtectedSource(ref, revision, scope, false, "")
}

func (p *HelperPool) admitProtectedSource(ref agentbackend.ConversationRef, revision string, scope protectedScope, active bool, reader string) (*helperSource, error) {
	snapshot, bound, initial := scope.source, scope.watermark(), scope.initial
	if !validConversation(ref) || !validScopePart(revision) ||
		!canonicalPath(snapshot.Executable) || !canonicalPath(snapshot.Dotdir) ||
		snapshot.Owner.SessionID != ref.NativeID || !lowerHex(snapshot.Owner.InstanceID, 32) ||
		snapshot.Directory.Inode == 0 || snapshot.Journal.Inode == 0 || snapshot.Directory == snapshot.Journal ||
		!bound.valid() || bound.End <= binaryHeaderBytes ||
		(scope.startup != (sessionview.StartupAnchor{}) && (!scope.paging || !scope.turns ||
			(scope.fork != (protectedFork{}) && scope.fork.Version != forkRoleVersion) || initial != (protectedInitial{}) ||
			!scope.startup.Matches(sessionview.DirectWatermark(bound)))) ||
		(scope.startup == (sessionview.StartupAnchor{}) && scope.fork == (protectedFork{}) &&
			(initial.Sequence == 0 || initial.Sequence > bound.Sequence ||
				!active && bound.Sequence-initial.Sequence < 3 || !lowerHex(initial.ID, 32))) ||
		(scope.fork != (protectedFork{}) && (!scope.paging || scope.snapshot != 0 || scope.direct != 0 ||
			!scope.fork.valid(ref.NativeID) || bound.Sequence < 2)) ||
		(scope.fork.Version == forkRoleVersion && !scope.turns) ||
		(scope.direct != 0 && (scope.direct != protectedDirectTurns || scope.paging || scope.snapshot != 0)) ||
		(scope.snapshot != 0 && scope.paging) {
		return nil, ErrSourceLost
	}
	if !scope.paging && bound.End > protectedBoundBytes {
		return nil, ErrHelperLimit
	}
	var pagingBound Watermark
	if scope.paging {
		pagingBound = bound
		if scope.stoppedLock.Inode == 0 {
			// Live paging can extend the same source. A stopped scope stays
			// bound to its retained lock and its one exact final watermark.
			scope.source.Sequence, scope.source.End, scope.source.SHA256 = 0, 0, ""
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrSourceLost
	}
	p.order++
	executable := snapshot.Executable
	if reader != "" {
		executable = reader
	}
	return &helperSource{
		pool: p, admissionOrder: p.order, pagingBound: pagingBound, liveNewest: active, liveOlder: reader != "",
		member: helperMember{workspace: ref.Session.Workspace, slug: ref.Session.Slug, name: ref.Member, protected: true},
		key: helperKey{
			ref: ref, executable: executable, dotdir: snapshot.Dotdir,
			mode: protectedMode, redactionRevision: revision, protected: scope,
		},
	}, nil
}

func (s *ProtectedSource) ReadHistoryPage(ctx context.Context, req PageRequest) (NativePage, error) {
	if err := ctx.Err(); err != nil {
		return NativePage{}, err
	}
	if s.source.key.protected.paging {
		return s.source.readProtectedPaging(ctx, req)
	}
	if s.source.key.protected.snapshot != 0 {
		return NativePage{}, ErrSourceLost
	}
	if !s.source.protectedRequest(req) {
		return NativePage{}, ErrSourceLost
	}
	if err := s.recheck(ctx); err != nil {
		return NativePage{}, err
	}
	page, err := s.source.readProtected(ctx)
	if err != nil {
		return NativePage{}, err
	}
	if err := s.recheck(ctx); err != nil {
		return NativePage{}, err
	}
	return page, nil
}

// ForkSnapshot is the exact inherited pair and its independent role-text
// digest at one authenticated parent frontier.
type ForkSnapshot struct {
	Conversation agentbackend.ConversationRef
	Watermark    Watermark
	User         string
	Assistant    string
	SHA256       string
}

// ReadForkSnapshot reads one authenticated original pair. It does not allocate
// a child, operation ID or launch authority.
func (s *ProtectedSource) ReadForkSnapshot(ctx context.Context, req PageRequest) (ForkSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return ForkSnapshot{}, err
	}
	if s.source.key.protected.snapshot == 0 || !s.source.protectedRequest(req) {
		return ForkSnapshot{}, ErrSourceLost
	}
	if err := s.recheck(ctx); err != nil {
		return ForkSnapshot{}, err
	}
	page, err := s.source.readProtected(ctx)
	if err != nil {
		return ForkSnapshot{}, err
	}
	if err := s.recheck(ctx); err != nil {
		return ForkSnapshot{}, err
	}
	if len(page.Rows) != 2 || page.Rows[0].Role != "user" || page.Rows[1].Role != "assistant" ||
		page.Rows[0].Text == "" || page.Rows[1].Text == "" {
		return ForkSnapshot{}, ErrSourceLost
	}
	return ForkSnapshot{Conversation: page.Target, Watermark: page.Watermark,
		User: page.Rows[0].Text, Assistant: page.Rows[1].Text,
		SHA256: ForkSnapshotSHA256(page.Rows[0].Text, page.Rows[1].Text)}, nil
}

// ForkSnapshotSHA256 commits the exact role and text bytes inherited by a
// managed Fork. The child and receipt use the same digest without normalizing
// either text value.
func ForkSnapshotSHA256(user, assistant string) string {
	digest := sha256.New()
	var size [8]byte
	for _, value := range []string{"user", user, "assistant", assistant} {
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		digest.Write(size[:])
		digest.Write([]byte(value))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (s *ProtectedSource) recheck(ctx context.Context) error {
	if err := s.pin.Recheck(ctx); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.Close()
		return ErrSourceLost
	}
	return nil
}

// Close retires this exact helper lane after its admitted authority changes.
// It leaves the caller's pin and any successor lane alone.
func (s *ProtectedSource) Close() {
	source := s.source
	p := source.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	source.closed = true
	if source.slot != nil {
		p.retireLocked(source.member, source.slot)
	}
}

func (source *helperSource) protectedRequest(req PageRequest) bool {
	bound := source.key.protected.watermark()
	return req.Target == source.key.ref && req.Watermark == bound && req.Before == bound.Sequence+1
}

func (source *helperSource) readProtected(ctx context.Context) (NativePage, error) {
	return runHelper(ctx, source, false, func(slot *helperSlot) (NativePage, error) {
		return slot.child.protectedPage(source.key.ref, source.key.protected)
	})
}

type protectedFileID struct {
	Device string `json:"dev"`
	Inode  string `json:"ino"`
}

func protectedIdentity(id ownerlaunch.JournalFileID) protectedFileID {
	return protectedFileID{Device: strconv.FormatUint(id.Device, 10), Inode: strconv.FormatUint(id.Inode, 10)}
}

type protectedRequest struct {
	Watermark helperWatermark  `json:"watermark"`
	Instance  string           `json:"instance"`
	First     uint64           `json:"first"`
	Last      uint64           `json:"last"`
	Initial   protectedInitial `json:"initial"`
	Directory protectedFileID  `json:"directory"`
	Journal   protectedFileID  `json:"journal"`
	Direct    uint64           `json:"direct,omitempty"`
	Snapshot  uint8            `json:"snapshot,omitempty"`
}

func (child *historyChild) readyProtected(session string) error {
	fields, err := child.protectedReply(helperReadyBytes)
	if err != nil {
		return err
	}
	var kind, echoed string
	if len(fields) != 2 || !fields.read("type", &kind) || kind != "protected_ready" ||
		!fields.read("session", &echoed) || echoed != session {
		return ErrSourceLost
	}
	return nil
}

func (child *historyChild) protectedPage(ref agentbackend.ConversationRef, scope protectedScope) (NativePage, error) {
	bound := scope.watermark()
	req := protectedRequest{
		Watermark: helperWatermark(bound), Instance: scope.source.Owner.InstanceID,
		First: 1, Last: bound.Sequence, Initial: scope.initial,
		Directory: protectedIdentity(scope.source.Directory), Journal: protectedIdentity(scope.source.Journal),
		Direct: scope.direct,
	}
	req.Snapshot = scope.snapshot
	fields, err := child.exchangeProtected(req)
	if err != nil {
		return NativePage{}, err
	}
	rows, err := decodeProtectedPage(fields, ref.NativeID, req)
	if err != nil {
		return NativePage{}, err
	}
	return NativePage{Target: ref, Watermark: bound, Rows: rows}, nil
}

func (child *historyChild) exchangeProtected(req any) (helperFields, error) {
	return child.exchangeProtectedLimit(req, helperRequestBytes)
}

func (child *historyChild) exchangeProtectedLimit(req any, limit int) (helperFields, error) {
	if _, err := child.startProtectedExchange(req, limit); err != nil {
		return nil, err
	}
	return child.protectedReply(MaxPageBytes)
}

func (child *historyChild) startProtectedExchange(req any, limit int) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil || len(body)+1 > limit {
		return nil, ErrInvalidPage
	}
	frame := append(body, '\n')
	if n, err := child.input.Write(frame); err != nil || n != len(frame) {
		return nil, ErrSourceLost
	}
	return body, nil
}

func (child *historyChild) protectedReply(limit int) (helperFields, error) {
	frame, err := child.output.ReadSlice('\n')
	if err != nil || len(frame) > limit || child.output.Buffered() != 0 || !utf8.Valid(frame) {
		return nil, ErrSourceLost
	}
	fields := readProtectedObject(frame, 12)
	if fields == nil {
		return nil, ErrSourceLost
	}
	return fields, nil
}

// The protected replies and direct proof objects have more fields than
// ordinary history objects. Keep their wider limits local to this decoder.
func readProtectedObject(raw []byte, maxFields int) helperFields {
	fields := make(helperFields)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[key] != nil || len(fields) == maxFields || decoder.Decode(&value) != nil {
			return nil
		}
		fields[key] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil
	}
	return fields
}

func decodeProtectedPage(fields helperFields, session string, req protectedRequest) ([]Row, error) {
	if req.Snapshot > 2 || req.Snapshot != 0 && req.Direct != 0 {
		return nil, ErrSourceLost
	}
	var kind string
	if !fields.read("type", &kind) {
		return nil, ErrSourceLost
	}
	if kind == "coverage_hold" || kind == "error" {
		return nil, protectedRefusal(fields, kind)
	}
	var echoedSession string
	var first, last uint64
	bound, ok := readHelperWatermark(fields["watermark"])
	wantKind, wantFields := "protected_initial_page", 10
	if req.Snapshot != 0 {
		wantKind = "protected_snapshot"
		if req.Snapshot == 2 {
			var version uint8
			if !fields.read("snapshot", &version) || version != req.Snapshot {
				return nil, ErrSourceLost
			}
			wantFields++
		}
	}
	if req.Direct == protectedDirectTurns {
		var direct uint64
		if !fields.read("direct", &direct) || direct != req.Direct {
			return nil, ErrSourceLost
		}
		wantKind, wantFields = "protected_direct_page", 11
	}
	if kind != wantKind || len(fields) != wantFields ||
		!fields.read("session", &echoedSession) || echoedSession != session ||
		!ok || helperWatermark(bound) != req.Watermark ||
		!fields.read("first", &first) || first != req.First ||
		!fields.read("last", &last) || last != req.Last ||
		!echoesProtectedInitial(fields["initial"], req.Initial) ||
		!echoesProtectedFile(fields["directory"], req.Directory) ||
		!echoesProtectedFile(fields["journal"], req.Journal) {
		return nil, ErrSourceLost
	}
	if req.Direct == protectedDirectTurns {
		return decodeProtectedDirectRows(fields, bound, req)
	}

	proofFields := readHelperObject(fields["proof"])
	proof, ok := readProtectedProof(proofFields, bound, req.Instance, req.Initial.Sequence)
	if len(proofFields) != 6 || !ok {
		return nil, ErrSourceLost
	}
	rows, err := readHelperRows(fields["rows"], false)
	if err != nil || len(rows) != 2 || !proof.bindRows(rows, req.Initial.Sequence) {
		return nil, ErrSourceLost
	}
	if req.Snapshot != 0 && (rows[0].Text == "" || rows[1].Text == "") {
		return nil, ErrSourceLost
	}
	return rows, nil
}

func protectedRefusal(fields helperFields, kind string) error {
	if kind == "error" {
		return helperError(fields)
	}
	var reason string
	if len(fields) != 3 || !fields.read("reason", &reason) ||
		!bytes.Equal(bytes.TrimSpace(fields["rows"]), []byte("[]")) {
		return ErrSourceLost
	}
	switch reason {
	case "unsupported":
		return ErrProtectedUnsupported
	case "contradiction":
		return ErrProtectedCoverage
	case "limit":
		return ErrHelperLimit
	default:
		return ErrSourceLost
	}
}

type protectedProof struct {
	turn, response    string
	terminal, receipt Watermark
}

func readProtectedProof(fields helperFields, bound Watermark, instance string, input uint64) (protectedProof, bool) {
	var policy uint64
	var echoed string
	var proof protectedProof
	terminal, terminalOK := readHelperWatermark(fields["terminal"])
	receipt, receiptOK := readHelperWatermark(fields["receipt"])
	if !fields.read("policy", &policy) || policy != protectedPolicy ||
		!fields.read("instance", &echoed) || echoed != instance ||
		!fields.read("turn", &proof.turn) || !lowerHex(proof.turn, 32) ||
		!fields.read("response", &proof.response) || !lowerHex(proof.response, 32) ||
		!terminalOK || !receiptOK || terminal.Sequence <= input ||
		receipt.Sequence != terminal.Sequence+1 || receipt.Sequence >= bound.Sequence ||
		terminal.End < binaryHeaderBytes || receipt.End <= terminal.End || bound.End <= receipt.End {
		return protectedProof{}, false
	}
	proof.terminal, proof.receipt = terminal, receipt
	return proof, true
}

func (proof protectedProof) bindRows(rows []Row, input uint64) bool {
	if rows[0].Role != "user" || rows[0].ID != "event/"+strconv.FormatUint(input, 10)+"/input_received" ||
		rows[1].Role != "assistant" || rows[1].ID != proof.response+"/0" {
		return false
	}
	rows[0].TurnID, rows[1].TurnID = proof.turn, proof.turn
	return true
}

func decodeProtectedDirectRows(fields helperFields, bound Watermark, req protectedRequest) ([]Row, error) {
	rows, err := readHelperRows(fields["rows"], false)
	if err != nil || (len(rows) != 2 && len(rows) != 4) {
		return nil, ErrSourceLost
	}
	proofs := json.NewDecoder(bytes.NewReader(fields["proofs"]))
	if start, err := proofs.Token(); err != nil || start != json.Delim('[') {
		return nil, ErrSourceLost
	}
	var previous protectedProof
	for i := 0; i < len(rows); i += 2 {
		var raw json.RawMessage
		if proofs.Decode(&raw) != nil {
			return nil, ErrSourceLost
		}
		proofFields := readProtectedObject(raw, 7)
		input, ok := readProtectedInput(proofFields["input"])
		if len(proofFields) != 7 || !ok {
			return nil, ErrSourceLost
		}
		proof, ok := readProtectedProof(proofFields, bound, req.Instance, input.Sequence)
		if !ok {
			return nil, ErrSourceLost
		}
		if i == 0 {
			if input != req.Initial {
				return nil, ErrSourceLost
			}
		} else if input.Sequence <= previous.receipt.Sequence+1 || proof.terminal.End <= previous.receipt.End ||
			proof.turn == previous.turn || proof.response == previous.response || input.ID == req.Initial.ID {
			// Leave room for the first turn's close between its receipt and the next input.
			return nil, ErrSourceLost
		}
		if !proof.bindRows(rows[i:i+2], input.Sequence) {
			return nil, ErrSourceLost
		}
		previous = proof
	}
	if end, err := proofs.Token(); err != nil || end != json.Delim(']') {
		return nil, ErrSourceLost
	}
	return rows, nil
}

// Terminal input carries no request ID. The first pair's comparison with
// the original receipt consequently accepts only its exact Submit.
func readProtectedInput(raw json.RawMessage) (protectedInitial, bool) {
	fields := readHelperObject(raw)
	var input protectedInitial
	var source string
	if !fields.read("seq", &input.Sequence) || input.Sequence == 0 || !fields.read("source", &source) {
		return protectedInitial{}, false
	}
	switch source {
	case "submit":
		if len(fields) != 3 || !fields.read("request", &input.ID) || !lowerHex(input.ID, 32) {
			return protectedInitial{}, false
		}
		return input, true
	case "terminal":
		return input, len(fields) == 2
	default:
		return protectedInitial{}, false
	}
}

func echoesProtectedInitial(raw json.RawMessage, want protectedInitial) bool {
	fields := readHelperObject(raw)
	var actual protectedInitial
	return len(fields) == 2 && fields.read("seq", &actual.Sequence) &&
		fields.read("id", &actual.ID) && actual == want
}

func decodeProtectedInitial(raw json.RawMessage, actual *protectedInitial) bool {
	fields := readHelperObject(raw)
	return len(fields) == 2 && fields.read("seq", &actual.Sequence) && fields.read("id", &actual.ID)
}

func readProtectedFork(raw json.RawMessage, actual *protectedFork) bool {
	fields := readProtectedObject(raw, 5)
	bound, ok := readHelperWatermark(fields["watermark"])
	if !ok || !fields.read("source", &actual.Source) ||
		!fields.read("operation", &actual.Operation) {
		return false
	}
	switch {
	case len(fields) == 5 && fields.read("version", &actual.Version) && actual.Version == forkRoleVersion:
		if !fields.read("seed_sha256", &actual.SeedSHA256) {
			return false
		}
	case len(fields) == 4 && fields["version"] == nil:
		if !fields.read("snapshot_sha256", &actual.SnapshotSHA256) && !fields.read("seed_sha256", &actual.SeedSHA256) {
			return false
		}
	default:
		return false
	}
	actual.Watermark = helperWatermark(bound)
	return true
}

func echoesProtectedFork(raw json.RawMessage, want protectedFork) bool {
	var actual protectedFork
	want.PairSHA256 = ""
	return readProtectedFork(raw, &actual) && actual == want
}

func echoesProtectedFile(raw json.RawMessage, want protectedFileID) bool {
	fields := readHelperObject(raw)
	var actual protectedFileID
	return len(fields) == 2 && fields.read("dev", &actual.Device) &&
		fields.read("ino", &actual.Inode) && actual == want
}

func readProtectedFile(raw json.RawMessage, actual *protectedFileID) bool {
	fields := readHelperObject(raw)
	return len(fields) == 2 && fields.read("dev", &actual.Device) && fields.read("ino", &actual.Inode)
}

type protectedPagingRequest struct {
	Watermark  helperWatermark
	Sealed     helperWatermark
	Instance   string
	Initial    protectedInitial
	Startup    sessionview.StartupAnchor
	Fork       protectedFork
	Directory  protectedFileID
	Journal    protectedFileID
	Through    uint64
	Before     uint64
	SeedBefore uint64
	Turns      uint8
	Live       uint8
	Final      uint8
	Timing     uint8
	Activity   uint8

	// This proof is held by Go admission and never serialized to the helper.
	continuity    *ProtectedContinuity
	memberDirect  *MemberDirectInputs
	forkRole      *forkRoleProof
	forkSeedOnly  bool
	intervalFloor Watermark
}

func (req protectedPagingRequest) validForkOrdinal() bool {
	if req.Fork.Version != forkRoleVersion {
		return req.SeedBefore == 0
	}
	return req.Turns == 1 && req.Live == 0 && (req.Timing == 0 || req.Timing == sessionTimingVersion) && req.Activity == 0 &&
		(req.Before == 2 && req.SeedBefore >= 2 && req.Final == 0 ||
			req.Before != 2 && req.SeedBefore == 0)
}

func (req protectedPagingRequest) MarshalJSON() ([]byte, error) {
	if !req.validForkOrdinal() ||
		req.Live != 0 && (req.Live != 1 || req.Turns != 1 || req.Final != 0) ||
		req.Timing != 0 && (req.Timing > sessionTimingVersion || req.Turns != 1 || req.Before != 0 ||
			req.Through != req.Watermark.Sequence) ||
		req.Activity != 0 && (req.Activity != 1 || req.Turns != 1 || req.Before != 0 ||
			req.Through != req.Watermark.Sequence) {
		return nil, ErrSourceLost
	}
	var sealed *helperWatermark
	if req.Sealed != (helperWatermark{}) {
		sealed = &req.Sealed
	}
	var initial *protectedInitial
	var fork *protectedFork
	var startup *sessionview.StartupAnchor
	switch {
	case req.Startup != (sessionview.StartupAnchor{}):
		if req.Initial != (protectedInitial{}) || req.Fork != (protectedFork{}) || req.Turns != 1 ||
			!req.Startup.Matches(sessionview.DirectWatermark(req.Watermark)) ||
			sealed != nil && !req.Startup.Matches(sessionview.DirectWatermark(*sealed)) {
			return nil, ErrSourceLost
		}
		startup = &req.Startup
	case req.Fork != (protectedFork{}):
		if req.Initial != (protectedInitial{}) || sealed != nil && req.Sealed.Sequence < 2 {
			return nil, ErrSourceLost
		}
		fork = &req.Fork
	default:
		initial = &req.Initial
	}
	return json.Marshal(struct {
		Watermark  helperWatermark            `json:"watermark"`
		Sealed     *helperWatermark           `json:"sealed,omitempty"`
		Instance   string                     `json:"instance"`
		Initial    *protectedInitial          `json:"initial,omitempty"`
		Fork       *protectedFork             `json:"fork,omitempty"`
		Startup    *sessionview.StartupAnchor `json:"startup,omitempty"`
		Directory  protectedFileID            `json:"directory"`
		Journal    protectedFileID            `json:"journal"`
		Through    uint64                     `json:"through"`
		Before     uint64                     `json:"before"`
		SeedBefore uint64                     `json:"seed_before,omitempty"`
		Turns      uint8                      `json:"turns,omitempty"`
		Live       uint8                      `json:"live,omitempty"`
		Final      uint8                      `json:"final,omitempty"`
		Timing     uint8                      `json:"timing,omitempty"`
		Activity   uint8                      `json:"activity,omitempty"`
	}{req.Watermark, sealed, req.Instance, initial, fork, startup, req.Directory, req.Journal,
		req.Through, req.Before, req.SeedBefore, req.Turns, req.Live, req.Final, req.Timing, req.Activity})
}

func (req *protectedPagingRequest) UnmarshalJSON(body []byte) error {
	fields := readProtectedObject(body, 12)
	*req = protectedPagingRequest{}
	fieldCount := 7
	if fields["turns"] != nil {
		fieldCount++
		if !fields.read("turns", &req.Turns) || req.Turns != 1 {
			return ErrSourceLost
		}
	}
	if fields["live"] != nil {
		fieldCount++
		if req.Turns != 1 || fields["final"] != nil || !fields.read("live", &req.Live) || req.Live != 1 {
			return ErrSourceLost
		}
	}
	if fields["final"] != nil {
		fieldCount++
		if req.Turns != 1 || !fields.read("final", &req.Final) || req.Final != 1 {
			return ErrSourceLost
		}
	}
	if fields["timing"] != nil {
		fieldCount++
		if req.Turns != 1 || !fields.read("timing", &req.Timing) || req.Timing == 0 || req.Timing > sessionTimingVersion {
			return ErrSourceLost
		}
	}
	if fields["activity"] != nil {
		fieldCount++
		if req.Turns != 1 || !fields.read("activity", &req.Activity) || req.Activity != 1 {
			return ErrSourceLost
		}
	}
	if fields["sealed"] != nil {
		fieldCount++
	}
	if fields["seed_before"] != nil {
		fieldCount++
		if !fields.read("seed_before", &req.SeedBefore) || req.SeedBefore == 0 {
			return ErrSourceLost
		}
	}
	if len(fields) != fieldCount {
		return ErrSourceLost
	}
	bound, ok := readHelperWatermark(fields["watermark"])
	if !ok || !fields.read("instance", &req.Instance) || !fields.read("through", &req.Through) ||
		!fields.read("before", &req.Before) || !readProtectedFile(fields["directory"], &req.Directory) ||
		!readProtectedFile(fields["journal"], &req.Journal) {
		return ErrSourceLost
	}
	if (req.Final == 1 || req.Timing != 0 || req.Activity == 1) && (req.Before != 0 || req.Through != bound.Sequence) {
		return ErrSourceLost
	}
	req.Watermark = helperWatermark(bound)
	if fields["sealed"] != nil {
		seal, ok := readHelperWatermark(fields["sealed"])
		if !ok || !sameOrLaterBound(bound, seal) {
			return ErrSourceLost
		}
		req.Sealed = helperWatermark(seal)
	}
	if req.SeedBefore != 0 && fields["fork"] == nil {
		return ErrSourceLost
	}
	if fields["startup"] != nil {
		startup := readProtectedObject(fields["startup"], 4)
		if fields["initial"] != nil || fields["fork"] != nil || req.Turns != 1 ||
			len(startup) != 4 || !startup.read("seq", &req.Startup.Sequence) ||
			!startup.read("end", &req.Startup.End) || !startup.read("sha256", &req.Startup.SHA256) ||
			!startup.read("context_sha256", &req.Startup.ContextSHA256) ||
			!req.Startup.Matches(sessionview.DirectWatermark(bound)) ||
			req.Sealed != (helperWatermark{}) && !req.Startup.Matches(sessionview.DirectWatermark(req.Sealed)) {
			return ErrSourceLost
		}
		return nil
	}
	if fields["fork"] != nil && fields["initial"] == nil {
		if !readProtectedFork(fields["fork"], &req.Fork) || !req.validForkOrdinal() ||
			req.Sealed != (helperWatermark{}) && req.Sealed.Sequence < 2 {
			return ErrSourceLost
		}
		return nil
	}
	if fields["initial"] != nil && fields["fork"] == nil && (!decodeProtectedInitial(fields["initial"], &req.Initial) ||
		req.Sealed != (helperWatermark{}) && Watermark(req.Sealed).Sequence <= req.Initial.Sequence) {
		return ErrSourceLost
	}
	if fields["initial"] != nil && fields["fork"] == nil {
		return nil
	}
	return ErrSourceLost
}

type protectedPagingState struct {
	current         Watermark
	firstNewest     Watermark
	staged, checked uint64
}

// pagingProgress is a validated native advance. Keep it private to the
// helper exchange so a public read cannot mistake it for a page or refusal.
type pagingProgress struct {
	staged, checked uint64
	roomChecked     uint64
}

// Progress and a locally expired cursor both complete the exchange without
// retiring the child. Neither can carry a page.
type protectedPagingResult struct {
	page     NativePage
	progress pagingProgress
	hold     error
}

func (result protectedPagingResult) oneShot() (NativePage, error) {
	if result.progress != (pagingProgress{}) {
		return NativePage{}, ErrHelperUnavailable
	}
	return result.page, result.hold
}

func (source *helperSource) readProtectedPaging(ctx context.Context, page PageRequest) (NativePage, error) {
	return source.readProtectedPagingMode(ctx, page, false)
}

func (source *helperSource) readProtectedPagingMode(ctx context.Context, page PageRequest, final bool) (NativePage, error) {
	result, err := source.readProtectedPagingStep(ctx, page, final)
	if err != nil {
		return NativePage{}, err
	}
	return result.oneShot()
}

func (source *helperSource) readProtectedPagingStep(ctx context.Context, page PageRequest, final bool) (protectedPagingResult, error) {
	scope, current := source.key.protected, source.pagingBound
	step := activeReadStep(ctx)
	if step != nil {
		expectedLane := ReadStepStrict
		if source.member.earlierPage {
			expectedLane = ReadStepEarlier
		}
		if !scope.turns || !source.liveOlder && !source.member.earlierPage || source.key.protected.stoppedLock.Inode != 0 ||
			step.Lane() != 0 && (step.Lane() != expectedLane || step.cursor.earlier != source.earlierRead) {
			return protectedPagingResult{}, ErrReadStepDenied
		}
		var err error
		current, page, err = applyReadStepCut(step, current, page)
		if err != nil {
			return protectedPagingResult{}, err
		}
	}
	frozen := page.Watermark
	floor := scope.initial.Sequence
	if scope.startup.Valid() {
		floor = scope.startup.Sequence
	}
	if scope.fork != (protectedFork{}) {
		floor = 2
	}
	older := page.Before <= frozen.Sequence
	stopped := scope.stoppedLock.Inode != 0
	roleFork := scope.fork.Version == forkRoleVersion
	seedContinuation := page.SeedBefore != 0 && roleFork && page.Before == 2 &&
		source.forkRole != nil && page.SeedBefore >= 2 && page.SeedBefore <= uint64(len(source.forkRole.rows))
	if source.checkPagingPin == nil || page.Target != source.key.ref || !frozen.valid() ||
		!sameOrLaterBound(current, frozen) || frozen.End <= binaryHeaderBytes ||
		(stopped && frozen != current) ||
		(page.SeedBefore != 0 && !seedContinuation) ||
		(older && page.Before <= floor && !seedContinuation) ||
		(!older && (frozen != current || page.Before != current.Sequence+1)) {
		return protectedPagingResult{}, ErrSourceLost
	}
	req := protectedPagingRequest{
		Watermark: helperWatermark(current), Instance: scope.source.Owner.InstanceID, Initial: scope.initial, Startup: scope.startup,
		Sealed: helperWatermark(scope.sealed), continuity: source.continuity, memberDirect: source.memberDirect,
		Fork:      scope.fork,
		Directory: protectedIdentity(scope.source.Directory), Journal: protectedIdentity(scope.source.Journal),
		Through: frozen.Sequence,
	}
	if roleFork {
		req.Startup = sessionview.StartupAnchor{}
		req.SeedBefore, req.forkRole, req.forkSeedOnly = page.SeedBefore, source.forkRole, source.forkSeedOnly
	}
	if scope.turns {
		req.Turns = 1
	}
	if final {
		if !scope.turns || older || stopped || source.liveNewest {
			return protectedPagingResult{}, ErrSourceLost
		}
		req.Final = 1
	}
	if page.Timing || page.SessionTiming {
		if !scope.turns || older || stopped || !source.liveOlder {
			return protectedPagingResult{}, ErrSourceLost
		}
		req.Timing = 1
		if page.SessionTiming {
			req.Timing = sessionTimingVersion
		}
	}
	if page.Activity {
		if !scope.turns || older || stopped || !source.liveOlder {
			return protectedPagingResult{}, ErrSourceLost
		}
		req.Activity = 1
	}
	if older {
		req.Before = page.Before
	}
	// Older pages can keep a bound inside a previously open turn even after
	// Newest has advanced to an idle, closed bound. Do not change the slot key.
	if !roleFork && !final && (older && source.liveOlder || !older && source.liveNewest) {
		req.Live = 1
	}
	if step != nil && step.slot != nil {
		req.Live = 0
		if step.cursor.live {
			req.Live = 1
		}
	}
	frame, err := readStepFrame(step, req)
	if err != nil {
		return protectedPagingResult{}, err
	}
	var progress pagingProgress
	return runCheckedHelper(ctx, source, older, step, func(slot *helperSlot) (protectedPagingResult, error) {
		state := &slot.paging
		if older && (state.firstNewest.Sequence == 0 || !sameOrLaterBound(frozen, state.firstNewest)) {
			return protectedPagingResult{hold: ErrBoundExpired}, nil
		}
		if state.current.Sequence != 0 && !sameOrLaterBound(current, state.current) {
			return protectedPagingResult{}, ErrSourceLost
		}
		// A new child waited for startup after the in-lane check. A stopped
		// call rechecks again before sending its first paging request.
		if stopped && state.current.Sequence == 0 && source.checkPagingPin(ctx) != nil {
			return protectedPagingResult{}, ErrSourceLost
		}
		fields, err := slot.child.exchangeProtectedLimit(req, req.requestLimit())
		if err != nil {
			return protectedPagingResult{}, err
		}
		if step != nil {
			state.staged, state.checked = step.cursor.result.staged, step.cursor.result.checked
		}
		result, err := state.accept(fields, page.Target, req, frozen)
		progress = result.progress
		return result, err
	}, func(slot *helperSlot) error {
		if step == nil || progress == (pagingProgress{}) {
			return nil
		}
		return source.nextReadStep(slot, step, readStepCursor{cut: current, page: page, frame: frame,
			live: req.Live == 1, result: progress, earlier: source.earlierRead})
	})
}

func (req protectedPagingRequest) requestLimit() int {
	extra := timingFieldCount(req.Timing)*timingRequestBytes + int(req.Activity)*activityRequestBytes
	if req.Fork != (protectedFork{}) || req.Startup.Valid() {
		if req.Sealed != (helperWatermark{}) {
			return sealedForkRequestBytes + extra
		}
		return forkRequestBytes + extra
	}
	if req.Sealed != (helperWatermark{}) {
		return sealedRequestBytes + extra
	}
	return helperRequestBytes + extra
}

// The helper verifies the hashes and ancestor relation against journal bytes.
// A changed bound must advance both coordinates before we ask it to do so.
func sameOrLaterBound(next, prior Watermark) bool {
	return next == prior || (next.Sequence > prior.Sequence && next.End > prior.End)
}

// The caller must first bind the session and complete request echo. Only
// advancing counters within the proved cut and an empty array count as work.
func decodePagingProgress(fields helperFields, bound Watermark, prior pagingProgress) (pagingProgress, error) {
	return decodePagingProgressFrame(fields, bound, prior, false)
}

func decodePagingProgressFrame(fields helperFields, bound Watermark, prior pagingProgress, room bool) (pagingProgress, error) {
	var step pagingProgress
	if !fields.read("staged", &step.staged) || !fields.read("checked", &step.checked) ||
		!bytes.Equal(bytes.TrimSpace(fields["rows"]), []byte("[]")) ||
		step.checked > step.staged || step.staged > bound.Sequence || step.staged < prior.staged ||
		step.checked < prior.checked {
		return pagingProgress{}, ErrSourceLost
	}
	expected := 6
	if _, present := fields["room_checked"]; present {
		expected++
		if !room || !fields.read("room_checked", &step.roomChecked) || step.roomChecked == 0 ||
			step.roomChecked >= step.checked || step.staged != bound.Sequence {
			return pagingProgress{}, ErrSourceLost
		}
	}
	// A paused Room probe may advance its earlier-prefix position while
	// the main traversal remains at the candidate. A later checked record
	// can start a new probe.
	if len(fields) != expected || step == prior || step.checked == prior.checked && step.roomChecked < prior.roomChecked {
		return pagingProgress{}, ErrSourceLost
	}
	return step, nil
}

func (state *protectedPagingState) accept(fields helperFields, ref agentbackend.ConversationRef, req protectedPagingRequest, frozen Watermark) (protectedPagingResult, error) {
	var result protectedPagingResult
	var kind, session string
	if (req.Fork.Version == forkRoleVersion) != (req.forkRole != nil) || !req.validForkOrdinal() {
		return result, ErrSourceLost
	}
	if !fields.read("type", &kind) {
		return result, ErrSourceLost
	}
	if kind == "coverage_hold" || kind == "error" {
		return result, protectedRefusal(fields, kind)
	}
	if !fields.read("session", &session) || session != ref.NativeID || !echoesProtectedPaging(fields["request"], req) {
		return result, ErrSourceLost
	}
	if req.continuity == nil && req.Sealed != (helperWatermark{}) || req.continuity != nil &&
		req.Sealed != helperWatermark(snapshotWatermark(req.continuity.seal().JournalSnapshot)) {
		return result, ErrSourceLost
	}
	current := Watermark(req.Watermark)
	if kind == "protected_progress" {
		progress, err := decodePagingProgress(fields, current, pagingProgress{staged: state.staged, checked: state.checked})
		if err != nil {
			return result, err
		}
		state.current, state.staged, state.checked = current, progress.staged, progress.checked
		return protectedPagingResult{progress: progress}, nil
	}
	wantKind := "protected_pairs_page"
	if req.Turns == 1 {
		wantKind = "protected_turns_page"
	}
	timing, timingOK := readTurnTiming(fields["timing"], req.Timing)
	activity, tools, activityOK := readTurnActivity(fields["activity"], req.Activity, req.Through)
	totals, totalsOK := readSessionTiming(fields["totals"], req.Timing, timing)
	fieldCount := 8 + int(req.Final) + timingFieldCount(req.Timing) + int(req.Activity)
	if fields["totals"] != nil {
		fieldCount++
	}
	var nextSeed uint64
	if fields["next_seed_before"] != nil {
		fieldCount++
		if req.forkRole == nil || !fields.read("next_seed_before", &nextSeed) || nextSeed < 2 {
			return result, ErrSourceLost
		}
	}
	if kind != wantKind || len(fields) != fieldCount ||
		req.Final == 0 && fields["final"] != nil || !timingOK || !totalsOK || !activityOK ||
		!activity.matchesTiming(timing) || len(tools) != 0 && (req.Live != 1 || timing.CompletedAtMS != 0) {
		return result, ErrSourceLost
	}
	ancestor, ok := readHelperWatermark(fields["page_watermark"])
	if !ok || ancestor != frozen {
		return result, ErrSourceLost
	}
	var rows []Row
	var first, provedNextSeed uint64
	var final *ProtectedFinalAnswer
	var lastTurnFailed bool
	var err error
	if req.Turns == 1 {
		rows, first, provedNextSeed, final, lastTurnFailed, err = decodeProtectedTurnGroups(fields, ancestor, req, activity.TurnID, tools)
	} else {
		rows, first, err = decodeProtectedPairs(fields, ancestor, req)
	}

	if err != nil {
		return result, err
	}
	var next uint64
	var more bool
	if !fields.read("next_before", &next) || !fields.read("more", &more) ||
		nextSeed != provedNextSeed ||
		!req.Startup.Valid() && more != (nextSeed != 0 || first != 0 && first != req.floor()) ||
		(more && (next != first || first <= req.Startup.Sequence || nextSeed != 0 && first != 2)) ||
		(!more && next != 0) {
		return result, ErrSourceLost
	}
	if req.Before == 0 && state.firstNewest.Sequence == 0 {
		state.firstNewest = ancestor
	}
	state.current, state.staged, state.checked = current, current.Sequence, current.Sequence
	return protectedPagingResult{page: NativePage{
		Target: ref, Watermark: ancestor, Rows: rows, NextBefore: next, NextSeedBefore: nextSeed,
		More: more, Timing: timing, Totals: totals, Activity: activity, LastTurnFailed: req.Before == 0 && lastTurnFailed, final: final,
	}}, nil
}

func echoesProtectedPaging(raw json.RawMessage, want protectedPagingRequest) bool {
	var got protectedPagingRequest
	want.continuity = nil
	want.memberDirect = nil
	want.forkRole, want.forkSeedOnly = nil, false
	// The v2 pair digest is for local row validation. The helper echoes
	// the original seed digest and the other wire fields.
	want.Fork.PairSHA256 = ""
	return json.Unmarshal(raw, &got) == nil && got == want
}

func (req protectedPagingRequest) floor() uint64 {
	if req.Fork != (protectedFork{}) {
		return 2
	}
	return req.Initial.Sequence
}

func decodeProtectedPairs(fields helperFields, bound Watermark, req protectedPagingRequest) ([]Row, uint64, error) {
	rows, err := readHelperRows(fields["rows"], true)
	if err != nil || len(rows) < 2 || len(rows)%2 != 0 {
		return nil, 0, ErrSourceLost
	}
	proofs := json.NewDecoder(bytes.NewReader(fields["proofs"]))
	if start, err := proofs.Token(); err != nil || start != json.Delim('[') {
		return nil, 0, ErrSourceLost
	}
	turns, responses, submits := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	inherited := make(map[string]bool)
	var previous protectedProof
	havePrevious := false
	var first uint64
	for i := 0; i < len(rows); i += 2 {
		var raw json.RawMessage
		if proofs.Decode(&raw) != nil {
			return nil, 0, ErrSourceLost
		}
		proofFields := readProtectedObject(raw, 7)
		if req.Fork != (protectedFork{}) && proofFields["fork"] != nil {
			if i != 0 {
				return nil, 0, ErrSourceLost
			}
			seed, ok := bindProtectedSeed(proofFields, req.Fork, rows[i:i+2])
			if !ok {
				return nil, 0, ErrSourceLost
			}
			turns[seed.turn], responses[seed.response], submits[seed.request] = true, true, true
			inherited[seed.request], inherited[seed.turn], inherited[seed.response], inherited[seed.item] = true, true, true, true
			first = 2
			continue
		}
		input, ok := readProtectedInput(proofFields["input"])
		if len(proofFields) != 7 || !ok || req.Fork == (protectedFork{}) &&
			(input.Sequence < req.Initial.Sequence ||
				(input.Sequence == req.Initial.Sequence && input != req.Initial) ||
				(input.Sequence > req.Initial.Sequence && input.ID == req.Initial.ID)) ||
			req.Fork != (protectedFork{}) && (input.Sequence <= 2 || input.ID == req.Fork.Operation) {
			return nil, 0, ErrSourceLost
		}
		producer := req.producer(input.Sequence)
		proof, ok := readProtectedProof(proofFields, bound, producer.instance, input.Sequence)
		if !ok || !producer.covers(proof.terminal, proof.receipt, proof.receipt.Sequence+1) ||
			(havePrevious && (input.Sequence <= previous.receipt.Sequence+1 || proof.terminal.End <= previous.receipt.End)) ||
			(req.Before != 0 && req.Before <= proof.receipt.Sequence+1) ||
			turns[proof.turn] || responses[proof.response] || submits[input.ID] ||
			inherited[proof.turn] || inherited[proof.response] || inherited[input.ID] ||
			!proof.bindRows(rows[i:i+2], input.Sequence) {
			return nil, 0, ErrSourceLost
		}
		if first == 0 {
			first = input.Sequence
		}
		turns[proof.turn], responses[proof.response] = true, true
		if input.ID != "" {
			submits[input.ID] = true
		}
		previous = proof
		havePrevious = true
	}
	if end, err := proofs.Token(); err != nil || end != json.Delim(']') {
		return nil, 0, ErrSourceLost
	}
	return rows, first, nil
}

type protectedSeedIDs struct {
	request, turn, response, item string
}

func bindProtectedSeed(fields helperFields, origin protectedFork, rows []Row) (protectedSeedIDs, bool) {
	var marker uint8
	var sequence uint64
	var seed protectedSeedIDs
	if len(rows) != 2 || len(fields) != 6 || !fields.read("fork", &marker) || marker != 1 ||
		!fields.read("seq", &sequence) || sequence != 2 ||
		!fields.read("request_id", &seed.request) || !lowerHex(seed.request, 32) ||
		!fields.read("turn_id", &seed.turn) || !lowerHex(seed.turn, 32) ||
		!fields.read("response_id", &seed.response) || !lowerHex(seed.response, 32) ||
		!fields.read("item_id", &seed.item) || !lowerHex(seed.item, 32) ||
		origin.Operation == seed.request || origin.Operation == seed.turn ||
		origin.Operation == seed.response || origin.Operation == seed.item ||
		seed.request == seed.turn || seed.request == seed.response || seed.request == seed.item ||
		seed.turn == seed.response || seed.turn == seed.item || seed.response == seed.item ||
		rows[0].Role != "user" || rows[0].ID != "fork/"+seed.request+"/user" || rows[0].Text == "" ||
		rows[1].Role != "assistant" || rows[1].ID != "fork/"+seed.item+"/assistant" || rows[1].Text == "" ||
		ForkSnapshotSHA256(rows[0].Text, rows[1].Text) != origin.pairSHA256() {
		return protectedSeedIDs{}, false
	}
	rows[0].TurnID, rows[1].TurnID = seed.turn, seed.turn
	return seed, true
}
