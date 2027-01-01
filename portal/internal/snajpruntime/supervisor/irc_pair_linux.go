//go:build linux

package supervisor

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

const (
	ircRegister byte = iota + 1
	ircOffer
	ircRelease
	ircAccepted
	ircReleased
	ircActivate
	ircActivated
	ircRun
	ircRunning
)

const ircControlWait = 4 * time.Second

type ircFrame [363]byte // header, owner IDs, transfer, endpoint, ordered stream identities

func ircControlFrame(owner ownerlaunch.Owner, side, operation byte, transfer uint64, endpoint string) ircFrame {
	var out ircFrame
	out[0], out[1], out[2] = 1, operation, side
	copy(out[3:35], owner.SessionID)
	copy(out[35:67], owner.InstanceID)
	binary.LittleEndian.PutUint64(out[67:75], transfer)
	copy(out[75:331], endpoint)
	return out
}

type ircWriter struct {
	owner              ownerlaunch.Owner
	channel            *net.UnixConn
	transfer           uint64
	paired             bool
	version            byte
	resumeRoomCut      uint64
	recoveryOperation  string
	updateResume       sessionview.UpdateResumeTarget
	startedPeer        bool
	nativeTeamFallback bool
	nativeDirect       bool
	primaryDaybreak    bool
	// Exact v2 commands awaiting their replies. The shared mutation slot
	// protects the reservations, including other endpoints on this FD.
	pendingRun            *ircRoomCommand
	pendingRelease        *ircPair
	pendingContactRelease *contactConnection
}

func (w *ircWriter) hasPendingIRC() bool {
	return w.pendingRun != nil || w.pendingRelease != nil || w.pendingContactRelease != nil
}

func (w *ircWriter) frame(side, operation byte, transfer uint64, endpoint string) ircFrame {
	frame := ircControlFrame(w.owner, side, operation, transfer, endpoint)
	if w.version != 0 {
		frame[0] = w.version
	}
	return frame
}

func readIRCFrame(ctx context.Context, writer *ircWriter, expected ircFrame) error {
	var actual ircFrame
	n, err := readWriterPacket(ctx, writer.channel, actual[:], writer.owner)
	if err != nil {
		return err
	}
	if n != len(actual) || actual != expected {
		return ErrIdentity
	}
	return nil
}

func ircControlDelayed(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.As(err, &timeout) && timeout.Timeout()
}

// A consumed, authenticated reply remains evidence after cancellation.
// A zero opcode with a deadline error means the original packet is unread.
func readIRCControlReply(ctx context.Context, writer *ircWriter, expected ircFrame, alternate *ircFrame) (byte, error) {
	var actual ircFrame
	n, err := readWriterPacket(ctx, writer.channel, actual[:], writer.owner)
	if n == len(actual) && (actual == expected || alternate != nil && actual == *alternate) {
		if deadline, ok := ctx.Deadline(); err == nil && ok && !time.Now().Before(deadline) {
			err = context.DeadlineExceeded
		}
		return actual[1], err
	}
	if n == 0 && ircControlDelayed(err) {
		return 0, err
	}
	return 0, errors.Join(ErrIdentity, err)
}

// registerIRCWriter is called only after the final detached owner has been
// proved. The frontend and any substituted process cannot register for it.
func registerIRCWriter(ctx context.Context, conn *net.UnixConn, owner ownerlaunch.Owner, recheck func(context.Context) error) (*ircWriter, error) {
	return registerIRCWriterVersion(ctx, conn, owner, recheck, 1)
}

func registerIRCWriterVersion(ctx context.Context, conn *net.UnixConn, owner ownerlaunch.Owner, recheck func(context.Context) error, version byte) (*ircWriter, error) {
	if conn == nil || recheck == nil || (version != 1 && version != 2) || !invocationPattern.MatchString(owner.SessionID) || !invocationPattern.MatchString(owner.InstanceID) {
		closeWriterChannels(conn)
		return nil, ErrIdentity
	}
	writer := &ircWriter{owner: owner, channel: conn, version: version}
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	if err := readIRCFrame(ctx, writer, writer.frame(0, ircRegister, 0, "")); err != nil {
		closeWriterChannels(conn)
		return nil, err
	}
	if err := recheck(ctx); err != nil {
		closeWriterChannels(conn)
		return nil, err
	}
	return writer, nil
}

// The original supervisor serializes use of its writers and pairs. An
// activation callback owns the exact cohort and grant check and serializes
// each synchronous write with withdrawal. It releases record locks before
// returning to a peer wait. Attachment proves no message or JOIN.
type ircPair struct {
	writers           [2]*ircWriter
	offers            [2]ircFrame
	streams           [2][2]int // fixed [agent, operator][host, client] topology
	releaseIssued     [2]bool
	releaseProved     [2]bool
	releaseInvalid    bool
	pendingRejoin     [2]ircFrame
	offered           bool
	offerAccepted     [2]bool
	activationPending bool
	rejoinHeld        bool
	joining           bool
	grant, endpoint   string
	streamMu          sync.Mutex
	cut               bool
	stopWatch         context.CancelFunc
	epochRoom         *ircRoom
}

type admitIRCEffect func(context.Context, func() error) error

func activateIRCPair(ctx context.Context, host, client *ircWriter, endpoint string, admit admitIRCEffect, retain func(*ircPair),
	checkRejoiningClient func(context.Context) error, admittedInitialAttach bool,
) (_ *ircPair, err error) {
	id := strings.TrimPrefix(endpoint, "team/")
	if host == nil || client == nil || host.channel == nil || client.channel == nil ||
		host.channel == client.channel || host.owner.PID == client.owner.PID ||
		host.owner.SessionID == client.owner.SessionID || host.owner.InstanceID == client.owner.InstanceID ||
		host.version != client.version || host.paired && host.version != 2 || client.paired || host.hasPendingIRC() || client.hasPendingIRC() ||
		host.transfer == ^uint64(0) || client.transfer == ^uint64(0) ||
		id == endpoint || !invocationPattern.MatchString(id) || admit == nil || retain == nil {
		return nil, ErrIdentity
	}
	// Legacy pairs share one deadline. A room attach keeps the handler's
	// budget for its full cohort checks and bounds each writer exchange.
	if host.version != 2 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ircControlWait)
		defer cancel()
	}
	if admittedInitialAttach && host.version == 2 {
		// The initial replacement Room grant already admits local socket
		// preparation. Each writer packet still checks the live grant.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	} else if err := issueIRCEffect(ctx, admit, ctx.Err); err != nil {
		return nil, err
	}
	pair := &ircPair{writers: [2]*ircWriter{host, client}, streams: [2][2]int{{-1, -1}, {-1, -1}}}
	hostWasPaired := host.paired
	defer func() {
		if err != nil {
			// A refused next action leaves each acknowledged transfer
			// eligible for exact RELEASE. An unknown packet still fences.
			if checkRejoiningClient != nil && pair.offered && !pair.activationPending {
				pair.rejoinHeld = true
				pair.shutdownStreams()
			} else if host.version != 2 || pair.offered {
				pair.abort()
			} else {
				pair.shutdownStreams()
				host.paired, client.paired = hostWasPaired, false
			}
		}
	}()
	for role := range pair.streams {
		streams, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		pair.streams[role] = streams
	}
	retain(pair)
	host.paired, client.paired = true, true
	admissions := [2]admitIRCEffect{admit, admit}
	if checkRejoiningClient != nil {
		admissions[1] = func(ctx context.Context, issue func() error) error {
			return admit(ctx, func() error {
				if err := checkRejoiningClient(ctx); err != nil {
					return err
				}
				return issue()
			})
		}
	}
	exchange := pair.exchangeActivationStep
	if checkRejoiningClient != nil {
		exchange = pair.exchangeRejoinStep
	}
	for side, writer := range pair.writers {
		writer.transfer++
		offer := writer.frame(byte(side), ircOffer, writer.transfer, endpoint)
		pair.offers[side] = offer
		expected := offer
		expected[1] = ircAccepted
		fds := [2]int{pair.streams[0][side], pair.streams[1][side]}
		for role, fd := range fds {
			var stat unix.Stat_t
			if err := unix.Fstat(fd, &stat); err != nil {
				return nil, err
			}
			at := 331 + role*16
			binary.LittleEndian.PutUint64(expected[at:at+8], stat.Dev)
			binary.LittleEndian.PutUint64(expected[at+8:at+16], stat.Ino)
		}
		if err := exchange(ctx, writer, admissions[side], offer, expected, fds[:]...); err != nil {
			return nil, err
		}
	}
	for side, writer := range pair.writers {
		activate := pair.offers[side]
		activate[1] = ircActivate
		expected := activate
		expected[1] = ircActivated
		if err := exchange(ctx, writer, admissions[side], activate, expected); err != nil {
			return nil, err
		}
	}
	if err := issueIRCEffect(ctx, admit, ctx.Err); err != nil {
		return nil, err
	}
	return pair, nil
}

func (p *ircPair) exchangeActivationStep(ctx context.Context, writer *ircWriter, admit admitIRCEffect,
	request, expected ircFrame, fds ...int,
) error {
	if writer.version == 2 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, ircControlWait)
		defer cancel()
	}
	if err := issueIRCEffect(ctx, admit, func() error {
		p.activationPending = true
		if request[1] == ircOffer {
			p.offered = true
		}
		return writeWriterPacket(ctx, writer.channel, request[:], fds...)
	}); err != nil {
		return err
	}
	if err := readIRCFrame(ctx, writer, expected); err != nil {
		return err
	}
	p.activationPending = false
	if request[1] == ircOffer {
		p.offerAccepted[request[2]] = true
	}
	return nil
}

// A new client that disconnected before admission has no control to
// release. Keep all host receipts, even if the client's reply timed out
// and the disconnect was discovered on a later retry.
func (p *ircPair) dropDisconnectedJoiner(side int) bool {
	if side != 1 || !p.joining {
		return false
	}
	w := p.writers[side]
	if writerChannelOpen(w.channel) {
		return false
	}
	if w.pendingRelease == p {
		w.pendingRelease = nil
	}
	p.pendingRejoin[side] = ircFrame{}
	p.offerAccepted[side] = false
	p.releaseIssued[side] = false
	return true
}

// Only a running Room's dropped-peer replacement can hold an in-flight
// activation step while leaving its established siblings connected.
func (p *ircPair) exchangeRejoinStep(ctx context.Context, writer *ircWriter, admit admitIRCEffect,
	request, expected ircFrame, fds ...int,
) error {
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	if p.joining && request[2] == 1 {
		defer func() {
			if p.activationPending && p.dropDisconnectedJoiner(1) {
				p.activationPending = false
			}
		}()
	}
	written := false
	err := issueIRCEffect(ctx, admit, func() error {
		var err error
		if room := p.epochRoom; room != nil {
			room.streamMu.Lock()
			defer room.streamMu.Unlock()
			if room.cut || room.watch.Err() != nil {
				return errIRCRoomRecoveryCut
			}
			var rights []byte
			if len(fds) != 0 {
				rights = unix.UnixRights(fds...)
			}
			err = writeRoomEpochPacket(writer.channel, request, rights)
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				return ErrIRCRoomRecoveryWait
			}
		} else {
			err = writeWriterPacket(ctx, writer.channel, request[:], fds...)
		}
		written = err == nil
		if !ircControlDelayed(err) {
			p.activationPending = true
			p.offered = true
		}
		return err
	})
	if !written {
		return err
	}
	side := request[2]
	if err == nil {
		var op byte
		op, err = readIRCControlReply(ctx, writer, expected, nil)
		if op != 0 {
			p.activationPending = false
			if op == ircAccepted {
				p.offerAccepted[side] = true
			}
			return err
		}
	}
	if !errors.Is(err, ErrIdentity) && ircControlDelayed(err) {
		p.activationPending = false
		p.pendingRejoin[side] = expected
		writer.pendingRelease = p
	}
	return err
}

func issueIRCEffect(ctx context.Context, admit admitIRCEffect, issue func() error) error {
	called := false
	var effectErr error
	err := admit(ctx, func() error {
		if called {
			effectErr = ErrIdentity
			return effectErr
		}
		called = true
		effectErr = issue()
		return effectErr
	})
	if !called && err == nil {
		return ErrIdentity
	}
	return errors.Join(err, effectErr)
}

// release follows a durable policy fence. The supervisor can retire the
// pair even while the native owners are busy or the original grant is gone.
func (p *ircPair) release(ctx context.Context) error {
	return p.releasePair(ctx, false)
}

func (p *ircPair) releasePair(ctx context.Context, running bool) error {
	return p.releasePairAdmitted(ctx, running, nil)
}

func (p *ircPair) releasePairAdmitted(ctx context.Context, running bool, admit admitIRCEffect) error {
	p.shutdownStreams()
	if p.stopWatch != nil {
		p.stopWatch()
	}
	if p.releaseInvalid {
		return ErrIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	if running {
		if err := p.drainPendingRejoin(ctx); err != nil {
			return err
		}
	}
	var issueErr error
	for side, writer := range p.writers {
		if p.rejoinHeld && !p.offerAccepted[side] {
			continue
		}
		if writer.version == 2 && (writer.pendingRun != nil || writer.pendingRelease != nil && writer.pendingRelease != p ||
			writer.pendingContactRelease != nil) {
			return ErrIdentity
		}
	}
	for side, writer := range p.writers {
		if p.releaseIssued[side] || p.rejoinHeld && !p.offerAccepted[side] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(issueErr, err)
		}
		frame := p.offers[side]
		frame[1] = ircRelease
		// Once the packet may have reached native, only its exact reply can
		// complete this side. Retrying disable never sends a second release.
		if admit != nil {
			err := issueIRCEffect(ctx, admit, func() error {
				p.releaseIssued[side], writer.pendingRelease = true, p
				err := writeRoomEpochPacket(writer.channel, frame, nil)
				if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
					p.releaseIssued[side], writer.pendingRelease = false, nil
					return ErrIRCRoomRecoveryWait
				}
				return err
			})
			if err != nil {
				return err
			}
		} else if running {
			if err := writeWriterPacket(ctx, writer.channel, frame[:]); err != nil {
				p.releaseInvalid = !ircControlDelayed(err)
				return err
			}
		}
		p.releaseIssued[side] = true
		if writer.version == 2 {
			writer.pendingRelease = p
		}
		if !running {
			issueErr = errors.Join(issueErr, writeWriterPacket(ctx, writer.channel, frame[:]))
		}
	}
	if running {
		if err := p.drainIssuedRelease(ctx); err != nil {
			return err
		}
	} else {
		for side, writer := range p.writers {
			if p.releaseProved[side] || p.rejoinHeld && !p.offerAccepted[side] {
				continue
			}
			frame := p.offers[side]
			frame[1] = ircReleased
			if err := readIRCFrame(ctx, writer, frame); err != nil {
				var timeout net.Error
				if ctx.Err() == nil && (!errors.As(err, &timeout) || !timeout.Timeout()) {
					p.releaseInvalid = true
				}
				return errors.Join(issueErr, err)
			}
			p.releaseProved[side] = true
			if writer.pendingRelease == p {
				writer.pendingRelease = nil
			}
		}
	}
	p.writers[0].paired, p.writers[1].paired = false, false
	return nil
}

// A cut can interrupt a peer-only release after either write. Drain the
// exact outstanding replies without finishing the ordinary release.
func (p *ircPair) drainIssuedRelease(ctx context.Context) error {
	if p.releaseInvalid {
		return ErrIdentity
	}
	ctx, cancel := context.WithTimeout(ctx, ircControlWait)
	defer cancel()
	for side, writer := range p.writers {
		if !p.releaseIssued[side] || p.releaseProved[side] {
			continue
		}
		if writer.pendingRelease != p || !writerChannelOpen(writer.channel) {
			if p.dropDisconnectedJoiner(side) {
				continue
			}
			p.releaseInvalid = true
			return ErrIdentity
		}
		frame := p.offers[side]
		frame[1] = ircReleased
		op, err := readIRCControlReply(ctx, writer, frame, nil)
		if op == 0 {
			if p.dropDisconnectedJoiner(side) {
				continue
			}
			p.releaseInvalid = errors.Is(err, ErrIdentity)
			return err
		}
		p.releaseProved[side] = true
		writer.pendingRelease = nil
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *ircPair) drainPendingRejoin(ctx context.Context) error {
	for side, writer := range p.writers {
		expected := p.pendingRejoin[side]
		if p.dropDisconnectedJoiner(side) || expected[1] == 0 {
			continue
		}
		if !writerChannelOpen(writer.channel) || writer.pendingRelease != p {
			if p.dropDisconnectedJoiner(side) {
				continue
			}
			p.releaseInvalid = true
			return ErrIdentity
		}
		op, err := readIRCControlReply(ctx, writer, expected, nil)
		if op == 0 {
			if p.dropDisconnectedJoiner(side) {
				continue
			}
			if errors.Is(err, ErrIdentity) {
				p.releaseInvalid = true
				p.abort()
			}
			return err
		}
		if op == ircAccepted {
			p.offerAccepted[side] = true
		}
		p.pendingRejoin[side] = ircFrame{}
		writer.pendingRelease = nil
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *ircPair) abort() {
	p.shutdownStreams()
	for _, writer := range p.writers {
		closeWriterChannels(writer.channel)
		writer.channel = nil
		writer.paired = false
	}
}

// Shutdown does not recycle descriptors while an in-flight offer is using
// them. The mutation owner closes its copies during ordinary retirement.
func (p *ircPair) cutStreams() {
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	p.cut = true
	for _, sockets := range p.streams {
		for _, fd := range sockets {
			if fd >= 0 {
				_ = unix.Shutdown(fd, unix.SHUT_RDWR)
			}
		}
	}
}

func (p *ircPair) streamsCut() bool {
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	return p.cut
}

func (p *ircPair) shutdownStreams() {
	p.streamMu.Lock()
	defer p.streamMu.Unlock()
	p.cut = true
	for role := range p.streams {
		for side, fd := range p.streams[role] {
			if fd >= 0 {
				_ = unix.Shutdown(fd, unix.SHUT_RDWR)
				_ = unix.Close(fd)
				p.streams[role][side] = -1
			}
		}
	}
}
