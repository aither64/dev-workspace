package history

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const (
	protectedIntervalRequestBytes   = 1024
	protectedIntervalChainWireBytes = 4096
)

// The native boundary records the predecessor cut separately from the end of
// its own batch. The caller must independently authenticate both positions.
type protectedIntervalScope struct {
	Version      uint8                     `json:"version"`
	Operation    string                    `json:"operation"`
	Predecessor  string                    `json:"predecessor"`
	ConfigSHA256 string                    `json:"config_sha256"`
	Boundary     helperWatermark           `json:"boundary"`
	Prior        []protectedIntervalIssuer `json:"prior,omitempty"`
	PriorCount   uint64                    `json:"prior_count,omitempty"`
	PriorSHA256  string                    `json:"prior_sha256,omitempty"`
}

type protectedIntervalIssuer struct {
	Instance string          `json:"instance"`
	Through  helperWatermark `json:"through"`
}

type protectedIntervalRequest struct {
	Instance           string
	Initial            protectedInitial
	Startup            sessionview.StartupAnchor
	Directory, Journal protectedFileID
	Watermark          Watermark
	Before             uint64
	Interval           protectedIntervalScope
	continuity         *ProtectedContinuity
	streamPrior        []protectedIntervalIssuer
}

func (req protectedIntervalRequest) validIssuers() bool {
	scope := req.Interval
	if scope.Version == 3 {
		return len(scope.Prior) == 0 && scope.PriorCount != 0 &&
			scope.PriorCount == uint64(len(req.streamPrior)) && lowerHex(scope.PriorSHA256, 64)
	}
	if scope.PriorCount != 0 || scope.PriorSHA256 != "" {
		return false
	}
	if scope.Version == 1 {
		return len(scope.Prior) == 0
	}
	if scope.Version != 2 || len(scope.Prior) == 0 {
		return false
	}
	seen := map[string]bool{scope.Predecessor: true, req.Instance: true}
	prior := Watermark(scope.Boundary)
	for _, issuer := range scope.Prior {
		end := Watermark(issuer.Through)
		if !lowerHex(issuer.Instance, 32) || seen[issuer.Instance] || !end.valid() ||
			!sameOrLaterBound(end, prior) || !sameOrLaterBound(req.Watermark, end) {
			return false
		}
		seen[issuer.Instance], prior = true, end
	}
	return true
}

func (req protectedIntervalRequest) valid() bool {
	interval, boundary := req.Interval, Watermark(req.Interval.Boundary)
	lead := req.Initial.Sequence > 0 && req.Initial.Sequence < boundary.Sequence && lowerHex(req.Initial.ID, 32)
	startup := req.Startup != (sessionview.StartupAnchor{})
	return req.validIssuers() && lowerHex(interval.Operation, 32) && lowerHex(interval.Predecessor, 32) &&
		lowerHex(interval.ConfigSHA256, 64) && lowerHex(req.Instance, 32) && req.Instance != interval.Predecessor &&
		boundary.valid() && boundary.Sequence >= 3 && boundary.End > binaryHeaderBytes &&
		req.Watermark.valid() && sameOrLaterBound(req.Watermark, boundary) &&
		(req.Before == 0 || req.Before > boundary.Sequence && req.Before <= req.Watermark.Sequence) &&
		validIntervalFile(req.Directory) && validIntervalFile(req.Journal) && req.Directory != req.Journal &&
		(startup && req.Initial == (protectedInitial{}) && req.Startup.Matches(sessionview.DirectWatermark(boundary)) ||
			!startup && lead)
}

func (req protectedIntervalRequest) wireLimit() int {
	if req.Interval.Version == 2 {
		return protectedIntervalChainWireBytes
	}
	return protectedIntervalRequestBytes
}

func validIntervalFile(id protectedFileID) bool {
	_, device := canonicalTurnNumber(id.Device)
	inode, ok := canonicalTurnNumber(id.Inode)
	return device && ok && inode != 0
}

func (req protectedIntervalRequest) MarshalJSON() ([]byte, error) {
	if !req.valid() {
		return nil, ErrInvalidPage
	}
	var initial *protectedInitial
	var startup *sessionview.StartupAnchor
	if req.Startup.Valid() {
		startup = &req.Startup
	} else {
		initial = &req.Initial
	}
	raw, err := json.Marshal(struct {
		Turns     uint8                      `json:"turns"`
		Instance  string                     `json:"instance"`
		Initial   *protectedInitial          `json:"initial,omitempty"`
		Startup   *sessionview.StartupAnchor `json:"startup,omitempty"`
		Directory protectedFileID            `json:"directory"`
		Journal   protectedFileID            `json:"journal"`
		Watermark helperWatermark            `json:"watermark"`
		Through   uint64                     `json:"through"`
		Before    uint64                     `json:"before"`
		Interval  protectedIntervalScope     `json:"interval"`
	}{1, req.Instance, initial, startup, req.Directory, req.Journal, helperWatermark(req.Watermark),
		req.Watermark.Sequence, req.Before, req.Interval})
	if err != nil {
		return nil, err
	}
	if len(raw)+1 > req.wireLimit() {
		return nil, ErrHelperLimit
	}
	return raw, nil
}

func (req protectedIntervalRequest) echoed(raw json.RawMessage) bool {
	fields := readProtectedObject(raw, 9)
	interval := readProtectedObject(fields["interval"], 7)
	boundary, boundaryOK := readHelperWatermark(interval["boundary"])
	watermark, watermarkOK := readHelperWatermark(fields["watermark"])
	var turns, version, through, before uint64
	var instance, operation, predecessor, config string
	if len(fields) != 9 || !req.echoedIssuers(interval) || !boundaryOK || !watermarkOK ||
		boundary != Watermark(req.Interval.Boundary) || watermark != req.Watermark ||
		!fields.read("turns", &turns) || turns != 1 ||
		!fields.read("instance", &instance) || instance != req.Instance ||
		!fields.read("through", &through) || through != req.Watermark.Sequence ||
		!fields.read("before", &before) || before != req.Before ||
		!echoesProtectedFile(fields["directory"], req.Directory) || !echoesProtectedFile(fields["journal"], req.Journal) ||
		!interval.read("version", &version) || version != uint64(req.Interval.Version) ||
		!interval.read("operation", &operation) || operation != req.Interval.Operation ||
		!interval.read("predecessor", &predecessor) || predecessor != req.Interval.Predecessor ||
		!interval.read("config_sha256", &config) || config != req.Interval.ConfigSHA256 {
		return false
	}
	if !req.Startup.Valid() {
		return fields["startup"] == nil && echoesProtectedInitial(fields["initial"], req.Initial)
	}
	startup := readProtectedObject(fields["startup"], 4)
	var anchor sessionview.StartupAnchor
	return fields["initial"] == nil && len(startup) == 4 && startup.read("seq", &anchor.Sequence) &&
		startup.read("end", &anchor.End) && startup.read("sha256", &anchor.SHA256) &&
		startup.read("context_sha256", &anchor.ContextSHA256) && anchor == req.Startup
}

func (req protectedIntervalRequest) echoedIssuers(interval helperFields) bool {
	if req.Interval.Version == 3 {
		var count uint64
		var digest string
		return len(interval) == 7 && interval.read("prior_count", &count) && count == req.Interval.PriorCount &&
			interval.read("prior_sha256", &digest) && digest == req.Interval.PriorSHA256
	}
	if req.Interval.Version == 1 {
		return len(interval) == 5
	}
	var issuers []json.RawMessage
	if len(interval) != 6 || !interval.read("prior", &issuers) || len(issuers) != len(req.Interval.Prior) {
		return false
	}
	for i, raw := range issuers {
		fields := readProtectedObject(raw, 2)
		var instance string
		through, ok := readHelperWatermark(fields["through"])
		if len(fields) != 2 || !ok || !fields.read("instance", &instance) ||
			req.Interval.Prior[i] != (protectedIntervalIssuer{instance, helperWatermark(through)}) {
			return false
		}
	}
	return true
}

// A progress reply is rowless. A terminal interval page always carries its
// explicit gap. Keeping the type distinct avoids reusing whole-prefix results.
type protectedIntervalResult struct {
	page     NativePage
	gap      bool
	progress pagingProgress
}

func (child *historyChild) protectedIntervalStep(ref agentbackend.ConversationRef, req protectedIntervalRequest,
	prior pagingProgress, memberDirect *MemberDirectInputs,
) (protectedIntervalResult, error) {
	fields, err := child.exchangeProtectedLimit(req, req.wireLimit())
	if err != nil {
		return protectedIntervalResult{}, err
	}
	return decodeProtectedInterval(fields, ref, req, prior, memberDirect)
}

func decodeProtectedInterval(fields helperFields, ref agentbackend.ConversationRef, req protectedIntervalRequest,
	prior pagingProgress, memberDirect *MemberDirectInputs,
) (protectedIntervalResult, error) {
	var result protectedIntervalResult
	var kind, session string
	if !req.valid() || !fields.read("type", &kind) {
		return result, ErrSourceLost
	}
	if kind == "coverage_hold" || kind == "error" {
		if errors.Is(protectedRefusal(fields, kind), ErrHelperLimit) {
			return result, ErrHelperLimit
		}
		return result, ErrSourceLost
	}
	if !fields.read("session", &session) || session != ref.NativeID || !req.echoed(fields["request"]) {
		return result, ErrSourceLost
	}
	if kind == "protected_progress" {
		progress, err := decodePagingProgress(fields, req.Watermark, prior)
		return protectedIntervalResult{progress: progress}, err
	}
	var gap, more bool
	var next uint64
	bound, ok := readHelperWatermark(fields["page_watermark"])
	if kind != "protected_interval_page" || len(fields) != 9 || !ok || bound != req.Watermark ||
		!fields.read("gap", &gap) || !gap || !fields.read("more", &more) || !fields.read("next_before", &next) {
		return result, ErrSourceLost
	}
	floor := Watermark(req.Interval.Boundary)
	groups := protectedPagingRequest{Instance: req.Instance, Initial: req.Initial, Startup: req.Startup,
		Before: req.Before, intervalFloor: floor, memberDirect: memberDirect, continuity: req.continuity}
	rows, first, _, _, _, err := decodeProtectedTurnGroups(fields, bound, groups, "", nil)
	if err != nil || more && (next != first || first <= floor.Sequence+1) || !more && next != 0 {
		return result, ErrSourceLost
	}
	return protectedIntervalResult{gap: true, page: NativePage{
		Target: ref, Watermark: bound, Rows: rows, NextBefore: next, More: more,
	}}, nil
}

// ProtectedIntervalAdmission describes a checked seat and independent audience
// at one settled cut. Check retains their full authority through each exchange.
// A caller also keeps the pin and repeats Check through publication.
type ProtectedIntervalAdmission struct {
	Conversation agentbackend.ConversationRef
	Pin          liveJournalPin
	Owner        ownerlaunch.Owner
	Reader       string
	Policy       string
	Check        func(context.Context) error
	InitialSeq   uint64
	InitialID    string
	Startup      sessionview.StartupAnchor
	Operation    string
	Predecessor  string
	ConfigSHA256 string
	Cut          Watermark
	Boundary     Watermark
	MemberDirect *MemberDirectInputs
	Chain        *ReleasedIntervalChain
}

// ProtectedIntervalSource uses a separate lane in the admitted grant's pool.
// The cursor key additionally binds the proof, audience, executable and W.
type ProtectedIntervalSource struct {
	source  *helperSource
	request protectedIntervalRequest
}

func (p *HelperPool) ProtectedIntervalSource(admission ProtectedIntervalAdmission) (*ProtectedIntervalSource, error) {
	if admission.Pin == nil {
		return nil, ErrSourceLost
	}
	snapshot, err := admission.Pin.Snapshot()
	if err != nil {
		return nil, ErrSourceLost
	}
	return p.protectedIntervalSource(admission, snapshot, ownerlaunch.JournalFileID{}, admission.Pin.Recheck)
}

func (p *HelperPool) protectedIntervalSource(admission ProtectedIntervalAdmission, snapshot ownerlaunch.JournalSnapshot,
	stoppedLock ownerlaunch.JournalFileID, recheck func(context.Context) error,
) (*ProtectedIntervalSource, error) {
	if admission.Check == nil || snapshot.Owner != admission.Owner || !canonicalPath(admission.Reader) ||
		!lowerHex(admission.Policy, 64) || !admission.Cut.valid() || admission.Cut.Sequence == 0 ||
		admission.Cut.Sequence+1 != admission.Boundary.Sequence || admission.Cut.End <= binaryHeaderBytes ||
		admission.Cut.End >= admission.Boundary.End || admission.InitialSeq > admission.Cut.Sequence ||
		admission.Startup.Valid() && !admission.Startup.Matches(sessionview.DirectWatermark(admission.Cut)) {
		return nil, ErrSourceLost
	}
	req := protectedIntervalRequest{
		Instance: snapshot.Owner.InstanceID, Initial: protectedInitial{admission.InitialSeq, admission.InitialID},
		Startup: admission.Startup, Directory: protectedIdentity(snapshot.Directory), Journal: protectedIdentity(snapshot.Journal),
		Watermark: snapshotWatermark(snapshot), Interval: protectedIntervalScope{
			Version: 1, Operation: admission.Operation, Predecessor: admission.Predecessor,
			ConfigSHA256: admission.ConfigSHA256, Boundary: helperWatermark(admission.Boundary),
		},
	}
	if err := req.bindReleased(admission.Chain, snapshot, stoppedLock); err != nil {
		return nil, err
	}
	if !req.valid() {
		return nil, ErrSourceLost
	}
	identity, err := json.Marshal(struct {
		Request protectedIntervalRequest
		Cut     Watermark
		Owner   ownerlaunch.Owner
		Reader  string
		Writer  string
		Dotdir  string
		Policy  string
	}{req, admission.Cut, snapshot.Owner, admission.Reader, snapshot.Executable, snapshot.Dotdir, admission.Policy})
	if err != nil {
		return nil, ErrSourceLost
	}
	digest := sha256.Sum256(identity)
	if admission.Chain != nil {
		digest, err = releasedIntervalDigest(digest, admission.Chain, req.continuity, stoppedLock)
		if err != nil {
			return nil, err
		}
	}
	source, err := p.admitProtectedSource(admission.Conversation, admission.Policy, protectedScope{
		source: snapshot, initial: req.Initial, startup: req.Startup, paging: true, turns: true,
		intervalDigest: digest, stoppedLock: stoppedLock,
	}, false, admission.Reader)
	if err != nil {
		return nil, err
	}
	source.member.interval = true
	source.memberDirect = admission.MemberDirect
	source.checkPagingPin = func(ctx context.Context) error {
		if err := admission.Check(ctx); err != nil {
			return err
		}
		return recheck(ctx)
	}
	return &ProtectedIntervalSource{source: source, request: req}, nil
}

func (s *ProtectedIntervalSource) Watermark() Watermark { return s.request.Watermark }

func (s *ProtectedIntervalSource) CursorKey(key [32]byte) [32]byte {
	if key == ([32]byte{}) {
		return key
	}
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("snajpagent-history-recovery-interval-v1\x00"))
	mac.Write(s.source.key.protected.intervalDigest[:])
	copy(key[:], mac.Sum(nil))
	return key
}

func (s *ProtectedIntervalSource) ReadHistoryPage(ctx context.Context, page PageRequest) (NativePage, error) {
	if s.source.key.protected.stoppedLock.Inode != 0 {
		return s.readStoppedHistoryPage(ctx, page)
	}
	return s.readHistoryPage(ctx, page)
}

func (s *ProtectedIntervalSource) readHistoryPage(ctx context.Context, page PageRequest) (NativePage, error) {
	source, req := s.source, s.request
	step := activeReadStep(ctx)
	if step != nil && step.slot != nil && (step.Lane() != ReadStepInterval || step.cursor.cut != req.Watermark) {
		return NativePage{}, ErrReadStepDenied
	}
	oldest, newest := req.Interval.Boundary.Sequence, req.Watermark.Sequence+1
	if page.Target != source.key.ref || page.Watermark != req.Watermark || page.Before <= oldest ||
		page.Before > newest || page.SeedBefore != 0 || page.Timing || page.SessionTiming || page.Activity {
		return NativePage{}, ErrSourceLost
	}
	older := page.Before != newest
	if older {
		req.Before = page.Before
	}
	frame, err := readStepFrame(step, req)
	if err != nil {
		return NativePage{}, err
	}
	var progress pagingProgress
	result, err := runCheckedHelper(ctx, source, older, step, func(slot *helperSlot) (protectedIntervalResult, error) {
		if older && slot.paging.firstNewest != req.Watermark {
			return protectedIntervalResult{}, ErrBoundExpired
		}
		if step != nil {
			progress = step.cursor.result
		}
		if req.Interval.Version == 3 && !slot.child.intervalPriorSent {
			if err := slot.child.sendIntervalPrior(page.Target.NativeID, req); err != nil {
				return protectedIntervalResult{}, err
			}
			if source.checkPagingPin(ctx) != nil {
				return protectedIntervalResult{}, ErrSourceLost
			}
		}
		result, err := slot.child.protectedIntervalStep(page.Target, req, progress, source.memberDirect)
		progress = result.progress
		if err == nil && result.gap && !older {
			slot.paging.firstNewest = req.Watermark
		}
		if err == nil && !result.gap && step == nil {
			return protectedIntervalResult{}, ErrHelperUnavailable
		}
		return result, err
	}, func(slot *helperSlot) error {
		if progress == (pagingProgress{}) {
			return nil
		}
		return source.nextReadStep(slot, step, readStepCursor{cut: req.Watermark, page: page, frame: frame, result: progress})
	})
	if err != nil {
		return NativePage{}, err
	}
	if !result.gap {
		return NativePage{}, ErrSourceLost
	}
	return result.page, nil
}

// VerifyHeldProtectedInterval returns only a verdict for private held/joining
// qualification. The owner of the transfer supplies and rechecks the exact
// held seat and its independent exclusion. No grant or cursor is retained.
func VerifyHeldProtectedInterval(ctx context.Context, admission ProtectedIntervalAdmission) error {
	if admission.Chain != nil {
		return ErrSourceLost
	}
	pool := newHelperPool(1, defaultHelperTimeout)
	defer pool.Close()
	source, err := pool.ProtectedIntervalSource(admission)
	if err != nil {
		return err
	}
	bound := source.Watermark()
	page, err := source.ReadHistoryPage(ctx, PageRequest{Target: admission.Conversation, Watermark: bound, Before: bound.Sequence + 1})
	if err != nil || len(page.Rows) != 0 || page.More {
		return ErrSourceLost
	}
	return ctx.Err()
}
