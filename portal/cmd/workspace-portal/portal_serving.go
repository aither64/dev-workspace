package main

import (
	"context"
	"errors"
	"path/filepath"
)

var errPortalServingSelection = errors.New("workspace portal serving selection is unavailable")

type portalServingSelection struct {
	executable, packageRoot, reader, writer string
	freshManagedNew                         bool
	newWriter, pairedReader                 string
	check                                   func() error
}

func (s *portalServingSelection) openHistoryReader(ctx context.Context, writer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	actual, err := filepath.EvalSymlinks(writer)
	if err != nil || actual != s.writer && actual != s.newWriter || s.reader == "" || s.check() != nil {
		return "", errPortalServingSelection
	}
	if actual == s.newWriter && s.pairedReader != "" {
		return s.pairedReader, nil
	}
	return s.reader, nil
}
