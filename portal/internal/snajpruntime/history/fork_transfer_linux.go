//go:build linux

package history

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

const (
	forkTransferVersion      = 3
	forkTransferRequestBytes = 768
)

var forkTransferAddress = regexp.MustCompile(`^[a-z][a-z0-9]{0,63}$`)

// ForkTransferAdmission holds a single original owner in the caller's frozen
// cohort. The caller retains the journal pin and independent transfer rights
// through acceptance of the destination receipt. Only qualified retained
// transfers supply the config, auth and input digest fields.
type ForkTransferAdmission struct {
	ProtectedAdmission
	Reader             string
	Config             string
	ConfigSHA256       string
	AuthDir            string
	AuthDirectory      ownerlaunch.JournalFileID
	AuthRevisionSHA256 string
	InputSHA256        string
	StartupWitness     sessionview.DirectWatermark
}

// ForkTransferSnapshot is one role's complete settled source at its pinned
// cut. A nonnil empty Rows slice is the proved empty-peer case.
type ForkTransferSnapshot struct {
	Conversation agentbackend.ConversationRef
	Watermark    Watermark
	Rows         []ForkTransferRow
}

// ForkTransferRow retains user input provenance for receipt validation before
// the caller maps the role and literal text to the destination seed.
type ForkTransferRow struct {
	Role, Text string
	Input      *ForkTransferInput
}

// Sequence identifies the original journal event. TurnID identifies the turn
// that consumed it. A later Direct input on retained B has no native request
// ID in its event and needs an independent accepted delivery join.
type ForkTransferInput struct {
	Sequence  uint64
	Event     string
	TurnID    string
	RequestID string
}

type forkTransferRequest struct {
	Version     uint8                      `json:"snapshot"`
	Instance    string                     `json:"instance"`
	Watermark   helperWatermark            `json:"watermark"`
	Directory   protectedFileID            `json:"directory"`
	Journal     protectedFileID            `json:"journal"`
	Initial     *protectedInitial          `json:"initial,omitempty"`
	Startup     *sessionview.StartupAnchor `json:"startup,omitempty"`
	InputSHA256 string                     `json:"input_sha256,omitempty"`
}

// ReadForkTransferSnapshot makes one bounded, private helper exchange on the
// exact idle pin. It has no cursor, public projection or mutation authority.
// A strict refusal cannot authorize a retained transfer by itself.
func (p *HelperPool) ReadForkTransferSnapshot(ctx context.Context, admission ForkTransferAdmission) (ForkTransferSnapshot, error) {
	var zero ForkTransferSnapshot
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	ref := admission.Conversation
	retained := admission.InputSHA256 != ""
	if !forkTransferAddress.MatchString(ref.Member) || !canonicalPath(admission.Reader) || admission.Pin == nil || admission.Continuity != nil {
		return zero, ErrSourceLost
	}
	if ref.Member == "lead" {
		if admission.Startup != (sessionview.StartupAnchor{}) {
			return zero, ErrSourceLost
		}
	} else if !admission.Startup.Valid() {
		return zero, ErrSourceLost
	}
	if retained {
		if !canonicalPath(admission.Config) || !canonicalPath(admission.AuthDir) ||
			!lowerHex(admission.ConfigSHA256, 64) || !lowerHex(admission.AuthRevisionSHA256, 64) ||
			!lowerHex(admission.InputSHA256, 64) || admission.AuthDirectory.Inode == 0 {
			return zero, ErrSourceLost
		}
		if ref.Member == "lead" {
			if admission.StartupWitness != (sessionview.DirectWatermark{}) {
				return zero, ErrSourceLost
			}
		} else if admission.InitialSequence != 0 || admission.InitialID != "" ||
			admission.Startup.Sequence != 1 || admission.StartupWitness.Sequence != 4 ||
			!Watermark(admission.StartupWitness).valid() || !admission.Startup.Matches(admission.StartupWitness) ||
			admission.InputSHA256 != emptyPublicDisplayInputSHA256 ||
			admission.MemberDirect != nil && len(*admission.MemberDirect) != 0 {
			return zero, ErrSourceLost
		}
	} else if admission.Config != "" || admission.ConfigSHA256 != "" || admission.AuthDir != "" ||
		admission.AuthDirectory != (ownerlaunch.JournalFileID{}) || admission.AuthRevisionSHA256 != "" ||
		admission.StartupWitness != (sessionview.DirectWatermark{}) {
		return zero, ErrSourceLost
	}
	protected, err := p.openLiveProtectedSource(admission.ProtectedAdmission, protectedScope{paging: true, turns: true}, nil, admission.Reader)
	if err != nil {
		return zero, err
	}
	defer protected.Close()
	source := protected.source
	source.member.forkTransfer = true
	scope, bound := source.key.protected, source.pagingBound
	// The transfer lane never extends a prior reply to a different cut.
	source.key.protected.source.Sequence = bound.Sequence
	source.key.protected.source.End = bound.End
	source.key.protected.source.SHA256 = bound.SHA256
	if retained {
		if scope.startup.Valid() && !sameOrLaterBound(bound, Watermark(admission.StartupWitness)) {
			return zero, ErrSourceLost
		}
		// Use the reader's existing mask setup in a separate transfer lane.
		// Only the snapshot exchange below can produce transfer rows.
		_, err := preparePublicDisplayScope(source, PublicDisplayAdmission{
			ProtectedAdmission: admission.ProtectedAdmission,
			Config:             admission.Config, ConfigSHA256: admission.ConfigSHA256,
			AuthDir: admission.AuthDir, AuthDirectory: admission.AuthDirectory,
			AuthRevisionSHA256: admission.AuthRevisionSHA256,
			StartupWitness:     admission.StartupWitness,
		}, nil)
		if err != nil {
			return zero, err
		}
	}
	req := forkTransferRequest{
		Version: forkTransferVersion, Instance: scope.source.Owner.InstanceID, Watermark: helperWatermark(bound),
		Directory: protectedIdentity(scope.source.Directory), Journal: protectedIdentity(scope.source.Journal),
		InputSHA256: admission.InputSHA256,
	}
	if scope.startup.Valid() {
		req.Startup = &scope.startup
	} else {
		req.Initial = &scope.initial
	}
	return runHelper(ctx, source, false, func(slot *helperSlot) (ForkTransferSnapshot, error) {
		fields, err := slot.child.exchangeProtectedLimit(req, forkTransferRequestBytes)
		if err != nil {
			return zero, err
		}
		return decodeForkTransferSnapshot(fields, ref, req)
	})
}

func decodeForkTransferSnapshot(fields helperFields, ref agentbackend.ConversationRef, req forkTransferRequest) (ForkTransferSnapshot, error) {
	var zero ForkTransferSnapshot
	var kind, session string
	if !fields.read("type", &kind) {
		return zero, ErrSourceLost
	}
	if kind == "coverage_hold" || kind == "error" {
		return zero, protectedRefusal(fields, kind)
	}
	if kind != "protected_role_snapshot" || len(fields) != 4 || !fields.read("session", &session) || session != ref.NativeID ||
		req.Version != forkTransferVersion || (ref.Member == "lead") != (req.Initial != nil) || !req.echoedBy(fields["request"]) {
		return zero, ErrSourceLost
	}
	rows, err := decodeForkTransferRows(fields["rows"], req)
	if err != nil {
		return zero, err
	}
	return ForkTransferSnapshot{Conversation: ref, Watermark: Watermark(req.Watermark), Rows: rows}, nil
}

func (req forkTransferRequest) echoedBy(raw json.RawMessage) bool {
	fields := readProtectedObject(raw, 7)
	wantFields := 6
	if req.InputSHA256 != "" {
		wantFields++
		var digest string
		if !fields.read("input_sha256", &digest) || digest != req.InputSHA256 {
			return false
		}
	}
	var version uint8
	var instance string
	bound, valid := readHelperWatermark(fields["watermark"])
	if len(fields) != wantFields || !fields.read("snapshot", &version) || version != req.Version ||
		!fields.read("instance", &instance) || instance != req.Instance || !valid || helperWatermark(bound) != req.Watermark ||
		!echoesProtectedFile(fields["directory"], req.Directory) || !echoesProtectedFile(fields["journal"], req.Journal) {
		return false
	}
	if req.Initial != nil {
		return echoesProtectedInitial(fields["initial"], *req.Initial)
	}
	startup := readHelperObject(fields["startup"])
	var actual sessionview.StartupAnchor
	return req.Startup != nil && len(startup) == 4 && startup.read("seq", &actual.Sequence) && startup.read("end", &actual.End) &&
		startup.read("sha256", &actual.SHA256) && startup.read("context_sha256", &actual.ContextSHA256) && actual == *req.Startup
}

func decodeForkTransferRows(raw json.RawMessage, req forkTransferRequest) ([]ForkTransferRow, error) {
	if len(raw) > MaxPageBytes || !utf8.Valid(raw) {
		return nil, ErrInvalidPage
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('[') {
		return nil, ErrSourceLost
	}
	rows := make([]ForkTransferRow, 0)
	seenSeq := make(map[uint64]bool)
	seenID := make(map[string]bool)
	for decoder.More() {
		var item json.RawMessage
		if err := decoder.Decode(&item); err != nil {
			return nil, ErrSourceLost
		}
		fields := readProtectedObject(item, 3)
		var row ForkTransferRow
		if !fields.read("role", &row.Role) || !fields.read("text", &row.Text) ||
			len(row.Text) == 0 || len(row.Text) > helperTextBytes || strings.ContainsRune(row.Text, 0) {
			return nil, ErrSourceLost
		}
		switch row.Role {
		case "assistant":
			if len(fields) != 2 {
				return nil, ErrSourceLost
			}
		case "user":
			if req.Startup != nil && req.InputSHA256 != "" {
				return nil, ErrSourceLost
			}
			input, ok := readForkTransferInput(fields["input"], req)
			if len(fields) != 3 || !ok || seenSeq[input.Sequence] || (input.RequestID != "" && seenID[input.RequestID]) {
				return nil, ErrSourceLost
			}
			seenSeq[input.Sequence] = true
			if input.RequestID != "" {
				seenID[input.RequestID] = true
			}
			row.Input = &input
		default:
			return nil, ErrSourceLost
		}
		rows = append(rows, row)
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
		return nil, ErrSourceLost
	}
	if req.Initial != nil && (len(rows) == 0 || rows[0].Input == nil || rows[0].Input.Sequence != req.Initial.Sequence) {
		return nil, ErrSourceLost
	}
	return rows, nil
}

func readForkTransferInput(raw json.RawMessage, req forkTransferRequest) (ForkTransferInput, bool) {
	var input ForkTransferInput
	fields := readProtectedObject(raw, 4)
	count := 3
	if fields["id"] != nil {
		count++
		if !fields.read("id", &input.RequestID) || !lowerHex(input.RequestID, 32) {
			return input, false
		}
	}
	if len(fields) != count || !fields.read("seq", &input.Sequence) || input.Sequence == 0 || input.Sequence >= req.Watermark.Sequence ||
		!fields.read("turn_id", &input.TurnID) || !lowerHex(input.TurnID, 32) || !fields.read("event", &input.Event) ||
		(input.Event != "input_received" && input.Event != "steering_added") {
		return input, false
	}
	if req.Initial != nil {
		if input.Sequence < req.Initial.Sequence {
			return input, false
		}
		if input.Sequence == req.Initial.Sequence {
			return input, input.Event == "input_received" && input.RequestID == req.Initial.ID
		}
	} else if req.Startup == nil || input.Sequence <= req.Startup.Sequence {
		return input, false
	}
	return input, input.RequestID != "" || (req.InputSHA256 != "" && input.Event == "input_received")
}
