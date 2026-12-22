//go:build linux

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/communication"
	"github.com/aither64/dev-workspace/portal/internal/session"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	"github.com/aither64/dev-workspace/portal/internal/teamruntime"
	"golang.org/x/sys/unix"
)

type snajpagentContactOwner struct {
	lead    supervisor.ContactLead
	custody sessionlaunch.LeadCustody
	host    *hostcontroller.Controller
	fresh   hostcontroller.HostObservation
}

func (o snajpagentContactOwner) request(ctx context.Context, binding supervisor.ContactBinding, operation string, fds ...int) (supervisor.ContactReply, error) {
	return o.host.ExchangeContact(ctx, o.fresh, o.custody.Supervisor, o.custody.Spec.WorkspaceUID,
		supervisor.ContactRequest{Version: 1, Operation: operation, Lead: o.lead, Binding: binding}, fds...)
}

func (o snajpagentContactOwner) exchange(ctx context.Context, binding supervisor.ContactBinding, operation, outcome string, fds ...int) (bool, error) {
	reply, err := o.request(ctx, binding, operation, fds...)
	if err != nil {
		return false, err
	}
	if reply.Outcome == "pending" && operation == supervisor.ContactProbe {
		return false, nil
	}
	if reply.Outcome != outcome {
		return false, fmt.Errorf("%w: native contact %s", teamruntime.ErrSnajpagentTeamHeld, operation)
	}
	return true, nil
}

func (s *Server) checkSnajpagentCommunicationCandidate(ctx context.Context, endpoint communication.EndpointRecord) error {
	op, err := (snajpagentCommunication{s}).open(ctx, endpoint, false)
	if err != nil {
		return err
	}
	return errors.Join(s.checkSnajpagentContactEndpoint(ctx, op), op.Close(ctx))
}

func (s *Server) checkSnajpagentContactEndpoint(ctx context.Context, op *SnajpagentTeamScope) error {
	host, err := hostcontroller.New(op.config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
	if err != nil {
		return err
	}
	fresh, _, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
	if err != nil {
		return err
	}
	capable, err := snajpagentContactCapability(ctx, op.Custody, fresh.ControlGroup)
	if err != nil || !capable {
		return errors.Join(err, communication.ErrSnajpagentNativeContact)
	}
	owner := snajpagentContactOwner{snajpagentContactLead(op), op.Custody, host, fresh}
	_, err = owner.exchange(ctx, supervisor.ContactBinding{}, supervisor.ContactIdentify, "capable")
	return errors.Join(err, op.Check(ctx))
}

type snajpagentContactSupport struct {
	worker     supervisor.WorkerRequest
	advertised bool
	err        error
}

func updateQualifiedSnajpagentContact(support [2]snajpagentContactSupport, revoke bool, exchange func() error) error {
	var capable int
	for _, owner := range support {
		if owner.err != nil {
			return owner.err
		}
		v2 := owner.worker.IRCControl && owner.worker.HostContextSHA256 != ""
		if owner.advertised != v2 {
			return communication.ErrSnajpagentNativeContact
		}
		if owner.advertised {
			capable++
		}
	}
	if capable == len(support) {
		return exchange()
	}
	if revoke && capable == 0 {
		return nil
	}
	// The capable supervisor can still hold this grant's previous transfer.
	return communication.ErrSnajpagentNativeContact
}

func (s *Server) updateSnajpagentContact(ctx context.Context, transition *os.File, held map[string]*session.RuntimeLock,
	grant communication.PiGrantRecord, revoke bool,
) (result error) {
	if grant.A.Snajpagent == nil || grant.B.Snajpagent == nil || (grant.RevokedAt != nil) != revoke {
		return communication.ErrSnajpagentNativeContact
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	endpoints := [2]communication.EndpointRecord{grant.A, grant.B}
	if endpoints[0].Slug() > endpoints[1].Slug() {
		endpoints[0], endpoints[1] = endpoints[1], endpoints[0]
	}
	var owners [2]snajpagentContactOwner
	binding := supervisor.ContactBinding{Grant: grant.ID}
	var support [2]snajpagentContactSupport
	for side, e := range endpoints {
		config := s.snajpagentTeamConfig(e.Slug())
		op, err := OpenSnajpagentTeamScopeBorrowed(ctx, config, transition, held[e.Slug()])
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, op.Close(context.WithoutCancel(ctx))) }()
		if err := verifySnajpagentCommunicationEndpoint(ctx, e, op); err != nil {
			return err
		}
		ref := e.Conversation()
		unlock, err := op.teams.LockConversation(ctx, e.Slug(), ref.Session.Incarnation+"/"+ref.Incarnation)
		if err != nil {
			return err
		}
		defer unlock()
		host, err := hostcontroller.New(config.HostStateRoot, s.config.SnajpagentNew.HostHelper)
		if err != nil {
			return err
		}
		fresh, _, _, err := observeSnajpagentHistoryOwner(ctx, host, op.Custody)
		if err != nil {
			return err
		}
		capable, err := snajpagentContactCapability(ctx, op.Custody, fresh.ControlGroup)
		support[side] = snajpagentContactSupport{op.Custody.Spec.Worker, capable, err}
		binding.Leads[side] = snajpagentContactLead(op)
		owners[side] = snajpagentContactOwner{binding.Leads[side], op.Custody, host, fresh}
	}
	return updateQualifiedSnajpagentContact(support, revoke, func() error {
		return connectSnajpagentContact(ctx, owners, binding, revoke)
	})
}

// The portal only allocates and transfers descriptors. It never reads or
// writes these streams. Once offered, both supervisors retain shutdown handles.
func connectSnajpagentContact(ctx context.Context, owners [2]snajpagentContactOwner, binding supervisor.ContactBinding, revoke bool) (result error) {
	var attempts [2]string
	for side, owner := range owners {
		reply, err := owner.request(ctx, binding, supervisor.ContactDiscover)
		if err != nil || reply.Outcome != "found" && reply.Outcome != "absent" {
			return errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
		}
		attempts[side] = reply.Attempt
	}
	release := func(ctx context.Context, attempts [2]string) error {
		var result error
		for side, owner := range owners {
			if attempts[side] == "" {
				continue
			}
			exact := binding
			exact.Attempt = attempts[side]
			_, err := owner.exchange(ctx, exact, supervisor.ContactRelease, "released")
			result = errors.Join(result, err)
		}
		return result
	}
	if revoke {
		return release(ctx, attempts)
	}
	probe := func() (bool, error) {
		ready := true
		for _, owner := range owners {
			joined, err := owner.exchange(ctx, binding, supervisor.ContactProbe, "ready")
			if err != nil {
				return false, err
			}
			ready = ready && joined
		}
		return ready, nil
	}
	if attempts[0] != "" && attempts[0] == attempts[1] {
		binding.Attempt = attempts[0]
		if ready, err := probe(); err == nil && ready {
			return nil
		}
	}
	// Close stale custody before allocating a fresh route for this explicit
	// operation. A former route never supplies frames to its successor.
	if err := release(ctx, attempts); err != nil {
		return err
	}
	var attempt [16]byte
	if _, err := rand.Read(attempt[:]); err != nil {
		return err
	}
	binding.Attempt = hex.EncodeToString(attempt[:])
	attempts = [2]string{binding.Attempt, binding.Attempt}
	streams := [2][2]int{{-1, -1}, {-1, -1}}
	defer func() {
		for _, pair := range streams {
			for _, fd := range pair {
				if fd >= 0 {
					if result != nil {
						_ = unix.Shutdown(fd, unix.SHUT_RDWR)
					}
					_ = unix.Close(fd)
				}
			}
		}
		if result != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			result = errors.Join(result, release(cleanup, attempts))
		}
	}()
	for role := range streams {
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return err
		}
		streams[role] = fds
	}
	for side, owner := range owners {
		if _, err := owner.exchange(ctx, binding, supervisor.ContactOffer, "offered", streams[0][side], streams[1][side]); err != nil {
			return err
		}
	}
	for _, owner := range owners {
		if _, err := owner.exchange(ctx, binding, supervisor.ContactActivate, "activated"); err != nil {
			return err
		}
	}
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready, err := probe()
		if err != nil || ready {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// The lifecycle owner already holds local exclusion. Cutting either end
// shuts both streams without a peer session lock. The exact local native
// acknowledgment proves settled custody; remote native sees terminal EOF.
func fenceSnajpagentLeadContacts(ctx context.Context, runtime snajpagentHistoryHost, lead sessionlaunch.LeadCustody) (bool, error) {
	if !lead.Spec.Worker.IRCControl {
		return false, nil
	}
	fresh, observation, _, err := observeSnajpagentHistoryOwner(ctx, runtime, lead)
	if err != nil {
		return false, err
	}
	capable, err := snajpagentContactCapability(ctx, lead, fresh.ControlGroup)
	if err != nil || !capable {
		return false, err
	}
	return exchangeSnajpagentContactFence(ctx, runtime, fresh, observation, lead)
}

func exchangeSnajpagentContactFence(ctx context.Context, runtime snajpagentHistoryHost, fresh hostcontroller.HostObservation,
	observation supervisor.Observation, lead sessionlaunch.LeadCustody,
) (bool, error) {
	// The custody reader admits the complete retained binding. Join its
	// ready lead to the original receipt and this exact current owner.
	binding, descriptor := lead.Binding, lead.Spec.Descriptor
	row := session.BackendConversation{Address: "lead", State: "ready",
		Incarnation: lead.Spec.LeadIncarnation, NativeID: lead.Owner.SessionID}
	if binding.Schema != 1 || binding.BackendContract != 1 || binding.Backend != snajpagentNewBackend ||
		binding.State != "ready" || binding.Revision < 3 || binding.CreationReceiptID != lead.Spec.ReceiptID ||
		binding.Workspace != descriptor.Workspace || binding.Slug != descriptor.Slug ||
		binding.SessionIncarnation != descriptor.Incarnation ||
		len(binding.Conversations) == 0 || binding.Conversations[0] != row {
		return false, teamruntime.ErrSnajpagentTeamHeld
	}
	ref := agentbackend.ConversationRef{
		Session: agentbackend.SessionRef{Workspace: descriptor.Workspace, Slug: descriptor.Slug, Incarnation: descriptor.Incarnation},
		Backend: snajpagentNewBackend, Member: row.Address, Incarnation: row.Incarnation, NativeID: row.NativeID,
	}
	exchange, ok := runtime.(interface {
		ExchangeContact(context.Context, hostcontroller.HostObservation, supervisor.Observation, uint32, supervisor.ContactRequest, ...int) (supervisor.ContactReply, error)
	})
	if !ok {
		return false, teamruntime.ErrSnajpagentTeamHeld
	}
	reply, err := exchange.ExchangeContact(ctx, fresh, observation, lead.Spec.WorkspaceUID,
		supervisor.ContactRequest{Version: 1, Operation: supervisor.ContactFence,
			Lead: supervisor.ContactLead{Conversation: ref, Supervisor: observation.WorkerHost(), Owner: lead.Owner}})
	if err != nil || reply.Outcome != "released" {
		return false, errors.Join(err, teamruntime.ErrSnajpagentTeamHeld)
	}
	return true, nil
}
