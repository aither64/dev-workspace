//go:build linux

package history

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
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
	InputSHA256        string
}

type publicDisplaySetup struct {
	Config             string          `json:"config"`
	ConfigSHA256       string          `json:"config_sha256"`
	AuthDir            string          `json:"auth_dir"`
	AuthDirectory      protectedFileID `json:"auth_directory"`
	AuthRevisionSHA256 string          `json:"auth_revision_sha256"`
	InitialSeq         uint64          `json:"initial_seq"`
}

const publicDisplayMode = "display"

// PublicDisplaySource starts no worker and returns only the native reader's
// separately proved projection. It retains neither mutation nor final proof.
func (p *HelperPool) PublicDisplaySource(admission PublicDisplayAdmission) (Source, error) {
	if !canonicalPath(admission.Config) || !canonicalPath(admission.AuthDir) ||
		!lowerHex(admission.ConfigSHA256, 64) || !lowerHex(admission.InputSHA256, 64) || admission.AuthDirectory.Inode == 0 ||
		!lowerHex(admission.AuthRevisionSHA256, 64) || admission.Startup.Valid() {
		return nil, ErrSourceLost
	}
	source, err := p.openLiveProtectedSource(admission.ProtectedAdmission,
		protectedScope{paging: true, turns: true}, admission.ActivePin, admission.Reader)
	if err != nil {
		return nil, err
	}
	setup, err := json.Marshal(publicDisplaySetup{
		Config: admission.Config, ConfigSHA256: admission.ConfigSHA256,
		AuthDir: admission.AuthDir, AuthDirectory: protectedIdentity(admission.AuthDirectory),
		AuthRevisionSHA256: admission.AuthRevisionSHA256, InitialSeq: admission.InitialSequence,
	})
	if err != nil || len(setup)+1 > helperSetupBytes {
		return nil, ErrSourceLost
	}
	helper := source.source
	helper.startup = append(setup, '\n')
	helper.key.mode = publicDisplayMode
	helper.key.redactionHash = sha256.Sum256(setup)
	helper.member.display = true
	return publicDisplaySource{helper: helper, inputSHA256: admission.InputSHA256}, nil
}

type publicDisplaySource struct {
	helper      *helperSource
	inputSHA256 string
}

type publicDisplayRequest struct {
	Watermark helperWatermark `json:"watermark"`
	Directory protectedFileID `json:"directory"`
	Journal   protectedFileID `json:"journal"`
	Through   uint64          `json:"through"`
	Before    uint64          `json:"before"`
	InputSHA  string          `json:"input_sha256"`
	Timing    uint8           `json:"timing,omitempty"`
}

func (source publicDisplaySource) ReadHistoryPage(ctx context.Context, page PageRequest) (NativePage, error) {
	helper := source.helper
	scope, bound := helper.key.protected, helper.pagingBound
	older := page.Before <= page.Watermark.Sequence
	if page.Target != helper.key.ref || !page.Watermark.valid() || !sameOrLaterBound(bound, page.Watermark) ||
		page.Watermark.Sequence < scope.initial.Sequence ||
		(older && page.Before <= scope.initial.Sequence) ||
		(!older && (page.Watermark != bound || page.Before != bound.Sequence+1)) {
		return NativePage{}, ErrSourceLost
	}
	req := publicDisplayRequest{
		Watermark: helperWatermark(bound), Directory: protectedIdentity(scope.source.Directory),
		Journal: protectedIdentity(scope.source.Journal), Through: page.Watermark.Sequence, InputSHA: source.inputSHA256,
	}
	if page.Timing {
		if older || !helper.liveOlder {
			return NativePage{}, ErrSourceLost
		}
		req.Timing = 1
	}
	if older {
		req.Before = page.Before
	}
	return runHelper(ctx, helper, older, func(slot *helperSlot) (NativePage, error) {
		fields, err := slot.child.exchangeProtectedLimit(req, helperRequestBytes+int(req.Timing)*timingRequestBytes)
		if err != nil {
			return NativePage{}, err
		}
		return decodePublicDisplayPage(fields, page.Target, page.Watermark, req, scope.initial.Sequence)
	})
}

func (child *historyChild) readyPublicDisplay(setup []byte, session string) error {
	reply, err := child.roundTrip(setup, helperReadyBytes)
	if err != nil {
		return err
	}
	var echoed string
	if reply.kind != "display_ready" || len(reply.fields) != 2 || !reply.fields.read("session", &echoed) || echoed != session {
		return ErrSourceLost
	}
	return nil
}

func decodePublicDisplayPage(fields helperFields, ref agentbackend.ConversationRef, frozen Watermark, req publicDisplayRequest, initial uint64) (NativePage, error) {
	var kind, session string
	if !fields.read("type", &kind) {
		return NativePage{}, ErrSourceLost
	}
	if kind == "coverage_hold" || kind == "error" {
		return NativePage{}, protectedRefusal(fields, kind)
	}
	page := NativePage{Target: ref, Watermark: frozen}
	echo := readProtectedObject(fields["request"], 7)
	bound, boundOK := readHelperWatermark(echo["watermark"])
	ancestor, ancestorOK := readHelperWatermark(fields["page_watermark"])
	var through, before uint64
	var inputSHA string
	cut := req.Before
	if cut == 0 {
		cut = frozen.Sequence + 1
	}
	var finalID *string
	timing, timingOK := readTurnTiming(fields["timing"], req.Timing)
	var timingEcho uint8
	if kind != "protected_public_page" || len(fields) != 8+int(req.Timing) ||
		json.Unmarshal(fields["final_id"], &finalID) != nil || !timingOK ||
		(req.Timing == 0 && echo["timing"] != nil) ||
		(req.Timing == 1 && (!echo.read("timing", &timingEcho) || timingEcho != 1)) ||
		!fields.read("session", &session) || session != ref.NativeID ||
		len(echo) != 6+int(req.Timing) || !boundOK || helperWatermark(bound) != req.Watermark || !ancestorOK || ancestor != frozen ||
		!echoesProtectedFile(echo["directory"], req.Directory) || !echoesProtectedFile(echo["journal"], req.Journal) ||
		!echo.read("through", &through) || through != req.Through || !echo.read("before", &before) || before != req.Before ||
		!echo.read("input_sha256", &inputSHA) || inputSHA != req.InputSHA ||
		!fields.read("more", &page.More) || !fields.read("next_before", &page.NextBefore) ||
		(page.More && (page.NextBefore <= initial || page.NextBefore >= cut)) || (!page.More && page.NextBefore != 0) {
		return NativePage{}, ErrSourceLost
	}
	rows, err := readHelperRows(fields["rows"], true)
	if err != nil || page.More && len(rows) == 0 {
		return NativePage{}, ErrSourceLost
	}
	var lastEvent uint64
	for i := range rows {
		row := &rows[i]
		seq, ok := publicDisplayRowSequence(*row)
		if !ok || seq != 0 && (seq < initial || seq >= cut || seq <= lastEvent) {
			return NativePage{}, ErrSourceLost
		}
		if seq != 0 {
			lastEvent = seq
		}
		if row.Role == "user" {
			row.Input.Sequence = seq
		}
		if finalID != nil && row.Role == "assistant" && row.ID == *finalID {
			page.DisplayFinalID = row.ID
		}
	}
	if finalID != nil && page.DisplayFinalID == "" {
		return NativePage{}, ErrSourceLost
	}
	page.Rows, page.Timing = rows, timing
	return page, nil
}

func publicDisplayRowSequence(row Row) (uint64, bool) {
	if row.Role == "assistant" {
		response, suffix, ok := strings.Cut(row.ID, "/")
		ordinal, err := strconv.ParseUint(suffix, 10, 63)
		return 0, ok && lowerHex(response, 32) && err == nil && strconv.FormatUint(ordinal, 10) == suffix
	}
	event, ok := strings.CutPrefix(row.ID, "event/")
	seqText, kind, hasSequence := strings.Cut(event, "/")
	seq, err := strconv.ParseUint(seqText, 10, 63)
	if !ok || !hasSequence || err != nil || seq == 0 || strconv.FormatUint(seq, 10) != seqText {
		return 0, false
	}
	if row.Role == "user" {
		return seq, kind == "input_received" && row.Text != ""
	}
	return seq, row.Role == "tool" &&
		(kind == "tool_started" && row.Text == "Tool started" || kind == "tool_finished" && row.Text == "Tool finished")
}
