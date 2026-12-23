package web

import (
	"context"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

// Optional Room Status changes the generation observed by Inspect. Keep
// selected History's Ready checks together against that Status on the same
// admitted supervisor, even when the requests select different members.
type snajpagentMemberReadyGuard struct {
	mu    sync.Mutex
	hosts map[supervisor.Observation]*snajpagentMemberReadyWindow
}

type snajpagentMemberReadyWindow struct {
	changed       chan struct{}
	users         int
	inspects      int
	status        bool
	waitingStatus int
}

func (g *snajpagentMemberReadyGuard) acquire(ctx context.Context, host supervisor.Observation, status bool) (func(), error) {
	g.mu.Lock()
	window := g.hosts[host]
	if window == nil {
		window = &snajpagentMemberReadyWindow{changed: make(chan struct{})}
		if g.hosts == nil {
			g.hosts = make(map[supervisor.Observation]*snajpagentMemberReadyWindow)
		}
		g.hosts[host] = window
	}
	window.users++
	if status {
		window.waitingStatus++
	}
	for ctx.Err() == nil && (window.status ||
		status && window.inspects != 0 || !status && window.waitingStatus != 0) {
		changed := window.changed
		g.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		g.mu.Lock()
	}
	if status {
		window.waitingStatus--
	}
	if err := ctx.Err(); err != nil {
		g.leave(host, window)
		return nil, err
	}
	if status {
		window.status = true
	} else {
		window.inspects++
	}
	g.mu.Unlock()

	return func() {
		g.mu.Lock()
		if status {
			window.status = false
		} else {
			window.inspects--
		}
		g.leave(host, window)
	}, nil
}

// leave consumes one user and unlocks. Waiters remain users until they
// acquire or cancel, so a second window cannot open for the same host.
func (g *snajpagentMemberReadyGuard) leave(host supervisor.Observation, window *snajpagentMemberReadyWindow) {
	window.users--
	close(window.changed)
	if window.users == 0 {
		delete(g.hosts, host)
	} else {
		window.changed = make(chan struct{})
	}
	g.mu.Unlock()
}
