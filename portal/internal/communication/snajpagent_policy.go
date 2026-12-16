package communication

import (
	"context"
	"errors"
)

var ErrSnajpagentNativeContact = errors.New("Snajpagent communication requires an approved native IRC contact")

func IsSnajpagentLegacySend(caller, peer EndpointRecord, req Request) bool {
	return (req.Action == "send" || req.Action == "reply") && (caller.Snajpagent != nil || peer.Snajpagent != nil)
}

// ReadSnajpagentLegacySend serves only the exact old outcome. It takes no
// delivery or writer lock and creates no fresh request.
func (s Service) ReadSnajpagentLegacySend(ctx context.Context, caller, peer EndpointRecord, req Request) (EndpointView, error) {
	if err := validateRequest(caller, req); err != nil {
		return EndpointView{}, err
	}
	view, err := s.ReadEndpoint(ctx, caller)
	if err != nil {
		return EndpointView{}, err
	}
	for _, m := range view.Messages {
		if m.ID != req.MessageID {
			continue
		}
		if !m.From.equal(caller) || !m.To.equal(peer) || m.Text != req.Message || m.ReplyTo != req.ReplyTo {
			return EndpointView{}, errors.New("message ID was already used with different content")
		}
		view.Messages = []PiMessageRecord{m}
		return view, nil
	}
	return EndpointView{}, ErrSnajpagentNativeContact
}
