package main

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/history"
)

var errPortalServingSelection = errors.New("workspace portal serving selection is unavailable")

// Supplied at build time for an exact, reviewed passive-reader package.
var portalServingNativePlainReader string
var portalServingTimerDueReader string
var portalServingEarlierReader string
var portalServingEarlierFrontierReader string
var portalServingGoalFieldReader string
var portalServingReadStepsReader string
var portalServingSessionTimingReader string
var portalServingPrimaryReader string
var portalServingPrimaryReadStepsReader string
var portalServingPrimarySessionTimingReader string

type portalServingSelection struct {
	executable, packageRoot, reader, writer           string
	freshManagedNew, useOwnWriter                     bool
	pairedWriter, primaryWriter, pairedReader         string
	declaredPrimary, previousPrimary, savedPrimary    string
	previousPrimaryWriter, savedPrimaryWriter         string
	primaryReader, originalPrimaryReader              string
	legacyFailedDirectReader, boundFailedDirectReader string
	check                                             func() error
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
	return app != "" && (app == s.packageRoot || app == s.primaryPackage() || app == s.previousPrimary || app == s.savedPrimary)
}

// Intake is owned by the fresh primary for New and by the previous
// primary for Whole Fork when present. Both still depend on the incumbent.
func (s *portalServingSelection) intakePackages(app string) []string {
	if app == "" || app != s.primaryPackage() && app != s.previousPrimary {
		return nil
	}
	packages := []string{app}
	if app == s.primaryPackage() {
		if s.savedPrimary != "" {
			packages = append(packages, s.savedPrimary)
		}
		if s.previousPrimary != "" {
			packages = append(packages, s.previousPrimary)
		}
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
		actual != s.primaryWriter && actual != s.previousPrimaryWriter && actual != s.savedPrimaryWriter ||
		s.reader == "" || s.check() != nil {
		return "", errPortalServingSelection
	}
	if actual == s.primaryWriter && s.savedPrimary != "" {
		if !s.supportsPrimaryHistoryReader(s.primaryReader) {
			return "", errPortalServingSelection
		}
		return s.primaryReader, nil
	}
	if actual != s.writer && s.pairedReader != "" {
		return s.pairedReader, nil
	}
	return s.reader, nil
}

func (s *portalServingSelection) failedDirectReaderMode(writer, reader string) history.FailedDirectProofMode {
	if writer == "" || reader == "" {
		return 0
	}
	actual, err := filepath.EvalSymlinks(writer)
	if err != nil {
		return 0
	}
	// The receipt pin carries the app's writer link. Keep it tied to its
	// own slot even if it now resolves to another qualified writer.
	switch {
	case actual == s.pairedWriter && reader == s.legacyFailedDirectReader &&
		(writer == actual || writer == filepath.Join(s.packageRoot, "bin", "snajpagent")):
		return history.FailedDirectLegacy
	case actual == s.primaryWriter && reader == s.boundFailedDirectReader &&
		(writer == actual || writer == filepath.Join(s.primaryPackage(), "bin", "snajpagent")):
		return history.FailedDirectBound
	}
	return 0
}

// History Activity is qualified with the paired reader in the serving release.
// A continues to use its separately retained reader and protocol.
func (s *portalServingSelection) supportsHistoryActivity(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader || s.supportsPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsPrimaryHistoryReader(reader string) bool {
	return s.declaredPrimary != "" && s.savedPrimary != "" && reader != "" &&
		reader == s.primaryReader && reader == portalServingPrimaryReader
}

func (s *portalServingSelection) supportsHistoryNativePlain(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingNativePlainReader || s.supportsPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsHistoryTimerDue(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingTimerDueReader || s.supportsPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsHistoryEarlier(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingEarlierReader
}

func (s *portalServingSelection) supportsHistoryEarlierFrontier(reader string) bool {
	return s.supportsHistoryEarlier(reader) && reader == portalServingEarlierFrontierReader
}

func (s *portalServingSelection) supportsHistoryGoalField(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingGoalFieldReader || s.supportsPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsHistoryReadSteps(reader string) bool {
	return (reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingReadStepsReader) ||
		(s.supportsPrimaryHistoryReader(reader) && reader == portalServingPrimaryReadStepsReader)
}

func (s *portalServingSelection) supportsHistorySessionTiming(reader string) bool {
	return (reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingSessionTimingReader) ||
		(s.supportsPrimaryHistoryReader(reader) && reader == portalServingPrimarySessionTimingReader)
}
