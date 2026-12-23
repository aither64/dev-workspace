package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
)

type snajpagentPlanHandoff struct {
	grant    *snajpagentHistoryGrant
	body     implementPlanRequest
	selector string
	source   snajpagentPlanRequest
}

func planPreparationInput(body implementPlanRequest, source snajpagentPlanRequest) preparationInput {
	return preparationInput{
		Backend: snajpagentNewBackend, Sensitive: body.Sensitive || source.SourceSensitive,
		RawPrompt: planCreationGoal(source.SourceSlug, source.Text), BrowserNotificationsEnabled: body.BrowserNotificationsEnabled,
		CustomName: strings.TrimSpace(body.Name), Date: strings.TrimSpace(body.CreationDate), Provider: body.Provider,
		Model: preparationValue{Present: true, Value: *body.Model}, Effort: preparationValue{Present: true, Value: *body.ReasoningEffort},
		Attachments: []string{}, Plan: &source,
	}
}

func (s *Server) serveSnajpagentPlanTransfer(w http.ResponseWriter, r *http.Request, transport *snajpagentHistoryTransport,
	grant *snajpagentHistoryGrant, selector string, body implementPlanRequest,
) {
	ctx := r.Context()
	slug, err := creationDestination(strings.TrimSpace(body.Name), strings.TrimSpace(body.CreationDate))
	if err != nil || slug == grant.audience.receipt.Slug || !validPreparationID(body.ClientUserMessageID) ||
		body.Team != nil || body.CatalogDigest != nil || body.AutomaticGoals != nil || body.Model == nil || body.ReasoningEffort == nil {
		refuseSnajpagentHTTP(w, r, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "invalid session request", http.StatusBadRequest)
		})
		return
	}
	var record sessionPreparation
	var prepared *snajpagentPlanHandoff
	var errAttempt error
	var newlyAccepted bool

	runtime := s.snajpagentHistoryIssuer()
	currentGrant := func(runCtx context.Context) bool {
		return runtime.currentHistoryGrant(context.WithValue(runCtx, snajpagentHistoryGrantKey{}, grant)) == grant
	}
	currentRead := func(runCtx context.Context, transition *os.File) error {
		if !currentGrant(runCtx) {
			return sessionlaunch.ErrHeld
		}
		return s.snajpagentWebRead(runCtx, transition, false)
	}
	// The same destination receipt can outlive a changed proposal or write grant.
	// Inspect the saved binding before touching the current source.
	inspect := func(transition *os.File) (sessionPreparation, error) {
		record, err := s.readManagedPreparation(body.ClientUserMessageID)
		if err != nil {
			return sessionPreparation{}, err
		}
		saved := record.managedReceipt()
		plan := saved.Request.Plan
		if record.State != "handed_off" || record.Slug != slug || saved.Schema != snajpagentPlanReceiptSchema || plan == nil ||
			plan.SourceSlug != grant.audience.receipt.Slug || plan.SourceReceiptSHA256 != grant.audience.receiptSHA256 ||
			plan.Selector != selector || plan.TurnID != body.PlanTurnID || plan.TextSHA256 != body.PlanSHA256 ||
			record.InputDigest != versionedPreparationDigest(planPreparationInput(body, *plan), managedNewPreparationSchema) {
			return sessionPreparation{}, sessionlaunch.ErrConflict
		}
		// Confirm the exact original using the same scoped lock or active
		// winner witness as New. No preparation or worker action is attached.
		confirmed, _, err := s.handoffManagedNewLocked(ctx, transition, body.ClientUserMessageID,
			record.Snapshot.Input, s.snajpagentWebRuntime(), managedNewHandoffOptions{
				checkRead: currentRead, confirm: true,
				discovery: &managedNewDiscovery{receipt: saved, packageRoot: record.Managed.Package},
			})
		return confirmed, err
	}
	publish := func(transition *os.File) {
		if currentRead(ctx, transition) != nil || newlyAccepted && s.checkSnajpagentPlan(ctx, "new") != nil {
			errAttempt = sessionlaunch.ErrHeld
			return
		}
		scope := grant.audience.receipt
		lock, err := session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
		if err != nil {
			errAttempt = err
			return
		}
		lead, err := s.openProtectedHistoryLeadLocked(ctx, scope, lock, func(ctx context.Context) error {
			return s.snajpagentWebRead(ctx, transition, false)
		})
		if lead != nil {
			defer lead.release()
		}
		if err != nil || lead.audience != grant.audience {
			errAttempt = sessionlaunch.ErrHeld
			return
		}
		runtime.publication.RLock()
		defer runtime.publication.RUnlock()
		if runtime.grants[grant.audience.receipt] != grant || ctx.Err() != nil || transport.boundJSON(ctx) != nil {
			errAttempt = sessionlaunch.ErrHeld
			return
		}
		defer transport.abortUnfinished()
		transport.checkPublication = func(ctx context.Context) error {
			action := "recover"
			if newlyAccepted {
				action = "new"
			}
			if err := s.checkSnajpagentPlan(ctx, action); err != nil {
				return err
			}
			current, err := lead.reopen(ctx, scope)
			if err != nil || !reflect.DeepEqual(current, lead.custody) {
				return sessionlaunch.ErrHeld
			}
			return ctx.Err()
		}
		s.writeJSON(transport, http.StatusAccepted, managedHTTPStatus(record, "running"))
		transport.finish()
	}
	attempt := func(transition *os.File, run snajpagentNewRuntime, discovery *managedNewDiscovery) {
		if errAttempt = s.checkSnajpagentPlan(ctx, "recover"); errAttempt != nil {
			return
		}
		if errAttempt = currentRead(ctx, transition); errAttempt != nil {
			return
		}
		record, errAttempt = inspect(transition)
		if errAttempt == nil {
			publish(transition)
			return
		}
		if !errors.Is(errAttempt, os.ErrNotExist) || prepared == nil {
			return
		}
		start := make(chan struct{})
		defer close(start)
		record, _, errAttempt = s.handoffManagedNewLocked(ctx, transition, body.ClientUserMessageID,
			planPreparationInput(body, prepared.source), run, managedNewHandoffOptions{
				checkRead: currentRead, confirm: true, discovery: discovery, plan: prepared,
				accept: func(record sessionPreparation, grant *snajpagentProvisionGrant) error {
					if grant == nil {
						return nil
					}
					newlyAccepted = true
					installed := s.config.SnajpagentNew
					checkTransfer := installed.CheckPlanTransfer
					accepted := record.managedReceipt()
					workerRun := run
					workerRun.authorizePlan = func(ctx context.Context, current snajpagentCreationReceipt) error {
						if checkTransfer == nil || s.config.SnajpagentNew != installed || installed.CheckPlanTransfer == nil ||
							!current.sameRequest(accepted) || !currentGrant(ctx) {
							return sessionlaunch.ErrHeld
						}
						return checkTransfer(ctx)
					}
					return s.launchManagedNewLocked(record, workerRun, grant, start)
				},
			})
		if errAttempt == nil {
			publish(transition)
		}
	}
	withTransition := func(operation func(*os.File)) {
		transition, release, err := s.acquireSnajpagentCreationTransition(ctx)
		if err != nil {
			errAttempt = err
			return
		}
		defer release()
		operation(transition)
	}
	withTransition(func(transition *os.File) { attempt(transition, snajpagentNewRuntime{}, nil) })
	if errAttempt == nil {
		return
	}
	if body.Action == "new" && errors.Is(errAttempt, os.ErrNotExist) && s.checkSnajpagentPlan(ctx, "new") == nil {
		op, err := s.openSnajpagentObservation(ctx, grant.audience.receipt.Slug, true)
		if err == nil {
			proposal, readErr := s.captureSnajpagentPlan(ctx, grant, op.lead)
			if readErr == nil && proposal.matches(runtime.key, grant, op.lead, body, selector) {
				prepared = &snajpagentPlanHandoff{grant: grant, body: body, selector: selector,
					source: proposal.creationSource(grant, op.lead, selector)}
			}
			op.release()
		}
		if prepared != nil {
			run, discovery := s.snajpagentWebRuntime(), &managedNewDiscovery{}
			withTransition(func(transition *os.File) { attempt(transition, run, discovery) })
			if errors.Is(errAttempt, errManagedNewNeedsDiscovery) {
				discovery.err = s.discoverManagedNewModels(ctx, discovery, run)
				withTransition(func(transition *os.File) { attempt(transition, run, discovery) })
			}
		}
	}
	if errAttempt != nil {
		refuseSnajpagentHTTP(w, r, func(w http.ResponseWriter, r *http.Request) {
			s.writeManagedPreparationHold(w, r, body.ClientUserMessageID, errAttempt)
		})
	}
}

// Acquire the same creation and runtime order as Fork. The source proof is
// borrowed by the New handoff through its last passive snapshot comparison.
func (s *Server) lockSnajpagentPlanHandoff(ctx context.Context, transition *os.File, slug string, plan snajpagentPlanHandoff,
) (func(context.Context) error, func(), error) {
	scope := plan.grant.audience.receipt
	if scope.Slug == slug {
		return nil, nil, sessionlaunch.ErrConflict
	}
	creation, err := session.LockCreation(s.config.AuthorityDir, slug)
	if err != nil {
		return nil, nil, err
	}
	var source, target *session.RuntimeLock
	var lead *snajpagentHistoryLead
	var conversation func()
	release := func() {
		if conversation != nil {
			conversation()
		}
		if lead != nil {
			lead.release()
		} else if source != nil {
			_ = source.Close()
		}
		if target != nil {
			_ = target.Close()
		}
		_ = creation.Close()
	}
	lockSource := func() error {
		source, err = session.LockExistingRuntimeSharedContext(ctx, s.config.AuthorityDir, scope.Slug)
		return err
	}
	lockTarget := func() error {
		target, err = session.LockRuntimeExclusiveContext(ctx, s.config.AuthorityDir, slug)
		return err
	}
	first, second := lockSource, lockTarget
	if slug < scope.Slug {
		first, second = second, first
	}
	if err = first(); err == nil {
		err = second()
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	lead, err = s.openProtectedHistoryLeadLocked(ctx, scope, source, func(ctx context.Context) error {
		return s.checkSnajpagentHistoryAuthority(ctx, transition, false)
	})
	source = nil // The held opener owns the runtime lock even on failure.
	if err != nil || lead.audience != plan.grant.audience {
		release()
		return nil, nil, sessionlaunch.ErrHeld
	}
	conversation, err = lead.lockDeliveryDestination(ctx, s, lead.audience.handle.Conversation)
	if err != nil {
		release()
		return nil, nil, err
	}
	verify := func(ctx context.Context) error {
		runtime := s.snajpagentHistoryIssuer()
		if runtime.currentHistoryGrant(ctx) != plan.grant || s.checkSnajpagentPlan(ctx, "new") != nil {
			return sessionlaunch.ErrHeld
		}
		proposal, err := s.captureSnajpagentPlan(ctx, plan.grant, lead)
		if err != nil || !proposal.matches(runtime.key, plan.grant, lead, plan.body, plan.selector) ||
			proposal.creationSource(plan.grant, lead, plan.selector) != plan.source {
			return sessionlaunch.ErrHeld
		}
		client, peer, _, err := s.connectSnajpagentProtectedOwner(ctx, lead.custody)
		if err != nil {
			return err
		}
		defer client.Close()
		if err := client.SnapshotReady(ctx, sessionview.DirectWatermark(proposal.bound)); err != nil {
			return err
		}
		if s.checkSnajpagentPlan(ctx, "new") != nil || runtime.currentHistoryGrant(ctx) != plan.grant {
			return sessionlaunch.ErrHeld
		}
		current, err := lead.reopen(ctx, scope)
		if err != nil || !reflect.DeepEqual(current, lead.custody) || peer(ctx) != nil {
			return sessionlaunch.ErrHeld
		}
		return ctx.Err()
	}
	return verify, release, nil
}
