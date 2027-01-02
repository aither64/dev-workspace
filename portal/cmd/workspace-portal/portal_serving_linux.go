//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/aither64/dev-workspace/portal/internal/agentteams"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
	"golang.org/x/sys/unix"
)

// Qualified viewer builds bind the retained passive reader's measured ELF.
var portalServingRetainedReaderSHA256 string

// These remain empty until the corrected writer and reader are qualified
// together and their executable digests are supplied by the serving build.
var portalServingBoundFailedDirectWriterSHA256 string
var portalServingBoundFailedDirectReaderSHA256 string
var portalServingSavedRFailedDirectWriterSHA256 string
var portalServingSavedRFailedDirectReaderSHA256 string
var portalServingOrdinaryWriterSHA256 string
var portalServingOrdinaryOwnReaderSHA256 string
var portalServingOrdinaryViewerReaderSHA256 string
var portalServingOrdinaryPredecessorFile string
var portalServingSavedNFailedDirectWriterSHA256 string
var portalServingSavedNFailedDirectReaderSHA256 string

type portalServingDeclaration struct {
	Schema                 int    `json:"schema"`
	WorkspaceName          string `json:"workspaceName"`
	WorkspaceRoot          string `json:"workspaceRoot"`
	RuntimeRoot            string `json:"runtimeRoot"`
	Reader                 string `json:"reader"`
	FreshManagedNew        bool   `json:"freshManagedNew,omitempty"`
	PairedPackage          string `json:"pairedPackage,omitempty"`
	UseOwnWriter           bool   `json:"useOwnWriter,omitempty"`
	PrimaryPackage         string `json:"primaryPackage,omitempty"`
	PreviousPrimaryPackage string `json:"previousPrimaryPackage,omitempty"`
	RecoveryPackage        string `json:"recoveryPackage,omitempty"`
	UpdatePackage          string `json:"updatePackage,omitempty"`
	UpdateHost             string `json:"updateHost,omitempty"`
}

func openPortalServingSelection(options serveOptions, allowServeOnly bool) (*portalServingSelection, error) {
	if !options.compatibleServing {
		return nil, nil
	}
	selection, err := readPortalServingPair(options, allowServeOnly)
	if err != nil {
		return nil, err
	}
	if err := bindPortalServingLinks(options, selection); err != nil {
		return nil, err
	}
	return selection, nil
}

func bindPortalServingLinks(options serveOptions, selection *portalServingSelection) error {
	profile, err := readCommunicationProfileIdentity(options.hostProfile)
	if err != nil {
		return errPortalServingSelection
	}
	home := options.servingLinksHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if !canonicalAbsolutePath(home) {
		return errPortalServingSelection
	}
	name := "workspace-portal@" + options.workspaceName + ".service"
	unitLink := filepath.Join(home, ".config/systemd/user", name)
	root := selection.packageRoot
	unit := filepath.Join(root, "share/dev-workspace/portal-serving", name)
	selection.check = func() error {
		if err := checkPortalServingSelection(options.hostProfile, profile, options.packageRoot, unitLink, unit); err != nil {
			return err
		}
		if selection.freshManagedNew {
			target, err := os.Readlink(filepath.Join(home, "bin", "dev-session"))
			if err != nil || target != filepath.Join(root, "bin", "dev-session") {
				return errPortalServingSelection
			}
		}
		return nil
	}
	return selection.check()
}

// The host checks the profile and unit separately before changing the link.
// Preflight only reads the immutable executable and native pair used at serve.
func checkPortalServingPair(args []string) error {
	if len(args) != 3 {
		return errPortalServingSelection
	}
	_, err := readPortalServingPair(serveOptions{workspaceName: args[0], workspace: args[1], packageRoot: args[2]}, false)
	return err
}

func servingDeclarationFile(root string) string {
	replay := filepath.Join(root, "share/dev-workspace/portal-serving-replay.json")
	if _, err := os.Lstat(replay); !os.IsNotExist(err) {
		return replay
	}
	join := filepath.Join(root, "share/dev-workspace/portal-serving-join.json")
	if _, err := os.Lstat(join); !os.IsNotExist(err) {
		return join
	}
	room := filepath.Join(root, "share/dev-workspace/portal-serving-room.json")
	if _, err := os.Lstat(room); !os.IsNotExist(err) {
		return room
	}
	primary := filepath.Join(root, "share/dev-workspace/portal-serving-primary.json")
	if _, err := os.Lstat(primary); !os.IsNotExist(err) {
		return primary
	}
	active := filepath.Join(root, "share/dev-workspace/portal-serving-active.json")
	if _, err := os.Lstat(active); !os.IsNotExist(err) {
		return active
	}
	viewer := filepath.Join(root, "share/dev-workspace/portal-serving-viewer.json")
	if _, err := os.Lstat(viewer); !os.IsNotExist(err) {
		return viewer
	}
	live := filepath.Join(root, "share/dev-workspace/portal-serving-live.json")
	if _, err := os.Lstat(live); !os.IsNotExist(err) {
		return live
	}
	latest := filepath.Join(root, "share/dev-workspace/portal-serving-latest.json")
	if _, err := os.Lstat(latest); !os.IsNotExist(err) {
		return latest
	}
	selected := filepath.Join(root, "share/dev-workspace/portal-serving-selected.json")
	if _, err := os.Lstat(selected); !os.IsNotExist(err) {
		return selected
	}
	current := filepath.Join(root, "share/dev-workspace/portal-serving-current.json")
	if _, err := os.Lstat(current); os.IsNotExist(err) {
		return filepath.Join(root, "share/dev-workspace/portal-serving.json")
	}
	return current
}

func readPortalServingPair(options serveOptions, allowServeOnly bool) (*portalServingSelection, error) {
	executable, err := os.Executable()
	if err != nil || !snajpagentStoreProgram(executable, "workspace-portal") {
		return nil, errPortalServingSelection
	}
	selection, err := readPortalServingPackage(options, executable, allowServeOnly, func(root string) ([]byte, error) {
		return readSnajpagentAuthorityFile(servingDeclarationFile(root), 0)
	})
	if err != nil {
		return nil, err
	}
	if selection.recoveryPackage != portalServingRecoveryPackage || selection.selectUpdateTarget(executable, portalServingUpdatePackage) != nil {
		return nil, errPortalServingSelection
	}
	if selection.recoveryPackage == "" && (portalServingRecoveryIntervalReader != "" ||
		portalServingRecoveryWriterSHA256 != "" || portalServingRecoveryIntervalReaderSHA256 != "") {
		return nil, errPortalServingSelection
	}
	writer, err := snajpagentReadNative(options.packageRoot)
	if err != nil {
		return nil, errPortalServingSelection
	}
	// The own-writer package supplies the CLI and supervisor. The viewer
	// supplies both passive readers for serving this successor chain.
	if allowServeOnly && selection.useOwnWriter && selection.savedPrimary != "" {
		return nil, errPortalServingSelection
	}
	readers := []string{selection.reader, selection.pairedReader, selection.primaryReader,
		selection.originalPrimaryReader, selection.savedRReader, selection.originalSavedRReader,
		selection.savedNReader, selection.originalSavedNReader}
	for _, reader := range readers {
		if err := checkPortalServingReader(reader, writer); err != nil {
			return nil, err
		}
	}
	selection.writer = writer
	if !selection.hasSeparatePrimary() {
		if err := selection.checkPrimaryHistoryReader(snajpagentDirectWriterDigest); err != nil {
			return nil, err
		}
		return selection, nil
	}
	writers := []string{writer}
	for _, app := range []struct {
		root string
		path *string
	}{
		{selection.packageRoot, &selection.pairedWriter},
		{selection.primaryPackage(), &selection.primaryWriter},
		{selection.savedR, &selection.savedRWriter},
		{selection.savedN, &selection.savedNWriter},
		{selection.savedPrimary, &selection.savedPrimaryWriter},
		{selection.previousPrimary, &selection.previousPrimaryWriter},
		{selection.recoveryPackage, &selection.recoveryWriter},
	} {
		if app.root == "" {
			continue
		}
		native, err := snajpagentReadNative(app.root)
		if err != nil || slices.Contains(writers, native) || slices.Contains(readers, native) {
			return nil, errPortalServingSelection
		}
		*app.path = native
		writers = append(writers, native)
	}
	for i := range selection.ordinaryPredecessors {
		predecessor := &selection.ordinaryPredecessors[i]
		native, err := snajpagentReadNative(predecessor.App)
		predecessor.writer = native
		if err != nil || slices.Contains(writers, native) && !selection.sharedOrdinaryWriter(i) || slices.Contains(readers, native) {
			return nil, errPortalServingSelection
		}
		writers = append(writers, native)
	}
	if selection.recoveryPackage != "" {
		ok, err := supervisor.ReadRoomRecoveryMarker(selection.recoveryPackage)
		reader := portalServingRecoveryIntervalReader
		if err != nil || !ok || !snajpagentStoreProgram(reader, "snajpagent") ||
			slices.Contains(readers, reader) || slices.Contains(writers, reader) ||
			checkPortalServingReader(reader, selection.recoveryWriter) != nil ||
			portalServingRecoveryWriterSHA256 == "" ||
			snajpagentDirectWriterDigest(selection.recoveryWriter) != portalServingRecoveryWriterSHA256 ||
			portalServingRecoveryIntervalReaderSHA256 == "" ||
			snajpagentDirectWriterDigest(reader) != portalServingRecoveryIntervalReaderSHA256 {
			return nil, errPortalServingSelection
		}
		selection.recoveryReader = reader
		if selection.savedR != "" {
			marker, err := readSnajpagentRecoveryPair(selection.recoveryPackage)
			if err != nil || marker.Reader != reader {
				return nil, errPortalServingSelection
			}
			if _, err := checkSnajpagentRecoverySources(selection, selection.savedPrimary, selection.recoveryPackage, marker); err != nil {
				return nil, errPortalServingSelection
			}
		}
	}
	if err := selection.checkRetainedHistoryReader(snajpagentDirectWriterDigest); err != nil {
		return nil, err
	}
	if err := selection.checkPrimaryHistoryReader(snajpagentDirectWriterDigest); err != nil {
		return nil, err
	}
	if selection.updatePackage != "" {
		if err := selection.checkUpdateTarget(); err != nil {
			return nil, err
		}
	}
	if selection.savedR != "" {
		if enabled, err := supervisor.ReadRoomRecoveryMarker(selection.primaryPackage()); err != nil || !enabled {
			return nil, errPortalServingSelection
		}
	}
	return selection, nil
}

const (
	originalBWriterSHA256       = "5a1c448ffb345ddd3b7984a140972736d285e87aa41a3d1973fc7da43d8b2562" // f8710c27
	originalNWriterSHA256       = "bcd9a8ddc4fb8412a42c682eac5195623be2fa81bf8b59cf1327ecfd80ae785e" // a3b672cd
	originalNOwnReaderSHA256    = "6924e59d074d2ebed099d1cebefb1ec69c923c5ecb2bcf39af362ac1e3dd0b3b" // 0cca80ce
	originalNViewerReaderSHA256 = "39e9e319bacf2910fd96827c8c5c0a1bfc4d58c07117c78b292fde35e97118e5" // 4dff61b1
	rebasedWriterSHA256         = "4832a21fac162be99889698a089eac67773ffcf10a8edcd63c8bde62e2bc5f42" // 37f4aa8e
	rebasedOwnReaderSHA256      = "21e27c65f9ced950590723f3395651e819b78570da2c9293104ee6d5ffefefca" // 7a03f41c
	rebasedViewerReaderSHA256   = "9f01499471dc03f5ba3736a6743a4e7462995c9ec8bb959e77d53a3433e6e012" // 6b462bdd
)

func (s *portalServingSelection) checkRetainedHistoryReader(digest func(string) string) error {
	steps, timing := portalServingReadStepsReader != "", portalServingSessionTimingReader != ""
	earlier, earlierFrontier := portalServingEarlierReader != "", portalServingEarlierFrontierReader != ""
	if portalServingRetainedReaderSHA256 == "" && !steps && !timing && !earlier && !earlierFrontier {
		return nil
	}
	reader := s.pairedReader
	if reader == "" || reader == s.reader || portalServingRetainedReaderSHA256 == "" ||
		steps && !s.supportsHistoryReadSteps(reader) || timing && !s.supportsHistorySessionTiming(reader) ||
		earlier && (!steps || !s.supportsHistoryEarlier(reader)) ||
		earlierFrontier && !s.supportsHistoryEarlierFrontier(reader) ||
		digest(reader) != portalServingRetainedReaderSHA256 || s.pairedWriter == "" || digest(s.pairedWriter) != originalBWriterSHA256 {
		return errPortalServingSelection
	}
	return nil
}

// A fresh N viewer binds a new passive executable beside the original N
// declaration. The own-writer package and its command path remain independent.
func (s *portalServingSelection) checkPrimaryHistoryReader(digest func(string) string) error {
	if s.savedR != "" {
		return s.checkOrdinaryHistoryReaders(digest)
	}
	if s.hasSavedRReaderFlags() || portalServingOrdinaryWriterSHA256 != "" ||
		portalServingOrdinaryOwnReaderSHA256 != "" || portalServingOrdinaryViewerReaderSHA256 != "" || len(s.ordinaryPredecessors) != 0 {
		return errPortalServingSelection
	}
	if s.savedN != "" {
		return s.checkRebasedHistoryReaders(digest)
	}
	if s.hasSavedNReaderFlags() || s.primaryWriter != "" && digest(s.primaryWriter) == rebasedWriterSHA256 {
		return errPortalServingSelection
	}
	steps, timing := portalServingPrimaryReadStepsReader, portalServingPrimarySessionTimingReader
	if s.savedPrimary == "" || s.useOwnWriter {
		if portalServingPrimaryReader == "" && steps == "" && timing == "" {
			return nil
		}
		return errPortalServingSelection
	}
	if !s.supportsPrimaryHistoryReader(s.primaryReader) || s.originalPrimaryReader == "" ||
		s.originalPrimaryReader == s.primaryReader || s.originalPrimaryReader == s.reader || s.originalPrimaryReader == s.pairedReader ||
		steps != "" && steps != s.primaryReader || timing != "" && timing != s.primaryReader ||
		portalServingBoundFailedDirectWriterSHA256 == "" || portalServingBoundFailedDirectReaderSHA256 == "" ||
		digest(s.originalPrimaryReader) != originalNOwnReaderSHA256 ||
		digest(s.primaryReader) != portalServingBoundFailedDirectReaderSHA256 ||
		digest(s.primaryWriter) != portalServingBoundFailedDirectWriterSHA256 {
		return errPortalServingSelection
	}
	return nil
}

func (s *portalServingSelection) hasSavedRReaderFlags() bool {
	return portalServingSavedRReader != "" || portalServingSavedRReadStepsReader != "" ||
		portalServingSavedRSessionTimingReader != "" || portalServingSavedRFailedDirectWriterSHA256 != "" ||
		portalServingSavedRFailedDirectReaderSHA256 != ""
}

// A supervisor-only release keeps the exact native executable. Check the
// same pair when validating both the store links and their binary digests.
func (s *portalServingSelection) sharedOrdinaryWriter(i int) bool {
	p := s.ordinaryPredecessors[i]
	// A given writer can occur only in one consecutive run of supervisors.
	first := 0
	for first < i && s.ordinaryPredecessors[first].writer == s.primaryWriter &&
		s.ordinaryPredecessors[first].WriterSHA256 == portalServingOrdinaryWriterSHA256 {
		first++
	}
	if i == first {
		return p.writer == s.primaryWriter && p.WriterSHA256 == portalServingOrdinaryWriterSHA256
	}
	// The cycle writer was shipped with one supervisor.
	if portalServingOrdinaryWriterSHA256 == steerWriterSHA256 && s.ordinaryPredecessors[first].WriterSHA256 == cycleWriterSHA256 {
		first++
	}
	if retainedPrimary(imageWriterSHA256) {
		image := first
		for first < i && s.ordinaryPredecessors[first].WriterSHA256 == imageWriterSHA256 &&
			s.ordinaryPredecessors[first].writer == s.ordinaryPredecessors[image].writer {
			first++
		}
		if first == i && first > image {
			return p.WriterSHA256 == imageWriterSHA256 && p.writer == s.ordinaryPredecessors[image].writer
		}
	}
	if i == first+1 && retainedPrimary(updateBaseWriterSHA256) {
		prev := s.ordinaryPredecessors[first]
		return p.writer == prev.writer && p.WriterSHA256 == updateBaseWriterSHA256 && prev.WriterSHA256 == p.WriterSHA256
	}
	return false
}

// The successor has an independent native and passive-reader identity. Its
// proof must never be inferred from that of the retained R owner.
func (s *portalServingSelection) checkOrdinaryHistoryReaders(digest func(string) string) error {
	if portalServingOrdinaryWriterSHA256 == "" || portalServingOrdinaryOwnReaderSHA256 == "" ||
		digest(s.pairedWriter) != originalBWriterSHA256 || digest(s.primaryWriter) != portalServingOrdinaryWriterSHA256 ||
		digest(s.savedRWriter) != rebasedWriterSHA256 || digest(s.originalSavedRReader) != rebasedOwnReaderSHA256 ||
		digest(s.savedNWriter) != originalNWriterSHA256 || digest(s.originalSavedNReader) != originalNOwnReaderSHA256 ||
		digest(s.savedPrimaryWriter) != originalHWriterSHA256 || digest(s.previousPrimaryWriter) != originalDWriterSHA256 {
		return errPortalServingSelection
	}
	seen := []string{portalServingOrdinaryWriterSHA256, originalBWriterSHA256, rebasedWriterSHA256,
		originalNWriterSHA256, originalHWriterSHA256, originalDWriterSHA256}
	for i, predecessor := range s.ordinaryPredecessors {
		if digest(predecessor.writer) != predecessor.WriterSHA256 || slices.Contains(seen, predecessor.WriterSHA256) && !s.sharedOrdinaryWriter(i) {
			return errPortalServingSelection
		}
		seen = append(seen, predecessor.WriterSHA256)
	}
	if s.useOwnWriter {
		if digest(s.primaryReader) != portalServingOrdinaryOwnReaderSHA256 || s.hasSavedRReaderFlags() ||
			s.hasSavedNReaderFlags() || portalServingOrdinaryViewerReaderSHA256 != "" ||
			portalServingPrimaryReader != "" || portalServingPrimaryReadStepsReader != "" ||
			portalServingPrimarySessionTimingReader != "" || portalServingBoundFailedDirectWriterSHA256 != "" ||
			portalServingBoundFailedDirectReaderSHA256 != "" {
			return errPortalServingSelection
		}
		return nil
	}
	if !s.supportsPrimaryHistoryReader(s.primaryReader) || !s.supportsSavedRHistoryReader(s.savedRReader) ||
		!s.supportsSavedNHistoryReader(s.savedNReader) || portalServingOrdinaryViewerReaderSHA256 == "" ||
		digest(s.originalPrimaryReader) != portalServingOrdinaryOwnReaderSHA256 ||
		digest(s.primaryReader) != portalServingOrdinaryViewerReaderSHA256 ||
		digest(s.savedRReader) != rebasedViewerReaderSHA256 || digest(s.savedNReader) != originalNViewerReaderSHA256 ||
		portalServingSavedRFailedDirectWriterSHA256 != rebasedWriterSHA256 ||
		portalServingSavedRFailedDirectReaderSHA256 != rebasedViewerReaderSHA256 ||
		portalServingSavedNFailedDirectWriterSHA256 != originalNWriterSHA256 ||
		portalServingSavedNFailedDirectReaderSHA256 != originalNViewerReaderSHA256 ||
		portalServingPrimaryReadStepsReader != "" && portalServingPrimaryReadStepsReader != s.primaryReader ||
		portalServingPrimarySessionTimingReader != "" && portalServingPrimarySessionTimingReader != s.primaryReader ||
		portalServingSavedRReadStepsReader != "" && portalServingSavedRReadStepsReader != s.savedRReader ||
		portalServingSavedRSessionTimingReader != "" && portalServingSavedRSessionTimingReader != s.savedRReader ||
		portalServingSavedNReadStepsReader != "" && portalServingSavedNReadStepsReader != s.savedNReader ||
		portalServingSavedNSessionTimingReader != "" && portalServingSavedNSessionTimingReader != s.savedNReader {
		return errPortalServingSelection
	}
	if (portalServingBoundFailedDirectWriterSHA256 != "" || portalServingBoundFailedDirectReaderSHA256 != "") &&
		!ordinaryBoundDirectProof() {
		return errPortalServingSelection
	}
	if len(s.ordinaryPredecessors) != 0 &&
		(portalServingPrimaryReadStepsReader != s.primaryReader || portalServingPrimarySessionTimingReader != s.primaryReader) {
		return errPortalServingSelection
	}
	return nil
}

func ordinaryBoundDirectProof() bool {
	return portalServingOrdinaryWriterSHA256 != "" && portalServingOrdinaryViewerReaderSHA256 != "" &&
		portalServingBoundFailedDirectWriterSHA256 == portalServingOrdinaryWriterSHA256 &&
		portalServingBoundFailedDirectReaderSHA256 == portalServingOrdinaryViewerReaderSHA256
}

func (s *portalServingSelection) hasSavedNReaderFlags() bool {
	return portalServingSavedNReader != "" || portalServingSavedNReadStepsReader != "" ||
		portalServingSavedNSessionTimingReader != "" || portalServingSavedNFailedDirectWriterSHA256 != "" ||
		portalServingSavedNFailedDirectReaderSHA256 != ""
}

// Tie the longer shape to the exact measured native roles. Only the viewer
// supplies the passive overrides; the own app supplies its declared reader.
func (s *portalServingSelection) checkRebasedHistoryReaders(digest func(string) string) error {
	if digest(s.pairedWriter) != originalBWriterSHA256 || digest(s.primaryWriter) != rebasedWriterSHA256 ||
		digest(s.savedNWriter) != originalNWriterSHA256 || digest(s.savedPrimaryWriter) != originalHWriterSHA256 ||
		digest(s.previousPrimaryWriter) != originalDWriterSHA256 ||
		digest(s.originalSavedNReader) != originalNOwnReaderSHA256 {
		return errPortalServingSelection
	}
	if s.useOwnWriter {
		if digest(s.primaryReader) != rebasedOwnReaderSHA256 || s.hasSavedNReaderFlags() ||
			portalServingPrimaryReader != "" || portalServingPrimaryReadStepsReader != "" ||
			portalServingPrimarySessionTimingReader != "" || portalServingBoundFailedDirectWriterSHA256 != "" ||
			portalServingBoundFailedDirectReaderSHA256 != "" {
			return errPortalServingSelection
		}
		return nil
	}
	if !s.supportsPrimaryHistoryReader(s.primaryReader) || !s.supportsSavedNHistoryReader(s.savedNReader) ||
		digest(s.originalPrimaryReader) != rebasedOwnReaderSHA256 ||
		digest(s.primaryReader) != rebasedViewerReaderSHA256 || digest(s.savedNReader) != originalNViewerReaderSHA256 ||
		portalServingBoundFailedDirectWriterSHA256 != rebasedWriterSHA256 ||
		portalServingBoundFailedDirectReaderSHA256 != rebasedViewerReaderSHA256 ||
		portalServingSavedNFailedDirectWriterSHA256 != originalNWriterSHA256 ||
		portalServingSavedNFailedDirectReaderSHA256 != originalNViewerReaderSHA256 ||
		portalServingPrimaryReadStepsReader != "" && portalServingPrimaryReadStepsReader != s.primaryReader ||
		portalServingPrimarySessionTimingReader != "" && portalServingPrimarySessionTimingReader != s.primaryReader ||
		portalServingSavedNReadStepsReader != "" && portalServingSavedNReadStepsReader != s.savedNReader ||
		portalServingSavedNSessionTimingReader != "" && portalServingSavedNSessionTimingReader != s.savedNReader {
		return errPortalServingSelection
	}
	return nil
}

// A serving executable can declare the incumbent that owns the installed
// links. With useOwnWriter it also supplies its own supervisor and CLI.
func readPortalServingPackage(options serveOptions, executable string, allowServeOnly bool,
	readDeclaration func(string) ([]byte, error)) (*portalServingSelection, error) {
	var predecessors []portalServingOrdinaryPredecessor
	if portalServingOrdinaryPredecessorFile != "" {
		raw, err := readSnajpagentAuthorityFile(portalServingOrdinaryPredecessorFile, 0)
		if err != nil {
			return nil, errPortalServingSelection
		}
		predecessors, err = decodeOrdinaryPredecessors(raw)
		if err != nil {
			return nil, err
		}
	}
	return readPortalServingPackageWithPredecessors(options, executable, allowServeOnly, readDeclaration, predecessors)
}

func decodeOrdinaryPredecessors(data []byte) ([]portalServingOrdinaryPredecessor, error) {
	var rows []json.RawMessage
	if decodeSnajpagentInstalledValue(data, &rows) != nil || len(rows) == 0 {
		return nil, errPortalServingSelection
	}
	pins := make([]portalServingOrdinaryPredecessor, len(rows))
	for i, row := range rows {
		pin := &pins[i]
		if decodeSnajpagentInstalledValue(row, pin) != nil ||
			requireSnajpagentInstalledFields(row, []string{"app", "writerSHA256", "boundFailedDirect"}) != nil ||
			!snajpagentNewStorePath.MatchString(pin.App) || len(pin.WriterSHA256) != 64 ||
			strings.Trim(pin.WriterSHA256, "0123456789abcdef") != "" {
			return nil, errPortalServingSelection
		}
	}
	return pins, nil
}

func readPortalServingPackageWithPredecessors(options serveOptions, executable string, allowServeOnly bool,
	readDeclaration func(string) ([]byte, error), ordinary []portalServingOrdinaryPredecessor) (*portalServingSelection, error) {
	root := filepath.Dir(filepath.Dir(executable))
	raw, err := readDeclaration(root)
	if err != nil {
		return nil, errPortalServingSelection
	}
	decl, err := decodePortalServingDeclaration(raw, options, allowServeOnly)
	if err != nil || root == decl.RuntimeRoot || root == decl.PrimaryPackage || root == decl.PreviousPrimaryPackage || root == decl.RecoveryPackage || root == decl.UpdatePackage {
		return nil, errPortalServingSelection
	}
	selection := &portalServingSelection{executable: executable, packageRoot: root, reader: decl.Reader,
		freshManagedNew: decl.FreshManagedNew, useOwnWriter: decl.UseOwnWriter, declaredPrimary: decl.PrimaryPackage,
		previousPrimary: decl.PreviousPrimaryPackage, recoveryPackage: decl.RecoveryPackage,
		updatePackage: decl.UpdatePackage, updateHost: decl.UpdateHost}
	paired := decl.PairedPackage
	if len(ordinary) != 0 && (!selection.hasSeparatePrimary() || paired == "" || decl.RecoveryPackage != "") {
		return nil, errPortalServingSelection
	}
	if paired == "" {
		return selection, nil
	}
	commandPackage := paired
	if selection.hasSeparatePrimary() {
		commandPackage = selection.primaryPackage()
	}
	if paired == root || ((allowServeOnly || options.devSession != "") &&
		options.devSession != filepath.Join(commandPackage, "bin", "dev-session")) {
		return nil, errPortalServingSelection
	}
	raw, err = readDeclaration(paired)
	if err != nil {
		return nil, errPortalServingSelection
	}
	incumbent, err := decodePortalServingDeclaration(raw, options, false)
	if err != nil || incumbent.UseOwnWriter || incumbent.PairedPackage != "" {
		return nil, errPortalServingSelection
	}
	if incumbent.Reader != decl.Reader || selection.hasSeparatePrimary() {
		if incumbent.Reader == "" || decl.Reader == "" {
			return nil, errPortalServingSelection
		}
		selection.pairedReader = decl.Reader
	}
	var primaryReader string
	if decl.PrimaryPackage != "" {
		primary, err := checkPortalServingPrimary(decl, decl.PrimaryPackage, true, options, readDeclaration)
		previous := primary.PreviousPrimaryPackage
		if err != nil || previous == root || previous == decl.PrimaryPackage {
			return nil, errPortalServingSelection
		}
		selection.previousPrimary = previous
		primaryReader = primary.Reader
	}
	if previous := selection.previousPrimary; previous != "" || len(ordinary) != 0 {
		applications := []string{root, decl.PrimaryPackage, paired, decl.RuntimeRoot}
		chain, err := readPortalServingPredecessors(decl, previous, len(ordinary)+4, applications, options, readDeclaration)
		if err != nil || len(ordinary) != 0 && len(chain) != len(ordinary)+4 {
			return nil, errPortalServingSelection
		}
		for _, owner := range chain {
			applications = append(applications, owner.root)
		}
		ownReader := primaryReader
		if decl.UseOwnWriter {
			ownReader = decl.Reader
		}
		selection.ordinaryPredecessors = slices.Clone(ordinary)
		for i, pin := range ordinary {
			if chain[i].root != pin.App || chain[i].declaration.Reader != ownReader {
				return nil, errPortalServingSelection
			}
			selection.ordinaryPredecessors[i].previous = chain[i].declaration.PreviousPrimaryPackage
		}
		chain = chain[len(ordinary):]
		selection.previousPrimary = chain[len(chain)-1].root
		if len(chain) >= 2 {
			selection.savedPrimary = chain[len(chain)-2].root
			if decl.UseOwnWriter {
				primaryReader = decl.Reader
			} else if portalServingPrimaryReader != "" {
				selection.originalPrimaryReader = primaryReader
				primaryReader = portalServingPrimaryReader
				if !snajpagentStoreProgram(primaryReader, "snajpagent") {
					return nil, errPortalServingSelection
				}
			}
			readers := []string{primaryReader}
			if !decl.UseOwnWriter {
				readers = append(readers, decl.Reader)
				if selection.originalPrimaryReader != "" {
					readers = append(readers, selection.originalPrimaryReader)
				}
			}
			retained := []string{incumbent.Reader}
			for _, owner := range chain {
				if len(chain) >= 3 {
					readers = append(readers, owner.declaration.Reader)
				} else {
					retained = append(retained, owner.declaration.Reader)
				}
			}
			if len(chain) >= 3 {
				savedN := chain[len(chain)-3]
				selection.savedN, selection.originalSavedNReader = savedN.root, savedN.declaration.Reader
				if !decl.UseOwnWriter {
					selection.savedNReader = portalServingSavedNReader
					if portalServingPrimaryReader == "" || !snajpagentStoreProgram(selection.savedNReader, "snajpagent") {
						return nil, errPortalServingSelection
					}
					readers = append(readers, selection.savedNReader)
				}
			}
			if len(chain) == 4 {
				savedR := chain[0]
				selection.savedR, selection.originalSavedRReader = savedR.root, savedR.declaration.Reader
				if !decl.UseOwnWriter {
					selection.savedRReader = portalServingSavedRReader
					if !snajpagentStoreProgram(selection.savedRReader, "snajpagent") {
						return nil, errPortalServingSelection
					}
					readers = append(readers, selection.savedRReader)
				}
			}
			var seen []string
			for _, reader := range readers {
				if reader == "" || slices.Contains(retained, reader) || slices.Contains(seen, reader) ||
					slices.Contains(applications, strings.TrimSuffix(reader, "/bin/snajpagent")) {
					return nil, errPortalServingSelection
				}
				seen = append(seen, reader)
			}
			selection.primaryReader = primaryReader
		} else if primaryReader != "" && decl.Reader != primaryReader {
			if decl.Reader == incumbent.Reader || decl.Reader == chain[0].declaration.Reader {
				return nil, errPortalServingSelection
			}
			for _, reader := range []string{decl.Reader, primaryReader} {
				if slices.Contains(applications, strings.TrimSuffix(reader, "/bin/snajpagent")) {
					return nil, errPortalServingSelection
				}
			}
		}
	}
	if recovery := selection.recoveryPackage; recovery != "" &&
		(selection.includesPairedPackage(recovery) || recovery == paired ||
			selection.savedR != "" && selection.updateHost == "") {
		return nil, errPortalServingSelection
	}
	decl.RecoveryPackage = ""
	decl.UpdatePackage = ""
	decl.UpdateHost = ""
	if target := selection.updatePackage; target != "" &&
		(selection.savedN == "" || selection.savedR == "" || selection.includesPairedPackage(target) || target == paired) {
		return nil, errPortalServingSelection
	}
	decl.PairedPackage = ""
	decl.PrimaryPackage = ""
	decl.PreviousPrimaryPackage = ""
	decl.Reader = incumbent.Reader
	decl.UseOwnWriter = false
	if incumbent != decl {
		return nil, errPortalServingSelection
	}
	selection.reader = incumbent.Reader
	selection.packageRoot = paired
	return selection, nil
}

type portalServingOwner struct {
	root        string
	declaration portalServingDeclaration
}

func readPortalServingPredecessors(decl portalServingDeclaration, root string, limit int, seen []string,
	options serveOptions, readDeclaration func(string) ([]byte, error),
) ([]portalServingOwner, error) {
	var chain []portalServingOwner
	for root != "" {
		if len(chain) >= limit || slices.Contains(seen, root) {
			return nil, errPortalServingSelection
		}
		entry, err := checkPortalServingPrimary(decl, root, len(chain)+1 < limit, options, readDeclaration)
		if err != nil {
			return nil, err
		}
		chain = append(chain, portalServingOwner{root, entry})
		seen = append(seen, root)
		root = entry.PreviousPrimaryPackage
	}
	return chain, nil
}

// Match an own-writer declaration to the original workspace and incumbent.
// The caller validates the predecessor package before using a non-flat declaration.
func checkPortalServingPrimary(decl portalServingDeclaration, app string, allowPrevious bool, options serveOptions, readDeclaration func(string) ([]byte, error)) (portalServingDeclaration, error) {
	raw, err := readDeclaration(app)
	if err != nil {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	primary, err := decodePortalServingDeclaration(raw, options, false)
	if err != nil {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	previous := primary.PreviousPrimaryPackage
	if previous != "" && !allowPrevious {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	decl.PrimaryPackage = ""
	decl.RecoveryPackage = ""
	decl.UpdatePackage = ""
	decl.UpdateHost = ""
	decl.PreviousPrimaryPackage = previous
	decl.UseOwnWriter = true
	decl.Reader = primary.Reader
	if primary != decl {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	return primary, nil
}

func checkPortalServingReader(reader, writer string) error {
	if reader == "" {
		return nil
	}
	if reader == writer {
		return errPortalServingSelection
	}
	info, err := os.Lstat(reader)
	actual, resolveErr := filepath.EvalSymlinks(reader)
	if err != nil || resolveErr != nil || actual != reader {
		return errPortalServingSelection
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != 0 || !info.Mode().IsRegular() ||
		info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0222 != 0 {
		return errPortalServingSelection
	}
	return nil
}

func decodePortalServingDeclaration(raw []byte, options serveOptions, allowServeOnly bool) (portalServingDeclaration, error) {
	var decl portalServingDeclaration
	if decodeSnajpagentInstalledValue(raw, &decl) != nil ||
		decl.Schema != 1 || !workspaceNamePattern.MatchString(decl.WorkspaceName) ||
		decl.WorkspaceName != options.workspaceName || decl.WorkspaceRoot != options.workspace ||
		!canonicalAbsolutePath(decl.WorkspaceRoot) || decl.WorkspaceRoot == "/" ||
		decl.RuntimeRoot != options.packageRoot || !snajpagentNewStorePath.MatchString(decl.RuntimeRoot) ||
		decl.Reader != "" && !snajpagentStoreProgram(decl.Reader, "snajpagent") {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	fields := []string{"schema", "workspaceName", "workspaceRoot", "runtimeRoot", "reader"}
	if decl.FreshManagedNew {
		fields = append(fields, "freshManagedNew")
	}
	if (allowServeOnly || options.pairedCommand || decl.UseOwnWriter || decl.PrimaryPackage != "") && decl.PairedPackage != "" &&
		decl.FreshManagedNew && decl.PairedPackage != decl.RuntimeRoot &&
		snajpagentNewStorePath.MatchString(decl.PairedPackage) {
		fields = append(fields, "pairedPackage")
	}
	if decl.UseOwnWriter && decl.FreshManagedNew && decl.PairedPackage != "" && decl.Reader != "" {
		fields = append(fields, "useOwnWriter")
	}
	if !decl.UseOwnWriter && decl.FreshManagedNew && decl.PairedPackage != "" && decl.Reader != "" &&
		decl.PrimaryPackage != decl.RuntimeRoot && decl.PrimaryPackage != decl.PairedPackage &&
		snajpagentNewStorePath.MatchString(decl.PrimaryPackage) {
		fields = append(fields, "primaryPackage")
	}
	if decl.UseOwnWriter && decl.PrimaryPackage == "" && decl.FreshManagedNew && decl.PairedPackage != "" && decl.Reader != "" &&
		decl.PreviousPrimaryPackage != decl.RuntimeRoot && decl.PreviousPrimaryPackage != decl.PairedPackage &&
		snajpagentNewStorePath.MatchString(decl.PreviousPrimaryPackage) {
		fields = append(fields, "previousPrimaryPackage")
	}
	if decl.RecoveryPackage != "" && !decl.UseOwnWriter && decl.PrimaryPackage != "" &&
		snajpagentNewStorePath.MatchString(decl.RecoveryPackage) &&
		decl.RecoveryPackage != decl.RuntimeRoot && decl.RecoveryPackage != decl.PairedPackage &&
		decl.RecoveryPackage != decl.PrimaryPackage {
		fields = append(fields, "recoveryPackage")
		if snajpagentStoreProgram(decl.UpdateHost, "workspace-snajpagent-update-host") {
			fields = append(fields, "updateHost")
		}
	}
	if decl.UpdatePackage != "" && decl.RecoveryPackage == "" && !decl.UseOwnWriter && decl.PrimaryPackage != "" &&
		snajpagentNewStorePath.MatchString(decl.UpdatePackage) && canonicalAbsolutePath(decl.UpdatePackage) &&
		decl.UpdatePackage != decl.RuntimeRoot && decl.UpdatePackage != decl.PairedPackage &&
		decl.UpdatePackage != decl.PrimaryPackage && snajpagentStoreProgram(decl.UpdateHost, "workspace-snajpagent-update-host") {
		fields = append(fields, "updatePackage", "updateHost")
	}
	if requireSnajpagentInstalledFields(raw, fields) != nil {
		return portalServingDeclaration{}, errPortalServingSelection
	}
	return decl, nil
}

func openFreshPortalServingSelection(options serveOptions) (*portalServingSelection, error) {
	options.compatibleServing = true
	selection, err := openPortalServingSelection(options, false)
	if err != nil || !selection.freshManagedNew {
		return nil, errPortalServingSelection
	}
	return selection, nil
}

func loadServePairedSnajpagentWriters(ctx context.Context, options serveOptions, selection *portalServingSelection) (
	primary, retained, previous, saved, savedN, savedR *portalweb.SnajpagentPairedWriter, ordinary []*portalweb.SnajpagentPairedWriter, err error,
) {
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	primary, err = preparePairedSnajpagentWriter(ctx, options, authority, selection, selection.primaryPackage())
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	readFiles := func() ([]byte, error) {
		return readSnajpagentAuthorityFile(snajpagentPairedFilesPath, 0)
	}
	bindSnajpagentPairedFiles(primary, authority, readFiles)
	if !selection.hasSeparatePrimary() {
		selection.loadFailedDirectReaders(snajpagentDirectWriterDigest)
		return primary, nil, nil, nil, nil, nil, nil, nil
	}
	retained, err = preparePairedSnajpagentWriter(ctx, options, authority, selection, selection.packageRoot)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	bindSnajpagentPairedFiles(retained, authority, readFiles)
	if selection.savedPrimary != "" {
		saved, err = preparePairedSnajpagentWriter(ctx, options, authority, selection, selection.savedPrimary)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, nil, err
		}
		bindSnajpagentPairedFiles(saved, authority, readFiles)
	}
	if selection.savedN != "" {
		savedN, err = preparePairedSnajpagentWriter(ctx, options, authority, selection, selection.savedN)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, nil, err
		}
		bindSnajpagentPairedFiles(savedN, authority, readFiles)
	}
	if selection.savedR != "" {
		savedR, err = preparePairedSnajpagentWriter(ctx, options, authority, selection, selection.savedR)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, nil, err
		}
		bindSnajpagentPairedFiles(savedR, authority, readFiles)
	}
	for _, predecessor := range selection.ordinaryPredecessors {
		writer, err := preparePairedSnajpagentWriter(ctx, options, authority, selection, predecessor.App)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, nil, err
		}
		bindSnajpagentPairedFiles(writer, authority, readFiles)
		ordinary = append(ordinary, writer)
	}
	fork := primary
	if selection.previousPrimary != "" {
		previous, err = preparePairedSnajpagentWriter(ctx, options, authority, selection, selection.previousPrimary)
		if err != nil {
			return nil, nil, nil, nil, nil, nil, nil, err
		}
		bindSnajpagentPairedFiles(previous, authority, readFiles)
		fork = previous
	}
	bindSnajpagentPairedFork(fork, authority, func() ([]byte, error) {
		return readSnajpagentAuthorityFile(snajpagentPairedForkPath, 0)
	})
	selection.loadFailedDirectReaders(snajpagentDirectWriterDigest)
	return primary, retained, previous, saved, savedN, savedR, ordinary, nil
}

// Resolve the private proof modes at serving startup. Native paths were
// proved by the selected declarations and stay fixed for this process.
func (s *portalServingSelection) loadFailedDirectReaders(digest func(string) string) {
	s.legacyFailedDirectReader, s.boundFailedDirectReader, s.savedNFailedDirectReader, s.savedRFailedDirectReader = "", "", "", ""
	reader := s.pairedReader
	if reader == "" {
		reader = s.reader
	}
	if s.pairedWriter != "" && reader != "" &&
		portalServingRetainedReaderSHA256 != "" && digest(s.pairedWriter) == originalBWriterSHA256 &&
		digest(reader) == portalServingRetainedReaderSHA256 {
		s.legacyFailedDirectReader = reader
	}
	if s.supportsPrimaryHistoryReader(s.primaryReader) && s.checkPrimaryHistoryReader(digest) == nil {
		if s.savedR == "" || ordinaryBoundDirectProof() {
			s.boundFailedDirectReader = s.primaryReader
		}
		if s.supportsSavedRHistoryReader(s.savedRReader) {
			s.savedRFailedDirectReader = s.savedRReader
		}
		if s.supportsSavedNHistoryReader(s.savedNReader) {
			s.savedNFailedDirectReader = s.savedNReader
		}
	}
}

func checkInstalledSnajpagentWriter(ctx context.Context, options serveOptions, authority snajpagentNewAuthority, selection *portalServingSelection, app string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if app == options.packageRoot {
		_, err := verifySnajpagentGatewayTurnsPackage(options, authority)
		return err
	}
	_, err := preparePairedSnajpagentWriter(ctx, options, authority, selection, app)
	return err
}

func preparePairedSnajpagentWriter(ctx context.Context, options serveOptions, authority snajpagentNewAuthority,
	selection *portalServingSelection, app string) (*portalweb.SnajpagentPairedWriter, error) {
	update := selection.isUpdateApp(app)
	if !selection.includesPairedPackage(app) && !update {
		return nil, errPortalServingSelection
	}
	original := options.packageRoot
	replacement := options
	replacement.packageRoot = app
	paths, err := readSnajpagentTeamPaths(authority.HostHelper)
	if err != nil || paths.HostProfile != options.hostProfile || authority.OwnerUID != os.Geteuid() ||
		authority.WorkspaceRoot != options.workspace || authority.WorkspaceName != options.workspaceName {
		return nil, errPortalServingSelection
	}
	native, err := snajpagentReadNative(app)
	if err != nil {
		return nil, err
	}
	primary := app == selection.primaryPackage()
	previous := app == selection.previousPrimary
	saved := app == selection.savedPrimary
	savedN := app == selection.savedN
	savedR := app == selection.savedR
	ordinary := selection.ordinaryPredecessor(app)
	if selection.hasSeparatePrimary() {
		expected := selection.pairedWriter
		switch {
		case primary:
			expected = selection.primaryWriter
		case ordinary != nil:
			expected = ordinary.writer
		case update:
			expected = selection.updateNative(app)
		case savedR:
			expected = selection.savedRWriter
		case savedN:
			expected = selection.savedNWriter
		case saved:
			expected = selection.savedPrimaryWriter
		case previous:
			expected = selection.previousPrimaryWriter
		}
		if native != expected {
			return nil, errPortalServingSelection
		}
	}
	check := func(ctx context.Context) error {
		if err := selection.check(); err != nil {
			return err
		}
		if err := paths.checkCurrent(ctx, original, authority, selection.writer); err != nil {
			return err
		}
		current, err := verifySnajpagentGatewayTurnsPackageWith(replacement, authority, 0,
			verifySnajpagentNewPackageFiles, snajpagentReadNative)
		if err != nil || current != native {
			return errPortalServingSelection
		}
		return ctx.Err()
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	authoritative, err := agentteams.LoadInstalled(original)
	proposed, nextErr := agentteams.LoadInstalled(app)
	if err != nil || nextErr != nil || !authoritative.Managed || !proposed.Managed ||
		authoritative.Catalog == nil || proposed.Catalog == nil ||
		authoritative.Catalog.CatalogDigest != proposed.Catalog.CatalogDigest {
		return nil, errPortalServingSelection
	}
	markers := []func(string) (bool, error){
		supervisor.ReadManagedSessionMarker, supervisor.ReadNativeTeamMarker,
		supervisor.ReadNativeTeamFallbackMarker, supervisor.ReadNativeTeamGoalsMarker, supervisor.ReadNativeDirectMarker,
	}
	predecessor := original
	if selection.hasSeparatePrimary() && (primary || previous || saved || savedN || savedR || ordinary != nil) {
		predecessor = selection.packageRoot
		markers = append(markers, supervisor.ReadFixedPrimarySelectionMarker, supervisor.ReadNativeFileContinuityMarker)
	}
	if saved || savedN || savedR || ordinary != nil || primary && selection.previousPrimary != "" {
		predecessor = selection.previousPrimary
		switch {
		case primary && len(selection.ordinaryPredecessors) != 0:
			predecessor = selection.ordinaryPredecessors[0].App
		case ordinary != nil:
			predecessor = ordinary.previous
		case primary && selection.savedR != "":
			predecessor = selection.savedR
		case savedR || primary && selection.savedN != "":
			predecessor = selection.savedN
		case savedN || primary && selection.savedPrimary != "":
			predecessor = selection.savedPrimary
		}
		markers = append(markers, supervisor.ReadNativeWholeForkMarker, supervisor.ReadNativeWholeForkDirectV1Marker)
	}
	if ordinary != nil || primary && len(selection.ordinaryPredecessors) != 0 {
		markers = append(markers, supervisor.ReadRoomRecoveryMarker)
	}
	for _, marker := range markers {
		before, beforeErr := marker(predecessor)
		after, afterErr := marker(app)
		if beforeErr != nil || afterErr != nil || before && !after {
			return nil, errPortalServingSelection
		}
	}
	if !selection.hasSeparatePrimary() {
		if selection.pairedReader != "" && (native == selection.pairedReader || native == selection.writer) {
			return nil, errPortalServingSelection
		}
		selection.pairedWriter = native
	}
	var nativeDigest string
	if primary || previous || saved || savedN || savedR || ordinary != nil || update {
		nativeDigest = snajpagentDirectWriterDigest(native)
	}
	readmission, snapshotReady, err := selection.pairedWriterDirectCapabilities(app, nativeDigest)
	if err != nil {
		return nil, err
	}
	pair := &portalweb.SnajpagentPairedWriter{
		PackageRoot:                app,
		Check:                      check,
		EarlierHistory:             nativeDigest == originalDWriterSHA256 || nativeDigest == originalHWriterSHA256,
		AllowsDirectReadmission:    readmission,
		DurableDirectSnapshotReady: snapshotReady,
		AllowsFreshDurableComposer: selection.pairedWriterAllowsFreshDurableComposer(app, nativeDigest),
		CheckFileContinuity: func(ctx context.Context) error {
			if err := check(ctx); err != nil {
				return err
			}
			if supported, err := supervisor.ReadNativeFileContinuityMarker(app); err != nil || !supported {
				return errPortalServingSelection
			}
			return ctx.Err()
		},
	}
	if packages := selection.intakePackages(app); len(packages) != 0 {
		servingDir := filepath.Join(paths.UserStateRoot, "portal-serving")
		servingLock := filepath.Join(servingDir, authority.WorkspaceName+".lock")
		intakes := make([]pairedWriterIntake, 0, len(packages))
		for _, required := range packages {
			intakes = append(intakes, newPairedWriterIntake(servingDir, authority, original, required))
		}
		pair.Fresh = func(ctx context.Context) (func(), error) {
			return lockPairedWriterIntake(servingLock, func() error { return check(ctx) }, intakes...)
		}
	}
	return pair, nil
}

const originalHWriterSHA256 = "0c25f0d216b43dc8204d86b852371c8b0340cdf9e22b5985bf51e65bc5eec8e1" // 971f0d54
const originalDWriterSHA256 = "576f4bf307bae53acd06040f8fd381dfc4bd025eeacac94f56d4d09a8932dbc3" // 80ab8c29
const composerSWriterSHA256 = "a15896244fa4c84503c70c81712e5a0551a6e86509d408218cc34ae23f3fe28b" // 2b541f31

const composerSuccessorWriterSHA256 = "4d93dcef9fab035bade8a962845b70d5ee52bc5892064b7ed13f019036ee2ede" // 4007e392

const composerTaskWriterSHA256 = "40936c14d7beb782ffd533b9597dba33c60cec8ab2b8c7c0611982e7c4c481bf" // 5232b58b

const composerHostToolsWriterSHA256 = "7a6c29be7b697becbc4412479033d33997b41c434b6849d71216cdc80f309a7e" // 8ac06ab1

func (s *portalServingSelection) pairedWriterAllowsFreshDurableComposer(app, digest string) bool {
	if app == "" {
		return false
	}
	// A detached target is outside the New chain. Keep Steer and Queue
	// only for the measured peer-selection build with its checked reader.
	if s.isUpdateApp(app) {
		return len(s.updateSources) != 0 && s.qualifiedUpdateWriter(app, digest) &&
			s.updateReader != "" && s.updateReader == s.primaryReader && ordinaryBoundDirectProof() &&
			qualifiedBaseWriter(portalServingOrdinaryWriterSHA256)
	}
	ordinaryPrimary := s.hasSeparatePrimary() && s.savedR != "" && app == s.primaryPackage()
	// The installed New writer also anchors the qualified update line.
	if ordinaryPrimary && qualifiedBaseWriter(digest) && portalServingOrdinaryWriterSHA256 == digest && ordinaryBoundDirectProof() {
		return true
	}
	// Only qualified writers with their exact predecessor chain may use
	// the durable composer. Retained owners keep the same check as New.
	chain := s.ordinaryPredecessors
	if !ordinaryPrimary {
		index := slices.IndexFunc(chain, func(p portalServingOrdinaryPredecessor) bool { return p.App == app })
		if index < 0 || chain[index].WriterSHA256 != digest || s.savedR == "" {
			return false
		}
		chain = chain[index+1:]
	}
	switch digest {
	case steerWriterSHA256, cycleWriterSHA256, imageWriterSHA256:
		if retainedPrimary(digest) {
			return ordinaryBoundDirectProof()
		}
		prior := s.ordinaryPredecessor(app)
		return prior != nil && prior.writer == s.primaryWriter && portalServingOrdinaryWriterSHA256 == digest && ordinaryBoundDirectProof()
	case updateBaseWriterSHA256:
		return retainedPrimary(digest) && ordinaryBoundDirectProof()
	case composerSWriterSHA256:
		return len(chain) == 0
	case composerSuccessorWriterSHA256:
		return len(chain) == 1 && chain[0].WriterSHA256 == composerSWriterSHA256
	case composerHostToolsWriterSHA256:
		if len(chain) != 3 || chain[0].WriterSHA256 != composerTaskWriterSHA256 {
			return false
		}
		chain = chain[1:]
		fallthrough
	case composerTaskWriterSHA256:
		return len(chain) == 2 && chain[0].WriterSHA256 == composerSuccessorWriterSHA256 && chain[1].WriterSHA256 == composerSWriterSHA256
	}
	return false
}

// The longer chain requires the rebased writer whose packaged transport and
// History are qualified together. Original D and H keep their Direct grants.
func (s *portalServingSelection) pairedWriterDirectCapabilities(app, digest string) (bool, bool, error) {
	if s.isUpdateApp(app) {
		if len(s.updateSources) > 0 {
			if !s.qualifiedUpdateWriter(app, digest) {
				return false, false, errPortalServingSelection
			}
			return ordinaryBoundDirectProof(), false, nil
		}
		// Update qualification does not inherit R's Failed Direct readmission proof.
		if s.updateWriter == "" || digest != rebasedWriterSHA256 {
			return false, false, errPortalServingSelection
		}
		return false, false, nil
	}
	primary := s.savedPrimary != "" && app == s.primaryPackage()
	if s.savedR != "" {
		savedR, savedN := app == s.savedR, app == s.savedN
		if prior := s.ordinaryPredecessor(app); prior != nil && prior.WriterSHA256 == digest && (prior.writer == s.primaryWriter && digest == portalServingOrdinaryWriterSHA256 && digest != "" || retainedPrimary(digest)) {
			return prior.BoundFailedDirect && s.supportsPrimaryHistoryReader(s.primaryReader), false, nil
		}
		if primary != (digest != "" && digest == portalServingOrdinaryWriterSHA256) ||
			savedR != (digest == rebasedWriterSHA256) || savedN != (digest == originalNWriterSHA256) {
			return false, false, errPortalServingSelection
		}
		for _, predecessor := range s.ordinaryPredecessors {
			if primary && predecessor.writer == s.primaryWriter {
				continue
			}
			if (app == predecessor.App) != (digest == predecessor.WriterSHA256) {
				return false, false, errPortalServingSelection
			}
			if app == predecessor.App {
				return predecessor.BoundFailedDirect && s.supportsPrimaryHistoryReader(s.primaryReader), false, nil
			}
		}
		return primary && ordinaryBoundDirectProof() || savedR || savedN || digest == originalHWriterSHA256,
			digest == originalDWriterSHA256, nil
	}
	if s.savedN != "" {
		savedN := app == s.savedN
		if primary != (digest == rebasedWriterSHA256) || savedN != (digest == originalNWriterSHA256) {
			return false, false, errPortalServingSelection
		}
		return primary || savedN || digest == originalHWriterSHA256, digest == originalDWriterSHA256, nil
	}
	if primary != (digest == originalNWriterSHA256) || digest == rebasedWriterSHA256 {
		return false, false, errPortalServingSelection
	}
	return primary || digest == originalHWriterSHA256, digest == originalDWriterSHA256, nil
}

// The paired writer check attests the immutable executable path during use.
func snajpagentDirectWriterDigest(native string) string {
	file, err := os.Open(native)
	if err != nil {
		return ""
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return ""
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}

type pairedWriterIntake struct {
	path, expected string
}

func newPairedWriterIntake(dir string, authority snajpagentNewAuthority, original, app string) pairedWriterIntake {
	path := filepath.Join(dir, fmt.Sprintf("%s-%x", authority.WorkspaceName, sha256.Sum256([]byte(app))))
	expected := strings.Join([]string{authority.WorkspaceName, authority.WorkspaceRoot, original, app, ""}, "\n")
	return pairedWriterIntake{path: path, expected: expected}
}

func lockPairedWriterIntake(lockPath string, checkPair func() error, intakes ...pairedWriterIntake) (release func(), err error) {
	lock, err := openPairedWriterIntakeFile(lockPath)
	if err != nil {
		return nil, errPortalServingSelection
	}
	defer func() {
		if release == nil {
			lock.Close()
		}
	}()
	if unix.Flock(int(lock.Fd()), unix.LOCK_SH|unix.LOCK_NB) != nil {
		return nil, errPortalServingSelection
	}
	// An interrupted installer can leave a listening portal and release the
	// lock before verifying its readiness. Retained work uses Check directly.
	for _, intake := range intakes {
		if err := intake.check(); err != nil {
			return nil, err
		}
	}
	if err := checkPair(); err != nil {
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func (intake pairedWriterIntake) check() error {
	if _, err := os.Lstat(intake.path + ".closed"); !errors.Is(err, os.ErrNotExist) {
		return errPortalServingSelection
	}
	ready, err := openPairedWriterIntakeFile(intake.path + ".ready")
	if err != nil {
		return errPortalServingSelection
	}
	defer ready.Close()
	data, err := io.ReadAll(io.LimitReader(ready, int64(len(intake.expected)+1)))
	if err != nil || string(data) != intake.expected {
		return errPortalServingSelection
	}
	return nil
}

func openPairedWriterIntakeFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errPortalServingSelection
	}
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFREG ||
		info.Uid != uint32(os.Geteuid()) || info.Mode&0777 != 0600 {
		_ = unix.Close(fd)
		return nil, errPortalServingSelection
	}
	return os.NewFile(uintptr(fd), path), nil
}

func checkPortalServingSelection(profilePath string, profile communicationProfileIdentity, runtime, unitLink, unit string) error {
	selected, err := filepath.EvalSymlinks(profilePath)
	current, profileErr := readCommunicationProfileIdentity(profilePath)
	link, linkErr := os.Readlink(unitLink)
	if err != nil || profileErr != nil || current != profile || selected != runtime || linkErr != nil || link != unit {
		return errPortalServingSelection
	}
	return nil
}
