//go:build linux

package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

const protectedIntervalIssuerBytes = 256

// Use the largest legal Before when choosing the pinned helper protocol.
// B == W admits only Newest, including after an idle ownership change.
func (req *protectedIntervalRequest) selectPriorWire() error {
	probe := *req
	if req.Watermark.Sequence > req.Interval.Boundary.Sequence {
		probe.Before = req.Watermark.Sequence
	}
	if _, err := probe.MarshalJSON(); !errors.Is(err, ErrHelperLimit) {
		return err
	}
	digest := sha256.New()
	for _, issuer := range req.Interval.Prior {
		frame, err := json.Marshal(issuer)
		if err != nil || len(frame)+1 > protectedIntervalIssuerBytes {
			return ErrInvalidPage
		}
		digest.Write(frame)
		digest.Write([]byte{'\n'})
	}
	req.streamPrior, req.Interval.Prior = req.Interval.Prior, nil
	req.Interval.Version = 3
	req.Interval.PriorCount = uint64(len(req.streamPrior))
	req.Interval.PriorSHA256 = hex.EncodeToString(digest.Sum(nil))
	return nil
}

// Acknowledge one line at a time so an early refusal cannot leave either
// pipe blocked behind subsequent writes. The caller retains the pinned lane.
func (child *historyChild) sendIntervalPrior(session string, req protectedIntervalRequest) error {
	if req.Before != 0 {
		return ErrBoundExpired
	}
	fields, err := child.exchangeProtectedLimit(req, req.wireLimit())
	if err != nil {
		return err
	}
	var kind, echoedSession string
	if len(fields) != 3 || !fields.read("type", &kind) || kind != "protected_interval_prior_ready" ||
		!fields.read("session", &echoedSession) || echoedSession != session || !req.echoed(fields["request"]) {
		return ErrSourceLost
	}
	for i, issuer := range req.streamPrior {
		fields, err = child.exchangeProtectedLimit(issuer, protectedIntervalIssuerBytes)
		if err != nil {
			return err
		}
		var index uint64
		if len(fields) != 3 || !fields.read("type", &kind) || kind != "protected_interval_prior_ack" ||
			!fields.read("session", &echoedSession) || echoedSession != session ||
			!fields.read("index", &index) || index != uint64(i)+1 {
			return ErrSourceLost
		}
	}
	child.intervalPriorSent = true
	return nil
}
