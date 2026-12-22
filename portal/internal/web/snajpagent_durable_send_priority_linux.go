//go:build linux

package web

import (
	"context"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/hostcontroller"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// The conversation flock remains the mutation fence. This in-process hint
// lets an authorized Stop interrupt a competing plain worker's pre-frame checks.
type snajpagentPlainSendPriority struct {
	mu      sync.Mutex
	workers map[agentbackend.ExecutionHandle]*snajpagentPlainSendPass
	stops   map[agentbackend.ExecutionHandle]int
}

func (p *snajpagentPlainSendPriority) register(handle agentbackend.ExecutionHandle, pass *snajpagentPlainSendPass) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stops[handle] != 0 || p.workers[handle] != nil {
		return nil, sessionlaunch.ErrHeld
	}
	if p.workers == nil {
		p.workers = make(map[agentbackend.ExecutionHandle]*snajpagentPlainSendPass)
	}
	p.workers[handle] = pass
	return func() {
		p.mu.Lock()
		delete(p.workers, handle)
		p.mu.Unlock()
	}, nil
}

func (p *snajpagentPlainSendPriority) hasYieldableWorker(handle agentbackend.ExecutionHandle) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	pass := p.workers[handle]
	if pass == nil {
		return false
	}
	pass.mu.Lock()
	defer pass.mu.Unlock()
	return !pass.frame && !pass.yielded
}

func (p *snajpagentPlainSendPriority) awaitStop(handle agentbackend.ExecutionHandle) func() {
	p.mu.Lock()
	if p.stops == nil {
		p.stops = make(map[agentbackend.ExecutionHandle]int)
	}
	p.stops[handle]++
	if pass := p.workers[handle]; pass != nil {
		pass.yield()
	}
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		p.stops[handle]--
		if p.stops[handle] == 0 {
			delete(p.stops, handle)
		}
		p.mu.Unlock()
	}
}

type snajpagentPlainSendPassKey struct{}

type snajpagentPlainSendPass struct {
	cancel context.CancelFunc

	mu         sync.Mutex
	yielded    bool
	committing bool
	frame      bool

	inspects sync.WaitGroup
}

func newSnajpagentPlainSendPass(parent context.Context) (context.Context, *snajpagentPlainSendPass) {
	ctx, cancel := context.WithCancel(parent)
	pass := &snajpagentPlainSendPass{cancel: cancel}
	return context.WithValue(ctx, snajpagentPlainSendPassKey{}, pass), pass
}

func snajpagentPlainSendPassFrom(ctx context.Context) *snajpagentPlainSendPass {
	pass, _ := ctx.Value(snajpagentPlainSendPassKey{}).(*snajpagentPlainSendPass)
	return pass
}

func (p *snajpagentPlainSendPass) yield() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.frame {
		return
	}
	p.yielded = true
	if !p.committing {
		p.cancel()
	}
}

func (p *snajpagentPlainSendPass) commit(ctx context.Context, issue func(context.Context) error) error {
	p.mu.Lock()
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	p.committing = true
	p.mu.Unlock()

	// Stop does not cancel the transaction once it starts. Honor the original
	// pass deadline and classify its acknowledgment before yielding.
	err := issue(ctx)

	p.mu.Lock()
	p.committing = false
	if p.yielded {
		p.cancel()
	}
	p.mu.Unlock()
	return err
}

func (p *snajpagentPlainSendPass) enterFrame(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	p.frame = true
	return nil
}

func (p *snajpagentPlainSendPass) finish() {
	p.cancel()
	p.inspects.Wait()
}

func (p *snajpagentPlainSendPass) inspect(ctx context.Context, host snajpagentHistoryHost,
	ref hostcontroller.RequestRef,
) (hostcontroller.HostObservation, error) {
	type result struct {
		observation hostcontroller.HostObservation
		err         error
	}
	if err := ctx.Err(); err != nil {
		return hostcontroller.HostObservation{}, err
	}
	reply := make(chan result, 1)
	p.inspects.Add(1)
	go func() {
		defer p.inspects.Done()
		fresh, err := host.Inspect(ctx, ref)
		reply <- result{fresh, err}
	}()
	select {
	case r := <-reply:
		if err := ctx.Err(); err != nil {
			return hostcontroller.HostObservation{}, err
		}
		return r.observation, r.err
	case <-ctx.Done():
		// The installed sudo helper can take longer to unwind than Stop's
		// lock budget. Only this passive read may outlive the exclusion.
		return hostcontroller.HostObservation{}, ctx.Err()
	}
}
