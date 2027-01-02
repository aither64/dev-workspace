package web

import (
	"slices"
	"sync"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

// Only the immutable update projection is reusable. Every lookup follows a
// fresh private file read and digest comparison. Callers still join each
// transfer to its predecessor and validate the entire chain.
var decodedUpdates updateDecodeCache

type updateDecodeKey struct {
	scope SnajpagentReceiptScope
	link  sessionlaunch.ManagedUpdateResumeLink
}

type updateDecodeCache struct {
	mu      sync.Mutex
	entries map[updateDecodeKey]sessionlaunch.ManagedUpdateResumeSource
}

func (c *updateDecodeCache) decode(raw []byte, scope SnajpagentReceiptScope, link sessionlaunch.ManagedUpdateResumeLink) (sessionlaunch.ManagedUpdateResumeSource, error) {
	key := updateDecodeKey{scope, link}
	c.mu.Lock()
	hit, ok := c.entries[key]
	c.mu.Unlock()
	if ok {
		return copyUpdateSource(hit), nil
	}
	record, err := decodeSnajpagentTransferSource(raw, scope, link.OperationID, true)
	if err != nil {
		return sessionlaunch.ManagedUpdateResumeSource{}, err
	}
	if len(raw) <= 128<<10 {
		c.mu.Lock()
		if c.entries == nil || len(c.entries) >= 64 {
			c.entries = make(map[updateDecodeKey]sessionlaunch.ManagedUpdateResumeSource)
		}
		c.entries[key] = *record.Update
		c.mu.Unlock()
		return copyUpdateSource(*record.Update), nil
	}
	return *record.Update, nil
}

func copyUpdateField[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyUpdateSource(source sessionlaunch.ManagedUpdateResumeSource) sessionlaunch.ManagedUpdateResumeSource {
	cut := &source.Cut
	cut.Members = slices.Clone(cut.Members)
	cut.Completed = copyUpdateField(cut.Completed)
	if r := cut.Completed; r != nil {
		r.Host = copyUpdateField(r.Host)
		r.Running = copyUpdateField(r.Running)
		r.Supervisor = copyUpdateField(r.Supervisor)
		r.Worker = copyUpdateField(r.Worker)
		r.Owner = copyUpdateField(r.Owner)
		r.Members = slices.Clone(r.Members)
		for i := range r.Members {
			r.Members[i].Ready = copyUpdateField(r.Members[i].Ready)
		}
		a := &r.Request
		a.Archive = copyUpdateField(a.Archive)
		a.Cold = copyUpdateField(a.Cold)
		a.Recovery = copyUpdateField(a.Recovery)
		a.Update = copyUpdateField(a.Update)
		a.Cohort = copyUpdateField(a.Cohort)
		if group := a.Cohort; group != nil {
			group.Members = slices.Clone(group.Members)
			for i := range group.Members {
				group.Members[i].Startup = copyUpdateField(group.Members[i].Startup)
			}
		}
	}
	return source
}
