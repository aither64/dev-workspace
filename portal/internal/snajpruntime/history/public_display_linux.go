//go:build linux

package history

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

// PublicDisplayAdmission is bound by the caller to the original fixed mixed
// writer, its launch and input proof, and a qualified passive reader.
type PublicDisplayAdmission struct {
	ProtectedAdmission
	ActivePin     *ownerlaunch.ActiveJournalPin
	Reader        string
	Config        string
	ConfigSHA256  string
	AuthDir       string
	AuthDirectory ownerlaunch.JournalFileID
	// AuthRevisionSHA256 binds the exact original native login revision from
	// trusted launch evidence. A current login sample cannot supply this value.
	AuthRevisionSHA256 string
	// Current native redaction source, independent of the original launch.
	MaskRevisionSHA256 string
	InputSHA256        string
	StartupWitness     sessionview.DirectWatermark
	// MemberRoom is the retained Team endpoint for the selected Startup peer.
	MemberRoom    string
	TimerWakes    bool
	TimerDue      bool // negotiated only with the qualified live display reader
	ReadSteps     bool // qualified matched display reader and opted-in read
	PrivateInputs []PublicDisplayPrivateInput
	// ManagedPlain enables the qualified reader’s independent plain input
	// projection. A non-nil empty slice still opts in.
	ManagedPlain []uint64
	// DisplayCeiling limits a lead Messages projection to an exact proved
	// prefix. The actual live pin and helper publication checks stay current.
	DisplayCeiling Watermark
}

// PublicDisplayPrivateInput is supplied only by the original attached input's
// retained claim. It is sent in private helper setup, never in the reply.
type PublicDisplayPrivateInput struct {
	Sequence     uint64                   `json:"seq"`
	PrivateInput sessionview.PrivateInput `json:"private_input"`
	SHA256       string                   `json:"-"`
}

// Even the smallest valid item needs these bytes in the private setup.
const MaxPublicDisplayPrivateInputs = helperSetupBytes / len(`{"seq":1,"private_input":{"visible_bytes":0,"literals":["x"]}}`)

type publicDisplaySetup struct {
	Config              string                       `json:"config"`
	ConfigSHA256        string                       `json:"config_sha256"`
	AuthDir             string                       `json:"auth_dir"`
	AuthDirectory       protectedFileID              `json:"auth_directory"`
	AuthRevisionSHA256  string                       `json:"auth_revision_sha256"`
	ReadSteps           uint8                        `json:"read_steps,omitempty"`
	TimerDue            uint8                        `json:"timer_due,omitempty"`
	InitialSeq          uint64                       `json:"initial_seq,omitempty"`
	Startup             *sessionview.StartupAnchor   `json:"startup,omitempty"`
	Witness             *sessionview.DirectWatermark `json:"witness,omitempty"`
	Room                *publicDisplayRoomSetup      `json:"room,omitempty"`
	PrivateInputs       []PublicDisplayPrivateInput  `json:"private_inputs,omitempty"`
	ManagedPlain        *[]uint64                    `json:"managed_plain,omitempty"`
	ManagedPlainWindow  *displayInputCommitment      `json:"managed_plain_window,omitempty"`
	PrivateInputsWindow *displayInputCommitment      `json:"private_inputs_window,omitempty"`
}

type publicDisplayRoomSetup struct {
	Instance string         `json:"instance"`
	Route    map[string]any `json:"route"`
}

const publicDisplayMode = "display"
const maxTimerDueMS = 1<<53 - 1 // exact JSON integer in browsers
const timerWakesRequestBytes = len(`,"timer_wakes":1`)
const emptyPublicDisplayInputSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// PublicDisplaySource starts no worker and returns only the native reader's
// separately proved projection. It retains neither mutation nor final proof.
func (p *HelperPool) PublicDisplaySource(admission PublicDisplayAdmission) (Source, error) {
	source, err := p.openPublicDisplaySource(admission, nil)
	if err != nil {
		return nil, err
	}
	if admission.TimerWakes {
		if admission.Conversation.Member != "lead" || admission.Startup.Valid() || admission.MemberRoom != "" {
			return nil, ErrSourceLost
		}
		source.timerWakes = 1
	}
	if admission.ReadSteps && admission.Conversation.Member == "lead" && admission.DisplayCeiling == (Watermark{}) {
		if admission.ActivePin != nil {
			source.checkFiles = admission.ActivePin.RecheckFiles
		} else if admission.Pin != nil {
			source.checkFiles = admission.Pin.RecheckFiles
		}
	}
	ceiling := admission.DisplayCeiling
	if ceiling != (Watermark{}) {
		if admission.Conversation.Member != "lead" || admission.Startup.Valid() || !ceiling.valid() ||
			ceiling.Sequence < admission.InitialSequence || !sameOrLaterBound(source.helper.pagingBound, ceiling) {
			return nil, ErrSourceLost
		}
		for _, file := range admission.PrivateInputs {
			if file.Sequence > ceiling.Sequence {
				return nil, ErrSourceLost
			}
		}
		source.displayCeiling = ceiling
	}
	return source, nil
}

func (p *HelperPool) openPublicDisplaySource(admission PublicDisplayAdmission, room *publicDisplayRoomSetup) (publicDisplaySource, error) {
	if !canonicalPath(admission.Config) || !canonicalPath(admission.AuthDir) ||
		!lowerHex(admission.ConfigSHA256, 64) || !lowerHex(admission.InputSHA256, 64) || admission.AuthDirectory.Inode == 0 ||
		!lowerHex(admission.AuthRevisionSHA256, 64) {
		return publicDisplaySource{}, ErrSourceLost
	}
	peer := admission.Startup.Valid()
	witness := Watermark(admission.StartupWitness)
	if peer && (room != nil || admission.Continuity != nil || admission.MemberDirect != nil ||
		admission.InputSHA256 != emptyPublicDisplayInputSHA256 || !witness.valid() ||
		!admission.Startup.Matches(admission.StartupWitness)) ||
		!peer && witness != (Watermark{}) ||
		admission.MemberRoom != "" && (!peer || admission.Conversation.Member == "lead" ||
			!strings.HasPrefix(admission.MemberRoom, "team/") || !lowerHex(strings.TrimPrefix(admission.MemberRoom, "team/"), 32)) {
		return publicDisplaySource{}, ErrSourceLost
	}
	source, err := p.openLiveProtectedSource(admission.ProtectedAdmission,
		protectedScope{paging: true, turns: true}, admission.ActivePin, admission.Reader)
	if err != nil {
		return publicDisplaySource{}, err
	}
	if peer && !sameOrLaterBound(source.source.pagingBound, witness) {
		return publicDisplaySource{}, ErrSourceLost
	}
	return preparePublicDisplayScope(source.source, admission, room)
}

func preparePublicDisplayScope(helper *helperSource, admission PublicDisplayAdmission, room *publicDisplayRoomSetup) (publicDisplaySource, error) {
	var startup *sessionview.StartupAnchor
	var witness *sessionview.DirectWatermark
	if admission.Startup.Valid() {
		startup, witness = &admission.Startup, &admission.StartupWitness
	}
	var captionBytes map[uint64]int
	if len(admission.PrivateInputs) != 0 {
		if room != nil || startup != nil || admission.Conversation.Member != "lead" ||
			!admission.ReadSteps && len(admission.PrivateInputs) > MaxPublicDisplayPrivateInputs {
			return publicDisplaySource{}, ErrSourceLost
		}
		captionBytes = make(map[uint64]int, len(admission.PrivateInputs))
		last := admission.InitialSequence
		for _, file := range admission.PrivateInputs {
			if file.Sequence <= last || file.Sequence > helper.pagingBound.Sequence ||
				file.PrivateInput.VisibleBytes < 0 || len(file.PrivateInput.Literals) == 0 {
				return publicDisplaySource{}, ErrSourceLost
			}
			last = file.Sequence
			captionBytes[file.Sequence] = file.PrivateInput.VisibleBytes
		}
	}
	var managedPlain *[]uint64
	if admission.ManagedPlain != nil {
		if !admission.TimerWakes || admission.Conversation.Member != "lead" || startup != nil ||
			admission.Continuity != nil || admission.MemberDirect != nil || admission.MemberRoom != "" {
			return publicDisplaySource{}, ErrSourceLost
		}
		last := admission.InitialSequence
		for _, seq := range admission.ManagedPlain {
			if _, attached := captionBytes[seq]; seq <= last || seq > helper.pagingBound.Sequence || attached {
				return publicDisplaySource{}, ErrSourceLost
			}
			last = seq
		}
		managedPlain = &admission.ManagedPlain
	}
	if admission.TimerDue && (room != nil || admission.DisplayCeiling != (Watermark{}) || !helper.liveOlder) {
		return publicDisplaySource{}, ErrSourceLost
	}
	fields := publicDisplaySetup{
		Config: admission.Config, ConfigSHA256: admission.ConfigSHA256,
		AuthDir: admission.AuthDir, AuthDirectory: protectedIdentity(admission.AuthDirectory),
		AuthRevisionSHA256: admission.AuthRevisionSHA256, InitialSeq: admission.InitialSequence, Startup: startup, Witness: witness, Room: room,
		PrivateInputs: admission.PrivateInputs, ManagedPlain: managedPlain,
	}
	if admission.MaskRevisionSHA256 != "" {
		if !lowerHex(admission.MaskRevisionSHA256, 64) {
			return publicDisplaySource{}, ErrSourceLost
		}
		fields.AuthRevisionSHA256 = admission.MaskRevisionSHA256
	}
	if admission.TimerDue {
		fields.TimerDue = 1
	}
	if admission.ReadSteps {
		fields.ReadSteps = 1
	}
	var windows displayInputWindows
	var setup []byte
	var err error
	if len(admission.PrivateInputs) <= MaxPublicDisplayPrivateInputs {
		setup, err = json.Marshal(fields)
	}
	if err == nil && admission.ReadSteps && (setup == nil || len(setup)+1 > helperSetupBytes) {
		windows, err = windowDisplayInputs(&fields)
		if err == nil {
			setup, err = json.Marshal(fields)
		}
	}
	if err == nil && !admission.ReadSteps && len(setup)+1 > helperSetupBytes && fields.TimerDue != 0 {
		// Prefer the caller's existing row coverage over optional timing.
		fields.TimerDue = 0
		setup, err = json.Marshal(fields)
	}
	if err == nil && !admission.ReadSteps && len(setup)+1 > helperSetupBytes && fields.ManagedPlain != nil {
		// With the complete digest and original setup, the legacy reader path
		// can still verify chat that needs no independent plain input coverage.
		fields.ManagedPlain = nil
		admission.ManagedPlain = nil
		setup, err = json.Marshal(fields)
	}
	if err != nil || len(setup)+1 > helperSetupBytes {
		return publicDisplaySource{}, ErrSourceLost
	}
	helper.startup = append(setup, '\n')
	helper.key.mode = publicDisplayMode
	helper.key.redactionHash = sha256.Sum256(setup)
	helper.timerDue = fields.TimerDue != 0
	helper.readSteps = fields.ReadSteps != 0
	helper.member.display = true
	helper.member.room = room != nil
	return publicDisplaySource{helper: helper, inputSHA256: admission.InputSHA256,
		startupWitness: Watermark(admission.StartupWitness), captionBytes: captionBytes, memberRoom: admission.MemberRoom,
		managedPlain: admission.ManagedPlain, windows: windows}, nil
}

type publicDisplaySource struct {
	checkFiles     func(context.Context) error
	helper         *helperSource
	inputSHA256    string
	startupWitness Watermark
	captionBytes   map[uint64]int
	displayCeiling Watermark
	memberRoom     string
	timerWakes     uint8
	managedPlain   []uint64
	windows        displayInputWindows
}

type publicDisplayRequest struct {
	Watermark  helperWatermark `json:"watermark"`
	Directory  protectedFileID `json:"directory"`
	Journal    protectedFileID `json:"journal"`
	Through    uint64          `json:"through"`
	Before     uint64          `json:"before"`
	InputSHA   string          `json:"input_sha256"`
	Timing     uint8           `json:"timing,omitempty"`
	Activity   uint8           `json:"activity,omitempty"`
	TimerWakes uint8           `json:"timer_wakes,omitempty"`
	timerDue   bool
}

func (source publicDisplaySource) ReadHistoryPage(ctx context.Context, page PageRequest) (NativePage, error) {
	helper := source.helper
	scope, bound := helper.key.protected, helper.pagingBound
	if source.displayCeiling != (Watermark{}) {
		if page.Timing || page.Activity || page.SessionTiming {
			return NativePage{}, ErrSourceLost
		}
		bound = source.displayCeiling
	}
	step := activeReadStep(ctx)
	if step != nil {
		if !helper.readSteps || step.Lane() != 0 && step.Lane() != ReadStepDisplay {
			return NativePage{}, ErrReadStepDenied
		}
		var err error
		bound, page, err = applyReadStepCut(step, bound, page)
		if err != nil {
			return NativePage{}, err
		}
	}
	older := page.Before <= page.Watermark.Sequence
	floor := scope.initial.Sequence
	if scope.startup.Valid() {
		floor = scope.startup.Sequence
	}
	if page.Target != helper.key.ref || !page.Watermark.valid() || !sameOrLaterBound(bound, page.Watermark) ||
		page.Watermark.Sequence < floor || (scope.startup.Valid() && !sameOrLaterBound(page.Watermark, source.startupWitness)) ||
		(older && page.Before <= floor) ||
		(!older && (page.Watermark != bound || page.Before != bound.Sequence+1)) {
		return NativePage{}, ErrSourceLost
	}
	req := publicDisplayRequest{
		Watermark: helperWatermark(bound), Directory: protectedIdentity(scope.source.Directory),
		Journal: protectedIdentity(scope.source.Journal), Through: page.Watermark.Sequence, InputSHA: source.inputSHA256,
	}
	if page.Timing || page.SessionTiming {
		if older || !helper.liveOlder {
			return NativePage{}, ErrSourceLost
		}
		req.Timing = 1
		if page.SessionTiming {
			req.Timing = sessionTimingVersion
		}
	}
	if page.Activity {
		if older || !helper.liveOlder {
			return NativePage{}, ErrSourceLost
		}
		req.Activity = 1
	}
	if older {
		req.Before = page.Before
	}
	return runPublicDisplayStep(ctx, source, older, step, readStepCursor{cut: bound, page: page}, req, source.timerWakes,
		func(fields helperFields, req publicDisplayRequest) (NativePage, error) {
			return decodePublicDisplayPage(fields, page.Target, page.Watermark, req, floor, scope.startup.Valid(), source.captionBytes, source.memberRoom, source.managedPlain)
		})
}

func runPublicDisplayStep[T any](ctx context.Context, source publicDisplaySource, older bool, step *ReadStep,
	cursor readStepCursor, req publicDisplayRequest, timerWakes uint8,
	decode func(helperFields, publicDisplayRequest) (T, error),
) (T, error) {
	req.timerDue = source.helper.timerDue
	limit := helperRequestBytes + timingFieldCount(req.Timing)*timingRequestBytes + int(req.Activity)*activityRequestBytes
	return runPublicReadStep(ctx, source, older, step, cursor, timerWakes, limit, &req, &req,
		func(raw json.RawMessage) bool { return echoesPublicDisplayRequest(raw, req) },
		func(fields helperFields) (T, error) { return decode(fields, req) })
}

func runPublicReadStep[T any](ctx context.Context, source publicDisplaySource, older bool, step *ReadStep,
	cursor readStepCursor, timerWakes uint8, limit int, base *publicDisplayRequest, request any,
	echoes func(json.RawMessage) bool, decode func(helperFields) (T, error),
) (T, error) {
	helper := source.helper
	// Two 2.5s slices plus the six-second exchange reserve do not fit
	// in the ordinary eight-second budget. Keep a single deadline from
	// lane entry through the last pin check, capped by the caller.
	batch := step != nil && helper.liveOlder && cursor.page.Before != 0
	budget := helper.pool.timeout
	if batch && budget == defaultHelperTimeout {
		budget = 12 * time.Second
	}
	deadline := time.Now().Add(budget)
	if parent, ok := ctx.Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	return runCheckedHelperWithin(ctx, helper, older, step, budget, func(slot *helperSlot) (T, error) {
		var zero T
		if slot.child.timerWakes {
			base.TimerWakes = timerWakes
		}
		if source.managedPlain != nil && base.TimerWakes != 1 {
			return zero, ErrProtectedUnsupported
		}
		var err error
		cursor.frame, err = readStepFrame(step, request)
		if err != nil {
			return zero, err
		}
		if step != nil {
			cursor.inputs, cursor.result = step.cursor.inputs, step.cursor.result
		}
		for exchanges := 1; ; exchanges++ {
			fields, err := slot.child.exchangeDisplayRequest(request, limit+int(base.TimerWakes)*timerWakesRequestBytes,
				helper.key.ref.NativeID, source.windows, &cursor.inputs)
			if err != nil {
				return zero, err
			}
			var kind string
			if step == nil || !fields.read("type", &kind) || kind != "protected_progress" {
				cursor.result = pagingProgress{}
				return decode(fields)
			}
			var session string
			if !fields.read("session", &session) || session != helper.key.ref.NativeID || !echoes(fields["request"]) {
				return zero, ErrSourceLost
			}
			cursor.result, err = decodePagingProgressFrame(fields, cursor.cut, cursor.result, helper.member.room)
			if err != nil || !batch || exchanges >= 16 || time.Until(deadline) < 6*time.Second {
				return zero, err
			}
			// A progress frame stays inside this one pinned Newest read.
			// Check the frozen files between slices. runCheckedHelperWithin
			// samples the live writer before and after the batch, including
			// when returning an unfinished continuation.
			if !older && source.checkFiles != nil && helper.checkPagingPin != nil {
				if source.checkFiles(ctx) != nil {
					return zero, ErrSourceLost
				}
			} else if err := helper.recheckPagingPin(ctx); err != nil {
				return zero, err
			}
			if ctx.Err() != nil || slot.ctx.Err() != nil || time.Until(deadline) < 6*time.Second {
				return zero, nil
			}
		}
	}, func(slot *helperSlot) error {
		if cursor.result == (pagingProgress{}) {
			return nil
		}
		return helper.nextReadStep(slot, step, cursor)
	})
}

// ReadPublicRoom uses the separate display lane for an already admitted lead
// room. The caller keeps the original prefix and current Room custody through
// publication.
func (p *HelperPool) ReadPublicRoom(ctx context.Context, admission PublicDisplayAdmission, owner sessionview.Identity,
	room sessionview.IRCObservation, before uint64, pin *ownerlaunch.ExactHistoryJournalPin,
) (sessionview.IRCPage, error) {
	route := room.Route
	if pin == nil || pin.Idle != admission.Pin || pin.Active != admission.ActivePin ||
		!room.Connected || !room.Joined || room.Endpoint != route.Endpoint ||
		route.Room != "#team" || route.Identity != "operator" || route.Peer != "" {
		return sessionview.IRCPage{}, ErrSourceLost
	}
	source, err := p.openPublicDisplaySource(admission, &publicDisplayRoomSetup{Instance: owner.InstanceID, Route: route.WireFields()})
	if err != nil {
		return sessionview.IRCPage{}, err
	}
	source.helper.checkPagingPin = func(ctx context.Context) error { return pin.RecheckRoomPrefix(ctx, room) }
	if step := activeReadStep(ctx); step != nil {
		cut := source.helper.pagingBound
		page, err := source.readSteppedRoom(ctx, owner, route, before, admission.TimerWakes, readStepCursor{
			cut: cut, turn: pin.State.ActiveTurnID, active: pin.State.Active,
			roomLive: roomReadObservation{bound: cut, schema: pin.State.Schema},
		}, step)
		if progress, ok := err.(*ReadProgress); ok {
			progress.roomObservation = func() (roomReadObservation, error) {
				live, schema, err := pin.RoomPrefixObservation(room)
				return roomReadObservation{bound: Watermark(live), schema: schema}, err
			}
		}
		return page, err
	}
	return source.readRoom(ctx, owner, route, before, admission.TimerWakes && admission.Conversation.Member == "lead")
}

func (source publicDisplaySource) readRoom(ctx context.Context, owner sessionview.Identity, route sessionview.IRCRoute, before uint64, timerWakes bool) (sessionview.IRCPage, error) {
	return source.readSteppedRoom(ctx, owner, route, before, timerWakes, readStepCursor{cut: source.helper.pagingBound}, nil)
}

func (source publicDisplaySource) readSteppedRoom(ctx context.Context, owner sessionview.Identity, route sessionview.IRCRoute,
	before uint64, timerWakes bool, cursor readStepCursor, step *ReadStep,
) (sessionview.IRCPage, error) {
	helper := source.helper
	snapshot := helper.key.protected.source
	if step != nil {
		if !helper.readSteps || cursor.active && cursor.turn == "" || step.Lane() != 0 && step.Lane() != ReadStepRoom {
			return sessionview.IRCPage{}, ErrReadStepDenied
		}
		if step.slot != nil {
			old := step.cursor
			if cursor.active != old.active || cursor.turn != old.turn ||
				!cursor.roomLive.follows(old.roomLive, cursor.active) {
				step.Discard()
				return sessionview.IRCPage{}, ErrReadStepDenied
			}
			cursor.cut = old.cut
		}
	}
	bound := cursor.cut
	if snapshot.Owner.SessionID != owner.SessionID || snapshot.Owner.InstanceID != owner.InstanceID || before > bound.Sequence {
		return sessionview.IRCPage{}, ErrSourceLost
	}
	req := publicDisplayRequest{Watermark: helperWatermark(bound), Directory: protectedIdentity(snapshot.Directory),
		Journal: protectedIdentity(snapshot.Journal), Through: bound.Sequence, Before: before, InputSHA: source.inputSHA256}
	var wakes uint8
	if timerWakes {
		wakes = 1
	}
	// A fresh Room read can open a bounded scan. A continued read can only
	// use the exact slot and the same joined operator route and open turn.
	return runPublicDisplayStep(ctx, source, false, step, cursor, req, wakes, func(fields helperFields, _ publicDisplayRequest) (sessionview.IRCPage, error) {
		var kind string
		if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
			return sessionview.IRCPage{}, protectedRefusal(fields, kind)
		}
		page, err := sessionview.DecodeIRCReadReply(fields, owner, route, sessionview.DirectWatermark(bound), before)
		if err != nil {
			return sessionview.IRCPage{}, err
		}
		if len(page.Rows) > MaxEntries {
			return sessionview.IRCPage{}, ErrInvalidPage
		}
		for i, row := range page.Rows {
			page.Rows[i].Text = maskRetiredSubscriptionTokens(row.Text)
			if row.Direction != "incoming" ||
				(row.Kind != "history_ready" && (row.Kind != "message" && row.Kind != "notice" || row.Stream == "")) {
				return sessionview.IRCPage{}, ErrInvalidPage
			}
		}
		return page, nil
	})
}

func (child *historyChild) readyPublicDisplay(setup []byte, session string, timerDue, readSteps bool) error {
	reply, err := child.roundTrip(setup, helperReadyBytes)
	if err != nil {
		return err
	}
	var echoed string
	var timerWakes uint8
	advertised := reply.fields.read("timer_wakes", &timerWakes) && timerWakes == 1
	expected := 2
	if advertised {
		expected++
	}
	var due, steps uint8
	if readSteps {
		expected++
	}
	if timerDue {
		expected++
	}
	if reply.kind != "display_ready" || !reply.fields.read("session", &echoed) || echoed != session ||
		len(reply.fields) != expected || (reply.fields["timer_wakes"] != nil && !advertised) ||
		(timerDue && (!reply.fields.read("timer_due", &due) || due != 1)) ||
		(!timerDue && reply.fields["timer_due"] != nil) ||
		(readSteps && (!reply.fields.read("read_steps", &steps) || steps != 1)) ||
		(!readSteps && reply.fields["read_steps"] != nil) {
		return ErrSourceLost
	}
	child.timerWakes = advertised
	return nil
}

func echoesPublicDisplayRequest(raw json.RawMessage, req publicDisplayRequest) bool {
	echo := readProtectedObject(raw, 9)
	bound, boundOK := readHelperWatermark(echo["watermark"])
	var through, before uint64
	var inputSHA string
	var timing, activity, timerWakes uint8
	return len(echo) == 6+timingFieldCount(req.Timing)+int(req.Activity)+int(req.TimerWakes) &&
		boundOK && helperWatermark(bound) == req.Watermark &&
		echoesProtectedFile(echo["directory"], req.Directory) && echoesProtectedFile(echo["journal"], req.Journal) &&
		echo.read("through", &through) && through == req.Through &&
		echo.read("before", &before) && before == req.Before &&
		echo.read("input_sha256", &inputSHA) && inputSHA == req.InputSHA &&
		(req.Timing != 0 || echo["timing"] == nil) && (req.Timing == 0 || echo.read("timing", &timing) && timing == req.Timing) &&
		(req.Activity != 0 || echo["activity"] == nil) && (req.Activity != 1 || echo.read("activity", &activity) && activity == 1) &&
		(req.TimerWakes != 0 || echo["timer_wakes"] == nil) && (req.TimerWakes != 1 || echo.read("timer_wakes", &timerWakes) && timerWakes == 1)
}

func decodePublicDisplayPage(fields helperFields, ref agentbackend.ConversationRef, frozen Watermark, req publicDisplayRequest, initial uint64, startupPeer bool, captionBytes map[uint64]int, memberRoom string, managedPlain []uint64) (NativePage, error) {
	var kind, session string
	if !fields.read("type", &kind) {
		return NativePage{}, ErrSourceLost
	}
	if kind == "coverage_hold" || kind == "error" {
		return NativePage{}, protectedRefusal(fields, kind)
	}
	page := NativePage{Target: ref, Watermark: frozen}
	ancestor, ancestorOK := readHelperWatermark(fields["page_watermark"])
	cut := req.Before
	if cut == 0 {
		cut = frozen.Sequence + 1
	}
	var finalID *string
	timing, timingOK := readTurnTiming(fields["timing"], req.Timing)
	activity, tools, activityOK := readTurnActivity(fields["activity"], req.Activity, req.Through)
	member := startupPeer && ref.Member != "lead" && ref.Member != ""
	totals, totalsOK := readSessionTiming(fields["totals"], req.Timing, timing)
	expected := 8 + timingFieldCount(req.Timing) + int(req.Activity)
	if fields["totals"] != nil {
		expected++
	}
	if fields["timer_due_ms"] != nil {
		expected++
		if !req.timerDue || (!member && req.TimerWakes != 1) || req.Timing == 0 ||
			req.Before != 0 || req.Through != frozen.Sequence ||
			req.Watermark != helperWatermark(frozen) || !fields.read("timer_due_ms", &page.TimerDueMS) ||
			page.TimerDueMS <= 0 || page.TimerDueMS > maxTimerDueMS {
			return NativePage{}, ErrSourceLost
		}
	}
	if kind != "protected_public_page" || len(fields) != expected ||
		!activityOK || len(tools) != 0 || !activity.matchesTiming(timing) ||
		json.Unmarshal(fields["final_id"], &finalID) != nil || !timingOK || !totalsOK ||
		!fields.read("session", &session) || session != ref.NativeID ||
		!echoesPublicDisplayRequest(fields["request"], req) || !ancestorOK || ancestor != frozen ||
		!fields.read("more", &page.More) || !fields.read("next_before", &page.NextBefore) ||
		(page.More && (page.NextBefore <= initial || page.NextBefore >= cut)) || (!page.More && page.NextBefore != 0) {
		return NativePage{}, ErrSourceLost
	}
	if !member {
		memberRoom = ""
	}
	rows, err := decodeHelperRows(fields["rows"], true, true, memberRoom, managedPlain != nil && req.TimerWakes == 1)
	if err != nil || page.More && len(rows) == 0 {
		return NativePage{}, ErrSourceLost
	}
	var lastEvent, lastIRCSource uint64
	seenIRC := make(map[string]bool)
	for i := range rows {
		row := &rows[i]
		seq, ok := publicDisplayRowSequence(*row, initial, captionBytes)
		var source uint64
		if row.irc != nil {
			seq, source, ok = publicDisplayIRCRowSequence(row.ID, initial)
			if seenIRC[row.irc.itemID] || page.More && seq < page.NextBefore {
				return NativePage{}, ErrSourceLost
			}
			seenIRC[row.irc.itemID] = true
		}
		if !ok || seq != 0 && (seq < initial || seq >= cut || seq < lastEvent ||
			seq == lastEvent && (lastIRCSource == 0 || source <= lastIRCSource)) {
			return NativePage{}, ErrSourceLost
		}
		if seq != 0 {
			lastEvent, lastIRCSource = seq, source
		}
		if row.Role == "user" {
			if startupPeer {
				return NativePage{}, ErrSourceLost
			}
			if row.Input.NativePlain {
				_, managed := slices.BinarySearch(managedPlain, seq)
				_, attached := captionBytes[seq]
				if seq <= initial || managed || attached || row.ID != "event/"+strconv.FormatUint(seq, 10)+"/input_received" {
					return NativePage{}, ErrSourceLost
				}
			}
			row.Input.Sequence = seq
		}
		row.Text = maskRetiredSubscriptionTokens(row.Text)
		if finalID != nil && row.Role == "assistant" && row.ID == *finalID {
			page.DisplayFinalID = row.ID
		}
	}
	if finalID != nil && page.DisplayFinalID == "" {
		return NativePage{}, ErrSourceLost
	}
	page.Rows, page.Timing, page.Totals, page.Activity = rows, timing, totals, activity
	return page, nil
}

func publicDisplayRowSequence(row Row, initial uint64, captionBytes map[uint64]int) (uint64, bool) {
	if row.Role == "assistant" {
		response, suffix, ok := strings.Cut(row.ID, "/")
		ordinal, err := strconv.ParseUint(suffix, 10, 63)
		return 0, ok && lowerHex(response, 32) && err == nil && strconv.FormatUint(ordinal, 10) == suffix
	}
	event, ok := strings.CutPrefix(row.ID, "event/")
	seqText, kind, hasSequence := strings.Cut(event, "/")
	seq := canonicalPublicDisplaySequence(seqText)
	if !ok || !hasSequence || seq == 0 {
		return 0, false
	}
	if row.Role == "user" {
		if bytes, attached := captionBytes[seq]; attached {
			return seq, kind == "input_received" && (row.Text == "") == (bytes == 0)
		}
		return seq, row.Text != "" && (kind == "input_received" || kind == "steering_added" && seq > initial)
	}
	return seq, row.Role == "tool" &&
		(kind == "tool_started" && row.Text == "Tool started" || kind == "tool_finished" && row.Text == "Tool finished")
}

// IRC rows share an admission cut. The source suffix orders each group without
// presenting a local journal number as a room event identifier.
func publicDisplayIRCRowSequence(id string, initial uint64) (uint64, uint64, bool) {
	parts := strings.Split(id, "/")
	if len(parts) < 3 || parts[0] != "event" {
		return 0, 0, false
	}
	seq := canonicalPublicDisplaySequence(parts[1])
	if seq <= initial {
		return 0, 0, false
	}
	if len(parts) == 3 && parts[2] == "irc_authored" {
		return seq, 0, true
	}
	if len(parts) != 4 || parts[2] != "irc_admitted" {
		return 0, 0, false
	}
	source := canonicalPublicDisplaySequence(parts[3])
	return seq, source, source > initial && source < seq
}

func canonicalPublicDisplaySequence(value string) uint64 {
	seq, err := strconv.ParseUint(value, 10, 63)
	if err != nil || strconv.FormatUint(seq, 10) != value {
		return 0
	}
	return seq
}

func decodeMemberIRCDisplay(raw json.RawMessage, memberRoom string) *memberIRCDisplay {
	fields := readHelperObject(raw)
	var endpoint, stream, nick string
	var sequence uint64
	if len(fields) != 4 || !fields.read("endpoint", &endpoint) || endpoint != memberRoom ||
		!fields.read("stream", &stream) || !lowerHex(stream, 32) ||
		!fields.read("sequence", &sequence) || sequence == 0 || sequence > math.MaxInt64 ||
		!fields.read("nick", &nick) || !plainText(nick) || len(nick) > helperTextBytes {
		return nil
	}
	return &memberIRCDisplay{itemID: "team-irc:" + stream + ":" + strconv.FormatUint(sequence, 10), nick: nick}
}

// The reader masks exact live credentials. Retired subscription bearer
// tokens can outlive a login file in retained transcripts. Do not retain
// old credentials to recognize them.
var subscriptionToken = regexp.MustCompile(`(?i:(?:bearer[ \t]+|(?:access|refresh)_token["' ]*[:=][ "']*)[a-z0-9._~+/-]+=*)|eyJ[A-Za-z0-9_-]+[.][A-Za-z0-9_-]+[.][A-Za-z0-9_-]+`)

func maskRetiredSubscriptionTokens(text string) string {
	if !strings.Contains(text, "eyJ") && !strings.ContainsAny(text, "bB_") {
		return text
	}
	return subscriptionToken.ReplaceAllString(text, "[redacted]")
}
