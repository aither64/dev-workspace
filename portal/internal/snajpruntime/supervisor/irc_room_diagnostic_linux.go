//go:build linux

package supervisor

import (
	"errors"
	"log"
	"strconv"
)

type IRCRoomLossKind uint8

const (
	IRCRoomWatchUnknown IRCRoomLossKind = iota
	IRCRoomWatchSetup
	IRCRoomWatchComponentChanged
	IRCRoomWatchLost
	IRCRoomWatchOverflow
	IRCRoomWatchMalformed
	IRCRoomWatchDrainLimit
	IRCRoomWatchPoll
	IRCRoomWatchRead
	IRCRoomWatchRoster
	IRCRoomWatchLifecycle
	IRCRoomWatchAuthority
	IRCRoomWatchWriterControl
	IRCRoomInvalidRelease
	IRCRoomUncertainOffer
)

type IRCRoomWatchComponent uint8

const (
	IRCRoomComponentUnknown IRCRoomWatchComponent = iota
	IRCRoomComponentAuthority
	IRCRoomComponentRegistry
	IRCRoomComponentProfile
	IRCRoomComponentTransition
	IRCRoomComponentBinding
	IRCRoomComponentRoster
	IRCRoomComponentRuntimeLock
	IRCRoomComponentLifecycle
	IRCRoomComponentAncestor
	IRCRoomComponentShared
)

type IRCRoomWatchEvent uint8

const (
	IRCRoomEventUnknown IRCRoomWatchEvent = iota
	IRCRoomEventAttribute
	IRCRoomEventModify
	IRCRoomEventCreate
	IRCRoomEventDelete
	IRCRoomEventMove
	IRCRoomEventUnmount
	IRCRoomEventIgnored
)

// IRCRoomLoss carries only fixed diagnostics across the authority boundary.
type IRCRoomLoss struct {
	Kind      IRCRoomLossKind
	Component IRCRoomWatchComponent
	Event     IRCRoomWatchEvent
}

func (l *IRCRoomLoss) Error() string { return "Room authority lost" }

func fixedRoomLabel[T ~uint8](value T, labels []string) string {
	if int(value) < len(labels) {
		return labels[value]
	}
	return "unknown"
}

func (r *ircRoom) rememberLoss(err error) {
	if err == nil {
		return
	}
	var loss *IRCRoomLoss
	if errors.As(err, &loss) {
		first := *loss
		r.loss.CompareAndSwap(nil, &first)
	}
}

func (r *ircRoom) claimLossReport(loss IRCRoomLoss) bool {
	r.loss.CompareAndSwap(nil, &loss)
	return r.reportLoss.CompareAndSwap(false, true)
}

func (r *ircRoom) logLoss(fenced, released bool) {
	fence, release := "unknown", "unknown"
	if fenced {
		fence = "accepted"
	}
	if released {
		release = "released"
	}
	loss := r.loss.Load()
	epoch := ""
	if r.grant.RecoveryEpoch != 0 {
		epoch = " epoch=" + strconv.FormatUint(r.grant.RecoveryEpoch, 10)
	}
	log.Printf("snajpagent_room_fence reason=%s component=%s event=%s fence=%s release=%s%s",
		fixedRoomLabel(loss.Kind, []string{
			"unknown", "watch_setup", "component_changed", "watch_lost", "watch_overflow",
			"watch_malformed", "watch_drain_limit", "watch_poll", "watch_read", "roster",
			"lifecycle", "authority_recheck", "writer_control_closed", "invalid_release", "uncertain_offer",
		}),
		fixedRoomLabel(loss.Component, []string{
			"unknown", "authority", "registry", "host_profile", "transition", "binding",
			"roster", "runtime_lock", "lifecycle", "ancestor", "shared",
		}),
		fixedRoomLabel(loss.Event, []string{
			"unknown", "attribute", "modify", "create", "delete", "move", "unmount", "ignored",
		}),
		fence, release, epoch)
}
