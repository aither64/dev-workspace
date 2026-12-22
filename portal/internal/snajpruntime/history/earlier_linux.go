//go:build linux

package history

import (
	"bytes"
	"context"
	"encoding/json"
	"os"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"golang.org/x/sys/unix"
)

type protectedEarlierRequest struct {
	Watermark helperWatermark  `json:"watermark"`
	Frontier  *helperWatermark `json:"frontier,omitempty"`
	Instance  string           `json:"instance"`
	Initial   protectedInitial `json:"initial"`
	Directory protectedFileID  `json:"directory"`
	Journal   protectedFileID  `json:"journal"`
}

type earlierReadIdentity struct {
	cut      Watermark
	delivery [32]byte
	index    unix.Stat_t
}

// EarlierHistory holds a verified strict prefix alongside the real live pin.
// The caller owns the pin and must keep it through HTTP publication.
type EarlierHistory struct {
	bound Watermark
	pin   *ownerlaunch.JournalPin
	index unix.Stat_t
}

func (p EarlierHistory) Bound() Watermark { return p.bound }

func (p EarlierHistory) IndexIdentity() ownerlaunch.JournalFileID {
	return ownerlaunch.JournalFileID{Device: uint64(p.index.Dev), Inode: p.index.Ino}
}

func (p EarlierHistory) Recheck(ctx context.Context) error {
	if p.pin == nil || p.pin.RecheckFiles(ctx) != nil {
		return ErrSourceLost
	}
	index, err := SampleProtectedHistoryIndex(p.pin)
	if err != nil || index != p.index {
		return ErrSourceLost
	}
	return ctx.Err()
}

// SampleProtectedHistoryIndex binds the named private index to a pinned journal.
// A native read must still verify that the index covers its requested cut.
func SampleProtectedHistoryIndex(pin *ownerlaunch.JournalPin) (unix.Stat_t, error) {
	dir, journal, err := pin.EvidenceFiles()
	var stat unix.Stat_t
	if err != nil {
		return stat, ErrSourceLost
	}
	defer dir.Close()
	defer journal.Close()
	if unix.Fstatat(int(dir.Fd()), "history.idx", &stat, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0077 != 0 ||
		stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || stat.Ino == 0 || stat.Size <= 0 {
		return stat, ErrSourceLost
	}
	return earlierIndexStamp(stat), nil
}

// EarlierTurnsSource checks the index and chain through W for a typed
// coverage gap. It then admits only ordinary strict pages through the
// resulting P in a separate helper lane. No caller-supplied offset enters
// this proof, and the original pin always remains at W.
func (p *HelperPool) EarlierTurnsSource(ctx context.Context, admission ProtectedAdmission, executable string,
	delivery [32]byte, frontier Watermark,
) (EarlierHistory, Source, error) {
	if admission.Pin == nil || admission.Conversation.Member != "lead" || admission.Startup.Valid() ||
		admission.Continuity != nil || admission.MemberDirect != nil || !canonicalPath(executable) {
		return EarlierHistory{}, nil, ErrSourceLost
	}
	probe, err := p.openLiveProtectedSource(admission, protectedScope{paging: true, turns: true}, nil, executable)
	if err != nil {
		return EarlierHistory{}, nil, err
	}
	defer probe.Close()
	h := probe.source
	h.key.mode, h.member.earlier = "earlier", true
	index, err := SampleProtectedHistoryIndex(admission.Pin)
	if err != nil {
		return EarlierHistory{}, nil, err
	}
	proof := EarlierHistory{pin: admission.Pin, index: index}
	h.checkPagingPin = proof.Recheck
	scope := h.key.protected
	req := protectedEarlierRequest{
		Watermark: helperWatermark(h.pagingBound), Instance: scope.source.Owner.InstanceID, Initial: scope.initial,
		Directory: protectedIdentity(scope.source.Directory), Journal: protectedIdentity(scope.source.Journal),
	}
	if frontier != (Watermark{}) {
		if !earlierFrontierBeforeLive(frontier, Watermark(req.Watermark)) {
			return EarlierHistory{}, nil, ErrSourceLost
		}
		wire := helperWatermark(frontier)
		req.Frontier = &wire
	}
	proof.bound, err = runHelper(ctx, h, false, func(slot *helperSlot) (Watermark, error) {
		fields, err := slot.child.exchangeProtected(req)
		if err != nil {
			return Watermark{}, err
		}
		return decodeEarlierBound(fields, admission.Conversation.NativeID, req)
	})
	if err != nil {
		return EarlierHistory{}, nil, err
	}
	page, err := p.openLiveProtectedSource(admission, protectedScope{paging: true, turns: true}, nil, executable)
	if err != nil {
		return EarlierHistory{}, nil, err
	}
	page.source.member.earlierPage = true
	page.source.key.protected.earlier = proof.bound
	page.source.pagingBound = proof.bound
	page.source.earlierRead = earlierReadIdentity{cut: Watermark(req.Watermark), delivery: delivery, index: index}
	page.source.liveOlder = false
	page.source.checkPagingPin = proof.Recheck
	return proof, page, nil
}

func earlierIndexStamp(index unix.Stat_t) unix.Stat_t {
	// Access time can advance as the native helper reads the same file.
	return unix.Stat_t{Dev: index.Dev, Ino: index.Ino, Mode: index.Mode, Uid: index.Uid,
		Nlink: index.Nlink, Size: index.Size, Ctim: index.Ctim, Mtim: index.Mtim}
}

func (child *historyChild) readyEarlier(session string) error {
	fields, err := child.protectedReply(helperReadyBytes)
	if err != nil {
		return err
	}
	var kind, echoed string
	if len(fields) != 2 || !fields.read("type", &kind) || kind != "protected_earlier_ready" ||
		!fields.read("session", &echoed) || echoed != session {
		return ErrSourceLost
	}
	return nil
}

func decodeEarlierBound(fields helperFields, session string, req protectedEarlierRequest) (Watermark, error) {
	var kind, echoed string
	if fields.read("type", &kind) && (kind == "coverage_hold" || kind == "error") {
		return Watermark{}, protectedRefusal(fields, kind)
	}
	echo, err := json.Marshal(req)
	bound, ok := readHelperWatermark(fields["page_watermark"])
	if kind != "protected_earlier_bound" || len(fields) != 4 ||
		!fields.read("session", &echoed) || echoed != session ||
		err != nil || !bytes.Equal(fields["request"], echo) || !ok || bound.SHA256 == req.Watermark.SHA256 ||
		bound.Sequence <= req.Initial.Sequence || bound.Sequence >= req.Watermark.Sequence ||
		bound.End <= binaryHeaderBytes || bound.End >= req.Watermark.End {
		return Watermark{}, ErrSourceLost
	}
	if req.Frontier != nil {
		// The qualified helper echoes the exact request only after proving this
		// predecessor against the same scan that established P and W.
		frontier := Watermark(*req.Frontier)
		if !earlierFrontierBeforeLive(frontier, Watermark(req.Watermark)) ||
			!sameOrLaterBound(frontier, bound) || frontier != bound && frontier.SHA256 == bound.SHA256 {
			return Watermark{}, ErrSourceLost
		}
	}
	return bound, nil
}

func earlierFrontierBeforeLive(frontier, live Watermark) bool {
	return frontier.valid() && frontier.Sequence > 0 && frontier.End >= binaryHeaderBytes &&
		frontier.Sequence < live.Sequence && frontier.End < live.End && frontier.SHA256 != live.SHA256
}
