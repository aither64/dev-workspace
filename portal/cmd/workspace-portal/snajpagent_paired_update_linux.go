package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

const (
	steerWriterSHA256            = "41b76897de9e284d752d3ee7536c4bfbcabb38ed0761f861bddabd3dc07d4933"
	replayUpdateSHA256           = "92b889b4bd541ec45fd17aec4f29987cda51fa5c70050a51ff42d34d55941662"
	steerUpdateSHA256            = "28807f93ffe2e93346752852b8222b3bce7ad97d3ac65c73dabf8e6c70ff02b0"
	cycleWriterSHA256            = "0c608b471f3a6d545521f28dac036a71a9ea7b782bcddaf1c16837b9fcdf300d"
	cycleUpdateSHA256            = "d22213046de16c29a23b98ffaab1aff64a6edad8250c0dd4cea42817185f2a2d"
	imageWriterSHA256            = "b84ea6692bce82516340f8cd7563187a5254e1d9119c0de8a52a70799555df73"
	imageUpdateSHA256            = "82d5793808aafceaba167fcc50d542bf8583b479e05976b06fdf61382f97ac7f"
	updateProviderWriterSHA256   = "78f2f3380463a03cc4da9c718a94bfa8bc36a5f03a7703bf40b5e01073eb5b61"
	updateCompactWriterSHA256    = "c98d20d2a46b88271a91bfbad31c9323b4de7f0c5359fc7b4b4d65a737b2eb37"
	updateActiveWriterSHA256     = "310bd96fb925b95f223bcbc09f3b70082fceb7b8eaaa785851c2a0116d4fe082"
	updatePipelineReaderSHA256   = "1b97157ab2c32941d4ec5fccaa8c3c998c0df08b59a68225bbcbf1bed152cebe"
	updatePeerTimerReaderSHA256  = "981654b264fe3fe179e61047568895e768c4861f9f043f43965a51d24a0eb7a9"
	updateFrontierReaderSHA256   = "d9d66c5bd946f4cc1a96857a3f00cb5bd81371a92f6eebbec2d968946d53eff6"
	updateJoinedRoomReaderSHA256 = "7413ac62ae7564da93b92f176bd1f5c3e9a429f9af065c515425e69b9ace59ae"
	updateAccountingReaderSHA256 = "48500f3718eaf7c08064648dc9adc67359d190d4d3100972414442befbf6dd4e"
	updatePagingReaderSHA256     = "f00e8e1ee329d3b4dd78f188030d3038cfc401b384020b8195de13a28bfce734"
	updateDeferredReaderSHA256   = "b580c5f1f2bad9a19ed732cfd18bbbc7618546c0e48569663c51d65f628380db"
	updatePrefixReaderSHA256     = "295c65c80b2ea19c2d87e7403da6fad0b346dc76523d47517fad0c074511f102"
	updateActiveReaderSHA256     = "249a925895b7bc1ab30e607d5485e6630325fcfeaaa830918a2a8b8a0f924b6e"
	updatePeerReaderSHA256       = "d66559a713c11539de07d193fd5ff7d6cd573d32c82b82448ab83f57266f02a7"
	updateBaseWriterSHA256       = "62eb97d31c57a14cfeddd0bfe0873673fc801ca8a0b697bc2c7790a6338a4fdc"
	updateGapWriterSHA256        = "3751c86e8855c12979e9a378ba15977e788ae1e086c51df6a83872077ff73fc4"
)

func incrementalDisplayReader(digest string) bool {
	return digest == updatePrefixReaderSHA256 || digest == updateDeferredReaderSHA256 || digest == updatePagingReaderSHA256 ||
		digest == updateAccountingReaderSHA256 || digest == updatePipelineReaderSHA256 ||
		digest == updatePeerTimerReaderSHA256 || digest == updateJoinedRoomReaderSHA256 || digest == updateFrontierReaderSHA256
}

func qualifiedBaseWriter(digest string) bool {
	return digest == updateBaseWriterSHA256 || digest == imageWriterSHA256 || digest == cycleWriterSHA256 || digest == steerWriterSHA256
}

// Earlier builds remain eligible only through their pinned predecessor records.
func retainedPrimary(digest string) bool {
	switch portalServingOrdinaryWriterSHA256 {
	case steerWriterSHA256:
		return digest == cycleWriterSHA256 || digest == imageWriterSHA256 || digest == updateBaseWriterSHA256
	case cycleWriterSHA256:
		return digest == imageWriterSHA256 || digest == updateBaseWriterSHA256
	case imageWriterSHA256:
		return digest == updateBaseWriterSHA256
	}
	return false
}

// Old worker CLIs require their own package in portal-serving.json. Bind
// the successor to the compiled target and that exact predecessor.
func (s *portalServingSelection) selectUpdateTarget(executable, target string) error {
	if target == s.updatePackage {
		return nil
	}
	share := filepath.Join(filepath.Dir(filepath.Dir(executable)), "share/dev-workspace")
	link, err := os.Readlink(filepath.Join(share, "snajpagent-update-latest"))
	if os.IsNotExist(err) {
		link, err = os.Readlink(filepath.Join(share, "snajpagent-update-selected"))
	}
	if os.IsNotExist(err) {
		link, err = os.Readlink(filepath.Join(share, "snajpagent-update-active"))
	}
	if os.IsNotExist(err) {
		link, err = os.Readlink(filepath.Join(share, "snajpagent-update-current"))
	}
	if os.IsNotExist(err) {
		link, err = os.Readlink(filepath.Join(share, "snajpagent-update-target"))
	}
	if err != nil || target == "" || link != target || s.updatePackage == "" || s.includesPairedPackage(target) {
		return errPortalServingSelection
	}
	marker, err := supervisor.ReadGracefulUpdateMarker(target)
	if err != nil || marker.Primary == "" || !slices.Contains(marker.Sources, s.updatePackage) {
		return errPortalServingSelection
	}
	if marker.Sources[len(marker.Sources)-1] != s.updatePackage {
		legacy, err := os.Readlink(filepath.Join(share, "snajpagent-update-target"))
		i := slices.Index(marker.Sources, s.updatePackage)
		if err != nil || marker.Sources[i+1] != legacy {
			return errPortalServingSelection
		}
	}
	s.updatePackage = target
	return nil
}

func (s *portalServingSelection) qualifiedUpdateWriter(app, digest string) bool {
	writer := s.updateNative(app)
	if writer == "" || s.primaryWriter == "" {
		return false
	}
	if writer == s.primaryWriter {
		return digest != "" && digest == portalServingOrdinaryWriterSHA256
	}
	if !qualifiedBaseWriter(portalServingOrdinaryWriterSHA256) {
		return false
	}
	if app != s.updatePackage {
		return digest != "" && digest == s.retainedNatives[app].digest
	}
	if portalServingOrdinaryViewerReaderSHA256 == updateActiveReaderSHA256 || incrementalDisplayReader(portalServingOrdinaryViewerReaderSHA256) {
		if portalServingOrdinaryWriterSHA256 == steerWriterSHA256 {
			return retainedSteerUpdate(digest)
		}
		if portalServingOrdinaryWriterSHA256 == cycleWriterSHA256 {
			return digest == cycleUpdateSHA256
		}
		if portalServingOrdinaryWriterSHA256 == imageWriterSHA256 {
			return digest == imageUpdateSHA256
		}
		return digest == updateProviderWriterSHA256
	}
	return digest == updateGapWriterSHA256
}

func (s *portalServingSelection) checkUpdateTarget() error {
	// Only the detached application can acquire the Update role.
	writer, marker, err := readSnajpagentUpdateTarget(s.updatePackage)
	if err != nil || !s.matchesUpdateMarker(marker) || marker.Primary == "" && writer != s.savedRWriter {
		return errPortalServingSelection
	}
	if marker.Primary != "" {
		s.updateSources = slices.Clone(marker.Sources)
		s.retainedUpdates = nil
		for _, app := range marker.Sources {
			if s.ordinaryPredecessor(app) == nil {
				s.retainedUpdates = append(s.retainedUpdates, app)
			}
		}
	}
	s.updateWriter, s.updateReader = writer, marker.Reader
	if marker.Primary != "" {
		// The detached worker keeps its original marker and update chain.
		// Only the portal reads history with the qualified viewer.
		s.updateReader = s.primaryReader
	}
	return nil
}

func readSnajpagentUpdateTarget(app string) (string, supervisor.GracefulUpdateMarker, error) {
	marker, err := supervisor.ReadGracefulUpdateMarker(app)
	if err != nil {
		return "", marker, err
	}
	writer, err := snajpagentReadNative(app)
	if err != nil {
		return "", marker, errPortalServingSelection
	}
	digest := snajpagentDirectWriterDigest(writer)
	expected := rebasedWriterSHA256
	if marker.Primary != "" {
		primary, err := snajpagentReadNative(marker.Primary)
		if err != nil {
			return "", marker, errPortalServingSelection
		}
		expected = snajpagentDirectWriterDigest(primary)
		if expected != portalServingOrdinaryWriterSHA256 && !retainedPrimary(expected) {
			return "", marker, errPortalServingSelection
		}
		if primary != writer {
			reader := snajpagentDirectWriterDigest(marker.Reader)
			switch {
			case expected == steerWriterSHA256 && reader == updateActiveReaderSHA256:
				expected = steerUpdateSHA256
				if digest == replayUpdateSHA256 {
					expected = replayUpdateSHA256
				}
			case expected == cycleWriterSHA256 && reader == updateActiveReaderSHA256:
				expected = cycleUpdateSHA256
			case expected == imageWriterSHA256 && reader == updateActiveReaderSHA256:
				expected = imageUpdateSHA256
			case expected != updateBaseWriterSHA256:
				return "", marker, errPortalServingSelection

			case reader == updatePeerReaderSHA256:
				expected = updateGapWriterSHA256
			case reader == updateActiveReaderSHA256:
				expected = updateActiveWriterSHA256
				if digest == updateCompactWriterSHA256 || digest == updateProviderWriterSHA256 {
					expected = digest
				}
			default:
				return "", marker, errPortalServingSelection
			}
		}
	}
	if expected == "" || digest != expected {
		return "", marker, errPortalServingSelection
	}
	if _, err := os.Lstat(filepath.Join(app, "share/dev-workspace/portal-serving.json")); !os.IsNotExist(err) {
		return "", marker, errPortalServingSelection
	}
	for _, command := range []string{"workspace-portal", "dev-session"} {
		if checkPortalServingReader(filepath.Join(app, "bin", command), writer) != nil {
			return "", marker, errPortalServingSelection
		}
	}
	if checkPortalServingReader(marker.Reader, writer) != nil {
		return "", marker, errPortalServingSelection
	}
	for _, source := range marker.Sources {
		if checkSnajpagentUpdateCapabilities(source, app) != nil {
			return "", marker, errPortalServingSelection
		}
	}
	return writer, marker, nil
}

func (s *portalServingSelection) matchesUpdateMarker(marker supervisor.GracefulUpdateMarker) bool {
	if marker.Primary != "" {
		if marker.Primary != s.primaryPackage() || marker.Reader == "" || s.primaryReader == "" {
			return false
		}
		if marker.Reader != s.primaryReader && (!incrementalDisplayReader(portalServingOrdinaryViewerReaderSHA256) ||
			snajpagentDirectWriterDigest(marker.Reader) != updateActiveReaderSHA256) {
			return false
		}
		return s.qualifiedUpdateChain(marker.Sources, s.primaryWriter, marker.Reader)
	}
	return s.savedN != "" && marker.Reader != "" && marker.Reader == s.savedRReader &&
		slices.Equal(marker.Sources, []string{s.savedN})
}

// A supervisor-only release can retain an identical pair of native
// writers. The source marker and its exact primary are checked separately.
func retainedSteerUpdate(digest string) bool {
	return portalServingOrdinaryWriterSHA256 == steerWriterSHA256 && (digest == steerUpdateSHA256 || digest == replayUpdateSHA256)
}

func (s *portalServingSelection) qualifiedUpdateChain(sources []string, native, reader string) bool {
	if len(sources) == 0 {
		return false
	}
	retained := make(map[string]retainedNative)
	for i, source := range sources {
		if s.ordinaryPredecessor(source) != nil {
			continue
		}
		// Preserve the exact old package, primary and prefix. The new
		// reader also accepts journals written by the previous pair.
		writer, marker, err := readSnajpagentUpdateTarget(source)
		// Retained detached applications can precede a supervisor-only
		// primary change. The original primary must be a named source, with
		// its original writer or a qualified earlier writer.
		samePrimary := marker.Primary == s.primaryPackage()
		if !samePrimary && s.ordinaryPredecessor(marker.Primary) != nil && slices.Contains(sources[i+1:], marker.Primary) {
			prior, readErr := snajpagentReadNative(marker.Primary)
			samePrimary = readErr == nil && (prior == native ||
				retainedPrimary(snajpagentDirectWriterDigest(prior)))
		}
		if err != nil || marker.Primary == "" || !samePrimary ||
			!slices.Equal(marker.Sources, sources[:i]) {
			return false
		}
		if marker.Reader != reader && (snajpagentDirectWriterDigest(reader) != updateActiveReaderSHA256 ||
			snajpagentDirectWriterDigest(marker.Reader) != updatePeerReaderSHA256) {
			return false
		}
		digest := snajpagentDirectWriterDigest(writer)
		if writer != native && !retainedPrimary(digest) && digest != updateGapWriterSHA256 && digest != updateActiveWriterSHA256 && digest != updateCompactWriterSHA256 && digest != updateProviderWriterSHA256 &&
			!retainedSteerUpdate(digest) && !(retainedPrimary(cycleWriterSHA256) && digest == cycleUpdateSHA256) &&
			!((portalServingOrdinaryWriterSHA256 == imageWriterSHA256 || retainedPrimary(imageWriterSHA256)) && digest == imageUpdateSHA256) {
			return false
		}
		retained[source] = retainedNative{writer: writer, digest: digest}
	}
	s.retainedNatives = retained
	return true
}

// Preserve the capabilities of each qualified source independently.
func checkSnajpagentUpdateCapabilities(source, target string) error {
	markers := []func(string) (bool, error){
		supervisor.ReadManagedSessionMarker, supervisor.ReadNativeTeamMarker,
		supervisor.ReadNativeTeamFallbackMarker, supervisor.ReadNativeTeamGoalsMarker,
		supervisor.ReadNativeDirectMarker, supervisor.ReadFixedPrimarySelectionMarker,
		supervisor.ReadNativeFileContinuityMarker, supervisor.ReadNativeWholeForkMarker,
		supervisor.ReadNativeWholeForkDirectV1Marker, supervisor.ReadTeamProviderMarker, supervisor.ReadPeerSelectionMarker,
	}
	for _, marker := range markers {
		before, beforeErr := marker(source)
		after, afterErr := marker(target)
		if beforeErr != nil || afterErr != nil || before && !after {
			return errPortalServingSelection
		}
	}
	return nil
}

func bindSnajpagentPairedUpdate(ctx context.Context, options serveOptions, selection *portalServingSelection,
	services *portalweb.SnajpagentNewServices) error {
	if selection.updatePackage == "" {
		return nil
	}
	// Validate the app before registering UpdateWriter, which is also consulted
	// outside Update admission for existing receipts and lifecycle commands.
	targetApp := selection.updatePackage
	if selection.includesPairedPackage(targetApp) || services.SavedNWriter == nil ||
		services.SavedNWriter.PackageRoot != selection.savedN || !services.CanBindUpdateWriter(targetApp) ||
		selection.updateWriter == "" || selection.updateReader == "" {
		return errPortalServingSelection
	}
	authority, err := loadInstalledSnajpagentNewAuthority()
	if err != nil {
		return err
	}
	for _, app := range selection.retainedUpdates {
		if !services.CanBindUpdateWriter(app) {
			return errPortalServingSelection
		}
		previous, err := preparePairedSnajpagentWriter(ctx, options, authority, selection, app)
		if err != nil {
			return err
		}
		bindSnajpagentPairedFiles(previous, authority, func() ([]byte, error) {
			return readSnajpagentAuthorityFile(snajpagentPairedFilesPath, 0)
		})
		services.SavedOrdinaryWriters = append(services.SavedOrdinaryWriters, previous)
	}
	target, err := preparePairedSnajpagentWriter(ctx, options, authority, selection, targetApp)
	if err != nil {
		return err
	}
	bindSnajpagentPairedFiles(target, authority, func() ([]byte, error) {
		return readSnajpagentAuthorityFile(snajpagentPairedFilesPath, 0)
	})
	services.UpdateWriter = target
	if selection.updateHost == "" || checkPortalServingReader(selection.updateHost, authority.HostHelper) != nil {
		return nil
	}
	sources := selection.updateSources
	if len(sources) == 0 {
		sources = []string{selection.savedN}
	}
	policyPath := filepath.Join(filepath.Dir(filepath.Dir(selection.updateHost)), "share/dev-workspace/snajpagent-update-policy.json")
	policy, err := readSnajpagentAuthorityFile(policyPath, 0)
	if err != nil || checkSnajpagentHostUpdatePolicy(policy, authority, target.PackageRoot, sources) != nil {
		// An older helper must leave update unavailable without taking
		// ordinary serving offline.
		return nil
	}
	services.UpdateSources = slices.Clone(selection.updateSources)
	services.UpdateHostHelper = selection.updateHost
	// Only the new package is an update destination. Historical display
	// also needs to check an already adopted predecessor during rollout.
	writers := map[string]*portalweb.SnajpagentPairedWriter{targetApp: target, selection.savedN: services.SavedNWriter}
	for _, writer := range services.SavedOrdinaryWriters {
		if writer != nil {
			writers[writer.PackageRoot] = writer
		}
	}
	checkPair := func(ctx context.Context, sourceApp, destination string) error {
		source, next := writers[sourceApp], writers[destination]
		if !slices.Contains(sources, sourceApp) || source == nil || next == nil ||
			source.Check == nil || next.Check == nil ||
			services.GatewayTurns != portalweb.GatewayTurnsWrite || !services.ManagedSessionV1 ||
			services.CheckHistoryPair == nil || services.CheckHistoryPair(ctx) != nil ||
			next.Check(ctx) != nil || source.Check(ctx) != nil {
			return errPortalServingSelection
		}
		return ctx.Err()
	}
	services.CheckUpdate = func(ctx context.Context, sourceApp, destination string) error {
		if destination != targetApp {
			return errPortalServingSelection
		}
		return checkPair(ctx, sourceApp, destination)
	}
	program, digest := portalServingUpdateRoomVerifier, portalServingUpdateRoomVerifierSHA256
	if program != "" || digest != "" {
		services.OpenUpdateRoomVerifier = func(ctx context.Context, sourceApp, targetApp string) (string, error) {
			if !selection.isUpdateApp(targetApp) || targetApp != target.PackageRoot &&
				slices.Index(sources, sourceApp) >= slices.Index(sources, targetApp) {
				return "", errPortalServingSelection
			}
			if err := checkPair(ctx, sourceApp, targetApp); err != nil {
				return "", err
			}
			if !snajpagentStoreProgram(program, "snajpagent") || !validSnajpagentUpdateVerifierDigest(digest) ||
				checkPortalServingReader(program, selection.updateWriter) != nil || snajpagentDirectWriterDigest(program) != digest {
				return "", errPortalServingSelection
			}
			return program, ctx.Err()
		}
	}
	return nil
}

func validSnajpagentUpdateVerifierDigest(digest string) bool {
	return len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}
