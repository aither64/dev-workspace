package workspacecodex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/turnretry"
)

// Use the existing delivery trace before SDK Send installs its own identity.
// Stage/cause codes are fixed: RPC errors can contain private input or settings.
// Observation must never wrap or replace the error returned to the caller.
func (c *Client) observeManagedDelivery(thread, id, phase string, started time.Time, err error) {
	if c.deliveryObserver == nil {
		return
	}
	stage := "managed:" + phase
	if err != nil {
		stage += ":" + managedDeliveryCause(err)
	}
	c.deliveryObserver(codex.DeliveryEvent{ThreadID: thread, ClientUserMessageID: id,
		Stage: stage, Duration: time.Since(started), Failed: err != nil})
}

func managedDeliveryCause(err error) string {
	var transport *codex.TransportError
	var unknown *codex.UnknownSendOutcomeError
	var unsent *codex.MessageNotSentError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &unknown):
		return "unknown"
	case errors.As(err, &unsent):
		return "unsent"
	case errors.As(err, &transport):
		return "transport"
	case errors.Is(err, turnretry.ErrPolicyUnavailable):
		return "policy-unavailable"
	case errors.Is(err, turnretry.ErrPolicyStale):
		return "policy-stale"
	case errors.Is(err, turnretry.ErrMissingProof):
		return "missing-proof"
	case errors.Is(err, turnretry.ErrProofIncomplete):
		return "proof-incomplete"
	case errors.Is(err, codex.ErrObserverWritesFrozen):
		return "observer-frozen"
	default:
		return "other"
	}
}

func (c *Client) RetryStore() turnretry.Store {
	return turnretry.Store{Root: c.RecoveryRoot, Workspace: c.workspace}
}

func (c *Client) RetryAvailable() bool {
	return c != nil && c.RetryPolicyResolver != nil && c.RecoveryRoot != "" && c.workspace != ""
}

// Callers already proved a retained target under their runtime/roster lock.
// Cancellation takes no outer lock and never submits or loads native work.
func (c *Client) CancelAutomaticRetry(ctx context.Context, thread, reason string) error {
	if !c.RetryAvailable() {
		return nil
	}
	if err := c.cancelProviderFallbackSource(ctx, thread, reason); err != nil {
		return err
	}
	scope, err := c.RetryScope(ctx, thread)
	if err != nil {
		return err
	}
	if _, err := c.RetryStore().Load(scope); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil && !errors.Is(err, turnretry.ErrMigrationPending) {
		return err
	}
	tx, err := c.RetryStore().Lock(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	if reason == "settings_changed" {
		if err := c.invalidateRetrySettings(ctx, tx); err != nil {
			return err
		}
	} else {
		tx.State.Cancel(reason)
	}
	if err := tx.Save(); err != nil {
		return err
	}
	if tx.State.Uncertain() {
		return errors.New("automatic submission requires reconciliation")
	}
	return nil
}

func (c *Client) RequireThreadIdle(ctx context.Context, thread, cwd string) error {
	if c.RecoveryRoot != "" && c.RetryPolicyResolver != nil {
		if scope, err := c.RetryScope(ctx, thread); err == nil {
			state, err := c.RetryStore().Load(scope)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err == nil && state.Owned() {
				return errors.New("conversation has pending automatic retry work")
			}
		}
	}
	return c.Client.RequireThreadIdle(ctx, thread, cwd)
}

func (c *Client) RetryScope(ctx context.Context, thread string) (turnretry.Scope, error) {
	metadata, err := c.ReadThreadMetadata(ctx, thread, false)
	if err != nil {
		return turnretry.Scope{}, err
	}
	slug := filepath.Base(metadata.Cwd)
	if metadata.ID != thread || !session.ValidSlug(slug) || metadata.Cwd != filepath.Join(c.workspace, "work", slug) || !workspaceThread(metadata.Source) {
		return turnretry.Scope{}, errors.New("retry thread ownership is unavailable")
	}
	summary, err := session.Find(c.workspace, slug)
	if err != nil || summary.Archived {
		return turnretry.Scope{}, errors.New("retry session is unavailable")
	}
	root := summary.Codex.ThreadID
	if root == "" {
		root = thread
	} // new managed root, before manifest binding
	return turnretry.Scope{Workspace: c.workspace, Slug: slug, Root: root, Thread: thread, Socket: c.socket}, nil
}

// The resolver is also an ownership check. The admission lock is deliberately
// below the roster/runtime locks already held by browser, team and CLI callers.
func (c *Client) retryAdmission(ctx context.Context, thread string) (*turnretry.Transaction, codex.ThreadPolicy, error) {
	if err := c.maintenanceAdmission(); err != nil {
		return nil, codex.ThreadPolicy{}, err
	}
	tx, policy, err := c.retryAdmissionUnfenced(ctx, thread)
	if err != nil || tx == nil {
		return tx, policy, err
	}
	if err := c.requireProviderFallbackInput(ctx, thread, tx.State); err != nil {
		tx.Close()
		return nil, policy, err
	}
	return tx, policy, nil
}

func (c *Client) retryAdmissionUnfenced(ctx context.Context, thread string) (*turnretry.Transaction, codex.ThreadPolicy, error) {
	if c.RetryPolicyResolver == nil || c.RecoveryRoot == "" {
		return nil, codex.ThreadPolicy{}, nil
	}
	policy, err := c.RetryPolicyResolver(ctx, thread)
	if err != nil {
		return nil, policy, err
	}
	scope, err := c.RetryScope(ctx, thread)
	if err != nil {
		return nil, policy, err
	}
	tx, err := c.RetryStore().Lock(ctx, scope)
	return tx, policy, err
}

func textHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (c *Client) retryProvider(ctx context.Context, scope turnretry.Scope) (string, error) {
	var response struct {
		Thread struct {
			ID       string `json:"id"`
			Provider string `json:"modelProvider"`
		} `json:"thread"`
	}
	if err := c.Request(ctx, "thread/read", map[string]any{"threadId": scope.Thread, "excludeTurns": true}, &response); err != nil {
		return "", err
	}
	if response.Thread.ID != scope.Thread || response.Thread.Provider == "" {
		return "", errors.New("loaded provider binding is unavailable")
	}
	return response.Thread.Provider, nil
}

// ConfirmRetryBinding records a binding only after the trusted provider/recovery
// owner has verified its explicit native load. Automatic dispatch never calls it.
func (c *Client) ConfirmRetryBinding(ctx context.Context, thread string, policy codex.ThreadPolicy) error {
	if c.RetryPolicyResolver == nil || c.RecoveryRoot == "" {
		return nil
	}
	scope, err := c.RetryScope(ctx, thread)
	if err != nil {
		return err
	}
	tx, err := c.RetryStore().Lock(ctx, scope)
	if err != nil {
		return err
	}
	defer tx.Close()
	return c.recordRetryBinding(ctx, tx, policy)
}

func (c *Client) captureRetry(ctx context.Context, tx *turnretry.Transaction, policy codex.ThreadPolicy, text, id, origin string, options codex.TurnOptions) error {
	if options.ThreadPolicy != (codex.ThreadPolicy{}) && !reflect.DeepEqual(options.ThreadPolicy, policy) {
		return errors.New("managed submission policy changed")
	}
	p, err := tx.State.Snapshot(id)
	if err != nil {
		return err
	}
	if p != nil {
		if p.TextDigest != textHash(text) {
			return errors.New("managed admission identity changed")
		}
		return nil
	}
	// Only real new input supersedes the admitted continuation. Passive
	// reconciliation must not cancel the source during destination handoff.
	if err := c.cancelProviderFallbackSource(ctx, tx.State.Scope.Thread, "manual_input"); err != nil {
		return err
	}
	tx.State.Cancel("manual_input")
	if !tx.State.Uncertain() {
		tx.State.Fallback, tx.State.Transitions = nil, 0
	}
	if err := tx.Save(); err != nil {
		return err
	}
	if tx.State.Uncertain() {
		return errors.New("automatic submission requires reconciliation before new work")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Native prefix verification belongs to the automatic worker. It must not
	// make explicit delivery wait for transcript paging or compaction.

	// Enrollment precedes the managed send. Latest-state observation by the
	// scheduler is used for existing threads; managed admission cannot consume
	// its own new terminal failure as a first-deployment baseline.
	if origin == "initial" && !tx.State.Enrolled {
		tx.State.Enroll(turnretry.Observation{})
	}
	if !tx.State.Enrolled {
		latest, err := c.latestTurn(ctx, tx.State.Scope.Thread)
		if err != nil {
			return err
		}
		o := turnretry.Observation{}
		if latest != nil {
			o.Turn, o.Status = latest.ID, latest.Status
		}
		tx.State.Enroll(o)
		if err := tx.Save(); err != nil {
			return err
		}
		again, err := c.latestTurn(ctx, tx.State.Scope.Thread)
		if err != nil {
			return err
		}
		if again != nil && (again.ID != o.Turn || again.Status != o.Status) {
			tx.State.Baseline, tx.State.BaselineActive = again.ID, false
		}
	}
	boundary, err := session.ObservationIdentity(c.workspace, tx.State.Scope.Slug, filepath.Join(c.workspace, "work", tx.State.Scope.Slug), tx.State.Scope.Root)
	if err != nil {
		return err
	}
	if tx.State.Boundary != "" && tx.State.Boundary != boundary {
		return errors.New("retry session incarnation changed")
	}
	tx.State.Boundary = boundary
	snapshot := turnretry.Snapshot{Epoch: tx.State.Epoch, Version: 1, ID: id, Origin: origin, CommonInstructions: c.retryCommonInstructions, Options: options, TextDigest: textHash(text)}
	snapshot.Options.ThreadPolicy = policy
	provider, err := c.retryProvider(ctx, tx.State.Scope)
	if err != nil {
		return holdRetryEvidence(tx)
	}
	snapshot.Provider = provider
	epoch, err := session.SocketIdentity(c.socket)
	if err != nil {
		return holdRetryEvidence(tx)
	}
	snapshot.SocketIdentity = epoch
	if binding := tx.State.Binding; binding != nil && binding.Epoch == tx.State.Epoch && binding.SocketIdentity == epoch && binding.Provider == provider && binding.CommonInstructions == c.retryCommonInstructions && reflect.DeepEqual(binding.Policy, policy) {
		snapshot.BindingDigest = binding.Digest
	}
	settings, err := c.Client.ReadThreadSettings(ctx, tx.State.Scope.Thread)
	if err == nil {
		if snapshot.Options.Model == "" {
			snapshot.Options.Model = settings.Model
		}
		if snapshot.Options.ReasoningEffort == "" {
			snapshot.Options.ReasoningEffort = settings.ReasoningEffort
		}
	}
	// Mode and actual queue execution settings are bound from the exact native
	// turn context after acceptance. A pre-send snapshot is not yet proof.
	snapshot.Digest, err = snapshot.Hash()
	if err != nil {
		return holdRetryEvidence(tx)
	}
	if err := tx.State.AdmitSnapshot(snapshot, ""); err != nil {
		return err
	}
	return tx.Save()
}

// Missing optional capture cannot authorize automation. The absent contributor
// will fail exact native proof; retain a visible hold while allowing explicit input.
func holdRetryEvidence(tx *turnretry.Transaction) error {
	tx.State.Phase, tx.State.Reason = "blocked", "evidence_unavailable"
	return tx.Save()
}

// Generic delivery identity is authoritative even when bounded retry evidence
// has been retired. Reconciliation precedes cancellation, capture and rebind;
// accepted input must never acquire today's settings or epoch on replay.
// Only ordinary dispatch may use a managed snapshot as admission evidence.
func (c *Client) reconcileRetrySend(ctx context.Context, state *turnretry.State, thread, text, id, action string, options codex.TurnOptions, entryLineage *bindingReceiptLineage, indexAbsence, firstUse bool) (codex.SendReceipt, bool, error) {
	var receipt codex.SendReceipt
	var found, attempted bool
	var err error
	if entryLineage == nil {
		started := time.Now()
		receipt, found, err = c.ReconcileSendWithOptions(ctx, thread, text, id, action, options)
		c.observeManagedDelivery(thread, id, "receipt-reconciliation", started, err)
		if err != nil || found {
			return receipt, found, err
		}
	}
	// Reconcile alone deliberately does not distinguish absent from prepared,
	// and acknowledged accepted IDs may now exist only in native history.
	started := time.Now()
	if entryLineage != nil {
		receipt, found, attempted, err = c.reconcileBoundRetrySendAttempt(ctx, entryLineage, thread, text, id, action, options, firstUse)
	} else if firstUse {
		attempted, err = c.Client.IsPreparedSendWithOptions(thread, text, id, action, options)
	} else {
		attempted, err = c.sendAttemptedWithOptions(ctx, thread, text, id, action, options, indexAbsence)
	}
	c.observeManagedDelivery(thread, id, "history-discovery", started, err)
	if err != nil || found || !attempted {
		return receipt, found, err
	}
	started = time.Now()
	receipt, found, err = c.ReconcileSendWithOptions(ctx, thread, text, id, action, options)
	c.observeManagedDelivery(thread, id, "receipt-reconciliation", started, err)
	if err != nil || found {
		return receipt, found, err
	}
	if discoveringMessage(ctx) {
		return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("earlier submission has no confirmed receipt")}
	}
	if state != nil {
		p, err := state.Snapshot(id)
		if err != nil {
			return codex.SendReceipt{}, false, err
		}
		if p != nil && p.TextDigest == textHash(text) {
			return codex.SendReceipt{}, false, nil
		}
	}
	started = time.Now()
	if prepared, err := c.Client.IsPreparedSendWithOptions(thread, text, id, action, options); err != nil || prepared {
		c.observeManagedDelivery(thread, id, "receipt-reconciliation", started, err)
		return codex.SendReceipt{}, false, err
	}
	err = errors.New("earlier submission has no managed admission proof")
	c.observeManagedDelivery(thread, id, "receipt-reconciliation", started, err)
	return codex.SendReceipt{}, false, err
}

func recoverRetryReceipt(tx *turnretry.Transaction, id, text string, receipt codex.SendReceipt) error {
	p, err := tx.State.Snapshot(id)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	} // The generic receipt remains authoritative.
	if p.TextDigest != textHash(text) {
		return errors.New("managed admission identity changed")
	}
	if receipt.TurnID != "" && p.Turn == "" {
		return bindRetryReceipt(tx, id, receipt)
	}
	if p.Turn != "" && receipt.TurnID != "" && p.Turn != receipt.TurnID {
		return errors.New("managed receipt identity changed")
	}
	return nil
}

// Only positive never-submitted evidence earns a definite rejection. A prior
// submitting/queued attempt keeps its uncertainty and original identity.
func (c *Client) retryAdmissionError(ctx context.Context, thread, text, id, action string, options codex.TurnOptions, cause error) error {
	attempted, err := c.Client.SendAttemptedWithOptions(ctx, thread, text, id, action, options)
	if err == nil && !attempted {
		return &codex.MessageNotSentError{Err: cause}
	}
	prepared, err := c.Client.IsPreparedSendWithOptions(thread, text, id, action, options)
	if err == nil && prepared {
		return &codex.MessageNotSentError{Err: cause}
	}
	return &codex.UnknownSendOutcomeError{Err: cause}
}

func retryReceiptDiagnostic(thread string, err error) {
	if err != nil {
		log.Printf("automatic retry evidence unavailable for thread %s: receipt_checkpoint_failed", thread)
	}
}

// Inspect every exact local namespace before asking native history anything.
// Inherited history visibility never creates a second local options owner.
func (c *Client) bindingSendOwner(lineage *bindingReceiptLineage, text, id, action string) (string, codex.TurnOptions, error) {
	owner := ""
	var options codex.TurnOptions
	compacted := false
	for _, target := range lineage.Targets {
		original, found, err := c.Client.OriginalSendOptions(target.ThreadID, text, id, action)
		unavailable := err != nil && err.Error() == "original message options are unavailable"
		if err != nil && !unavailable {
			return "", options, err
		}
		if !found && !unavailable {
			continue
		}
		if owner != "" {
			return "", options, errors.New("message identity has multiple original owners")
		}
		owner, options = target.ThreadID, original
		compacted = unavailable
	}
	if compacted {
		return owner, codex.TurnOptions{}, errors.New("original message options are unavailable")
	}
	return owner, options, nil
}

func (c *Client) OriginalSendOptions(thread, text, id, action string) (codex.TurnOptions, bool, error) {
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return codex.TurnOptions{}, false, err
	}
	if lineage == nil {
		return c.Client.OriginalSendOptions(thread, text, id, action)
	}
	owner, options, err := c.bindingSendOwner(lineage, text, id, action)
	return options, owner != "", err
}

// Native identity reads avoid transcript display work and do not import receipts.
// Client IDs without a local options owner fence replay, including identical
// inherited copies in descendants.
func (c *Client) bindingNativeSendPresent(ctx context.Context, lineage *bindingReceiptLineage, text, id string) (bool, error) {
	var identity codex.MessageIdentity
	present := false
	for _, target := range lineage.Targets {
		current, found, err := c.Client.FindMessageIdentityResumable(ctx, target.ThreadID, id, text)
		if err != nil {
			return false, err
		}
		if found {
			if present && identity != current {
				return false, errors.New("native message identity is malformed or conflicting")
			}
			identity, present = current, true
		}
	}
	return present, nil
}

func (c *Client) reconcileBindingSend(ctx context.Context, lineage *bindingReceiptLineage, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, bool, error) {
	return c.reconcileBindingSendWithFirstUse(ctx, lineage, thread, text, id, action, options, false)
}

func (c *Client) reconcileBindingSendWithFirstUse(ctx context.Context, lineage *bindingReceiptLineage, thread, text, id, action string, options codex.TurnOptions, firstUse bool) (codex.SendReceipt, bool, error) {
	owner, _, err := c.bindingSendOwner(lineage, text, id, action)
	compacted := err != nil && err.Error() == "original message options are unavailable"
	if err != nil && !compacted {
		return codex.SendReceipt{}, false, err
	}
	if owner != "" {
		receipt, found, err := c.Client.ReconcileSendWithOptions(ctx, owner, text, id, action, options)
		if err != nil || found {
			return receipt, found, err
		}
		if compacted {
			return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("compacted original receipt is not accepted")}
		}
		prepared, err := c.Client.IsPreparedSendWithOptions(owner, text, id, action, options)
		if err != nil {
			return codex.SendReceipt{}, false, err
		}
		if owner == thread && prepared {
			return codex.SendReceipt{}, false, nil
		}
		return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("original ancestor reservation cannot dispatch")}
	}
	if firstUse {
		// The SDK's ledger can own a queued input without owning Send options.
		// Keep that check on every target even when the new ID proves native absence.
		for _, target := range lineage.Targets {
			receipt, found, err := c.Client.ReconcileSendWithOptions(ctx, target.ThreadID, text, id, action, options)
			if found && target.ThreadID != thread {
				return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("original ancestor reservation cannot dispatch")}
			}
			if err != nil || found {
				return receipt, found, err
			}
		}
		return codex.SendReceipt{}, false, nil
	}
	read, cancel := messageIndexContext(ctx)
	defer cancel()
	present, err := c.bindingNativeSendPresent(read, lineage, text, id)
	if err != nil {
		return codex.SendReceipt{}, false, messageIndexError(read, err)
	}
	if present {
		return codex.SendReceipt{}, false, &codex.UnknownSendOutcomeError{Err: errors.New("native message has no original options owner")}
	}
	return codex.SendReceipt{}, false, nil
}

func (c *Client) ReconcileSendWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, bool, error) {
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return codex.SendReceipt{}, false, err
	}
	if lineage == nil {
		return c.Client.ReconcileSendWithOptions(ctx, thread, text, id, action, options)
	}
	return c.reconcileBindingSend(ctx, lineage, thread, text, id, action, options)
}

// Reconcile once at managed admission using fresh lineage and native proof.
// The entry lineage only identifies the scope that admission must still match.
func (c *Client) reconcileBoundRetrySendAttempt(ctx context.Context, entryLineage *bindingReceiptLineage, thread, text, id, action string, options codex.TurnOptions, firstUse bool) (codex.SendReceipt, bool, bool, error) {
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return codex.SendReceipt{}, false, false, err
	}
	if !reflect.DeepEqual(lineage, entryLineage) {
		return codex.SendReceipt{}, false, false, errors.New("binding lineage changed before admission")
	}
	receipt, found, err := c.reconcileBindingSendWithFirstUse(ctx, lineage, thread, text, id, action, options, firstUse)
	if err != nil || found {
		return receipt, found, false, err
	}
	attempted, err := c.localSendAttemptedWithOptions(ctx, thread, text, id, action, options)
	return codex.SendReceipt{}, false, attempted, err
}

func (c *Client) SendAttempted(ctx context.Context, thread, text, id, action string) (bool, error) {
	return c.SendAttemptedWithOptions(ctx, thread, text, id, action, codex.TurnOptions{})
}

func (c *Client) SendAttemptedWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	return c.sendAttemptedWithOptions(ctx, thread, text, id, action, options, false)
}

func (c *Client) sendAttemptedWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions, indexAbsence bool) (bool, error) {
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return false, err
	}
	if lineage != nil {
		_, found, err := c.reconcileBindingSend(ctx, lineage, thread, text, id, action, options)
		if err != nil || found {
			return found, err
		}
		// Reconciliation has already proved native absence at every target.
		// Preserve prepared/local attempts without another current-thread scan
		// or importing descendant options for an ownerless native identity.
		return c.localSendAttemptedWithOptions(ctx, thread, text, id, action, options)
	}
	// Retain the SDK's exact current-source/append-catching negative proof.
	if indexAbsence {
		read, cancel := messageIndexContext(ctx)
		defer cancel()
		found, err := c.Client.SendAttemptedWithOptionsIndexed(read, thread, text, id, action, options)
		return found, messageIndexError(read, err)
	}
	return c.Client.SendAttemptedWithOptionsResumable(ctx, thread, text, id, action, options)
}

func (c *Client) localSendAttemptedWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (bool, error) {
	_, found, err := c.Client.ReconcileSendWithOptions(ctx, thread, text, id, action, options)
	if err != nil || found {
		return found, err
	}
	return c.Client.IsPreparedSendWithOptions(thread, text, id, action, options)
}

func (c *Client) Send(ctx context.Context, thread, text, id, action string) (codex.SendReceipt, error) {
	return c.SendWithOptions(ctx, thread, text, id, action, codex.TurnOptions{})
}

// A trusted team dispatcher mints this marker only while holding team admission
// and the exact stable recipient's cross-process mutation exclusion. Ordinary
// sends, recovery, replacements and background continuations never mint it.
type memberAssignmentAdmissionKey struct{}

func (c *Client) SendMemberAssignmentWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	ctx = context.WithValue(ctx, memberAssignmentAdmissionKey{}, thread)
	return c.sendWithOptions(ctx, thread, text, id, action, options, false)
}

type guardedSendRetryKey struct{}

// GuardedSendRetry captures the ready connection for reconnect reconciliation.
// The caller holds the conversation and lineage exclusions and applies the
// returned function to both verification and Send.
func (c *Client) GuardedSendRetry(thread string) func(context.Context) context.Context {
	bind := c.Client.ReadyReadContext()
	return func(ctx context.Context) context.Context {
		return context.WithValue(bind(ctx), guardedSendRetryKey{}, thread)
	}
}

func (c *Client) SendWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	return c.sendWithOptions(ctx, thread, text, id, action, options, false)
}

// SendRecoveredWithOptions is runtime-local: the portal holds Runtime EX and
// has loaded an empty held thread with confirmed mode. Preserve normal retry
// admission and receipt handling without reentering queue-before-load recovery.
func (c *Client) SendRecoveredWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions) (codex.SendReceipt, error) {
	return c.sendWithOptions(ctx, thread, text, id, action, options, true)
}

func (c *Client) sendWithOptions(ctx context.Context, thread, text, id, action string, options codex.TurnOptions, recovered bool) (codex.SendReceipt, error) {
	expectedThread, guarded := ctx.Value(guardedSendRetryKey{}).(string)
	if guarded && (expectedThread == "" || expectedThread != thread || id == "" || recovered) {
		return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("guarded send identity is unavailable or changed")}
	}
	ordinary := action == "" && !recovered && ctx.Value(memberAssignmentAdmissionKey{}) == nil
	first, _ := ctx.Value(messageFirstUseKey{}).(*messageFirstUse)
	if !guarded {
		if err := c.enterMessageID(id, first); err != nil {
			return codex.SendReceipt{}, err
		}
	}
	lineage, err := c.bindingReceiptTargets(thread)
	if err != nil {
		return codex.SendReceipt{}, err
	}
	firstUse := first != nil && ordinary && !guarded && discoveringMessage(ctx) && c.sameMessageFirstUse(first, thread, lineage)
	if lineage != nil {
		started := time.Now()
		receipt, found, err := c.reconcileBindingSendWithFirstUse(ctx, lineage, thread, text, id, action, options, firstUse)
		c.observeManagedDelivery(thread, id, "binding-reconciliation", started, err)
		if err != nil || found {
			return receipt, err
		}
		if !guarded && !c.RetryAvailable() {
			return codex.SendReceipt{}, errors.New("current binding admission is unavailable")
		}
	} else if guarded {
		// Acknowledged receipts can survive only in native history.
		if receipt, found, err := c.reconcileRetrySend(ctx, nil, thread, text, id, action, options, nil, ordinary, false); err != nil || found {
			return receipt, err
		}
	}
	if guarded {
		// This App Server exposes no continuous loaded-policy proof. Even a
		// successful thread/start can leave the notification listener detached.
		return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("earlier send has no confirmed receipt")}
	}
	send := c.sendWithRecovery
	if recovered {
		send = c.Client.SendWithOptions
	}
	started := time.Now()
	tx, policy, err := c.retryAdmission(ctx, thread)
	c.observeManagedDelivery(thread, id, "admission", started, err)
	if err != nil {
		return codex.SendReceipt{}, c.retryAdmissionError(ctx, thread, text, id, action, options, err)
	}
	if tx == nil {
		if discoveringMessage(ctx) {
			return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("managed submission admission is unavailable")}
		}
		started = time.Now()
		receipt, err := send(ctx, thread, text, id, action, options)
		c.observeManagedDelivery(thread, id, "send", started, err)
		return receipt, err
	}
	defer tx.Close()
	var entryLineage *bindingReceiptLineage
	if ordinary {
		entryLineage = lineage
	}
	warmed, _ := ctx.Value(assignmentDiscoveryKey{}).(assignmentDiscovery)
	indexAbsence := lineage == nil && (ordinary || warmed == (assignmentDiscovery{c, thread, text, id, action}))
	if firstUse {
		snapshot, err := tx.State.Snapshot(id)
		if err != nil {
			return codex.SendReceipt{}, err
		}
		current := lineage
		if lineage == nil {
			current, err = c.bindingReceiptTargets(thread)
			if err != nil {
				return codex.SendReceipt{}, err
			}
			if current != nil {
				return codex.SendReceipt{}, errors.New("binding lineage changed before admission")
			}
		}
		firstUse = snapshot == nil && c.sameMessageFirstUse(first, thread, current)
	}
	receipt, found, err := c.reconcileRetrySend(ctx, &tx.State, thread, text, id, action, options, entryLineage, indexAbsence, firstUse)
	if err != nil || found {
		if err == nil {
			retryReceiptDiagnostic(thread, recoverRetryReceipt(tx, id, text, receipt))
		}
		return receipt, err
	}
	origin := "send"
	if strings.HasPrefix(action, "team:") {
		origin = "team"
	}
	started = time.Now()
	err = c.captureRetry(ctx, tx, policy, text, id, origin, options)
	c.observeManagedDelivery(thread, id, "capture", started, err)
	if err != nil {
		return codex.SendReceipt{}, c.retryAdmissionError(ctx, thread, text, id, action, options, err)
	}
	// Refresh the managed binding only as part of this explicitly requested
	// idle send, never from the automatic continuation path. Steering retains
	// the active binding and is proved from that turn's native context.
	// Explicit recovery keeps implicit execution held until the send receipt,
	// but still needs a fresh binding after confirming the collaboration mode.
	started = time.Now()
	active, readErr := c.Client.ActiveTurnID(ctx, thread)
	if readErr == nil && active == "" && (recovered || c.allowImplicitResume(thread)) {
		var refreshErr error
		unstarted := false
		if admitted, _ := ctx.Value(memberAssignmentAdmissionKey{}).(string); admitted == thread &&
			!recovered && origin == "team" && tx.State.Scope.Thread != tx.State.Scope.Root {
			unstarted, refreshErr = c.Client.ReconcileUnstartedThreadInstructionsWithPolicy(ctx, thread, policy)
		}
		if refreshErr == nil && !unstarted {
			refreshErr = c.Client.ReconcileThreadInstructionsWithPolicy(ctx, thread, policy)
		}
		if refreshErr != nil {
			c.observeManagedDelivery(thread, id, "policy-refresh", started, refreshErr)
			return codex.SendReceipt{}, c.retryAdmissionError(ctx, thread, text, id, action, options, refreshErr)
		}
		retryReceiptDiagnostic(thread, c.recordRetryBinding(ctx, tx, policy))
	}
	c.observeManagedDelivery(thread, id, "policy-refresh", started, readErr)
	// Keep the generic submission identity identical to the caller's immutable
	// options. Root policy is explicitly rebound before a fresh managed send by
	// the normal client path; team sends already provide their retained policy.
	started = time.Now()
	if lineage != nil {
		current, err := c.bindingReceiptTargets(thread)
		if err != nil || !reflect.DeepEqual(current, lineage) {
			return codex.SendReceipt{}, errors.New("binding lineage changed before submission")
		}
		// Reread all ledgers after native absence and ordinary owning admission.
		owner, _, err := c.bindingSendOwner(current, text, id, action)
		if err != nil {
			return codex.SendReceipt{}, err
		}
		if owner != "" {
			receipt, found, err := c.Client.ReconcileSendWithOptions(ctx, owner, text, id, action, options)
			if err != nil || found {
				return receipt, err
			}
			prepared, err := c.Client.IsPreparedSendWithOptions(owner, text, id, action, options)
			if err != nil || owner != thread || !prepared || discoveringMessage(ctx) {
				return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("original submission changed before dispatch")}
			}
		}
	}
	if firstUse {
		current := lineage
		if lineage == nil {
			current, err = c.bindingReceiptTargets(thread)
			if err != nil {
				return codex.SendReceipt{}, err
			}
		}
		if !c.sameMessageFirstUse(first, thread, current) {
			return codex.SendReceipt{}, &codex.UnknownSendOutcomeError{Err: errors.New("message first use scope changed before submission")}
		}
	} else if first != nil {
		ctx = context.WithValue(ctx, messageFirstUseKey{}, (*messageFirstUse)(nil))
	}
	receipt, err = send(context.WithValue(ctx, retryTransactionKey{}, tx), thread, text, id, action, options)
	if err == nil && receipt.TurnID != "" {
		// The durable generic receipt already proves delivery. Optional retry
		// evidence cannot turn that acknowledgement into an unknown send.
		retryReceiptDiagnostic(thread, bindRetryReceipt(tx, id, receipt))
	}
	c.observeManagedDelivery(thread, id, "send", started, err)
	return receipt, err
}

func bindRetryReceipt(tx *turnretry.Transaction, id string, receipt codex.SendReceipt) error {
	if _, err := tx.State.Snapshot(id); err != nil {
		return err
	}
	for i := range tx.State.Snapshots {
		p := &tx.State.Snapshots[i]
		if p.ID == id {
			p.Turn = receipt.TurnID
			if receipt.Steered {
				p.Origin = "steer"
				var err error
				p.Digest, err = p.Hash()
				if err != nil {
					return err
				}
			}
			return tx.Save()
		}
	}
	return errors.New("managed receipt has no admission snapshot")
}

func (c *Client) Queue(ctx context.Context, thread, text, id string) (codex.QueueEntry, error) {
	return c.QueueWithPolicy(ctx, thread, text, id, codex.ThreadPolicy{})
}
func (c *Client) QueueWithPolicy(ctx context.Context, thread, text, id string, policy codex.ThreadPolicy) (codex.QueueEntry, error) {
	if err := c.enterMessageID(id, nil); err != nil {
		return codex.QueueEntry{}, err
	}
	tx, current, err := c.retryAdmission(ctx, thread)
	if err != nil {
		return codex.QueueEntry{}, c.retryAdmissionError(ctx, thread, text, id, "", codex.TurnOptions{ThreadPolicy: current}, err)
	}
	if tx == nil {
		return c.Client.QueueWithPolicy(ctx, thread, text, id, policy)
	}
	defer tx.Close()
	if !reflect.DeepEqual(policy, codex.ThreadPolicy{}) && !reflect.DeepEqual(policy, current) {
		return codex.QueueEntry{}, c.retryAdmissionError(ctx, thread, text, id, "", codex.TurnOptions{ThreadPolicy: current}, errors.New("managed queue policy changed"))
	}
	if receipt, found, err := c.Client.ReconcileSendWithOptions(ctx, thread, text, id, "", codex.TurnOptions{ThreadPolicy: current}); err != nil || found {
		if err == nil {
			retryReceiptDiagnostic(thread, recoverRetryReceipt(tx, id, text, receipt))
		}
		return codex.QueueEntry{ID: receipt.QueuedSubmissionID, ClientUserMessageID: id, Text: text}, err
	}
	if err := c.captureRetry(ctx, tx, current, text, id, "queue", codex.TurnOptions{ThreadPolicy: current}); err != nil {
		return codex.QueueEntry{}, c.retryAdmissionError(ctx, thread, text, id, "", codex.TurnOptions{ThreadPolicy: current}, err)
	}
	if active, err := c.Client.ActiveTurnID(ctx, thread); err == nil && active == "" && c.allowImplicitResume(thread) {
		if err := c.Client.ReconcileThreadInstructionsWithPolicy(ctx, thread, current); err != nil {
			return codex.QueueEntry{}, c.retryAdmissionError(ctx, thread, text, id, "", codex.TurnOptions{ThreadPolicy: current}, err)
		}
		retryReceiptDiagnostic(thread, c.recordRetryBinding(ctx, tx, current))
	}
	return c.Client.QueueWithPolicy(ctx, thread, text, id, current)
}

type retryTransactionKey struct{}

func (c *Client) recordRetryBinding(ctx context.Context, tx *turnretry.Transaction, policy codex.ThreadPolicy) error {
	provider, err := c.retryProvider(ctx, tx.State.Scope)
	if err != nil {
		return err
	}
	epoch, err := session.SocketIdentity(c.socket)
	if err != nil {
		return err
	}
	b := turnretry.Binding{Epoch: tx.State.Epoch, Provider: provider, SocketIdentity: epoch, CommonInstructions: c.retryCommonInstructions, Policy: policy}
	b.Digest, err = b.Hash()
	if err != nil {
		return err
	}
	if old := tx.State.Binding; old != nil && old.Digest != b.Digest {
		tx.State.Cancel("binding_changed")
		tx.State.ManagedTurn = nil
		c.forgetRetryReader(tx.State.Scope.Thread)
	}
	tx.State.Binding = &b
	return tx.BindUnboundSnapshots(b)
}

func (c *Client) ActivateThread(ctx context.Context, thread string, policy codex.ThreadPolicy) error {
	return c.ActivateThreadWithSettings(ctx, thread, codex.ThreadSettings{Policy: policy})
}
func (c *Client) ActivateThreadWithSettings(ctx context.Context, thread string, settings codex.ThreadSettings) error {
	if held, ok := ctx.Value(retryTransactionKey{}).(*turnretry.Transaction); ok && held.State.Scope.Thread == thread {
		if err := c.Client.ActivateThreadWithSettings(ctx, thread, settings); err != nil {
			return err
		}
		// Native activation already accepted this delivery's queued input.
		// Optional proof bookkeeping cannot erase that receipt or prevent the
		// recovery owner from saving its ordinary execution permission.
		retryReceiptDiagnostic(thread, c.recordRetryBinding(ctx, held, settings.Policy))
		return nil
	}
	tx, policy, err := c.retryAdmission(ctx, thread)
	if err != nil {
		return err
	}
	if tx == nil {
		return c.Client.ActivateThreadWithSettings(ctx, thread, settings)
	}
	defer tx.Close()
	tx.State.Cancel("activated")
	if err := tx.Save(); err != nil {
		return err
	}
	if tx.State.Uncertain() {
		return errors.New("automatic submission requires reconciliation")
	}
	if settings.Policy != (codex.ThreadPolicy{}) {
		policy = settings.Policy
	}
	if err := c.Client.ActivateThreadWithSettings(ctx, thread, settings); err != nil {
		return err
	}
	return c.recordRetryBinding(ctx, tx, policy)
}

func (c *Client) StartThreadWithSettings(ctx context.Context, cwd string, environment map[string]string, settings codex.ThreadSettings) (string, error) {
	id, err := c.Client.StartThreadWithSettings(ctx, cwd, environment, settings)
	if err != nil || c.RetryPolicyResolver == nil || c.RecoveryRoot == "" {
		return id, err
	}
	scope, err := c.RetryScope(ctx, id)
	if err != nil {
		return id, err
	}
	tx, err := c.RetryStore().Lock(ctx, scope)
	if err != nil {
		return id, err
	}
	defer tx.Close()
	tx.State.Enroll(turnretry.Observation{})
	return id, c.recordRetryBinding(ctx, tx, settings.Policy)
}

func (c *Client) ReconcileThreadInstructionsWithPolicy(ctx context.Context, thread string, policy codex.ThreadPolicy) error {
	tx, _, err := c.retryAdmission(ctx, thread)
	if err != nil {
		return err
	}
	if tx == nil {
		return c.Client.ReconcileThreadInstructionsWithPolicy(ctx, thread, policy)
	}
	defer tx.Close()
	if tx.State.Binding != nil && (tx.State.Binding.CommonInstructions != c.retryCommonInstructions || !reflect.DeepEqual(tx.State.Binding.Policy, policy)) {
		tx.State.Cancel("binding_changed")
		if err := tx.Save(); err != nil {
			return err
		}
		if tx.State.Uncertain() {
			return errors.New("automatic submission requires reconciliation")
		}
	}
	if err := c.Client.ReconcileThreadInstructionsWithPolicy(ctx, thread, policy); err != nil {
		return err
	}
	return c.recordRetryBinding(ctx, tx, policy)
}

func (c *Client) EnsureInitialMessage(ctx context.Context, thread, cwd, text string, fresh bool) error {
	return c.EnsureInitialMessageWithOptions(ctx, thread, cwd, text, fresh, codex.TurnOptions{})
}
func (c *Client) EnsureInitialMessageWithOptions(ctx context.Context, thread, cwd, text string, fresh bool, options codex.TurnOptions) error {
	tx, policy, err := c.retryAdmission(ctx, thread)
	if err != nil {
		return err
	}
	if tx == nil {
		return c.Client.EnsureInitialMessageWithOptions(ctx, thread, cwd, text, fresh, options)
	}
	defer tx.Close()
	id := "initial:" + textHash(text)
	if err := c.captureRetry(ctx, tx, policy, text, id, "initial", options); err != nil {
		return err
	}
	return c.Client.EnsureInitialMessageWithOptions(ctx, thread, cwd, text, fresh, options)
}

func (c *Client) cancelRetryAdmission(ctx context.Context, thread, reason string, run func() error) error {
	var tx *turnretry.Transaction
	var err error
	if reason == "interrupted" {
		if err := c.cancelProviderFallbackSource(ctx, thread, reason); err != nil {
			return err
		}
		tx, _, err = c.retryAdmissionUnfenced(ctx, thread)
	} else {
		tx, _, err = c.retryAdmission(ctx, thread)
	}
	if err != nil {
		return err
	}
	if tx == nil {
		return run()
	}
	defer tx.Close()
	if reason == "settings_changed" {
		if err := c.invalidateRetrySettings(ctx, tx); err != nil {
			return err
		}
	} else {
		tx.State.Cancel(reason)
	}
	if err := tx.Save(); err != nil {
		return err
	}
	if tx.State.Uncertain() {
		return errors.New("automatic submission requires reconciliation")
	}
	return run()
}

func (c *Client) invalidateRetrySettings(ctx context.Context, tx *turnretry.Transaction) error {
	current, err := c.Client.ReadTurnState(ctx, tx.State.Scope.Thread)
	if err != nil {
		return err
	}
	return tx.State.InvalidateSettings(current.LatestTurnID)
}
func (c *Client) UpdateThreadSettings(ctx context.Context, thread string, update codex.ThreadSettingsUpdate) (codex.ThreadSettings, error) {
	tx, policy, err := c.retryAdmission(ctx, thread)
	if err != nil {
		return codex.ThreadSettings{}, err
	}
	if tx == nil {
		return c.Client.UpdateThreadSettings(ctx, thread, update)
	}
	defer tx.Close()
	before, err := c.Client.ReadTurnState(ctx, thread)
	if err != nil {
		return codex.ThreadSettings{}, err
	}
	if update.DaybreakEnabled != nil {
		if update.Model != nil || update.ReasoningEffort != nil || update.CollaborationMode != nil {
			return codex.ThreadSettings{}, errors.New("save the worker's model and reasoning before changing Daybreak")
		}
		return c.Client.SetThreadDaybreakForModel(ctx, thread, update.DaybreakModel, *update.DaybreakEnabled, func() error {
			if tx.State.Uncertain() {
				return errors.New("automatic submission requires reconciliation")
			}
			if err := tx.State.InvalidateSettings(before.LatestTurnID); err != nil {
				return err
			}
			return tx.Save()
		})
	}
	prior := tx.State.Binding
	warm := prior != nil && prior.Epoch == tx.State.Epoch && activeRetrySettingsTurn(before) && c.retrySettingsBindingUnchanged(ctx, tx.State.Scope, prior, policy)
	if err := tx.State.InvalidateSettings(before.LatestTurnID); err != nil {
		return codex.ThreadSettings{}, err
	}
	if err := tx.Save(); err != nil {
		return codex.ThreadSettings{}, err
	}
	if tx.State.Uncertain() {
		return codex.ThreadSettings{}, errors.New("automatic submission requires reconciliation")
	}
	result, err := c.Client.UpdateThreadSettings(ctx, thread, update)
	if err != nil || !warm {
		return result, err
	}
	// The same ongoing turn proves the settings owner's implicit resume kept
	// the warm object, including MCP/instructions/access, under managed admission.
	// A persisted sessionId cannot prove this: it survives native reloads.
	after, err := c.Client.ReadTurnState(ctx, thread)
	if err != nil || !activeRetrySettingsTurn(after) || after.LatestTurnID != before.LatestTurnID {
		return result, nil
	}
	current, err := c.RetryPolicyResolver(ctx, thread)
	if err != nil || !reflect.DeepEqual(current, policy) || !c.retrySettingsBindingUnchanged(ctx, tx.State.Scope, prior, current) {
		return result, nil
	}
	// Promote only the inherited witness. Old admissions and uncertain tuples
	// keep their original epoch/digest; queue admission never repairs authority.
	promoted := *prior
	promoted.Epoch = tx.State.Epoch
	promoted.Digest, err = promoted.Hash()
	if err != nil {
		return result, err
	}
	tx.State.Binding = &promoted
	if err := tx.Save(); err != nil {
		tx.State.Binding = nil
		return result, errors.Join(err, tx.Save())
	}
	return result, nil
}

func activeRetrySettingsTurn(state codex.TurnState) bool {
	return state.Status == "active" && state.LatestTurnID != "" && state.LatestTurnStatus == "inProgress"
}

func (c *Client) retrySettingsBindingUnchanged(ctx context.Context, scope turnretry.Scope, binding *turnretry.Binding, policy codex.ThreadPolicy) bool {
	if binding.CommonInstructions != c.retryCommonInstructions || !reflect.DeepEqual(binding.Policy, policy) || !c.allowImplicitResume(scope.Thread) {
		return false
	}
	identity, err := session.SocketIdentity(scope.Socket)
	if err != nil || identity != binding.SocketIdentity {
		return false
	}
	provider, err := c.retryProvider(ctx, scope)
	return err == nil && provider == binding.Provider
}
func (c *Client) Interrupt(ctx context.Context, thread string) error {
	// Pending goal preferences fence new work, never this safety path. The
	// resolver returns a disabled policy solely within this interrupt call.
	ctx = context.WithValue(ctx, goalPolicySafetyKey{}, thread)
	if err := maintenance.SuppressActive(ctx, c.RecoveryRoot, c.maintenanceProfile(), c.workspace, thread); err != nil {
		return err
	}
	if err := c.cancelProviderFallbackSource(ctx, thread, "interrupted"); err != nil {
		return err
	}
	tx, _, err := c.retryAdmissionUnfenced(ctx, thread)
	if err != nil {
		return err
	}
	if tx == nil {
		return c.Client.Interrupt(ctx, thread)
	}
	defer tx.Close()
	tx.State.Cancel("interrupted")
	if err := tx.Save(); err != nil {
		return err
	}
	if tx.State.Uncertain() {
		return errors.New("automatic submission requires reconciliation")
	}
	before, err := c.Client.ReadTurnState(ctx, thread)
	if err != nil {
		return err
	}
	if err := c.Client.Interrupt(ctx, thread); err != nil {
		return err
	}
	after, err := c.Client.ReadTurnState(ctx, thread)
	if err != nil {
		retryReceiptDiagnostic(thread, err)
		return nil
	}
	if before.LatestTurnID != "" && after.LatestTurnID == before.LatestTurnID &&
		(after.LatestTurnStatus == "interrupted" || after.LatestTurnStatus == "completed" || after.LatestTurnStatus == "failed") {
		tx.State.Handled = after.LatestTurnID
		tx.State.Cancel("interrupted")
		return tx.Save()
	}
	return nil
}
func (c *Client) StartQueue(ctx context.Context, thread, id string) error {
	return c.StartQueueWithPolicy(ctx, thread, id, codex.ThreadPolicy{})
}
func (c *Client) StartQueueWithPolicy(ctx context.Context, thread, id string, policy codex.ThreadPolicy) error {
	return c.cancelRetryAdmission(ctx, thread, "queue_started", func() error { return c.Client.StartQueueWithPolicy(ctx, thread, id, policy) })
}
