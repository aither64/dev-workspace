package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/aither64/codex-web/conversation/backend"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
)

const recentBudget = 128 << 10

// A grant belongs to one authenticated audience and worker generation.
// Keep one inert window of already published text through a browser reload.
// Its rows never enter History, paging, action offers or receipt discovery.
type recentMessages struct {
	bound    history.Watermark
	reader   snajpagentPublicHistoryReader
	files    snajpagentPublicHistoryFiles
	rows     string
	restored bool
}

type recentWindow struct {
	publication sync.Mutex
	slot, saved string
	latest      atomic.Pointer[recentMessages]
}

func (w *recentWindow) remember(bound history.Watermark, reader snajpagentPublicHistoryReader, files snajpagentPublicHistoryFiles, entries []backend.TranscriptEntry) {
	var rows []json.RawMessage
	remaining := recentBudget - 2
	for i := len(entries) - 1; i >= 0 && len(rows) < 32; i-- {
		e := entries[i]
		if e.Kind != "userMessage" && e.Kind != "agentMessage" || e.Text == "" || e.Communication != nil || e.Activity != nil {
			continue
		}
		if len(e.Text)+len(e.HTML) > remaining {
			break
		}
		// Only presentation fields from the server's Markdown renderer.
		row, err := json.Marshal(backend.TranscriptEntry{Kind: e.Kind, Text: e.Text, HTML: e.HTML, ItemID: e.ItemID, Timestamp: e.Timestamp})
		if err != nil || len(row)+1 > remaining {
			break
		}
		remaining -= len(row) + 1
		rows = append(rows, row)
	}
	slices.Reverse(rows)
	next := &recentMessages{bound: bound, reader: reader, files: files}
	if len(rows) > 0 {
		if encoded, err := json.Marshal(rows); err == nil {
			next.rows = string(encoded)
		}
	}
	for {
		old := w.latest.Load()
		if old != nil && !old.restored && old.bound != bound && !timingBoundAdvances(bound, old.bound) {
			return
		}
		if w.latest.CompareAndSwap(old, next) {
			return
		}
	}
}

// A selected public reader can only be replaced by strict History.
// Order that transition against the single bounded HTML attribute write.
func (g *snajpagentHistoryGrant) selectStrictHistory() {
	g.recent.publication.Lock()
	defer g.recent.publication.Unlock()
	g.publicReader.Store(snajpagentStrictHistorySelection)
	g.forgetRecent()
}

func (g *snajpagentHistoryGrant) forgetRecent() {
	if g.recent.slot != "" {
		_ = os.Remove(g.recent.slot)
		g.recent.saved = ""
	}
}

func (g *snajpagentHistoryGrant) claimStrictHistory() bool {
	g.recent.publication.Lock()
	defer g.recent.publication.Unlock()
	if !g.publicReader.CompareAndSwap(nil, snajpagentStrictHistorySelection) {
		return false
	}
	g.forgetRecent()
	return true
}

func (g *snajpagentHistoryGrant) bindRecentMessages(transport *snajpagentHistoryTransport) func() string {
	item := g.recent.latest.Load()
	if item == nil || item.rows == "" || g.ctx.Err() != nil {
		return nil
	}
	current := func() bool {
		selected := g.publicReader.Load()
		if item.restored {
			return selected == nil && g.ctx.Err() == nil && item.files.unchanged()
		}
		return selected != nil && *selected == item.reader && g.ctx.Err() == nil && item.files.unchanged()
	}
	// The HTML streams after WriteHeader. Omit a withdrawn preview up to
	// the point the template emits it, then check it again before flush.
	emitted := false
	previous := transport.checkPublication
	transport.checkPublication = func(ctx context.Context) error {
		if previous != nil {
			if err := previous(ctx); err != nil {
				return err
			}
		}
		if item != nil && !current() {
			g.recent.latest.CompareAndSwap(item, nil)
			if emitted {
				return http.ErrAbortHandler
			}
			item = nil
		}
		return nil
	}
	return func() string {
		if item == nil {
			return ""
		}
		// The template calls this function directly inside the quoted
		// attribute. Check the actual write after escaping, even for
		// changes that happened during template evaluation.
		transport.writePreview = func(data []byte) error {
			g.recent.publication.Lock()
			defer g.recent.publication.Unlock()
			if !current() {
				return nil
			}
			emitted = true
			return transport.writeBody(data)
		}
		return item.rows
	}
}
