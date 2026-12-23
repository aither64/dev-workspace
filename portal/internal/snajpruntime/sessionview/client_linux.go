// Package sessionview speaks snajpagent's Linux SV/1 owner protocol. Callers
// resolve an authorized native owner before dialing and own submission recovery.
// The wire reference is snajpagent 254b298cd135's design/session-view.md and
// src/session_view.c. The owner keeps receipt lookup in memory per instance.
package sessionview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var (
	ErrIdentity       = errors.New("SV/1 owner identity mismatch")
	ErrProtocol       = errors.New("invalid SV/1 message")
	ErrUnsupported    = errors.New("SV/1 capability unavailable")
	ErrControllerBusy = errors.New("SV/1 controller already reserved")
	// ErrControllerReservationBusy is an explicit refusal of the initial
	// reserve frame. ErrControllerBusy by itself can also follow commit.
	ErrControllerReservationBusy = fmt.Errorf("%w: reserve refused", ErrControllerBusy)
	ErrStaleController           = errors.New("stale SV/1 controller")
	ErrInProgress                = errors.New("SV/1 client has an operation in progress")
	ErrPendingReceipt            = errors.New("SV/1 client has a pending submission receipt")
	ErrInvalidInput              = errors.New("invalid SV/1 submission input")
	ErrRefused                   = errors.New("SV/1 owner refused request")
)

const requestTimeout = 15 * time.Second

type Identity struct {
	SessionID  string
	InstanceID string
}

// PeerIdentity describes the Unix peer on the connection that supplied hello.
// Callers requiring process continuity also verify the peer's process start.
type PeerIdentity struct {
	PID int32
	UID uint32
}

// Controller refers to a lease bound on this specific connection.
type Controller struct {
	Generation     uint64
	UnroutedDrafts bool
	client         *Client
}

// Client allows one operation at a time. Use a separate passive client to
// observe independently of a controller or look up an uncertain submission.
// Close can interrupt a blocked operation and releases any lease on this socket.
type Client struct {
	conn     *net.UnixConn
	identity Identity
	features map[string]bool

	mu                           sync.Mutex
	generation                   uint64
	state                        stateObservation
	stateUnread                  bool
	pendingID                    string
	pendingQueue                 QueueMutationRequest
	terminalQueue                QueueMutationReceipt
	pendingTurn                  turnExpectation
	terminal                     Receipt
	pendingPause                 GoalPauseRequest
	terminalPause                GoalPauseReceipt
	pendingGoal                  GoalRequest
	terminalGoal                 GoalReceipt
	contextRecoveryReleaseIssued bool
	pendingSelect                SelectPrimaryRequest
	terminalSelect               SelectPrimaryReceipt
	pendingDirect                DirectRequest
	terminalDirect               DirectReceipt
	pendingShutdown              PrepareShutdownRequest
	terminalShutdown             PrepareShutdownReceipt
	updateReleaseIssued          bool
}

// Probe performs a passive hello for the exact native session and returns the
// observed instance and Unix peer for launcher-side process verification.
func Probe(ctx context.Context, socketPath, sessionID string) (Identity, PeerIdentity, error) {
	client, peer, err := connect(ctx, socketPath, Identity{SessionID: sessionID})
	if err != nil {
		return Identity{}, PeerIdentity{}, err
	}
	defer client.Close()
	return client.identity, peer, nil
}

// Dial requires both the retained native session ID and live owner instance.
func Dial(ctx context.Context, socketPath string, expected Identity) (*Client, error) {
	client, _, err := DialWithPeer(ctx, socketPath, expected)
	return client, err
}

// DialWithPeer returns the kernel credentials of the connection that supplied
// the exact hello. The caller owns the connection and any process verification.
func DialWithPeer(ctx context.Context, socketPath string, expected Identity) (*Client, PeerIdentity, error) {
	if !lowerHex(expected.InstanceID, 32) {
		return nil, PeerIdentity{}, ErrIdentity
	}
	return connect(ctx, socketPath, expected)
}

func connect(ctx context.Context, socketPath string, expected Identity) (*Client, PeerIdentity, error) {
	if !lowerHex(expected.SessionID, 32) {
		return nil, PeerIdentity{}, ErrIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	conn, peer, err := dialOwner(ctx, socketPath)
	if err != nil {
		return nil, PeerIdentity{}, err
	}
	client := &Client{conn: conn}
	if err := client.hello(ctx, expected); err != nil {
		client.Close()
		return nil, PeerIdentity{}, err
	}
	return client, peer, nil
}

func (c *Client) hello(ctx context.Context, expected Identity) error {
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if err := c.send(ctx, map[string]any{"type": "hello", "version": 1}); err != nil {
		return err
	}
	reply, err := readMessage(c.conn)
	if err != nil {
		return c.fail(ctx, err)
	}
	var kind string
	var version int
	var identity Identity
	var features []string
	if len(reply) != 5 || !reply.read("type", &kind) || kind != "capabilities" ||
		!reply.read("version", &version) || version != 1 ||
		!reply.read("session", &identity.SessionID) || !reply.read("instance", &identity.InstanceID) ||
		!reply.read("features", &features) {
		return ErrProtocol
	}
	if identity.SessionID != expected.SessionID || !lowerHex(identity.InstanceID, 32) ||
		(expected.InstanceID != "" && identity.InstanceID != expected.InstanceID) {
		return ErrIdentity
	}
	c.features = make(map[string]bool, len(features))
	for _, feature := range features {
		if feature == "" || c.features[feature] {
			return ErrProtocol
		}
		c.features[feature] = true
	}
	if !c.Supports("observe") {
		return ErrUnsupported
	}
	if c.Supports(GoalPolicyCapability) &&
		(!c.Supports(GoalReadCapability) || !c.Supports(GoalMutateCapability)) {
		return ErrProtocol
	}
	c.identity = identity
	return nil
}

func (c *Client) Identity() Identity           { return c.identity }
func (c *Client) Supports(feature string) bool { return c.features[feature] }
func (c *Client) Close() error                 { return c.conn.Close() }

// AcquireController reserves and binds the shared classic/SV/1 controller.
func (c *Client) AcquireController(ctx context.Context) (Controller, error) {
	controller, err := c.AcquireControllerWithReserveRefusal(ctx)
	if err == ErrControllerReservationBusy {
		err = ErrControllerBusy
	}
	return controller, err
}

// AcquireControllerWithReserveRefusal distinguishes an explicit denial before
// any controller reservation from a failure while committing a reservation.
func (c *Client) AcquireControllerWithReserveRefusal(ctx context.Context) (Controller, error) {
	done, err := c.begin(ctx, true)
	if err != nil {
		return Controller{}, err
	}
	defer done()
	if !c.Supports("control") {
		return Controller{}, ErrUnsupported
	}
	if c.generation != 0 {
		return Controller{}, ErrControllerBusy
	}
	generation, err := c.reserve(ctx)
	if err != nil {
		return Controller{}, err
	}
	if err := c.send(ctx, map[string]any{"type": "commit", "generation": generation}); err != nil {
		return Controller{}, err
	}
	reply, err := c.expect(ctx, "bound", "")
	if err != nil {
		// Closing relinquishes any reservation or lease established by either step.
		return Controller{}, c.fail(ctx, err)
	}
	var bound uint64
	var unrouted bool
	if len(reply) != 3 || !reply.read("generation", &bound) || bound != generation ||
		!reply.read("unrouted_drafts", &unrouted) {
		return Controller{}, c.fail(ctx, ErrProtocol)
	}
	c.generation = generation
	return Controller{Generation: generation, UnroutedDrafts: unrouted, client: c}, nil
}

// reserve requests a generation under the client's request lock.
func (c *Client) reserve(ctx context.Context) (uint64, error) {
	if err := c.send(ctx, map[string]any{"type": "reserve"}); err != nil {
		return 0, err
	}
	reply, err := c.expect(ctx, "reserved", "")
	if err != nil {
		if errors.Is(err, ErrControllerBusy) {
			return 0, ErrControllerReservationBusy
		}
		return 0, err
	}
	var generation uint64
	if len(reply) != 2 || !reply.read("generation", &generation) || generation == 0 || generation > math.MaxInt64 {
		return 0, c.fail(ctx, ErrProtocol)
	}
	return generation, nil
}

// RequestCancel is the legacy generation-only interrupt intent. Use
// CancelTurn when the caller must select and obtain a receipt for one turn.
func (c *Client) RequestCancel(ctx context.Context, controller Controller) error {
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if err := c.checkController(controller, "cancel"); err != nil {
		return err
	}
	if err := c.send(ctx, map[string]any{"type": "cancel", "generation": c.generation}); err != nil {
		return err
	}
	reply, err := c.expect(ctx, "control", "")
	if err != nil {
		return err
	}
	var intent string
	if len(reply) != 2 || !reply.read("intent", &intent) || intent != "cancel" {
		return c.fail(ctx, ErrProtocol)
	}
	return nil
}

// Detach releases the lease and closes this connection. The owner continues.
func (c *Client) Detach(ctx context.Context, controller Controller) error {
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if err := c.checkController(controller, "detach"); err != nil {
		return err
	}
	if err := c.send(ctx, map[string]any{"type": "detach", "generation": c.generation}); err != nil {
		return err
	}
	reply, err := c.expect(ctx, "detached", "")
	if err != nil {
		return err
	}
	if len(reply) != 1 {
		return c.fail(ctx, ErrProtocol)
	}
	c.generation = 0
	_ = c.Close()
	return nil
}

func (c *Client) checkController(controller Controller, feature string) error {
	if !c.Supports(feature) {
		return ErrUnsupported
	}
	if c.generation == 0 || controller.client != c || controller.Generation != c.generation {
		return ErrStaleController
	}
	return nil
}

func (c *Client) begin(ctx context.Context, request bool) (func(), error) {
	if err := c.lock(ctx); err != nil {
		return nil, err
	}
	stop, err := c.startIO(ctx, request)
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	return func() {
		stop()
		c.mu.Unlock()
	}, nil
}

func (c *Client) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.mu.TryLock() {
		return ErrInProgress
	}
	return nil
}

func (c *Client) startIO(ctx context.Context, request bool) (func() bool, error) {
	deadline, _ := ctx.Deadline()
	if request {
		limit := time.Now().Add(requestTimeout)
		if deadline.IsZero() || limit.Before(deadline) {
			deadline = limit
		}
	}
	if err := c.conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	return context.AfterFunc(ctx, func() { _ = c.Close() }), nil
}

func (c *Client) fail(ctx context.Context, err error) error {
	_ = c.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (c *Client) send(ctx context.Context, request map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if err := writeMessage(c.conn, data); err != nil {
		return c.fail(ctx, err)
	}
	return nil
}

func (c *Client) expect(ctx context.Context, expectedKind, requestID string) (message, error) {
	for {
		reply, kind, err := c.receive(ctx)
		if err != nil {
			return nil, err
		}
		switch kind {
		case expectedKind:
			return reply, nil
		case "state":
			continue
		case "result":
			if err := c.retainTerminal(reply); err != nil {
				return nil, c.fail(ctx, err)
			}
		case "error":
			err := decodeRefusal(reply, requestID)
			if err == ErrProtocol {
				return nil, c.fail(ctx, err)
			}
			if err == ErrStaleController {
				c.generation = 0
			}
			return nil, err
		default:
			return nil, c.fail(ctx, ErrProtocol)
		}
	}
}

func (c *Client) receive(ctx context.Context) (message, string, error) {
	reply, err := readMessage(c.conn)
	if err != nil {
		return nil, "", c.fail(ctx, err)
	}
	var kind string
	if !reply.read("type", &kind) {
		return nil, "", c.fail(ctx, ErrProtocol)
	}
	switch kind {
	case "state":
		var goalOwner Identity
		if c.Supports(GoalPauseCapability) || c.Supports(GoalReadCapability) {
			goalOwner = c.identity
		}
		state, err := decodeState(reply, c.state, goalOwner, c.Supports(SelectPrimaryCapability))
		if err != nil {
			return nil, "", c.fail(ctx, err)
		}
		if state.GoalPolicy.Present() != c.Supports(GoalPolicyCapability) {
			return nil, "", c.fail(ctx, protocolField("managed goal policy capability"))
		}
		if state.ContextRecovery != (ContextRecovery{}) && (!c.Supports(ContextRecoveryCapability) ||
			state.ContextRecovery.Predecessor == c.identity.InstanceID) {
			return nil, "", c.fail(ctx, protocolField("context recovery capability or predecessor"))
		}
		if (state.UpdateResume.Status != "") != c.Supports(UpdateResumeCapability) {
			return nil, "", c.fail(ctx, protocolField("update resume capability"))
		}
		if state.UpdateResume.Status != "" {
			state.UpdateResume.Owner = c.identity
			if !state.UpdateResume.follows(c.state.UpdateResume) {
				return nil, "", c.fail(ctx, protocolField("update resume changed"))
			}
		}
		c.state, c.stateUnread = state, true
	case "exit":
		var status uint8
		if len(reply) != 2 || !reply.read("status", &status) {
			return nil, "", c.fail(ctx, ErrProtocol)
		}
		return nil, "", c.fail(ctx, io.EOF)
	}
	return reply, kind, nil
}

func decodeRefusal(reply message, requestID string) error {
	var reason, id string
	if !reply.read("message", &reason) || reason == "" {
		return ErrProtocol
	}
	if requestID == "" {
		if len(reply) != 2 {
			return ErrProtocol
		}
	} else if len(reply) != 3 || !reply.read("id", &id) || id != requestID {
		return ErrProtocol
	}
	switch reason {
	case "session already has a controller or reservation":
		return ErrControllerBusy
	case "stale controller generation", "controller is not bound":
		return ErrStaleController
	default:
		return ErrRefused
	}
}

func lowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := range len(value) {
		if ch := value[i]; !(ch >= '0' && ch <= '9') && !(ch >= 'a' && ch <= 'f') {
			return false
		}
	}
	return true
}

func validInput(id, text string) bool {
	return lowerHex(id, 32) && len(text) > 0 && len(text) <= maxPromptBytes &&
		utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func protocolField(field string) error {
	return fmt.Errorf("%w: %s", ErrProtocol, field)
}
