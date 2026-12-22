package main

import (
	"context"
	"errors"
	"path/filepath"
)

var errPortalServingSelection = errors.New("workspace portal serving selection is unavailable")

// Supplied at build time for an exact, reviewed passive-reader package.
var portalServingNativePlainReader string
var portalServingTimerDueReader string
var portalServingGoalFieldReader string
var portalServingReadStepsReader string
var portalServingSessionTimingReader string

type portalServingSelection struct {
	executable, packageRoot, reader, writer   string
	freshManagedNew, useOwnWriter             bool
	pairedWriter, primaryWriter, pairedReader string
	declaredPrimary, previousPrimary          string
	previousPrimaryWriter                     string
	check                                     func() error
}

func (s *portalServingSelection) hasSeparatePrimary() bool {
	return s.useOwnWriter || s.declaredPrimary != ""
}

func (s *portalServingSelection) primaryPackage() string {
	if s.declaredPrimary != "" {
		return s.declaredPrimary
	}
	if s.useOwnWriter {
		return filepath.Dir(filepath.Dir(s.executable))
	}
	return s.packageRoot
}

func (s *portalServingSelection) includesPairedPackage(app string) bool {
	return app != "" && (app == s.packageRoot || app == s.primaryPackage() || app == s.previousPrimary)
}

// Intake is owned by the fresh primary for New and by the previous
// primary for Whole Fork when present. Both still depend on the incumbent.
func (s *portalServingSelection) intakePackages(app string) []string {
	if app == "" || app != s.primaryPackage() && app != s.previousPrimary {
		return nil
	}
	packages := []string{app}
	if app == s.primaryPackage() && s.previousPrimary != "" {
		packages = append(packages, s.previousPrimary)
	}
	if s.hasSeparatePrimary() {
		packages = append(packages, s.packageRoot)
	}
	return packages
}

func (s *portalServingSelection) displayPair() bool {
	return !s.hasSeparatePrimary() && s.packageRoot != filepath.Dir(filepath.Dir(s.executable))
}

func (s *portalServingSelection) pairedLifecycleCLI() string {
	if s.displayPair() || s.declaredPrimary != "" && s.previousPrimary != "" {
		return filepath.Join(filepath.Dir(s.executable), "dev-session")
	}
	return ""
}

func (s *portalServingSelection) openHistoryReader(ctx context.Context, writer string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	actual, err := filepath.EvalSymlinks(writer)
	if err != nil || actual != s.writer && actual != s.pairedWriter &&
		actual != s.primaryWriter && actual != s.previousPrimaryWriter ||
		s.reader == "" || s.check() != nil {
		return "", errPortalServingSelection
	}
	if actual != s.writer && s.pairedReader != "" {
		return s.pairedReader, nil
	}
	return s.reader, nil
}

// A retained proof only applies to the measured B writer and retained reader.
// The receipt pin may carry B's package-local writer link.
func (s *portalServingSelection) supportsRetainedFailedDirect(writer, reader string) bool {
	if reader == "" || reader != s.pairedReader || s.pairedWriter == "" {
		return false
	}
	actual, err := filepath.EvalSymlinks(writer)
	return err == nil && actual == s.pairedWriter &&
		(writer == actual || writer == filepath.Join(s.packageRoot, "bin", "snajpagent"))
}

// History Activity is qualified with the paired reader in the serving release.
// A continues to use its separately retained reader and protocol.
func (s *portalServingSelection) supportsHistoryActivity(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader
}

func (s *portalServingSelection) supportsHistoryNativePlain(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingNativePlainReader
}

func (s *portalServingSelection) supportsHistoryTimerDue(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingTimerDueReader
}

func (s *portalServingSelection) supportsHistoryGoalField(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingGoalFieldReader
}

func (s *portalServingSelection) supportsHistoryReadSteps(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingReadStepsReader
}

func (s *portalServingSelection) supportsHistorySessionTiming(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingSessionTimingReader
}
