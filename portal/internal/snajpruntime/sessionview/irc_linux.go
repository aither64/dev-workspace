//go:build linux

package sessionview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	IRCReadCapability    = "irc_read"
	IRCPrivateCapability = "irc_private_v1"
)

var ErrIRCHistoryUnavailable = errors.New("native IRC history is unavailable")

// IRCRoute comes from the same owner's observation. The adapter keeps the
// native routing object private and compares it before every operation.
type IRCRoute struct {
	Connection, Conversation, Identity string
	Generation                         uint64
	Endpoint, Room, Peer, Membership   string
	CaseMapping                        uint8
}

// WireFields returns this route in the SV/1 encoding.
func (r IRCRoute) WireFields() map[string]any {
	fields := map[string]any{"connection": r.Connection, "conversation": r.Conversation,
		"generation": r.Generation, "identity": r.Identity}
	switch {
	case r.Room != "":
		fields["room"], fields["membership"], fields["endpoint"], fields["casemapping"] = r.Room, r.Membership, r.Endpoint, r.CaseMapping
	case r.Peer != "":
		fields["peer"] = r.Peer
	default:
		fields["endpoint"] = r.Endpoint
	}
	return fields
}

func decodeIRCRoute(raw json.RawMessage) (IRCRoute, error) {
	var route IRCRoute
	fields, err := decodeObject(raw)
	if err != nil || !fields.read("connection", &route.Connection) || !lowerHex(route.Connection, 32) ||
		!fields.read("conversation", &route.Conversation) || !lowerHex(route.Conversation, 32) ||
		!fields.read("identity", &route.Identity) || (route.Identity != "operator" && route.Identity != "agent") ||
		!fields.read("generation", &route.Generation) || route.Generation == 0 || route.Generation > math.MaxInt64 {
		return route, ErrProtocol
	}
	switch {
	case fields["room"] != nil:
		if len(fields) != 8 || !fields.read("room", &route.Room) || !ircSelector(route.Room, 51) ||
			!fields.read("membership", &route.Membership) || !lowerHex(route.Membership, 32) ||
			!fields.read("casemapping", &route.CaseMapping) || route.CaseMapping > 3 ||
			!fields.read("endpoint", &route.Endpoint) || !ircSelector(route.Endpoint, 255) {
			return route, ErrProtocol
		}
	case fields["peer"] != nil:
		if len(fields) != 5 || !fields.read("peer", &route.Peer) || !ircSelector(route.Peer, 30) {
			return route, ErrProtocol
		}
	default:
		if len(fields) != 5 || !fields.read("endpoint", &route.Endpoint) || !ircSelector(route.Endpoint, 255) {
			return route, ErrProtocol
		}
	}
	return route, nil
}

func ircSelector(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

type IRCObservation struct {
	Route     IRCRoute
	Endpoint  string
	Connected bool
	Joined    bool
}

type ircStateRoute struct {
	IRCObservation
	sequence uint64
}

// IRCRoutes returns the currently observed routes for one managed Team
// endpoint. The caller separately admits the room and peer identities.
func (c *Client) IRCRoutes(ctx context.Context, endpoint string) ([]IRCObservation, error) {
	return c.ircRoutes(ctx, endpoint, 0)
}

// ResumedRoomRoutes limits the authenticated STATE to #team channel rows
// published after this writer's admitted managed resume cut.
func (c *Client) ResumedRoomRoutes(ctx context.Context, endpoint string, cut uint64) ([]IRCObservation, error) {
	if cut == 0 {
		return nil, ErrInvalidInput
	}
	return c.ircRoutes(ctx, endpoint, cut)
}

func (c *Client) ircRoutes(ctx context.Context, endpoint string, cut uint64) ([]IRCObservation, error) {
	if !strings.HasPrefix(endpoint, "team/") || !lowerHex(strings.TrimPrefix(endpoint, "team/"), 32) {
		return nil, ErrInvalidInput
	}
	done, err := c.begin(ctx, false)
	if err != nil {
		return nil, err
	}
	defer done()
	if cut > c.state.Sequence {
		return nil, ErrProtocol
	}
	var selected []IRCObservation
	for _, current := range c.state.irc {
		if current.Endpoint != endpoint {
			continue
		}
		if cut != 0 {
			if current.Route.Room != "#team" {
				continue
			}
			if current.sequence == 0 || current.sequence > c.state.Sequence {
				return nil, ErrProtocol
			}
			if current.sequence <= cut {
				continue
			}
		}
		selected = append(selected, current.IRCObservation)
	}
	return selected, nil
}

func (c *Client) SupportsPrivateIRC() bool {
	return c.Supports(IRCPrivateCapability) && c.Supports(IRCReadCapability)
}

// RetainedIRCRoutes only exposes the local human participant's saved queries.
func (c *Client) RetainedIRCRoutes(ctx context.Context, endpoint string) ([]IRCObservation, error) {
	if !c.SupportsPrivateIRC() {
		return nil, ErrUnsupported
	}
	routes, err := c.IRCRoutes(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var saved []IRCObservation
	seen := make(map[IRCRoute]bool)
	for _, route := range routes {
		if !retainedIRCQuery(route) {
			continue
		}
		if seen[route.Route] {
			return nil, ErrProtocol
		}
		seen[route.Route] = true
		saved = append(saved, route)
	}
	return saved, nil
}

func retainedIRCQuery(route IRCObservation) bool {
	return route.Route.Identity == "operator" && route.Route.Peer != "" && route.Route.Room == ""
}

func decodeIRCObservations(state message) ([]ircStateRoute, error) {
	var out []ircStateRoute
	for _, catalog := range []string{"channels", "queries", "connections"} {
		if state[catalog] == nil {
			continue
		}
		var rows []json.RawMessage
		if !state.read(catalog, &rows) || rows == nil {
			return nil, ErrProtocol
		}
		for _, raw := range rows {
			row, err := decodeObject(raw)
			if err != nil {
				return nil, err
			}
			var observed ircStateRoute
			if !row.read("endpoint", &observed.Endpoint) {
				return nil, ErrProtocol
			}
			if !strings.HasPrefix(observed.Endpoint, "team/") || !lowerHex(strings.TrimPrefix(observed.Endpoint, "team/"), 32) {
				continue // ordinary TCP rooms are outside this adapter
			}
			observed.Route, err = decodeIRCRoute(row["route"])
			if err != nil || observed.Route.Endpoint != "" && observed.Route.Endpoint != observed.Endpoint ||
				(catalog == "channels") != (observed.Route.Room != "") ||
				(catalog == "queries") != (observed.Route.Peer != "") {
				return nil, ErrProtocol
			}
			// Native STATE publishes both connection roles. A null role has
			// not reported a connection for this generation.
			connected, err := decodeObject(row["connected"])
			if err != nil || len(connected) != 2 {
				return nil, ErrProtocol
			}
			for _, identity := range []string{"agent", "operator"} {
				var online bool
				if !bytes.Equal(connected[identity], []byte("null")) && !connected.read(identity, &online) {
					return nil, ErrProtocol
				}
				if identity == observed.Route.Identity {
					observed.Connected = online
				}
			}
			if catalog == "channels" && !bytes.Equal(row["joined"], []byte("null")) && !row.read("joined", &observed.Joined) {
				return nil, ErrProtocol
			}
			if catalog == "channels" && !row.read("seq", &observed.sequence) {
				// Original/retained consumers do not require a channel sequence.
				observed.sequence = 0
			}
			out = append(out, observed)
		}
	}
	return out, nil
}

func (c *Client) hasIRCRoute(target IRCObservation, send bool) bool {
	for _, route := range c.state.irc {
		if route.Route == target.Route && route.Endpoint == target.Endpoint &&
			(!send || route.Connected && (route.Route.Room == "" || route.Joined)) {
			return true
		}
	}
	return false
}

// SubmitIRC sends one plain operator message with the same controller and
// request ID as the existing native route. A committed result establishes
// local admission only, including a partial send or a private diagnostic.
func (c *Client) SubmitIRC(ctx context.Context, controller Controller, target IRCObservation, id, text string, check func(context.Context) error) (Receipt, error) {
	if !validInput(id, text) || strings.TrimSpace(text) == "" || strings.HasPrefix(strings.TrimSpace(text), "/") ||
		target.Route.Identity != "operator" || (target.Route.Room == "" && target.Route.Peer == "") || check == nil {
		return Receipt{}, ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return Receipt{}, err
	}
	defer done()
	if err := c.checkController(controller, "submit"); err != nil {
		return Receipt{}, err
	}
	if !c.hasIRCRoute(target, true) {
		return Receipt{}, ErrIdentity
	}
	if c.pendingID != "" {
		return Receipt{}, ErrPendingReceipt
	}
	if err := check(ctx); err != nil {
		return Receipt{}, err
	}
	unknown := Receipt{RequestID: id, Status: Unknown}
	reply, err := c.sendSubmission(ctx, map[string]any{"type": "submit", "generation": c.generation,
		"id": id, "text": text, "route": target.Route.WireFields()}, id)
	if err != nil {
		return unknown, err
	}
	var status ReceiptStatus
	if !reply.read("status", &status) {
		return unknown, c.fail(ctx, ErrProtocol)
	}
	if status == Pending {
		receipt, err := decodeReceipt(reply, id, turnExpectation{}, false)
		if err != nil {
			return unknown, c.fail(ctx, err)
		}
		c.pendingID = receipt.RequestID
		return receipt, check(ctx)
	}
	var sequence, cleared uint64
	var diagnostic string
	if len(reply) != 6 || (status != Committed && status != Rejected && status != Discarded) ||
		!reply.read("seq", &sequence) || sequence > math.MaxInt64 || (status == Committed && sequence == 0) ||
		!reply.read("draft_cleared", &cleared) || cleared != 0 || !reply.read("event", &diagnostic) {
		return unknown, c.fail(ctx, ErrProtocol)
	}
	if err := check(ctx); err != nil {
		return unknown, err
	}
	return Receipt{RequestID: id, Status: status, Sequence: sequence}, nil
}

type IRCRow struct {
	// Optional portal display metadata, outside the native read reply.
	Timestamp string `json:"timestamp,omitempty"`
	Seq       uint64 `json:"seq"`
	Kind      string `json:"kind"`
	Stream    string `json:"stream"`
	Sequence  uint64 `json:"sequence"`
	Nick      string `json:"nick"`
	Text      string `json:"text"`
	Direction string `json:"direction"`
	SendID    string `json:"send_id"`
	State     string `json:"state"`
	Gap       bool   `json:"gap"`
}

type IRCPage struct {
	Rows        []IRCRow
	NextBefore  uint64
	More        bool
	StreamReset bool
}

// ReadIRC is a bounded passive page from the same admitted owner. The
// qualified native producer masks whole chat rows before release.
func (c *Client) ReadIRC(ctx context.Context, target IRCObservation, watermark DirectWatermark, before uint64) (IRCPage, error) {
	return c.readIRC(ctx, target, watermark, before, false)
}

// ReadRetainedIRC reads only the original local operator query. It does not
// acquire the input controller or ask native to reopen any transport.
func (c *Client) ReadRetainedIRC(ctx context.Context, target IRCObservation, watermark DirectWatermark, before uint64) (IRCPage, error) {
	if !c.SupportsPrivateIRC() {
		return IRCPage{}, ErrUnsupported
	}
	if !retainedIRCQuery(target) {
		return IRCPage{}, ErrInvalidInput
	}
	return c.readIRC(ctx, target, watermark, before, true)
}

func (c *Client) readIRC(ctx context.Context, target IRCObservation, watermark DirectWatermark, before uint64, retained bool) (IRCPage, error) {
	if !c.Supports(IRCReadCapability) {
		return IRCPage{}, ErrUnsupported
	}
	if watermark.Sequence == 0 || !validJournalBoundary(watermark.Sequence, watermark.End, watermark.SHA256) || before > watermark.Sequence {
		return IRCPage{}, ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return IRCPage{}, err
	}
	defer done()
	if !c.hasIRCRoute(target, false) || !c.matchesIRCWatermark(watermark) {
		return IRCPage{}, ErrIdentity
	}
	request := map[string]any{"type": "irc_read", "session": c.identity.SessionID, "instance": c.identity.InstanceID,
		"watermark": watermark, "route": target.Route.WireFields(), "before": before}
	if retained {
		request["retained"] = 1
	}
	if err := c.send(ctx, request); err != nil {
		return IRCPage{}, err
	}
	reply, err := c.expect(ctx, "irc_read", "")
	if err != nil {
		return IRCPage{}, err
	}
	page, err := decodeIRCReadReply(reply, c.identity, target.Route, watermark, before, retained)
	if err != nil {
		if err == ErrIRCHistoryUnavailable {
			return IRCPage{}, err
		}
		return IRCPage{}, c.fail(ctx, err)
	}
	if !c.hasIRCRoute(target, false) || !c.matchesIRCWatermark(watermark) {
		return IRCPage{}, ErrIdentity
	}
	return page, ctx.Err()
}

// DecodeIRCReadReply validates the same reply for an independently pinned
// passive room reader. Its caller owns continued route and peer admission.
func DecodeIRCReadReply(fields map[string]json.RawMessage, identity Identity, route IRCRoute,
	watermark DirectWatermark, before uint64,
) (IRCPage, error) {
	return decodeIRCReadReply(fields, identity, route, watermark, before, false)
}

func decodeIRCReadReply(reply message, identity Identity, target IRCRoute, watermark DirectWatermark, before uint64, retained bool) (IRCPage, error) {
	var kind string
	if !reply.read("type", &kind) || kind != "irc_read" {
		return IRCPage{}, ErrProtocol
	}
	var status string
	if len(reply) == 2 && reply.read("status", &status) && status == "unavailable" {
		return IRCPage{}, ErrIRCHistoryUnavailable
	}
	var owner Identity
	var page IRCPage
	var w DirectWatermark
	var rawRows []json.RawMessage
	route, routeErr := decodeIRCRoute(reply["route"])
	wantFields := 9
	if retained {
		wantFields++
		var echoed int
		if !reply.read("retained", &echoed) || echoed != 1 {
			return IRCPage{}, ErrProtocol
		}
	} else if reply["retained"] != nil {
		return IRCPage{}, ErrProtocol
	}
	if len(reply) != wantFields || !reply.read("status", &status) || status != "ok" ||
		!reply.read("session", &owner.SessionID) || !reply.read("instance", &owner.InstanceID) || owner != identity ||
		!reply.read("watermark", &w) || w != watermark || routeErr != nil || route != target ||
		!reply.read("rows", &rawRows) || rawRows == nil || !reply.read("next_before", &page.NextBefore) || !reply.read("more", &page.More) ||
		(page.More && (page.NextBefore == 0 || page.NextBefore > watermark.Sequence || (before != 0 && page.NextBefore >= before))) ||
		(!page.More && page.NextBefore != 0) {
		return IRCPage{}, ErrProtocol
	}
	page.Rows = make([]IRCRow, 0, len(rawRows))
	var last uint64
	type roomMessage struct {
		stream string
		seq    uint64
	}
	seen := map[roomMessage]bool{}
	var stream string
	for _, raw := range rawRows {
		var row IRCRow
		fields, err := decodeObject(raw)
		if err != nil || len(fields) != 10 || !fields.read("seq", &row.Seq) || row.Seq <= last || row.Seq > watermark.Sequence ||
			(before != 0 && row.Seq >= before) || (page.More && row.Seq < page.NextBefore) ||
			!fields.read("kind", &row.Kind) || !validIRCRowKind(row.Kind) ||
			!fields.read("stream", &row.Stream) || row.Stream != "" && !lowerHex(row.Stream, 32) ||
			!fields.read("sequence", &row.Sequence) || row.Sequence > math.MaxInt64 || (row.Sequence == 0) != (row.Stream == "") ||
			!fields.read("nick", &row.Nick) || !fields.read("text", &row.Text) ||
			!fields.read("direction", &row.Direction) || !fields.read("send_id", &row.SendID) ||
			!fields.read("state", &row.State) || !fields.read("gap", &row.Gap) || !validIRCRowMetadata(row) {
			return IRCPage{}, ErrProtocol
		}
		last = row.Seq
		if target.Room != "" && row.Stream != "" && row.Sequence != 0 {
			key := roomMessage{row.Stream, row.Sequence}
			if seen[key] && (row.Kind == "message" || row.Kind == "notice") {
				continue
			}
			if row.Kind == "message" || row.Kind == "notice" {
				seen[key] = true
			}
			page.StreamReset = page.StreamReset || (stream != "" && stream != row.Stream)
			stream = row.Stream
		}
		page.Rows = append(page.Rows, row)
	}
	return page, nil
}

func validIRCRowKind(kind string) bool {
	switch kind {
	case "connected", "disconnected", "join", "part", "quit", "nick", "message", "notice", "topic", "mode", "history_ready":
		return true
	}
	return false
}

func validIRCRowMetadata(row IRCRow) bool {
	if row.Kind != "message" && row.Kind != "notice" && (row.Nick != "" || row.Text != "") ||
		row.Gap && row.Kind != "history_ready" || row.SendID != "" && !lowerHex(row.SendID, 32) ||
		(row.Direction != "" && row.Direction != "incoming" && row.Direction != "outgoing") {
		return false
	}
	switch row.State {
	case "", "none", "pending", "written", "acknowledged", "failed", "uncertain":
		return true
	}
	return false
}

func (c *Client) matchesIRCWatermark(w DirectWatermark) bool {
	return c.state.Sequence == w.Sequence && c.state.End == w.End && c.state.SHA256 == w.SHA256
}
