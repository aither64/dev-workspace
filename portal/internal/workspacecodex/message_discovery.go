package workspacecodex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/aither64/codex-web/codex"
)

// ErrMessageDiscoveryIncomplete applies only to this live POST before
// the writer. It says nothing about an earlier or delayed submission.
var ErrMessageDiscoveryIncomplete = errors.New("message history discovery incomplete before submission")

type messageDiscoveryKey struct{}

// WithMessageDiscovery opts an owner-checked ordinary Send into bounded
// history reads. The browser can continue those reads outside mutation locks.
func WithMessageDiscovery(ctx context.Context) context.Context {
	return context.WithValue(ctx, messageDiscoveryKey{}, true)
}

func discoveringMessage(ctx context.Context) bool {
	return ctx.Value(messageDiscoveryKey{}) == true
}

// Leave time to return the correlated result inside the operation window.
// Only use this for an identity scan, never around admission or a writer.
func messageIndexContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if discoveringMessage(ctx) {
		return context.WithTimeout(ctx, 25*time.Second)
	}
	return ctx, func() {}
}

func messageIndexError(ctx context.Context, err error) error {
	if discoveringMessage(ctx) && errors.Is(err, context.DeadlineExceeded) {
		return &codex.UnknownSendOutcomeError{Err: errors.Join(ErrMessageDiscoveryIncomplete, err)}
	}
	return err
}

type messageIdentityAdvancer interface {
	AdvanceMessageIdentityIndex(context.Context, string) (bool, error)
}

// SupportsMessageDiscovery is false when the serving binary is paired with an
// older SDK. The browser then keeps its existing dispatch path.
func (c *Client) SupportsMessageDiscovery() bool {
	_, ok := any(c.Client).(messageIdentityAdvancer)
	return c.Client != nil && ok
}

// MessageDiscoveryScope is established by the portal's current worker check.
// The cursor can resume optional paging within this scope only.
type MessageDiscoveryScope struct {
	Slug, Member, Owner, Thread string
}

type messageDiscoveryCursor struct {
	key     [32]byte
	binding []byte
}

func (c messageDiscoveryCursor) tag(offset []byte) []byte {
	mac := hmac.New(sha256.New, c.key[:])
	mac.Write(c.binding)
	mac.Write(offset)
	return mac.Sum(nil)
}

func (c messageDiscoveryCursor) encode(index int) string {
	var offset [4]byte
	binary.BigEndian.PutUint32(offset[:], uint32(index))
	return base64.RawURLEncoding.EncodeToString(append(offset[:], c.tag(offset[:])...))
}

func (c messageDiscoveryCursor) decode(token string, count int) int {
	if len(token) != base64.RawURLEncoding.EncodedLen(4+sha256.Size) {
		return 0
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(data) != 4+sha256.Size || !hmac.Equal(data[4:], c.tag(data[:4])) {
		return 0
	}
	index := binary.BigEndian.Uint32(data[:4])
	if uint64(index) >= uint64(count) {
		return 0
	}
	return int(index)
}

// AdvanceConversationMessageIndex warms only disposable evidence on this
// serving client. A nonempty reply resumes at the first unfinished target.
// The caller budgets for a separate, final scope check before releasing it.
func (c *Client) AdvanceConversationMessageIndex(ctx context.Context, startBy, finishBy time.Time, scope MessageDiscoveryScope, token string, key [32]byte) (string, error) {
	step, ok := any(c.Client).(messageIdentityAdvancer)
	if c.Client == nil || !ok || startBy.IsZero() || finishBy.IsZero() {
		return "", errors.New("message discovery is unavailable")
	}
	pages, finish := context.WithDeadline(ctx, finishBy)
	defer finish()
	if pagingDeadline, _ := pages.Deadline(); pagingDeadline.Before(startBy) {
		startBy = pagingDeadline
	}
	thread := scope.Thread
	generation, _ := c.ObserverGeneration()
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return "", err
	}
	targets := []string{thread}
	if lineage != nil {
		if len(lineage.Targets) == 0 {
			return "", errors.New("message discovery lineage is unavailable")
		}
		targets = targets[:0]
		for _, target := range lineage.Targets {
			targets = append(targets, target.ThreadID)
		}
	}
	binding, err := json.Marshal(struct {
		Scope      MessageDiscoveryScope
		Lineage    *bindingReceiptLineage
		Generation uint64
	}{scope, lineage, generation})
	if err != nil {
		return "", err
	}
	cursor := messageDiscoveryCursor{key: key, binding: binding}
	index := cursor.decode(token, len(targets))
	advanced := false
	var longest time.Duration
	// startBy gates entry to each SDK call. Queue wait and native paging
	// inside that call share the effective finish deadline.
	for index < len(targets) && time.Until(startBy) > longest {
		started := time.Now()
		done, err := step.AdvanceMessageIdentityIndex(pages, targets[index])
		if err != nil {
			// A slower call can use the rest of the paging window. Keep
			// only the progress from successful steps in this request.
			if advanced && errors.Is(err, context.DeadlineExceeded) &&
				pages.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				break
			}
			return "", err
		}
		longest = max(longest, time.Since(started))
		// A validated warm target progresses the sweep even without item pages.
		advanced = true
		if done {
			index++
		}
	}
	current, err := c.bindingReceiptTargets(thread)
	if err != nil || !reflect.DeepEqual(lineage, current) {
		return "", errors.Join(errors.New("message discovery lineage changed"), err)
	}
	if after, _ := c.ObserverGeneration(); after != generation {
		return "", &codex.TransportError{Err: errors.New("message discovery connection changed")}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !advanced {
		return "", context.DeadlineExceeded
	}
	if index < len(targets) {
		return cursor.encode(index), nil
	}
	return "", nil
}
