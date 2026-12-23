//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	contactOfferOp byte = iota + 10
	contactAcceptedOp
	contactActivateOp
	contactActivatedOp
	contactReleaseOp
	contactReleasedOp
	contactProbeOp
	contactReadyOp
	contactPendingOp
)

const maxLeadContacts = 8

// ContactAuthority joins both current lead witnesses to the exact saved grant.
// Admit runs one write with the grant read lock held and returns before a
// native acknowledgment wait. Watch owns independent revocation/loss custody.
type ContactAuthority struct {
	Admit func(context.Context, ContactRequest, func() error) error
	Watch func(context.Context, ContactRequest, func(func() error)) error
}

type contactConnection struct {
	binding       ContactBinding
	writer        *ircWriter
	frame         ircFrame
	issued        bool
	activated     bool
	releaseIssued bool
	pendingReply  ircFrame
	released      bool
	stopWatch     context.CancelFunc
	check         func() error
	mu            sync.Mutex
	streams       []int
}

func (c *contactConnection) fence() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, fd := range c.streams {
		_ = unix.Shutdown(fd, unix.SHUT_RDWR)
	}
	closeContactFDs(c.streams)
	c.streams = nil
}

func (c *contactConnection) withStreams(fn func([]int) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.streams) != 2 {
		return ErrIdentity
	}
	return fn(c.streams)
}

func (c *contactConnection) healthy() error {
	return c.withStreams(func(streams []int) error {
		var fds [2]unix.PollFd
		for i, fd := range streams {
			fds[i] = unix.PollFd{Fd: int32(fd), Events: unix.POLLRDHUP}
		}
		n, err := unix.Poll(fds[:], 0)
		if err != nil || n != 0 {
			return ErrIdentity
		}
		return nil
	})
}

func (c *contactConnection) exchange(ctx context.Context, admit admitIRCEffect, operation, success byte) (byte, error) {
	writer := c.writer
	if writer.channel == nil || writer.hasPendingIRC() {
		return 0, ErrIdentity
	}
	frame := c.frame
	frame[1] = operation
	expected := frame
	expected[1] = success
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	var written, invalidWrite bool
	write := func(fds ...int) error {
		err := writeWriterPacket(ctx, writer.channel, frame[:], fds...)
		written = err == nil
		invalidWrite = err != nil && !ircControlDelayed(err)
		return err
	}
	issue := func() error {
		if operation != contactOfferOp {
			return write()
		}
		return c.withStreams(func(streams []int) error {
			for role, fd := range streams {
				var stat unix.Stat_t
				if err := unix.Fstat(fd, &stat); err != nil {
					return err
				}
				at := 331 + role*16
				binary.LittleEndian.PutUint64(expected[at:at+8], stat.Dev)
				binary.LittleEndian.PutUint64(expected[at+8:at+16], stat.Ino)
			}
			return write(streams...)
		})
	}
	err := issueIRCEffect(ctx, admit, issue)
	if !written {
		if invalidWrite {
			c.fence()
			closeWriterChannels(writer.channel)
		}
		return 0, err
	}
	if operation == contactOfferOp {
		c.issued = true
	}

	// Reserve the original lane before a read. If the operation is held,
	// cleanup owns the exact receipt and any resulting transfer.
	c.pendingReply = expected
	writer.pendingContactRelease = c
	var op byte
	if err == nil {
		op, err = c.readReply(ctx)
	}
	if err != nil {
		c.fence()
		if errors.Is(err, ErrIdentity) || !ircControlDelayed(err) {
			closeWriterChannels(writer.channel)
		}
	}
	if err == nil || !c.issued {
		writer.pendingContactRelease = nil
	}
	return op, err
}

func (c *contactConnection) readReply(ctx context.Context) (byte, error) {
	pending := c.frame
	pending[1] = contactPendingOp
	expected := c.pendingReply[1]
	op, err := readIRCControlReply(ctx, c.writer, c.pendingReply, &pending)
	if op != 0 {
		c.pendingReply = ircFrame{}
		if expected == contactAcceptedOp && op == contactPendingOp {
			c.issued = false // A refused OFFER installed no native transfer.
		}
	}
	return op, err
}

func (c *contactConnection) release(ctx context.Context) error {
	return c.releaseAdmitted(ctx, nil)
}

func (c *contactConnection) releaseAdmitted(ctx context.Context, admit admitIRCEffect) error {
	c.fence()
	if c.released || !c.issued {
		c.stopWatch()
		return nil
	}
	writer := c.writer
	if !writerChannelOpen(writer.channel) || writer.pendingRun != nil || writer.pendingRelease != nil ||
		writer.pendingContactRelease != nil && writer.pendingContactRelease != c {
		return ErrIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	if c.pendingReply[1] != 0 && !c.releaseIssued {
		_, err := c.readReply(ctx)
		if errors.Is(err, ErrIdentity) {
			closeWriterChannels(writer.channel)
		}
		if !c.issued {
			writer.pendingContactRelease = nil
			c.stopWatch()
			return err
		}
		if err != nil {
			return err
		}
	}
	if !c.releaseIssued {
		frame := c.frame
		frame[1] = contactReleaseOp
		if admit != nil {
			err := issueIRCEffect(ctx, admit, func() error {
				c.releaseIssued, writer.pendingContactRelease = true, c
				c.pendingReply = frame
				c.pendingReply[1] = contactReleasedOp
				err := writeRoomEpochPacket(writer.channel, frame, nil)
				if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
					c.releaseIssued, writer.pendingContactRelease, c.pendingReply = false, nil, ircFrame{}
					return ErrIRCRoomRecoveryWait
				}
				return err
			})
			if err != nil {
				return err
			}
		} else if err := writeWriterPacket(ctx, writer.channel, frame[:]); err != nil {
			if !ircControlDelayed(err) {
				closeWriterChannels(writer.channel)
			}
			return err
		}
		c.releaseIssued = true
		writer.pendingContactRelease = c
		frame[1] = contactReleasedOp
		c.pendingReply = frame
	} else if writer.pendingContactRelease != c {
		return ErrIdentity
	}
	op, err := c.readReply(ctx)
	switch {
	case op == contactReleasedOp:
		writer.pendingContactRelease = nil
		c.released = true
		c.stopWatch()
		return err
	case op == contactPendingOp:
		writer.pendingContactRelease = nil
		return ErrIdentity // The native side did not prove closure.
	case errors.Is(err, ErrIdentity):
		closeWriterChannels(writer.channel)
	}
	return err
}

func (s *workerServer) handleContact(ctx context.Context, request ContactRequest, fds []int) ContactReply {
	reply := ContactReply{Request: request, Outcome: "held"}
	if !request.matchesHost(s.scope.Host) || s.team == nil || s.team.Contact.Admit == nil || s.team.Contact.Watch == nil ||
		(request.Operation == ContactOffer && !validContactStreams(fds)) || (request.Operation != ContactOffer && len(fds) != 0) {
		return reply
	}
	generation := s.mutation.Load()
	if generation%2 != 0 || !s.mutation.CompareAndSwap(generation, generation+1) {
		return reply
	}
	defer s.mutation.Add(1)
	lead := s.managedReady.Load()
	writer := s.ircWriters["lead"]
	if lead == nil || lead.receipt.State != WorkerReady || lead.receipt.Owner != request.Lead.Owner ||
		writer == nil || writer.owner != request.Lead.Owner {
		return reply
	}
	if request.Operation == ContactIdentify {
		reply.Outcome = "capable"
		return reply
	}
	if request.Operation == ContactFence {
		// Close every stream before any bounded acknowledgment wait. Settle
		// the exact pending release before map iteration can pick another.
		for _, c := range s.contacts {
			c.fence()
		}
		if pending := writer.pendingContactRelease; pending != nil {
			if pending.release(ctx) != nil {
				return reply
			}
		}
		for grant, c := range s.contacts {
			if err := c.release(ctx); err != nil {
				return reply
			}
			delete(s.contacts, grant)
		}
		reply.Outcome = "released"
		return reply
	}
	grant := request.Binding.Grant
	c := s.contacts[grant]
	if c != nil && c.writer != writer {
		return reply
	}
	if c != nil && c.binding.Leads != request.Binding.Leads {
		old, next := c.binding.Leads, request.Binding.Leads
		if request.Operation != ContactDiscover || old[0].Conversation != next[0].Conversation ||
			old[1].Conversation != next[1].Conversation || c.healthy() == nil {
			return reply
		}
		// The participant lineage is unchanged and the retained stream is
		// already cut. A replacement must settle the old transfer first.
		if c.release(ctx) != nil {
			return reply
		}
		delete(s.contacts, grant)
		c = nil
	}
	if request.Operation == ContactDiscover {
		reply.Outcome = "absent"
		if c != nil {
			reply.Outcome, reply.Attempt = "found", c.binding.Attempt
		}
		return reply
	}
	if c != nil && c.binding != request.Binding {
		return reply
	}
	if request.Operation == ContactRelease {
		if c != nil {
			if err := c.release(ctx); err != nil {
				return reply
			}
			delete(s.contacts, grant)
		}
		reply.Outcome = "released"
		return reply
	}
	if writer.hasPendingIRC() {
		return reply
	}
	admit := func(ctx context.Context, effect func() error) error {
		return s.team.Contact.Admit(ctx, request, func() error {
			if err := c.check(); err != nil {
				return err
			}
			return effect()
		})
	}
	if request.Operation == ContactOffer {
		if c != nil || len(s.contacts) >= maxLeadContacts || writer.transfer == ^uint64(0) {
			return reply
		}
		c = newContactConnection(writer, request, fds)
		if c == nil {
			return reply
		}
		c.check = s.armContact(ctx, request, c)
		if c.check == nil {
			c.fence()
			return reply
		}
		writer.transfer++
		c.frame = ircControlFrame(writer.owner, byte(request.side()), contactOfferOp, writer.transfer, request.Binding.endpoint())
		c.frame[0] = 2
		if s.contacts == nil {
			s.contacts = make(map[string]*contactConnection)
		}
		s.contacts[grant] = c
		response, err := c.exchange(ctx, admit, contactOfferOp, contactAcceptedOp)
		if err != nil || response != contactAcceptedOp {
			c.stopWatch()
			c.fence()
			if !c.issued || response == contactPendingOp {
				delete(s.contacts, grant)
			}
			return reply
		}
		reply.Outcome = "offered"
		return reply
	}
	if c == nil {
		if request.Operation == ContactProbe {
			reply.Outcome = "pending"
		}
		return reply
	}
	if err := c.healthy(); err != nil {
		c.fence()
		return reply
	}
	if request.Operation == ContactActivate {
		if !c.activated {
			response, err := c.exchange(ctx, admit, contactActivateOp, contactActivatedOp)
			if err != nil || response != contactActivatedOp {
				c.fence()
				return reply
			}
			c.activated = true
		}
		reply.Outcome = "activated"
	} else if c.activated {
		switch signal, err := c.exchange(ctx, admit, contactProbeOp, contactReadyOp); {
		case err != nil:
		case signal == contactReadyOp:
			reply.Outcome = "ready"
		default:
			reply.Outcome = "pending"
		}
	}
	return reply
}

func newContactConnection(writer *ircWriter, request ContactRequest, fds []int) *contactConnection {
	contact := &contactConnection{writer: writer, binding: request.Binding}
	for _, fd := range fds {
		own, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			contact.fence()
			return nil
		}
		contact.streams = append(contact.streams, own)
	}
	return contact
}

func (s *workerServer) armContact(ctx context.Context, request ContactRequest, contact *contactConnection) func() error {
	life, cancel := context.WithCancel(s.teamContext)
	contact.stopWatch = cancel
	armed := make(chan func() error, 1)
	go func() {
		defer cancel()
		defer contact.fence()
		_ = s.team.Contact.Watch(life, request, func(drain func() error) { armed <- drain })
	}()
	select {
	case drain := <-armed:
		return func() error { return errors.Join(drain(), life.Err(), contact.healthy()) }
	case <-life.Done():
	case <-ctx.Done():
		cancel()
	}
	return nil
}
