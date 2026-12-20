package stop

import (
	"context"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// SettledReader selects the exact paired passive helper for an already admitted writer.
type SettledReader func(context.Context, string) (string, error)

// SettledRelation caches only a successful structural proof. Its caller owns
// the current grant and must independently re-read the slot and admit the cut.
type SettledRelation struct {
	target         Target
	operation      string
	from, through  Bound
	writer, reader string
	source         settledSource
}

type settledSource struct {
	pins           evidencePins
	size           int64
	changed, mtime unix.Timespec
}

type settledChainRead struct {
	open      SettledReader
	operation string
	cached    *atomic.Pointer[SettledRelation]
}

// CanStartEvidence reports whether the existing terminal reader can start at bound.
func CanStartEvidence(bound Bound) bool {
	return validBound(bound) && bound.End <= evidencePrefixMax
}

func exceedsEvidenceBounds(from, through Bound) bool {
	return !CanStartEvidence(from) || through.End-from.End > evidenceRangeMax ||
		through.Sequence-from.Sequence > evidenceRecordsMax
}

// VerifySettledChain verifies a settled same-owner predecessor. The extended
// protocol covers only a structural overflow through the exact admitted cut.
func (r EvidenceReader) VerifySettledChain(ctx context.Context, target Target, operation string, from, through Bound,
	open SettledReader, cached *atomic.Pointer[SettledRelation],
) error {
	if !lowerHex(operation, 32) || !validBound(from) || !follows(from, through) {
		return ErrConflict
	}
	_, err := r.read(ctx, target, from, through, "", &settledChainRead{open: open, operation: operation, cached: cached})
	return err
}

func settledSourceAt(source EvidenceSource, ceiling Bound) (settledSource, bool) {
	pins, ok := source.pins(ceiling)
	if !ok || pins.name != "journal.bin" {
		return settledSource{}, false
	}
	id, info, ok := evidenceDescriptor(source.Journal, unix.S_IFREG)
	if !ok || id != pins.journal || info.Size < int64(ceiling.End) {
		return settledSource{}, false
	}
	return settledSource{pins: pins, size: info.Size, changed: info.Ctim, mtime: info.Mtim}, true
}

func verifyLongSettledChain(ctx context.Context, source EvidenceSource, from, through, ceiling Bound,
	verifyWriter func(context.Context, string) error, read settledChainRead,
) error {
	if read.open == nil || !follows(from, through) || !follows(through, ceiling) {
		return ErrHeld
	}
	writer := source.Executable
	if err := verifyWriter(ctx, writer); err != nil {
		return evidenceHold(ctx)
	}
	passive, err := read.open(ctx, writer)
	if err != nil || passive == writer || !absoluteEvidencePath(passive) {
		return evidenceHold(ctx)
	}
	stamp, ok := settledSourceAt(source, ceiling)
	if !ok {
		return ErrConflict
	}
	relation := SettledRelation{target: source.Target, operation: read.operation, from: from, through: through,
		writer: writer, reader: passive, source: stamp}
	// A live Activity sample can race an append before admission. The helper
	// can still prove its authenticated earlier cut, but only memoize a
	// relation to the independently rechecked current ceiling.
	canCache := read.cached != nil && read.operation != "" && source.Live != nil && through == ceiling
	var cached *SettledRelation
	if canCache {
		cached = read.cached.Load()
	}
	hit := cached != nil && *cached == relation
	if !hit {
		req := evidenceRequest{Directory: stamp.pins.directory, Journal: stamp.pins.journal,
			From: wireEvidenceBound(from), Through: wireEvidenceBound(through), SettledChain: 1}
		helper := source
		helper.Executable = passive
		if _, err := runEvidence(ctx, helper, req, from, through); err != nil {
			return err
		}
	}
	if err := source.Recheck(ctx); err != nil {
		return evidenceHold(ctx)
	}
	current, err := read.open(ctx, writer)
	if err != nil || current != passive {
		return evidenceHold(ctx)
	}
	if after, ok := settledSourceAt(source, ceiling); !ok || after != stamp {
		return ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !hit && canCache {
		read.cached.Store(&relation)
	}
	return nil
}
