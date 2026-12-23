package sessionview

import (
	"context"
	"errors"
	"math"
)

const SnapshotReadyCapability = "snapshot_ready"

var (
	ErrSnapshotInvalid     = errors.New("SV/1 snapshot frontier is invalid")
	ErrSnapshotConflict    = errors.New("SV/1 snapshot frontier changed")
	ErrSnapshotBusy        = errors.New("SV/1 snapshot frontier is busy")
	ErrSnapshotUnavailable = errors.New("SV/1 snapshot frontier is unavailable")
)

// SnapshotReady passively rechecks one exact idle owner frontier immediately
// before a caller transfers its protected snapshot. It does not bind a
// controller, retain a receipt or authorize the transfer on its own.
func (c *Client) SnapshotReady(ctx context.Context, watermark DirectWatermark) error {
	return c.snapshotReady(ctx, watermark, nil)
}

func (c *Client) GoalSnapshotReady(ctx context.Context, watermark DirectWatermark, revision uint64) error {
	if !c.Supports(GoalPolicyCapability) {
		return ErrUnsupported
	}
	return c.snapshotReady(ctx, watermark, &revision)
}

func (c *Client) snapshotReady(ctx context.Context, watermark DirectWatermark, goals *uint64) error {
	if !validJournalBoundary(watermark.Sequence, watermark.End, watermark.SHA256) ||
		goals != nil && (*goals > math.MaxInt64 || *goals > watermark.Sequence) {
		return ErrInvalidInput
	}
	done, err := c.begin(ctx, true)
	if err != nil {
		return err
	}
	defer done()
	if !c.Supports(SnapshotReadyCapability) {
		return ErrUnsupported
	}
	request := map[string]any{
		"type": SnapshotReadyCapability, "session": c.identity.SessionID,
		"instance": c.identity.InstanceID, "watermark": watermark,
	}
	expectedFields := 5
	if goals != nil {
		request["goal_set_revision"] = *goals
		expectedFields++
	}
	if err := c.send(ctx, request); err != nil {
		return err
	}
	reply, err := c.expect(ctx, SnapshotReadyCapability, "")
	if err != nil {
		return err
	}
	var kind, status string
	if !reply.read("type", &kind) || kind != SnapshotReadyCapability || !reply.read("status", &status) {
		return c.fail(ctx, ErrProtocol)
	}
	if status == "ok" {
		var session, instance string
		var echoed DirectWatermark
		if len(reply) != expectedFields || !reply.read("session", &session) || session != c.identity.SessionID ||
			!reply.read("instance", &instance) || instance != c.identity.InstanceID ||
			!reply.read("watermark", &echoed) || echoed != watermark {
			return c.fail(ctx, ErrProtocol)
		}
		if goals != nil {
			var revision uint64
			if !reply.read("goal_set_revision", &revision) || revision != *goals {
				return c.fail(ctx, ErrProtocol)
			}
		}
		return nil
	}
	if len(reply) != 2 {
		return c.fail(ctx, ErrProtocol)
	}
	switch status {
	case "invalid":
		return ErrSnapshotInvalid
	case "conflict":
		return ErrSnapshotConflict
	case "busy":
		return ErrSnapshotBusy
	case "unavailable":
		return ErrSnapshotUnavailable
	default:
		return c.fail(ctx, ErrProtocol)
	}
}
