//go:build linux

package supervisor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

const IRCContactCapability = "irc_contact_v1"

const (
	ContactIdentify = "contact-identify"
	ContactDiscover = "contact-discover"
	ContactOffer    = "contact-offer"
	ContactActivate = "contact-activate"
	ContactProbe    = "contact-probe"
	ContactRelease  = "contact-release"
	ContactFence    = "contact-fence"
)

type ContactLead struct {
	Conversation agentbackend.ConversationRef `json:"conversation"`
	Supervisor   WorkerHostRef                `json:"supervisor"`
	Owner        ownerlaunch.Owner            `json:"owner"`
}

func (l ContactLead) valid() bool {
	ref := l.Conversation
	return ref.Backend == "snajpagent" && ref.Member == "lead" && validPath(ref.Session.Workspace) &&
		slugPattern.MatchString(ref.Session.Slug) && digestPattern.MatchString(ref.Session.Incarnation) &&
		digestPattern.MatchString(ref.Incarnation) && invocationPattern.MatchString(ref.NativeID) &&
		l.Supervisor.valid() && l.Owner.SessionID == ref.NativeID && invocationPattern.MatchString(l.Owner.InstanceID) &&
		l.Owner.PID > 0 && l.Owner.StartTicks != 0 && l.Owner.BootID == l.Supervisor.BootID
}

type ContactBinding struct {
	Grant   string         `json:"grant"`
	Attempt string         `json:"attempt"`
	Leads   [2]ContactLead `json:"leads"` // ascending slugs select host then client
}

const contactEndpointPrefix = "contact."

func (b ContactBinding) valid() bool {
	a, z := b.Leads[0], b.Leads[1]
	host, client := a.Conversation.Session.Slug, z.Conversation.Session.Slug
	const framing = len(contactEndpointPrefix) + len("./") + 32
	return invocationPattern.MatchString(b.Grant) && a.valid() && z.valid() &&
		a.Conversation.Session.Workspace == z.Conversation.Session.Workspace &&
		host < client && len(host)+len(client)+framing <= 255 && a.Supervisor != z.Supervisor &&
		a.Owner.SessionID != z.Owner.SessionID && a.Owner.InstanceID != z.Owner.InstanceID && a.Owner.PID != z.Owner.PID
}

func (b ContactBinding) endpoint() string {
	data, _ := json.Marshal(b)
	sum := sha256.Sum256(data)
	return contactEndpointPrefix + b.Leads[0].Conversation.Session.Slug + "." + b.Leads[1].Conversation.Session.Slug + "/" + hex.EncodeToString(sum[:16])
}

type ContactRequest struct {
	Version   int            `json:"version"`
	Operation string         `json:"operation"`
	Lead      ContactLead    `json:"lead"`
	Binding   ContactBinding `json:"binding"`
}

func (r ContactRequest) side() int {
	for side, lead := range r.Binding.Leads {
		if lead == r.Lead {
			return side
		}
	}
	return -1
}

func (r ContactRequest) valid() bool {
	if r.Version != 1 || !r.Lead.valid() {
		return false
	}
	if r.Operation == ContactFence || r.Operation == ContactIdentify {
		return r.Binding == (ContactBinding{})
	}
	if !r.Binding.valid() || r.side() < 0 {
		return false
	}
	if r.Operation == ContactDiscover {
		return r.Binding.Attempt == ""
	}
	return invocationPattern.MatchString(r.Binding.Attempt) && (r.Operation == ContactOffer || r.Operation == ContactActivate ||
		r.Operation == ContactProbe || r.Operation == ContactRelease)
}

func (r ContactRequest) Encode() ([]byte, error) {
	if !r.valid() {
		return nil, ErrIdentity
	}
	return workerJSON(r, WorkerWireLimit)
}

type ContactReply struct {
	Request ContactRequest `json:"request"`
	Outcome string         `json:"outcome"`
	Attempt string         `json:"attempt,omitempty"`
}

func DecodeContactReply(data []byte, r ContactRequest) (ContactReply, error) {
	var reply ContactReply
	if !r.valid() || decodeWorkerJSON(data, WorkerWireLimit, &reply) != nil || reply.Request != r {
		return ContactReply{}, ErrIdentity
	}
	if reply.Attempt != "" && (reply.Outcome != "found" || !invocationPattern.MatchString(reply.Attempt)) {
		return ContactReply{}, ErrIdentity
	}
	switch reply.Outcome {
	case "capable":
		if r.Operation != ContactIdentify {
			return ContactReply{}, ErrIdentity
		}
	case "found", "absent":
		if r.Operation != ContactDiscover || (reply.Outcome == "found") != (reply.Attempt != "") {
			return ContactReply{}, ErrIdentity
		}
	case "held":
	case "offered":
		if r.Operation != ContactOffer {
			return ContactReply{}, ErrIdentity
		}
	case "activated":
		if r.Operation != ContactActivate {
			return ContactReply{}, ErrIdentity
		}
	case "ready", "pending":
		if r.Operation != ContactProbe {
			return ContactReply{}, ErrIdentity
		}
	case "released":
		if r.Operation != ContactRelease && r.Operation != ContactFence {
			return ContactReply{}, ErrIdentity
		}
	default:
		return ContactReply{}, ErrIdentity
	}
	return reply, nil
}

func (r ContactRequest) matchesHost(host Observation) bool {
	ref := r.Lead.Conversation.Session
	return r.Lead.Supervisor == host.WorkerHost() && ref.Workspace == host.Descriptor.Workspace &&
		ref.Slug == host.Descriptor.Slug && ref.Incarnation == host.Descriptor.Incarnation
}

func contactAncillary(conn *net.UnixConn, data []byte) (int, []int, error) {
	var ancillary [128]byte
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, nil, err
	}
	var n, size, flags int
	var receiveErr error
	err = raw.Read(func(fd uintptr) bool {
		n, size, flags, _, receiveErr = unix.Recvmsg(int(fd), data, ancillary[:], unix.MSG_CMSG_CLOEXEC)
		return receiveErr != unix.EAGAIN && receiveErr != unix.EWOULDBLOCK && receiveErr != unix.EINTR
	})
	if err != nil || receiveErr != nil {
		return n, nil, errors.Join(err, receiveErr)
	}
	messages, err := unix.ParseSocketControlMessage(ancillary[:size])
	var fds []int
	valid := err == nil && flags&(unix.MSG_CTRUNC|unix.MSG_TRUNC) == 0
	for _, message := range messages {
		if message.Header.Level != unix.SOL_SOCKET || message.Header.Type != unix.SCM_RIGHTS {
			valid = false
			continue
		}
		rights, err := unix.ParseUnixRights(&message)
		valid = valid && err == nil
		fds = append(fds, rights...)
	}
	if !valid || len(messages) > 1 || len(fds) != 0 && len(fds) != 2 {
		closeContactFDs(fds)
		return n, nil, ErrIdentity
	}
	return n, fds, nil
}

func closeContactFDs(fds []int) {
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
}

func validContactStreams(fds []int) bool {
	if len(fds) != 2 {
		return false
	}
	var identities [2][2]uint64
	for i, fd := range fds {
		var stat unix.Stat_t
		kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
		addr, addrErr := unix.Getpeername(fd)
		peer, unixStream := addr.(*unix.SockaddrUnix)
		if err != nil || kind != unix.SOCK_STREAM || addrErr != nil || !unixStream || strings.TrimPrefix(peer.Name, "@") != "" ||
			unix.Fstat(fd, &stat) != nil {
			return false
		}
		identities[i] = [2]uint64{stat.Dev, stat.Ino}
	}
	return identities[0] != identities[1]
}
