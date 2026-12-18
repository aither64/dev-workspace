package main

import (
	"context"
	"errors"
	"path/filepath"
)

var errPortalServingSelection = errors.New("workspace portal serving selection is unavailable")

type portalServingSelection struct {
	executable, packageRoot, reader, writer string
	freshManagedNew, useOwnWriter           bool
	pairedWriter, ownWriter, pairedReader   string
	check                                   func() error
}

func (s *portalServingSelection) primaryPackage() string {
	if s.useOwnWriter {
		return filepath.Dir(filepath.Dir(s.executable))
	}
	return s.packageRoot
}

func (s *portalServingSelection) includesPairedPackage(app string) bool {
	return app != "" && (app == s.packageRoot || app == s.primaryPackage())
}

func (s *portalServingSelection) displayPair() bool {
	return !s.useOwnWriter && s.packageRoot != filepath.Dir(filepath.Dir(s.executable))
}

func (s *portalServingSelection) openHistoryReader(ctx context.Context, writer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	actual, err := filepath.EvalSymlinks(writer)
	if err != nil || actual != s.writer && actual != s.pairedWriter && actual != s.ownWriter ||
		s.reader == "" || s.check() != nil {
		return "", errPortalServingSelection
	}
	if actual != s.writer && s.pairedReader != "" {
		return s.pairedReader, nil
	}
	return s.reader, nil
}

// History Activity is qualified with the paired reader in the serving release.
// A continues to use its separately retained reader and protocol.
func (s *portalServingSelection) supportsHistoryActivity(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader
}
