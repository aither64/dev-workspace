package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"golang.org/x/sys/unix"
)

// Cache only the inert attribute previously published by this operator's
// portal. Use the private volatile runtime directory, never session storage,
// the journal or the browser. A slot collision costs a miss.
func recentSlot(authority string, audience snajpagentHistoryAudience) string {
	if !filepath.IsAbs(authority) || audience.archived || audience.recovered {
		return ""
	}
	dir := filepath.Dir(authority)
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(dir, &st) != nil || st.Mode != unix.S_IFDIR|0700 || st.Uid != uint32(os.Geteuid()) ||
		unix.Statfs(dir, &fs) != nil || fs.Type != unix.TMPFS_MAGIC {
		return ""
	}
	return filepath.Join(dir, ".recent-"+planDigest(audience.receipt.Slug)[:2])
}

// Bump this namespace if masking or rendering rules change incompatibly.
// Recompute the binding from the current landing, including every launch
// and login file identity. The slot itself supplies no paths or permissions.
func (g *snajpagentHistoryGrant) recentDigest(reader string, files snajpagentPublicHistoryFiles, rows string) string {
	return planDigest(fmt.Sprintf("recent-v1\n%#v\n%q\n%#v\n%s", g.audience, reader, files, rows))
}

func (g *snajpagentHistoryGrant) saveRecent() {
	if g.recent.slot == "" {
		return
	}
	g.recent.publication.Lock()
	defer g.recent.publication.Unlock()
	item, selected := g.recent.latest.Load(), g.publicReader.Load()
	if item == nil || item.restored || selected == nil || *selected != item.reader || g.ctx.Err() != nil {
		return
	}
	if item.rows == "" {
		g.forgetRecent()
		return
	}
	digest := g.recentDigest(item.reader.executable, item.files, item.rows)
	if g.recent.saved == digest {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(g.recent.slot), ".recent-write-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(digest + "\n" + item.rows)
	if closeErr := f.Close(); err == nil && closeErr == nil && os.Rename(f.Name(), g.recent.slot) == nil {
		g.recent.saved = digest
	}
}

func (g *snajpagentHistoryGrant) restoreRecent(resolve func() (string, snajpagentPublicHistoryFiles, error)) {
	if g.recent.slot == "" || g.recent.latest.Load() != nil || g.publicReader.Load() != nil {
		return
	}
	f, err := os.OpenFile(g.recent.slot, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || time.Since(info.ModTime()) > 12*time.Hour {
		return
	}
	raw, err := readSnajpagentPrivateRecord(f, 65+recentBudget)
	if err != nil || len(raw) <= 65 || raw[64] != '\n' || !json.Valid(raw[65:]) {
		return
	}
	reader, files, err := resolve()
	rows := string(raw[65:])
	if err != nil || reader == "" || g.recentDigest(reader, files, rows) != string(raw[:64]) {
		return
	}
	// Do not seed the public reader, any watermark, or a startup witness.
	// The next actual History response always supersedes this preview.
	g.recent.latest.CompareAndSwap(nil, &recentMessages{reader: snajpagentPublicHistoryReader{executable: reader}, files: files, rows: rows, restored: true})
}

func (s *Server) recentLaunch(ctx context.Context, lead *snajpagentHistoryLead) (string, snajpagentPublicHistoryFiles, error) {
	services := s.snajpagentHistory.services.protected
	var zero snajpagentPublicHistoryFiles
	var st unix.Stat_t
	if services.openReader == nil || unix.Lstat(services.authDirectory, &st) != nil {
		return "", zero, errSnajpagentPublicHistoryOutsideScope
	}
	dir := sessionview.ManagedAuthDirectory{Device: uint64(st.Dev), Inode: st.Ino}
	if !ownerlaunch.MatchesManagedAuthDirectory(services.authDirectory, dir) {
		return "", zero, errSnajpagentPublicHistoryOutsideScope
	}
	exe := filepath.Join(lead.custody.Spec.Descriptor.AppStorePath, "bin", "snajpagent")
	reader, err := services.openReader(ctx, exe)
	if err != nil {
		return "", zero, err
	}
	launch, err := readSnajpagentPublicLaunch(lead, exe, services.authDirectory)
	if err != nil {
		return "", zero, err
	}
	files, err := sampleSnajpagentPublicLaunchFiles(launch, services.authDirectory, dir)
	return reader, files, err
}
