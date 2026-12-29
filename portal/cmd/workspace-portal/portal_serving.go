package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"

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
var portalServingSavedRReader string
var portalServingSavedRReadStepsReader string
var portalServingSavedRSessionTimingReader string
var portalServingSavedNReader string
var portalServingSavedNReadStepsReader string
var portalServingSavedNSessionTimingReader string
var portalServingUpdatePackage string
var portalServingUpdateRoomVerifier string
var portalServingUpdateRoomVerifierSHA256 string
var portalServingRecoveryPackage string
var portalServingRecoveryWriterSHA256 string
var portalServingRecoveryIntervalReader string
var portalServingRecoveryIntervalReaderSHA256 string
var portalServingRecoveryDurableSend string

type portalServingOrdinaryPredecessor struct {
	App               string `json:"app"`
	WriterSHA256      string `json:"writerSHA256"`
	BoundFailedDirect bool   `json:"boundFailedDirect"`
	writer            string
	previous          string
}

type retainedNative struct {
	writer string
	digest string
}

type portalServingSelection struct {
	executable, packageRoot, reader, writer           string
	freshManagedNew, useOwnWriter                     bool
	pairedWriter, primaryWriter, pairedReader         string
	declaredPrimary, previousPrimary, savedPrimary    string
	savedR, savedRWriter                              string
	savedN, savedNWriter                              string
	ordinaryPredecessors                              []portalServingOrdinaryPredecessor
	recoveryPackage, recoveryWriter, recoveryReader   string
	updatePackage, updateWriter, updateReader         string
	updateHost                                        string
	updateSources                                     []string
	retainedUpdates                                   []string
	retainedNatives                                   map[string]retainedNative
	previousPrimaryWriter, savedPrimaryWriter         string
	savedRReader, originalSavedRReader                string
	savedNReader, originalSavedNReader                string
	primaryReader, originalPrimaryReader              string
	legacyFailedDirectReader, boundFailedDirectReader string
	savedRFailedDirectReader                          string
	savedNFailedDirectReader                          string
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
	return app != "" && (app == s.packageRoot || app == s.primaryPackage() || app == s.previousPrimary || app == s.savedPrimary || app == s.savedN || app == s.savedR || s.ordinaryPredecessor(app) != nil)
}

func (s *portalServingSelection) ordinaryPredecessor(app string) *portalServingOrdinaryPredecessor {
	for i := range s.ordinaryPredecessors {
		if s.ordinaryPredecessors[i].App == app {
			return &s.ordinaryPredecessors[i]
		}
	}
	return nil
}

// Intake is owned by the fresh primary for New and by the previous
// primary for Whole Fork when present. Both still depend on the incumbent.
func (s *portalServingSelection) intakePackages(app string) []string {
	if app == "" || app != s.primaryPackage() && app != s.previousPrimary {
		return nil
	}
	packages := []string{app}
	if app == s.primaryPackage() {
		for _, predecessor := range s.ordinaryPredecessors {
			packages = append(packages, predecessor.App)
		}
		if s.savedR != "" {
			packages = append(packages, s.savedR)
		}
		if s.savedN != "" {
			packages = append(packages, s.savedN)
		}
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
	if s.isUpdateWriterLink(writer) {
		if err != nil || actual != s.updateNative(filepath.Dir(filepath.Dir(writer))) || s.updateReader == "" || s.check() != nil {
			return "", errPortalServingSelection
		}
		return s.updateReader, ctx.Err()
	}
	if err == nil {
		for _, predecessor := range s.ordinaryPredecessors {
			if actual == predecessor.writer && actual != s.primaryWriter || writer == filepath.Join(predecessor.App, "bin", "snajpagent") {
				if actual != predecessor.writer || writer != filepath.Join(predecessor.App, "bin", "snajpagent") ||
					!s.supportsPrimaryHistoryReader(s.primaryReader) || s.check() != nil {
					return "", errPortalServingSelection
				}
				return s.primaryReader, nil
			}
		}
	}
	if err != nil || actual != s.writer && actual != s.pairedWriter &&
		actual != s.primaryWriter && actual != s.previousPrimaryWriter &&
		actual != s.savedPrimaryWriter && actual != s.savedNWriter && actual != s.savedRWriter ||
		s.reader == "" || s.check() != nil {
		return "", errPortalServingSelection
	}
	if s.savedN != "" && (writer == filepath.Join(s.primaryPackage(), "bin", "snajpagent") && actual != s.primaryWriter ||
		writer == filepath.Join(s.savedN, "bin", "snajpagent") && actual != s.savedNWriter ||
		s.savedR != "" && writer == filepath.Join(s.savedR, "bin", "snajpagent") && actual != s.savedRWriter) {
		return "", errPortalServingSelection
	}
	switch {
	case s.savedR != "" && actual == s.savedRWriter:
		if !matchesServingWriter(writer, actual, s.savedR) || !s.supportsSavedRHistoryReader(s.savedRReader) {
			return "", errPortalServingSelection
		}
		return s.savedRReader, nil
	case s.savedN != "" && actual == s.savedNWriter:
		if !matchesServingWriter(writer, actual, s.savedN) || !s.supportsSavedNHistoryReader(s.savedNReader) {
			return "", errPortalServingSelection
		}
		return s.savedNReader, nil
	case actual == s.primaryWriter && s.savedPrimary != "":
		if !s.matchesPrimaryHistoryWriter(writer, actual) || !s.supportsPrimaryHistoryReader(s.primaryReader) {
			return "", errPortalServingSelection
		}
		return s.primaryReader, nil
	}
	if actual != s.writer && s.pairedReader != "" {
		return s.pairedReader, nil
	}
	return s.reader, nil
}

func (s *portalServingSelection) matchesPrimaryHistoryWriter(writer, actual string) bool {
	if len(s.ordinaryPredecessors) != 0 {
		return writer == filepath.Join(s.primaryPackage(), "bin", "snajpagent")
	}
	return matchesServingWriter(writer, actual, s.primaryPackage())
}

// Only the checked recovered interval uses the recovery reader. Ordinary
// History and its capability predicates keep their original selection.
func (s *portalServingSelection) openRecoveryIntervalReader(ctx context.Context, app, writer string) (string, error) {
	if ctx.Err() != nil || app == "" || app != s.recoveryPackage ||
		s.recoveryWriter == "" || s.recoveryReader == "" || s.check == nil {
		return "", errPortalServingSelection
	}
	actual, err := filepath.EvalSymlinks(writer)
	if err != nil || actual != s.recoveryWriter || !matchesServingWriter(writer, actual, s.recoveryPackage) ||
		s.check() != nil {
		return "", errPortalServingSelection
	}
	return s.recoveryReader, ctx.Err()
}

func (s *portalServingSelection) attachCLI() string {
	app := filepath.Dir(filepath.Dir(s.executable))
	if s.declaredPrimary != "" && s.updatePackage == "" {
		app = s.primaryPackage()
	}
	return filepath.Join(app, "bin", "dev-session")
}

// A receipt carries the app's writer link; a different app or alias cannot
// borrow the native executable's reader qualification.
func matchesServingWriter(writer, actual, app string) bool {
	return writer == actual || app != "" && writer == filepath.Join(app, "bin", "snajpagent")
}

func (s *portalServingSelection) isUpdateWriterLink(writer string) bool {
	// The target shares a native executable. Each app owns its own receipts.
	app := filepath.Dir(filepath.Dir(writer))
	return s.isUpdateApp(app) && writer == filepath.Join(app, "bin", "snajpagent")
}

// Retained applications can use distinct, independently verified writers.
func (s *portalServingSelection) updateNative(app string) string {
	if app == s.updatePackage {
		return s.updateWriter
	}
	if slices.Contains(s.retainedUpdates, app) {
		if s.retainedNatives != nil {
			return s.retainedNatives[app].writer
		}
		return s.primaryWriter
	}
	return ""
}

func (s *portalServingSelection) isUpdateApp(app string) bool {
	return app != "" && (app == s.updatePackage || slices.Contains(s.retainedUpdates, app))
}

func (s *portalServingSelection) failedDirectReaderMode(writer, reader string) history.FailedDirectProofMode {
	if writer == "" || reader == "" {
		return 0
	}
	actual, err := filepath.EvalSymlinks(writer)
	if err != nil {
		return 0
	}
	if s.isUpdateWriterLink(writer) {
		if len(s.updateSources) > 0 && reader == s.boundFailedDirectReader && reader == s.updateReader &&
			actual == s.updateNative(filepath.Dir(filepath.Dir(writer))) {
			return history.FailedDirectBound
		}
		return 0
	}
	for _, predecessor := range s.ordinaryPredecessors {
		if actual == predecessor.writer && writer != filepath.Join(s.primaryPackage(), "bin", "snajpagent") {
			if predecessor.BoundFailedDirect && reader == s.primaryReader &&
				s.supportsPrimaryHistoryReader(reader) && writer == filepath.Join(predecessor.App, "bin", "snajpagent") {
				return history.FailedDirectBound
			}
			return 0
		}
	}
	// The receipt pin carries the app's writer link. Keep it tied to its
	// own slot even if it now resolves to another qualified writer.
	switch {
	case actual == s.pairedWriter && reader == s.legacyFailedDirectReader &&
		matchesServingWriter(writer, actual, s.packageRoot):
		return history.FailedDirectLegacy
	case actual == s.primaryWriter && reader == s.boundFailedDirectReader &&
		s.matchesPrimaryHistoryWriter(writer, actual):
		return history.FailedDirectBound
	case s.savedR != "" && actual == s.savedRWriter && reader == s.savedRFailedDirectReader &&
		matchesServingWriter(writer, actual, s.savedR):
		return history.FailedDirectBound
	case s.savedN != "" && actual == s.savedNWriter && reader == s.savedNFailedDirectReader &&
		matchesServingWriter(writer, actual, s.savedN):
		return history.FailedDirectBound
	}
	return 0
}

// History Activity is qualified with the paired reader in the serving release.
// A continues to use its separately retained reader and protocol.
func (s *portalServingSelection) supportsHistoryActivity(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader || s.supportsQualifiedPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsQualifiedPrimaryHistoryReader(reader string) bool {
	return s.supportsPrimaryHistoryReader(reader) || s.supportsSavedRHistoryReader(reader) || s.supportsSavedNHistoryReader(reader)
}

func (s *portalServingSelection) supportsSavedRHistoryReader(reader string) bool {
	return s.declaredPrimary != "" && s.savedR != "" && reader != "" &&
		reader == s.savedRReader && reader == portalServingSavedRReader
}

func (s *portalServingSelection) supportsSavedNHistoryReader(reader string) bool {
	return s.declaredPrimary != "" && s.savedN != "" && reader != "" &&
		reader == s.savedNReader && reader == portalServingSavedNReader
}

func (s *portalServingSelection) supportsPrimaryHistoryReader(reader string) bool {
	return s.declaredPrimary != "" && s.savedPrimary != "" && reader != "" &&
		reader == s.primaryReader && reader == portalServingPrimaryReader
}

func (s *portalServingSelection) supportsHistoryNativePlain(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingNativePlainReader || s.supportsQualifiedPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsHistoryTimerDue(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingTimerDueReader || s.supportsQualifiedPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsHistoryEarlier(reader string) bool {
	return reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingEarlierReader
}

func (s *portalServingSelection) supportsHistoryEarlierFrontier(reader string) bool {
	return s.supportsHistoryEarlier(reader) && reader == portalServingEarlierFrontierReader
}

func (s *portalServingSelection) supportsHistoryGoalField(reader string) bool {
	return s.supportsHistoryActivity(reader) && reader == portalServingGoalFieldReader || s.supportsQualifiedPrimaryHistoryReader(reader)
}

func (s *portalServingSelection) supportsHistoryReadSteps(reader string) bool {
	return (reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingReadStepsReader) ||
		(s.supportsPrimaryHistoryReader(reader) && reader == portalServingPrimaryReadStepsReader) ||
		(s.supportsSavedRHistoryReader(reader) && reader == portalServingSavedRReadStepsReader) ||
		(s.supportsSavedNHistoryReader(reader) && reader == portalServingSavedNReadStepsReader)
}

func (s *portalServingSelection) supportsHistorySessionTiming(reader string) bool {
	return (reader != "" && reader == s.pairedReader && reader != s.reader && reader == portalServingSessionTimingReader) ||
		(s.supportsPrimaryHistoryReader(reader) && reader == portalServingPrimarySessionTimingReader) ||
		(s.supportsSavedRHistoryReader(reader) && reader == portalServingSavedRSessionTimingReader) ||
		(s.supportsSavedNHistoryReader(reader) && reader == portalServingSavedNSessionTimingReader)
}
