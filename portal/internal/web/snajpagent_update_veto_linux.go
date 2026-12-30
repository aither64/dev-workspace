package web

import (
	"context"
	"errors"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

var (
	errSnajpagentRestartIntakeBusy     = errors.New("A message is queued or its delivery is still unconfirmed. Wait for delivery before updating.")
	errSnajpagentRestartIntakeUnproved = errors.New("The portal can’t confirm whether all messages were delivered.")
)

func snajpagentRestartIntakeVeto(err error) bool {
	return errors.Is(err, errSnajpagentRestartIntakeBusy) || errors.Is(err, errSnajpagentRestartIntakeUnproved)
}

func snajpagentRestartShape(receipt snajpagentCreationReceipt, lead sessionlaunch.LeadCustody, full bool) bool {
	request, worker := receipt.Request, lead.Spec.Worker
	if request.Kind != "new" || request.Fork != nil || request.WholeFork != nil || !receipt.hasInitialInput() ||
		worker.AllowPrimarySelection || !worker.IRCControl {
		return false
	}
	if full {
		return request.Team != nil && receipt.Snajpagent.IRCControlVersion == 2 && receipt.Snajpagent.FixedPrimarySelection
	}
	return request.Team == nil && receipt.Snajpagent.IRCControlVersion == 1 && receipt.Snajpagent.NativeDirect && worker.NativeDirect
}

// Project the lead from admitted retained custody. Full admission has already
// verified the ordered Team binding against the original Ready lead.
func snajpagentUpdateLeadRef(a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody) (agentbackend.ConversationRef, error) {
	creation := retainedSnajpagentCreationRef(a.receipt)
	ref := agentbackend.ConversationRef{Session: creation.Session, Backend: snajpagentNewBackend,
		Member: "lead", Incarnation: creation.LeadIncarnation, NativeID: lead.Owner.SessionID}
	original := a.original.Binding
	if a.roster != nil {
		original = a.initialBinding
	}
	if ref.NativeID == "" || ref.Session.Workspace != a.scope.Workspace || ref.Session.Slug != a.scope.Slug ||
		a.receipt.WorkspaceName != a.scope.WorkspaceName ||
		lead.Spec.LeadIncarnation != ref.Incarnation || lead.Spec.ReceiptID != creation.ReceiptID ||
		lead.Binding.CreationReceiptID != creation.ReceiptID || !snajpagentLeadBindingPrefix(lead.Binding, original, ref) {
		return agentbackend.ConversationRef{}, sessionlaunch.ErrHeld
	}
	return ref, nil
}

// Caller holds the destination and (for Full) Team guards. An offer borrows
// the shared runtime guard. Every effect boundary repeats this census in EX.
func (s *Server) checkSnajpagentUpdateIntake(ctx context.Context, a *snajpagentColdAdmission, lead sessionlaunch.LeadCustody) error {
	installed := s.config.SnajpagentNew
	ref, err := snajpagentUpdateLeadRef(a, lead)
	if err != nil || installed.deliveryStoreVersion() != 2 {
		return errSnajpagentRestartIntakeUnproved
	}
	// Check the provisioned companion even when the current viewer has
	// withdrawn durable Send. Saved intake belongs to the whole incarnation.
	store, err := openSnajpagentArchiveDelivery(ctx, a.scope, 2, a.check)
	if err != nil {
		return errSnajpagentRestartIntakeUnproved
	}
	defer store.Close(context.WithoutCancel(ctx))
	delivery := snajpagentDeliveryStore{managed: store, scope: inputdelivery.ManagedProvisionScope{
		WorkspaceName: a.scope.WorkspaceName, Workspace: a.scope.Workspace, StoreVersion: 2,
	}}
	checkClaims, unlock, err := s.lockSnajpagentWriterClaims(ctx, delivery, unix.LOCK_SH)
	if err != nil {
		return errSnajpagentRestartIntakeUnproved
	}
	defer unlock()
	if err := proveSnajpagentUpdateIntake(ctx, store, ref.Session); err != nil {
		return err
	}
	if checkClaims() != nil {
		return errSnajpagentRestartIntakeUnproved
	}
	return nil
}

func proveSnajpagentUpdateIntake(ctx context.Context, store *inputdelivery.ManagedStore, ref agentbackend.SessionRef) error {
	if available, err := store.IntakeAvailable(ctx); err != nil || !available {
		return errSnajpagentRestartIntakeUnproved
	}
	pending, err := store.HasIntakeWork(ctx, ref)
	if err != nil {
		return errSnajpagentRestartIntakeUnproved
	}
	if pending {
		return errSnajpagentRestartIntakeBusy
	}
	return ctx.Err()
}

func verifySnajpagentRestartQueue(ctx context.Context, client *sessionview.Client, want sessionview.DirectWatermark) error {
	page, err := client.ReadQueuePage(ctx, client.Identity(), nil)
	if err != nil {
		return errSnajpagentRestartIntakeUnproved
	}
	if len(page.Entries) != 0 || page.Next != nil || page.Armed {
		return errSnajpagentRestartIntakeBusy
	}
	// A Room append can advance an empty Queue between State and
	// Queue. Never substitute this newer position for the one requested.
	if page.Watermark.Sequence > want.Sequence && page.Watermark.End > want.End {
		return sessionview.ErrQueueChanged
	}
	if page.Watermark != want {
		return errSnajpagentRestartIntakeUnproved
	}
	return ctx.Err()
}

// Only repeat a passive observation. Reservations, interrupts and Stop
// must stay outside the retry and use the fresh state that passed it.
func observeSnajpagentStableQueue(ctx context.Context, observe func() error) error {
	for attempt := 0; ; attempt++ {
		err := observe()
		if err != sessionview.ErrQueueChanged || attempt == 2 || ctx.Err() != nil {
			return err
		}
	}
}
