package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/aither64/codex-web/codex"
	"github.com/aither64/dev-workspace/portal/internal/maintenance"
	"github.com/aither64/dev-workspace/portal/internal/monitoroperation"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"os"
	"sort"
	"time"
)

type maintenanceTurnClient interface {
	ActiveTurnID(context.Context, string) (string, error)
	Request(context.Context, string, any, any) error
}

// thread/list's ancestor filter identifies native children. Retained participants
// and independent monitor threads always win over ancestry; they are not disposable.
func maintenanceChildren(ctx context.Context, c maintenanceTurnClient, actors map[string]maintenance.Participant, utilities map[string]bool, checkpoints ...func() error) ([]maintenance.Child, error) {
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, checkpoint := range checkpoints {
			if err := checkpoint(); err != nil {
				return err
			}
		}
		return nil
	}
	// An original is an ownership-discovery anchor, never a replacement effect
	// target. Both anchors retain the same current actor as the saved child owner.
	anchors := map[string]string{}
	for current, actor := range actors {
		if err := check(); err != nil {
			return nil, err
		}
		ids := []string{current}
		if actor.Binding != nil {
			ids = append(ids, actor.Binding.Current.Key.OriginalThreadID)
		}
		for _, id := range ids {
			if owner := anchors[id]; owner != "" && owner != current {
				return nil, errors.New("ambiguous native child ownership")
			}
			anchors[id] = current
		}
	}
	parents := make([]string, 0, len(anchors))
	for parent := range anchors {
		parents = append(parents, parent)
	}
	sort.Strings(parents)
	children := map[string]string{}
	for _, parent := range parents {
		if err := check(); err != nil {
			return nil, err
		}
		owner := anchors[parent]
		cursor := ""
		seen := map[string]bool{}
		for {
			params := map[string]any{"ancestorThreadId": parent, "archived": false, "modelProviders": []string{}, "limit": 100}
			if cursor != "" {
				params["cursor"] = cursor
			}
			var page struct {
				Data *[]struct {
					ID string `json:"id"`
				} `json:"data"`
				NextCursor *string `json:"nextCursor"`
			}
			if err := c.Request(ctx, "thread/list", params, &page); err != nil {
				return nil, err
			}
			if page.Data == nil {
				return nil, errors.New("native child inventory unavailable")
			}
			for _, child := range *page.Data {
				if err := check(); err != nil {
					return nil, err
				}
				if child.ID == "" || child.ID == parent {
					return nil, errors.New("invalid native child identity")
				}
				if _, known := anchors[child.ID]; known {
					continue
				}
				if utilities[child.ID] {
					continue
				}
				if prior := children[child.ID]; prior != "" && prior != owner {
					return nil, errors.New("ambiguous native child ownership")
				}
				children[child.ID] = owner
				if len(children) > 4096 {
					return nil, errors.New("native child inventory exceeds bound")
				}
			}
			if page.NextCursor == nil {
				break
			}
			if *page.NextCursor == "" || seen[*page.NextCursor] {
				return nil, errors.New("native child cursor repeated")
			}
			cursor = *page.NextCursor
			seen[cursor] = true
		}
	}
	ids := []string{}
	for thread := range children {
		ids = append(ids, thread)
	}
	sort.Strings(ids)
	out := []maintenance.Child{}
	for _, thread := range ids {
		if err := check(); err != nil {
			return nil, err
		}
		out = append(out, maintenance.Child{Parent: children[thread], Thread: thread})
	}
	return out, nil
}

// An interrupt racing natural completion is harmless only when a new ordinary
// read proves there is no active turn. Other RPC failures retain recovery.
func maintenanceInterrupt(ctx context.Context, c maintenanceTurnClient, thread string) error {
	turn, err := c.ActiveTurnID(ctx, thread)
	if err != nil || turn == "" {
		return err
	}
	if err = c.Request(ctx, "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn}, nil); err != nil {
		if ctx.Err() != nil {
			return err
		}
		active, readErr := c.ActiveTurnID(ctx, thread)
		if ctx.Err() == nil && readErr == nil && active == "" {
			return nil
		}
		return err
	}
	return nil
}

var errMaintenancePauseCancelled = errors.New("maintenance pause cancelled")
var errMaintenanceGraceExpired = errors.New("maintenance grace expired")

// Store updates replace the journal atomically. Keep the validated cancellation
// bit while that exact file remains current instead of decoding the entire
// child inventory before and after every native request.
type maintenancePauseState struct {
	file      os.FileInfo
	cancelled bool
}

func (m maintenanceControl) pauseLimits() (time.Duration, time.Duration) {
	call, recovery := m.pauseCallTimeout, m.pauseRecoveryTimeout
	if call <= 0 {
		call = 5 * time.Second
	}
	if recovery <= 0 {
		recovery = 30 * time.Second
	}
	return call, recovery
}
func (m maintenanceControl) checkPause(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.pauseState != nil {
		before, err := os.Stat(m.store.Path(id))
		if err != nil {
			return err
		}
		if saved := m.pauseState.file; saved != nil && os.SameFile(saved, before) && saved.Mode() == before.Mode() && saved.Size() == before.Size() && saved.ModTime() == before.ModTime() {
			if m.pauseState.cancelled {
				return errMaintenancePauseCancelled
			}
			return nil
		}
		o, err := m.store.Load(id)
		if err != nil {
			return err
		}
		after, err := os.Stat(m.store.Path(id))
		if err != nil {
			return err
		}
		if os.SameFile(before, after) && before.Mode() == after.Mode() && before.Size() == after.Size() && before.ModTime() == after.ModTime() {
			m.pauseState.file, m.pauseState.cancelled = after, o.CancelRequested
		} else {
			m.pauseState.file = nil
			return m.checkPause(ctx, id)
		}
		if o.CancelRequested {
			return errMaintenancePauseCancelled
		}
		return nil
	}
	o, err := m.store.Load(id)
	if err != nil {
		return err
	}
	if o.CancelRequested {
		return errMaintenancePauseCancelled
	}
	return nil
}

// A single context covers a complete logical client operation, including its
// nested reconciliation/pages/race recheck. A nonzero verification allowance
// never renews; interruption uses only the per-call and caller bounds.
func (m maintenanceControl) pauseNative(ctx context.Context, id string, grace, allowance time.Time, run func(context.Context) error) error {
	if err := m.checkPause(ctx, id); err != nil {
		return err
	}
	now := time.Now()
	call, _ := m.pauseLimits()
	deadline := now.Add(call)
	graceBound := !grace.IsZero() && now.Before(grace) && !deadline.Before(grace)
	if graceBound {
		deadline = grace
	}
	if !allowance.IsZero() && allowance.Before(deadline) {
		deadline = allowance
		graceBound = false
	}
	if !now.Before(deadline) {
		return &maintenance.ProofError{Reason: "pause-interrupt-timeout"}
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	err := run(bounded)
	cause := bounded.Err()
	cancel()
	if parentErr := ctx.Err(); parentErr != nil {
		return errors.Join(err, parentErr)
	}
	if cancelErr := m.checkPause(ctx, id); cancelErr != nil {
		return errors.Join(err, cancelErr)
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		if graceBound && (err == nil || errors.Is(err, context.DeadlineExceeded)) {
			return errors.Join(err, errMaintenanceGraceExpired)
		}
		reason := "pause-native-timeout"
		if grace.IsZero() || !now.Before(grace) {
			reason = "pause-interrupt-timeout"
		}
		return errors.Join(err, cause, &maintenance.ProofError{Reason: reason})
	}
	return err
}

// Only local result bookkeeping may detach from caller cancellation. In
// particular, an uncertain SDK submission keeps its original durable identity.
func (m maintenanceControl) saveMaintenanceResult(ctx context.Context, id string, change func(*maintenance.Operation) error) error {
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	call, _ := m.pauseLimits()
	bounded, cancel := context.WithTimeout(ctx, call)
	defer cancel()
	_, err := m.update(bounded, id, 0, change)
	return err
}
func (m maintenanceControl) pause(ctx context.Context, id string) (result maintenance.Response, err error) {
	m.pauseState = &maintenancePauseState{}
	defer func() {
		if ctx.Err() == nil && errors.Is(err, errMaintenancePauseCancelled) {
			result = maintenance.Response{Schema: 1, Status: "cancelled"}
			err = nil
		}
	}()
	o, err := m.store.Load(id)
	if err != nil {
		return result, err
	}
	if err = m.checkPause(ctx, id); err != nil {
		return result, err
	}
	if o.CutoverIntent || o.Phase == "draining-writers" {
		return maintenance.Response{Schema: 1, Status: "paused"}, nil
	}
	if o.PauseDeadline.IsZero() {
		var prepared struct {
			PauseTimeout int `json:"pauseTimeout"`
		}
		if err = json.Unmarshal(o.Preparation, &prepared); err != nil || prepared.PauseTimeout <= 0 {
			return result, errors.New("invalid prepared pause timeout")
		}
		o, err = m.update(ctx, id, 0, func(current *maintenance.Operation) error {
			if current.CancelRequested {
				return errMaintenancePauseCancelled
			}
			if current.PauseDeadline.IsZero() {
				current.PauseDeadline = time.Now().UTC().Add(time.Duration(prepared.PauseTimeout) * time.Second)
			}
			current.Phase = "pausing"
			return nil
		})
		if err != nil {
			return result, err
		}
	}
	_, recovery := m.pauseLimits()
	var quiescenceDeadline time.Time
	for {
		if err = m.checkPause(ctx, id); err != nil {
			return result, err
		}
		o, err = m.store.Load(id)
		if err != nil {
			return result, err
		}
		inGrace := time.Now().Before(o.PauseDeadline)
		interruptPass := !inGrace && quiescenceDeadline.IsZero()
		allowance := quiescenceDeadline
		passCtx, cancel := context.WithCancel(ctx)
		if inGrace {
			cancel()
			passCtx, cancel = context.WithDeadline(ctx, o.PauseDeadline)
		}
		// Busy participants get the saved grace without repeatedly scanning the
		// workspace. After grace, each interrupt has its own native-call bound;
		// earlier participants or ownership discovery cannot consume its budget.
		settled, passErr := m.pauseParticipants(passCtx, id, o, allowance, interruptPass)
		if passErr == nil && (settled || !inGrace) {
			settled, passErr = m.pauseServices(passCtx, id, o, allowance, settled, interruptPass)
		}
		cancel()
		var refusal *maintenance.ProofError
		if (errors.Is(passErr, errMaintenanceGraceExpired) || inGrace && errors.Is(passErr, context.DeadlineExceeded)) && !errors.As(passErr, &refusal) && ctx.Err() == nil {
			continue
		}
		if passErr != nil {
			return result, passErr
		}
		if err = m.checkPause(ctx, id); err != nil {
			return result, err
		}
		if interruptPass {
			// Interrupt acceptance is not quiescence. Only after every verified
			// remaining turn got its opportunity do passive checks share a bound.
			quiescenceDeadline = time.Now().Add(recovery)
			continue
		}
		if inGrace && !time.Now().Before(o.PauseDeadline) {
			continue
		}
		if settled {
			if !allowance.IsZero() && !time.Now().Before(allowance) {
				return result, &maintenance.ProofError{Reason: "pause-interrupt-timeout"}
			}
			bounded, cancel := context.WithCancel(ctx)
			if !allowance.IsZero() {
				cancel()
				bounded, cancel = context.WithDeadline(ctx, allowance)
			}
			_, err = m.update(bounded, id, 0, func(current *maintenance.Operation) error {
				if err := bounded.Err(); err != nil {
					return err
				}
				if current.CancelRequested {
					return errMaintenancePauseCancelled
				}
				current.Phase = "draining-writers"
				return nil
			})
			cancel()
			if err != nil {
				return result, err
			}
			return maintenance.Response{Schema: 1, Status: "paused"}, nil
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Verification scans share one absolute allowance. Interruption scans have no
// aggregate time budget, but still check caller cancellation between units.
// These checks cannot preempt a single filesystem read or JSON decode.
func (m maintenanceControl) checkPauseProgress(ctx context.Context, id string, allowance time.Time) error {
	if err := m.checkPause(ctx, id); err != nil {
		return err
	}
	if !allowance.IsZero() && !time.Now().Before(allowance) {
		return &maintenance.ProofError{Reason: "pause-interrupt-timeout"}
	}
	return nil
}

func (m maintenanceControl) pausePass(ctx context.Context, id string, o maintenance.Operation, allowance time.Time) (bool, error) {
	settled, err := m.pauseParticipants(ctx, id, o, allowance, true)
	if err != nil {
		return false, err
	}
	return m.pauseServices(ctx, id, o, allowance, settled, true)
}

func (m maintenanceControl) pauseParticipants(ctx context.Context, id string, o maintenance.Operation, allowance time.Time, interrupt bool) (bool, error) {
	settled := true
	for i, p := range o.Participants {
		if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
			return false, err
		}
		if err := m.identity(ctx, o, p); err != nil {
			return false, err
		}
		c := m.client(o, p)
		var active string
		err := func() error {
			if err := m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error { var e error; active, e = c.ActiveTurnID(call, p.Thread); return e }); err != nil {
				return err
			}
			if p.NoticeDisposition == "prepared" || p.NoticeDisposition == "unknown" {
				if active == p.SourceTurn && time.Now().Before(o.PauseDeadline) {
					attempted := false
					sendErr := m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error {
						if !time.Now().Before(o.PauseDeadline) {
							return errMaintenanceGraceExpired
						}
						attempted = true
						_, e := c.ConditionalSteer(call, p.Thread, p.Cwd, p.SourceTurn, p.NoticeText, p.NoticeID, p.NoticeAction)
						return e
					})
					if !attempted {
						return sendErr
					}
					disposition := "accepted"
					var unsent *codex.MessageNotSentError
					knownUnsent := errors.As(sendErr, &unsent)
					if sendErr != nil {
						disposition = "unknown"
						if knownUnsent {
							disposition = "refused"
						}
					}
					if err := m.saveMaintenanceResult(ctx, id, func(current *maintenance.Operation) error {
						current.Participants[i].NoticeDisposition = disposition
						return nil
					}); err != nil {
						return err
					}
					if sendErr != nil {
						if errors.Is(sendErr, errMaintenancePauseCancelled) || ctx.Err() != nil {
							return sendErr
						}
						if !knownUnsent {
							return errors.Join(&maintenance.ProofError{Reason: "notice-outcome-unknown"}, sendErr)
						}
						if errors.Is(sendErr, errMaintenanceGraceExpired) || errors.Is(sendErr, context.DeadlineExceeded) {
							return sendErr
						}
					}
				} else {
					if p.NoticeDisposition == "prepared" {
						if err := m.saveMaintenanceResult(ctx, id, func(current *maintenance.Operation) error {
							current.Participants[i].NoticeDisposition = "skipped"
							return nil
						}); err != nil {
							return err
						}
					}
					if err := m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error { return m.retireNotice(call, ctx, id, i, p, c) }); err != nil {
						return err
					}
				}
			}
			if interrupt && active != "" && !time.Now().Before(o.PauseDeadline) {
				if err := m.pauseNative(ctx, id, time.Time{}, allowance, func(call context.Context) error { return maintenanceInterrupt(call, c, p.Thread) }); err != nil {
					return err
				}
			}
			return nil
		}()
		c.Close()
		if err != nil {
			return false, err
		}
		if active != "" {
			settled = false
		}
	}
	return settled, nil
}

// Read the validated native-monitor list once for this service pass. The final
// stop-admission proof still owns receipts, observers and native quiescence;
// this local projection only keeps utility threads out of child interruption.
func maintenancePauseUtilities(ctx context.Context, summaries []session.Summary, socket string, list func(context.Context, string) ([]monitoroperation.Operation, error)) (map[string]bool, error) {
	roots := map[string]string{}
	for _, summary := range summaries {
		if !summary.Archived && summary.Codex.ThreadID != "" && summary.Codex.SocketPath == socket {
			roots[summary.Slug] = summary.Codex.ThreadID
		}
	}
	operations, err := list(ctx, "")
	if err != nil {
		return nil, err
	}
	utilities := map[string]bool{}
	projects := map[string]map[string]bool{}
	for _, op := range operations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		root, retained := roots[op.Owner.Slug]
		if !retained || op.Disposition == "archived" {
			continue
		}
		if op.Owner.RootThreadID != root {
			return nil, errors.New("monitor inventory has a different retained owner")
		}
		if op.Launch.ThreadID == "" {
			continue
		}
		if projects[op.Owner.Slug] == nil {
			projects[op.Owner.Slug] = map[string]bool{}
		}
		if utilities[op.Launch.ThreadID] || projects[op.Owner.Slug][op.Launch.ProjectID] {
			return nil, errors.New("monitor inventory has ambiguous native identities")
		}
		utilities[op.Launch.ThreadID] = true
		projects[op.Owner.Slug][op.Launch.ProjectID] = true
	}
	return utilities, nil
}

func (m maintenanceControl) pauseServices(ctx context.Context, id string, o maintenance.Operation, allowance time.Time, settled, interrupt bool) (bool, error) {
	for _, s := range o.Services {
		if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
			return false, err
		}
		c := m.client(o, maintenance.Participant{Workspace: s.Workspace})
		actors := map[string]maintenance.Participant{}
		for _, p := range o.Participants {
			if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
				c.Close()
				return false, err
			}
			if p.Workspace == s.Workspace {
				actors[p.Thread] = p
			}
		}
		// Retained independent members remain protected even when they were idle
		// at capture. Ancestry never turns one into an interruptible native child.
		protected := map[string]bool{}
		summaries, listErr := session.List(s.Workspace)
		if listErr != nil {
			c.Close()
			return false, listErr
		}
		rosters, storeErr := teamruntime.NewStore(m.store.Root, s.Workspace)
		if storeErr != nil {
			c.Close()
			return false, storeErr
		}
		utilityStore, storeErr := monitoroperation.NewStore(m.store.Root, s.Workspace)
		if storeErr != nil {
			c.Close()
			return false, storeErr
		}
		var utilities map[string]bool
		if err := m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error {
			var err error
			utilities, err = maintenancePauseUtilities(call, summaries, s.Socket, utilityStore.List)
			return err
		}); err != nil {
			c.Close()
			return false, err
		}
		for thread := range utilities {
			protected[thread] = true
		}
		for _, summary := range summaries {
			if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
				c.Close()
				return false, err
			}
			if summary.Archived || summary.Codex.ThreadID == "" || summary.Codex.SocketPath != s.Socket {
				continue
			}
			inc, identityErr := trackingIncarnation(s.Workspace, summary.Slug)
			if identityErr != nil {
				c.Close()
				return false, identityErr
			}
			base := maintenance.Participant{Workspace: s.Workspace, Slug: summary.Slug, Root: summary.Codex.ThreadID, Thread: summary.Codex.ThreadID, Incarnation: inc, SocketEpoch: s.SocketEpoch}
			lead, identityErr := m.captureParticipant(base, s)
			if identityErr != nil {
				c.Close()
				return false, identityErr
			}
			if utilities[lead.Thread] || utilities[base.Thread] {
				c.Close()
				return false, errors.New("ambiguous native utility ownership")
			}
			if _, captured := actors[lead.Thread]; !captured {
				actors[lead.Thread] = lead
			}
			protected[lead.Thread] = true
			protected[base.Thread] = true
			roster, rosterErr := rosters.Load(summary.Slug, summary.Codex.ThreadID)
			if rosterErr != nil && !errors.Is(rosterErr, os.ErrNotExist) {
				c.Close()
				return false, rosterErr
			}
			if roster != nil {
				for _, member := range roster.Members {
					if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
						c.Close()
						return false, err
					}
					if member.State != "ready" || member.RetireIntent != "" || member.RemovedAt != nil {
						continue
					}
					actor := base
					actor.Member, actor.Thread = member.Address, member.Thread
					current, identityErr := m.captureParticipant(actor, s)
					if identityErr != nil {
						c.Close()
						return false, identityErr
					}
					if utilities[current.Thread] || utilities[member.Thread] {
						c.Close()
						return false, errors.New("ambiguous native utility ownership")
					}
					if _, captured := actors[current.Thread]; !captured {
						actors[current.Thread] = current
					}
					protected[current.Thread] = true
					protected[member.Thread] = true
				}
			}
		}

		// Saved ancestry already proves ownership, but only a complete fresh
		// loaded set and current independent-thread protection permit an effect.
		// Interrupt these known children before potentially expensive discovery.
		known := map[string]string{}
		for _, child := range o.Children {
			if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
				c.Close()
				return false, err
			}
			if child.Workspace == s.Workspace && !protected[child.Thread] {
				known[child.Thread] = child.Parent
			}
		}
		var loaded []string
		var err error
		observeChild := func(thread, parent string) error {
			owner, owned := actors[parent]
			if !owned {
				return &maintenance.ProofError{Reason: "unowned-loaded-writer"}
			}
			if err := m.identity(ctx, o, owner); err != nil {
				return err
			}
			var active string
			if err := m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error { var e error; active, e = c.ActiveTurnID(call, thread); return e }); err != nil {
				return err
			}
			if interrupt && active != "" && !time.Now().Before(o.PauseDeadline) {
				if err := m.pauseNative(ctx, id, time.Time{}, allowance, func(call context.Context) error {
					if err := m.identity(call, o, owner); err != nil {
						return err
					}
					return maintenanceInterrupt(call, c, thread)
				}); err != nil {
					return err
				}
			}
			if active != "" {
				settled = false
			}
			return nil
		}
		observed := map[string]bool{}
		if interrupt && !time.Now().Before(o.PauseDeadline) && len(known) > 0 {
			err = m.pauseNative(ctx, id, time.Time{}, allowance, func(call context.Context) error {
				var e error
				loaded, e = c.LoadedThreadIDs(call)
				return e
			})
			if err != nil {
				c.Close()
				return false, err
			}

			for _, thread := range loaded {
				if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
					c.Close()
					return false, err
				}
				if protected[thread] || known[thread] == "" {
					continue
				}
				if err := observeChild(thread, known[thread]); err != nil {
					c.Close()
					return false, err
				}
				observed[thread] = true
			}
		}

		var children []maintenance.Child
		err = m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error {
			var e error
			children, e = maintenanceChildren(call, c, actors, protected, func() error { return m.checkPauseProgress(call, id, allowance) })
			return e
		})
		if err != nil {
			c.Close()
			return false, err
		}
		for _, child := range children {
			if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
				c.Close()
				return false, err
			}
			if parent := known[child.Thread]; parent != "" && parent != child.Parent {
				c.Close()
				return false, errors.New("ambiguous native child ownership")
			}
			known[child.Thread] = child.Parent
		}
		// Read the complete loaded set after discovery to include late children.
		err = m.pauseNative(ctx, id, o.PauseDeadline, allowance, func(call context.Context) error {
			var e error
			loaded, e = c.LoadedThreadIDs(call)
			return e
		})
		if err != nil {
			c.Close()
			return false, err
		}
		for _, thread := range loaded {
			if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
				c.Close()
				return false, err
			}
			if protected[thread] || observed[thread] {
				continue
			}
			if err := observeChild(thread, known[thread]); err != nil {
				c.Close()
				return false, err
			}
		}
		c.Close()
	}
	if err := m.checkPauseProgress(ctx, id, allowance); err != nil {
		return false, err
	}
	return settled, nil
}
