//go:build linux

package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/inputdelivery"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// A Fork hold reports only a code-owned stage. The wrapped error remains
// available for classification without logging receipt, journal or provider data.
type snajpagentWholeForkHold struct {
	stage string
	cause error
}

func (e snajpagentWholeForkHold) Error() string { return e.stage }
func (e snajpagentWholeForkHold) Unwrap() error { return e.cause }

func wholeForkHold(stage string, err error) error {
	if err == nil {
		return nil
	}
	var hold snajpagentWholeForkHold
	if errors.As(err, &hold) {
		return err
	}
	return snajpagentWholeForkHold{stage, err}
}

func (s *Server) reportWholeForkHold(ctx context.Context, phase string, start time.Time, err error) {
	if s.config.Logger == nil {
		return
	}
	stage, outcome := "admission", "held"
	var hold snajpagentWholeForkHold
	if errors.As(err, &hold) {
		stage = hold.stage
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		outcome = "deadline"
	} else if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		outcome = "canceled"
	}
	s.config.Logger.Printf("whole_fork_hold phase=%s stage=%s outcome=%s elapsed_ms=%d", phase, stage, outcome, time.Since(start).Milliseconds())
}

func (s *Server) qualifiedSnajpagentWholeForkWriter(ctx context.Context, app string) bool {
	installed := s.config.SnajpagentNew
	if installed == nil || s.config.snajpagentWebNew == nil || !installed.ManagedSessionV1 || installed.GatewayTurns != GatewayTurnsWrite ||
		installed.OpenHistoryReader == nil || installed.CheckOperator == nil ||
		s.requireSnajpagentWriter(ctx, app) != nil {
		return false
	}
	supported, err := supervisor.ReadNativeWholeForkMarker(app)
	return err == nil && supported
}

func (s *Server) freshSnajpagentWholeForkApp() string {
	if installed := s.config.SnajpagentNew; installed != nil && installed.PairedWriter != nil {
		if installed.PairedWriter.Fresh == nil {
			return ""
		}
		return installed.PairedWriter.PackageRoot
	}
	return s.config.PackageRoot
}

// A configured global permission takes precedence. The companion is an
// independent permission for the fresh own writer when no global grant exists.
func (s *Server) checkSnajpagentWholeForkPermission(ctx context.Context, app string) error {
	installed := s.config.SnajpagentNew
	if installed == nil || app == "" || app != s.freshSnajpagentWholeForkApp() {
		return sessionlaunch.ErrHeld
	}
	if installed.CheckForkTransfer != nil {
		return installed.CheckForkTransfer(ctx)
	}
	if pair := installed.PairedWriter; pair != nil && pair.CheckWholeFork != nil {
		return pair.CheckWholeFork(ctx)
	}
	return sessionlaunch.ErrHeld
}

func qualifiedSnajpagentWholeForkMode(app string, identity snajpagentCreationIdentity) bool {
	if identity.IRCControlVersion != 1 {
		return true
	}
	if !identity.NativeDirect || identity.NativeTeamFallback {
		return false
	}
	qualified, err := supervisor.ReadNativeWholeForkDirectV1Marker(app)
	return err == nil && qualified
}

func (s *Server) wholeForkSourceEligible(ctx context.Context, lead *snajpagentHistoryLead) bool {
	request := lead.receipt.Request
	app := s.freshSnajpagentWholeForkApp()
	installed := s.config.SnajpagentNew
	if installed == nil || (installed.CheckForkTransfer == nil && s.snajpagentPairedWriter(lead.custody.Spec.Descriptor.AppStorePath) == nil) {
		return false
	}
	return request.Kind == "new" && request.Plan == nil && request.Fork == nil && request.WholeFork == nil &&
		lead.custody.Phase == sessionlaunch.InputProved && lead.custody.Spec.Worker.ManagedResume.IsZero() &&
		len(request.InitialInput.AttachmentIDs) == 0 && request.InitialInput.PrivateInputSHA256 == "" &&
		s.qualifiedSnajpagentWholeForkWriter(ctx, app) && qualifiedSnajpagentWholeForkMode(app, lead.receipt.Snajpagent) &&
		s.checkSnajpagentWholeForkPermission(ctx, app) == nil
}

func (s *Server) serveSnajpagentWholeFork(ctx context.Context, w http.ResponseWriter, r *http.Request,
	grant *snajpagentHistoryGrant, form snajpagentForkForm, acceptanceDeadline time.Time,
) {
	slug, err := creationDestination(form.Name, form.CreationDate)
	if err != nil || slug == grant.audience.receipt.Slug || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" {
		s.writeError(w, r, http.StatusBadRequest, "Invalid session request.")
		return
	}
	started := time.Now()
	receipt, _, err := s.readSnajpagentCreationReceipt(slug)
	var config providerconfig.Config
	if errors.Is(err, os.ErrNotExist) {
		acceptance, cancel := context.WithDeadline(ctx, acceptanceDeadline)
		receipt, config, err = s.acceptSnajpagentWholeFork(acceptance, r, grant, form, slug)
		if err != nil {
			err = errors.Join(err, acceptance.Err())
		}
		cancel()
	} else if err == nil {
		if !sameSnajpagentWholeForkSubmission(receipt, grant, form) {
			err = sessionlaunch.ErrConflict
		} else {
			config, err = s.installedSnajpagentSelection(receipt.Request)
		}
	}
	if err != nil || receipt.Request.WholeFork == nil ||
		!s.qualifiedSnajpagentWholeForkWriter(ctx, receipt.Request.WholeFork.DestinationApp) ||
		!qualifiedSnajpagentWholeForkMode(receipt.Request.WholeFork.DestinationApp, receipt.Snajpagent) {
		s.reportWholeForkHold(ctx, "acceptance", started, err)
		s.writeError(w, r, http.StatusConflict, "Session fork is unavailable.")
		return
	}
	started = time.Now()
	err = s.continueSnajpagentWholeFork(ctx, r, grant, receipt, config)
	if err != nil {
		s.reportWholeForkHold(ctx, "continuation", started, err)
	}
	s.writeSnajpagentWholeForkResult(ctx, w, r, receipt, err)
}

func (s *Server) writeSnajpagentWholeForkResult(ctx context.Context, w http.ResponseWriter, r *http.Request,
	receipt snajpagentCreationReceipt, continuationErr error,
) {
	if err := ctx.Err(); err != nil {
		// The operation can expire while the HTTP connection remains open.
		// An unwritten response would report success without a proved result.
		status := http.StatusServiceUnavailable
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		s.writeError(w, r, status, "Session fork is unavailable.")
		return
	}
	state := "ready"
	if continuationErr != nil {
		state = "held"
	}
	slug := receipt.Request.Slug
	s.writeJSON(w, http.StatusAccepted, map[string]string{
		"slug": slug, "receiptId": receipt.ReceiptID, "state": state, "url": "/" + slug + "/",
	})
}

func sameSnajpagentWholeForkSubmission(receipt snajpagentCreationReceipt, grant *snajpagentHistoryGrant, form snajpagentForkForm) bool {
	request, source := receipt.Request, receipt.Request.WholeFork
	automaticGoals := form.AutomaticGoals != nil && *form.AutomaticGoals
	return receipt.Schema == snajpagentWholeForkReceiptSchema && source != nil &&
		source.SourceSlug == grant.audience.receipt.Slug && source.SourceReceiptSHA256 == grant.audience.receiptSHA256 &&
		source.SourceSessionIncarnation == grant.audience.handle.Conversation.Session.Incarnation && request.Sensitive == form.Sensitive &&
		(form.Provider == "" || form.Provider == request.HostProvider) && (form.Model == "" || form.Model == request.Model) &&
		(form.Effort == "" || form.Effort == request.Effort) && automaticGoals == request.AutomaticGoal &&
		(form.BrowserNotificationsEnabled == nil || reflect.DeepEqual(form.BrowserNotificationsEnabled, request.BrowserNotificationsEnabled))
}

func (s *Server) acceptSnajpagentWholeFork(ctx context.Context, r *http.Request, grant *snajpagentHistoryGrant,
	form snajpagentForkForm, slug string,
) (receipt snajpagentCreationReceipt, config providerconfig.Config, err error) {
	destination := s.freshSnajpagentWholeForkApp()
	if !s.qualifiedSnajpagentWholeForkWriter(ctx, destination) || s.checkSnajpagentWholeForkPermission(ctx, destination) != nil {
		return receipt, config, wholeForkHold("transfer-authority", sessionlaunch.ErrHeld)
	}
	transition, unlock, err := s.acquireSnajpagentCreationTransition(ctx)
	if err != nil {
		return receipt, config, wholeForkHold("transition-lock", err)
	}
	defer unlock()
	if err := s.uploadCreationMu.Lock(ctx); err != nil {
		return receipt, config, wholeForkHold("creation-lock", err)
	}
	defer s.uploadCreationMu.Unlock()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.closing || ctx.Err() != nil {
		return receipt, config, sessionlaunch.ErrHeld
	}
	app, release, err := s.lockFreshSnajpagentWriter(ctx, preparationInput{}, s.snajpagentWebRuntime(), s.config.PackageRoot)
	if release != nil {
		defer release()
	}
	if err != nil || !s.qualifiedSnajpagentWholeForkWriter(ctx, app) {
		return receipt, config, sessionlaunch.ErrHeld
	}
	err = s.withSnajpagentForkRuntimeLocks(ctx, grant.audience.receipt.Slug, slug, func(_, source, _ *session.RuntimeLock) error {
		return s.withSnajpagentWholeForkSource(ctx, r, grant, transition, source, func(lead *snajpagentHistoryLead, op *SnajpagentTeamScope, check func(context.Context) error) error {
			capture, close, err := s.captureSnajpagentForkSnapshots(ctx, grant, lead, op, check)
			if err != nil {
				return err
			}
			defer close()
			candidate, selected, err := s.newSnajpagentWholeForkReceipt(ctx, lead, op, capture, form, app)
			if err != nil {
				return wholeForkHold("destination-receipt", err)
			}
			policy := func(ctx context.Context, got snajpagentCreationReceipt) error {
				if !candidate.sameRequest(got) || !s.qualifiedSnajpagentWholeForkWriter(ctx, app) {
					return sessionlaunch.ErrHeld
				}
				if err := s.checkSnajpagentWholeForkGoalPolicy(ctx, got); err != nil {
					return err
				}
				return capture.cohort.recheck(ctx, lead, op, s.config.SnajpagentNew.HostHelper, capture.check)
			}
			receipt, _, err = s.acceptSnajpagentReceiptLockedPolicy(ctx, transition, candidate, nil, policy)
			config = selected
			return wholeForkHold("receipt-admission", err)
		})
	})
	return receipt, config, wholeForkHold("source-scope", err)
}

func (s *Server) withSnajpagentWholeForkSource(ctx context.Context, r *http.Request, grant *snajpagentHistoryGrant,
	transition *os.File, source *session.RuntimeLock,
	operation func(*snajpagentHistoryLead, *SnajpagentTeamScope, func(context.Context) error) error,
) (err error) {
	scope := grant.audience.receipt
	lead, err := s.openProtectedHistoryLeadLocked(ctx, scope, source, func(ctx context.Context) error {
		return s.checkSnajpagentHistoryAuthority(ctx, transition, false)
	})
	if err != nil {
		return err
	}
	defer lead.release()
	check := func(ctx context.Context) error {
		runtime := s.snajpagentHistoryIssuer()
		if runtime == nil || ctx.Err() != nil || grant.ctx.Err() != nil || lead.audience != grant.audience {
			return sessionlaunch.ErrHeld
		}
		runtime.publication.RLock()
		current := runtime.grants[scope] == grant
		runtime.publication.RUnlock()
		if !current || s.checkSnajpagentTeamOperator(ctx, r) != nil || !s.wholeForkSourceEligible(ctx, lead) {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return err
	}
	op, err := OpenSnajpagentTeamScopeBorrowed(ctx, s.snajpagentTeamRequestConfig(r, scope.Slug), transition, source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, op.Close(ctx)) }()
	return operation(lead, op, check)
}

func (capture snajpagentForkCapture) recheckLocal(ctx context.Context) error {
	if err := capture.check(ctx); err != nil {
		return err
	}
	for _, seat := range capture.cohort.seats {
		if err := seat.pin.RecheckFiles(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Server) continueSnajpagentWholeFork(ctx context.Context, r *http.Request, grant *snajpagentHistoryGrant,
	receipt snajpagentCreationReceipt, config providerconfig.Config,
) error {
	fork := receipt.Request.WholeFork
	run := s.snajpagentWebRuntime()
	provision := &snajpagentProvisionGrant{}
	run.AppStorePath, run.Provider, run.provision = fork.DestinationApp, config, provision
	var sourceCheck, sourceHostCheck func(context.Context) error
	if receipt.Request.Team != nil {
		run.wholeTeamForkHostCheck = &sessionlaunch.WholeTeamForkHostAdmission{
			CheckSource: func(ctx context.Context) error {
				if sourceHostCheck == nil {
					return sessionlaunch.ErrHeld
				}
				return sourceHostCheck(ctx)
			},
			StartAdmitted: func() {
				// The host runner is next. Readiness and every later effect
				// use the exact destination, including after a lost reply.
				sourceCheck, sourceHostCheck = nil, nil
			},
		}
	}
	run.managedPolicy = func(ctx context.Context, got snajpagentCreationReceipt) error {
		if !got.sameRequest(receipt) || s.checkSnajpagentTeamOperator(ctx, r) != nil ||
			!s.qualifiedSnajpagentWholeForkWriter(ctx, fork.DestinationApp) ||
			!qualifiedSnajpagentWholeForkMode(fork.DestinationApp, got.Snajpagent) {
			return sessionlaunch.ErrHeld
		}
		if sourceCheck != nil {
			if err := s.checkSnajpagentWholeForkGoalPolicy(ctx, got); err != nil {
				return err
			}
			return sourceCheck(ctx)
		}
		return nil
	}
	run.withDestinationLocks = func(ctx context.Context, transition *os.File, got snajpagentCreationReceipt,
		operation func(*session.RuntimeLock, *session.RuntimeLock) error,
	) error {
		return s.withSnajpagentWholeForkLaunchLocks(ctx, transition, got, run, operation, func(creation, source, destination *session.RuntimeLock) error {
			return s.withSnajpagentWholeForkSource(ctx, r, grant, transition, source, func(lead *snajpagentHistoryLead, op *SnajpagentTeamScope, check func(context.Context) error) error {
				capture, close, err := s.captureSnajpagentForkSnapshots(ctx, grant, lead, op, check)
				if err != nil {
					return err
				}
				defer close()
				if !sameSnajpagentWholeForkCapture(fork, lead, op, capture) {
					return wholeForkHold("source-changed", sessionlaunch.ErrHeld)
				}
				current, raw, err := s.readSnajpagentCreationReceipt(got.Request.Slug)
				if err != nil || !current.sameRequest(got) {
					return sessionlaunch.ErrHeld
				}
				sourceCheck = func(ctx context.Context) error {
					return capture.cohort.recheck(ctx, lead, op, s.config.SnajpagentNew.HostHelper, capture.check)
				}
				if receipt.Request.Team != nil {
					sourceHostCheck, sourceCheck = sourceCheck, capture.recheckLocal
				}
				// Bind the request-local grant only while both the destination
				// locks and the exact source proof are held.
				provision.server, provision.receiptSHA = s, planDigest(string(raw))
				defer func() {
					provision.server, provision.receiptSHA = nil, ""
					sourceCheck, sourceHostCheck = nil, nil
				}()
				return operation(creation, destination)
			})
		})
	}
	if receipt.Request.Team == nil || !snajpagentNewTeamLeadTracked(receipt) {
		progress, err := s.runTrackedSnajpagentNew(ctx, receipt, run)
		if err != nil || progress.Phase != sessionlaunch.Ready || !snajpagentNewTeamLeadTracked(receipt) {
			return wholeForkHold("lead-continuation", errors.Join(err, sessionlaunch.ErrHeld))
		}
	}
	if receipt.Request.Team != nil {
		if err := run.managedPolicy(ctx, receipt); err != nil {
			return err
		}
		return wholeForkHold("team-continuation", s.continueSnajpagentNewTeam(ctx, receipt))
	}
	return nil
}

func (s *Server) withSnajpagentWholeForkLaunchLocks(ctx context.Context, transition *os.File, receipt snajpagentCreationReceipt,
	run snajpagentNewRuntime, operation func(*session.RuntimeLock, *session.RuntimeLock) error,
	withSource func(*session.RuntimeLock, *session.RuntimeLock, *session.RuntimeLock) error,
) error {
	err := s.withSnajpagentDestinationLocks(ctx, transition, receipt, operation)
	if !errors.Is(err, errSnajpagentWholeForkSourceRequired) {
		return err
	}
	fork := receipt.Request.WholeFork
	app, release, err := s.lockFreshSnajpagentWriter(ctx, preparationInput{}, run, s.config.PackageRoot)
	if release != nil {
		defer release()
	}
	if err != nil || app != fork.DestinationApp {
		return sessionlaunch.ErrHeld
	}
	return s.withSnajpagentForkRuntimeLocks(ctx, fork.SourceSlug, receipt.Request.Slug, func(creation, source, destination *session.RuntimeLock) error {
		if err := s.requireSnajpagentCreationAdmission(ctx, transition, receipt); err != nil {
			_ = source.Close()
			return err
		}
		// A concurrent retry may have advanced the destination between
		// the two lock scopes. Reconcile it before opening the source.
		if err := operation(creation, destination); !errors.Is(err, errSnajpagentWholeForkSourceRequired) {
			_ = source.Close()
			return err
		}
		if err := s.checkSnajpagentWholeForkPermission(ctx, app); err != nil {
			_ = source.Close()
			return err
		}
		return withSource(creation, source, destination)
	})
}

func sameSnajpagentWholeForkCapture(fork *snajpagentWholeForkRequest, lead *snajpagentHistoryLead, op *SnajpagentTeamScope, capture snajpagentForkCapture) bool {
	if fork.SourceReceiptID != lead.receipt.ReceiptID || fork.SourceReceiptSHA256 != lead.audience.receiptSHA256 ||
		fork.SourceBindingSHA256 != inputdelivery.Digest(lead.binding) || fork.SourceApp != lead.custody.Spec.Descriptor.AppStorePath ||
		fork.SourceDeletionHistorySHA256 != lead.audience.deletionEpoch || len(fork.Roles) != len(capture.cohort.seats) ||
		(op.Roster == nil) != (fork.SourceRosterSHA256 == "") || op.Roster != nil && inputdelivery.Digest(*op.Roster) != fork.SourceRosterSHA256 {
		return false
	}
	for _, seat := range capture.cohort.seats {
		role := fork.role(seat.ref.Member)
		worker := seat.member.WorkerRef
		if seat.ref.Member == "lead" {
			worker = lead.custody.Worker
			if role == nil || role.Seed.Goals != capture.goals || role.Seed.GoalSetRevision != capture.goalRev {
				return false
			}
		}
		if role == nil || role.SourceOwner != seat.owner || role.SourceIncarnation != seat.ref.Incarnation ||
			role.SourceWorkerSHA256 != inputdelivery.Digest(worker) || role.SourceSettingsSHA256 != inputdelivery.Digest(seat.state) ||
			!reflect.DeepEqual(role.Seed.Rows, capture.rows[seat.ref.Member]) {
			return false
		}
	}
	return true
}
