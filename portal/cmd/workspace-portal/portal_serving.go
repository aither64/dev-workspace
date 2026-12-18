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
	newWriter                               string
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
	return s.reader, nil
}
