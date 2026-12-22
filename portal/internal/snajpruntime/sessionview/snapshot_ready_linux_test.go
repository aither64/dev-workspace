package sessionview

import (
	"errors"
	"strings"
	"testing"
)

func TestSnapshotReadyIsPassiveAndExact(t *testing.T) {
	watermark := DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}
	request := wireObject{"type": SnapshotReadyCapability, "session": testSession, "instance": testInstance,
		"watermark": watermark}
	socket := startOwner(t, func(o ownerFixture) {
		o.hello(SnapshotReadyCapability)
		o.want(request)
		o.reply(nativeState(11, 1500, strings.Repeat("a", 64), false))
		o.reply(wireObject{"type": SnapshotReadyCapability, "status": "ok", "session": testSession,
			"instance": testInstance, "watermark": watermark})
		o.wantClose()
	})
	client := dialTestOwner(t, socket)
	if err := client.SnapshotReady(t.Context(), watermark); err != nil {
		t.Fatal(err)
	}
	if state, err := client.NextState(t.Context()); err != nil || state.Sequence != watermark.Sequence {
		t.Fatalf("intervening state = %+v, %v", state, err)
	}
}

func TestSnapshotReadyRefusalsAndMalformedReplies(t *testing.T) {
	watermark := DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}
	for _, test := range []struct {
		name   string
		status string
		want   error
	}{
		{"invalid", "invalid", ErrSnapshotInvalid},
		{"conflict", "conflict", ErrSnapshotConflict},
		{"busy", "busy", ErrSnapshotBusy},
		{"unavailable", "unavailable", ErrSnapshotUnavailable},
		{"unknown", "other", ErrProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			socket := startOwner(t, func(o ownerFixture) {
				o.hello(SnapshotReadyCapability)
				o.want(wireObject{"type": SnapshotReadyCapability, "session": testSession,
					"instance": testInstance, "watermark": watermark})
				o.reply(wireObject{"type": SnapshotReadyCapability, "status": test.status})
				o.wantClose()
			})
			client := dialTestOwner(t, socket)
			if err := client.SnapshotReady(t.Context(), watermark); !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
		})
	}

	t.Run("changed echo", func(t *testing.T) {
		socket := startOwner(t, func(o ownerFixture) {
			o.hello(SnapshotReadyCapability)
			o.want(wireObject{"type": SnapshotReadyCapability, "session": testSession,
				"instance": testInstance, "watermark": watermark})
			changed := watermark
			changed.End++
			o.reply(wireObject{"type": SnapshotReadyCapability, "status": "ok", "session": testSession,
				"instance": testInstance, "watermark": changed})
		})
		client := dialTestOwner(t, socket)
		if err := client.SnapshotReady(t.Context(), watermark); !errors.Is(err, ErrProtocol) {
			t.Fatalf("changed echo: %v", err)
		}
	})
}

func TestSnapshotReadyRequiresCapabilityAndBoundary(t *testing.T) {
	watermark := DirectWatermark{Sequence: 11, End: 1500, SHA256: strings.Repeat("a", 64)}
	socket := startOwner(t, func(o ownerFixture) { o.hello(); o.wantClose() })
	client := dialTestOwner(t, socket)
	if err := client.SnapshotReady(t.Context(), watermark); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("missing capability: %v", err)
	}
	if err := client.SnapshotReady(t.Context(), DirectWatermark{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid boundary: %v", err)
	}
}
