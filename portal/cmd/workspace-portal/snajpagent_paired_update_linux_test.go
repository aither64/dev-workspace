package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func TestPortalServingUpdateRejectsSavedOrdinaryBinding(t *testing.T) {
	saved := &portalweb.SnajpagentPairedWriter{PackageRoot: "/saved-ordinary"}
	services := &portalweb.SnajpagentNewServices{
		SavedOrdinaryWriters: []*portalweb.SnajpagentPairedWriter{saved},
		SavedNWriter:         &portalweb.SnajpagentPairedWriter{PackageRoot: "/saved-n"},
	}
	// A contradictory proposed binding must fail before reading authority or
	// writing UpdateWriter into the shared receipt lookup.
	selection := &portalServingSelection{savedN: "/saved-n", updatePackage: saved.PackageRoot, updateWriter: "/native", updateReader: "/reader"}
	if err := bindSnajpagentPairedUpdate(t.Context(), serveOptions{}, selection, services); !errors.Is(err, errPortalServingSelection) || services.UpdateWriter != nil {
		t.Fatalf("saved owner shadowed by Update: %v", err)
	}
	if !services.CanBindUpdateWriter("/distinct-target") || services.CanBindUpdateWriter(saved.PackageRoot) {
		t.Fatal("Update target availability ignored saved owner identity")
	}
}

func TestPortalServingUpdateRoutesLiteralAppBeforeSharedRWriter(t *testing.T) {
	root := t.TempDir()
	native := filepath.Join(root, "native")
	if err := os.WriteFile(native, nil, 0700); err != nil {
		t.Fatal(err)
	}
	link := func(app string) string {
		t.Helper()
		bin := filepath.Join(app, "bin")
		if err := os.MkdirAll(bin, 0700); err != nil {
			t.Fatal(err)
		}
		writer := filepath.Join(bin, "snajpagent")
		if err := os.Symlink(native, writer); err != nil {
			t.Fatal(err)
		}
		return writer
	}
	update, savedR := filepath.Join(root, "update"), filepath.Join(root, "saved-r")
	updateLink, rLink := link(update), link(savedR)
	alias := link(filepath.Join(root, "alias"))
	selection := portalServingSelection{
		declaredPrimary: "/head", reader: "/ordinary", savedN: "/saved-n", savedR: savedR, savedRWriter: native,
		savedRReader: "/r-reader", savedRFailedDirectReader: "/r-reader", updatePackage: update,
		updateWriter: native, updateReader: "/update-reader", check: func() error { return nil },
	}
	oldReader := portalServingSavedRReader
	portalServingSavedRReader = selection.savedRReader
	t.Cleanup(func() { portalServingSavedRReader = oldReader })
	for _, tc := range []struct{ path, reader string }{
		{updateLink, selection.updateReader}, {rLink, selection.savedRReader}, {alias, ""},
	} {
		reader, err := selection.openHistoryReader(t.Context(), tc.path)
		if reader != tc.reader || (err != nil) != (tc.reader == "") {
			t.Errorf("reader for %s = %q, %v", tc.path, reader, err)
		}
	}
	if selection.failedDirectReaderMode(updateLink, selection.savedRReader) != 0 {
		t.Fatal("Update inherited the saved R Failed Direct proof")
	}
	current := selection
	current.primaryWriter = native
	current.primaryReader = selection.updateReader
	current.boundFailedDirectReader = selection.updateReader
	current.updateSources = []string{"/qualified"}
	if current.failedDirectReaderMode(updateLink, selection.updateReader) == 0 || current.failedDirectReaderMode(updateLink, selection.savedRReader) != 0 {
		t.Fatal("Update lost the primary proof or used the wrong reader")
	}
	for _, marker := range []struct {
		sources []string
		reader  string
		want    bool
	}{
		{[]string{selection.savedN}, selection.savedRReader, true},
		{[]string{selection.savedR}, selection.savedRReader, false},
		{[]string{selection.savedN, selection.savedR}, selection.savedRReader, false},
		{[]string{selection.savedN}, "/foreign-reader", false},
	} {
		if selection.matchesUpdateMarker(supervisor.GracefulUpdateMarker{Sources: marker.sources, Reader: marker.reader}) != marker.want {
			t.Errorf("wrong Update marker admission for %+v", marker)
		}
	}
	selection.check = func() error { return errPortalServingSelection }
	if reader, err := selection.openHistoryReader(t.Context(), updateLink); reader != "" || !errors.Is(err, errPortalServingSelection) {
		t.Fatalf("stale selection kept Update History: %q, %v", reader, err)
	}
}

func TestPortalServingUpdateTargetsCurrentPrimary(t *testing.T) {
	s := portalServingSelection{declaredPrimary: "/head", primaryReader: "/reader", savedN: "/legacy", ordinaryPredecessors: []portalServingOrdinaryPredecessor{{App: "/one"}, {App: "/two"}}}
	marker := supervisor.GracefulUpdateMarker{Primary: "/head", Reader: "/reader", Sources: []string{"/two", "/one"}}
	if !s.matchesUpdateMarker(marker) {
		t.Fatal("current pair refused")
	}
	for _, change := range []func(*supervisor.GracefulUpdateMarker){
		func(m *supervisor.GracefulUpdateMarker) { m.Primary = "/other" },
		func(m *supervisor.GracefulUpdateMarker) { m.Reader = "/other" },
		func(m *supervisor.GracefulUpdateMarker) { m.Sources = []string{"/two", "/legacy"} },
		func(m *supervisor.GracefulUpdateMarker) { m.Sources = []string{"/head"} },
	} {
		crossed := marker
		change(&crossed)
		if s.matchesUpdateMarker(crossed) {
			t.Fatalf("crossed marker %+v", crossed)
		}
	}
}

func TestPortalServingUpdateKeepsDurableComposer(t *testing.T) {
	const digest = "62eb97d31c57a14cfeddd0bfe0873673fc801ca8a0b697bc2c7790a6338a4fdc"
	oldW, oldR := portalServingOrdinaryWriterSHA256, portalServingOrdinaryViewerReaderSHA256
	oldBoundW, oldBoundR := portalServingBoundFailedDirectWriterSHA256, portalServingBoundFailedDirectReaderSHA256
	t.Cleanup(func() {
		portalServingOrdinaryWriterSHA256, portalServingOrdinaryViewerReaderSHA256 = oldW, oldR
		portalServingBoundFailedDirectWriterSHA256, portalServingBoundFailedDirectReaderSHA256 = oldBoundW, oldBoundR
	})
	portalServingOrdinaryWriterSHA256, portalServingOrdinaryViewerReaderSHA256 = digest, "reader-sha"
	portalServingBoundFailedDirectWriterSHA256, portalServingBoundFailedDirectReaderSHA256 = digest, "reader-sha"
	s := portalServingSelection{primaryWriter: "writer", primaryReader: "reader", updateWriter: "writer", updateReader: "reader", updatePackage: "update", updateSources: []string{"source"}}
	if !s.pairedWriterAllowsFreshDurableComposer("update", digest) || s.pairedWriterAllowsFreshDurableComposer("update", composerTaskWriterSHA256) {
		t.Fatal("wrong detached composer writer")
	}
	for _, change := range []func(*portalServingSelection){
		func(v *portalServingSelection) { v.updateSources = nil },
		func(v *portalServingSelection) { v.primaryWriter = "other" },
		func(v *portalServingSelection) { v.updateReader = "other" },
	} {
		crossed := s
		change(&crossed)
		if crossed.pairedWriterAllowsFreshDurableComposer("update", digest) {
			t.Fatal("unqualified composer writer")
		}
	}
	mixed := s
	mixed.updateWriter = "repaired"
	mixed.retainedUpdates = []string{"previous"}
	for _, tc := range []struct {
		app, digest string
		want        bool
	}{
		{"previous", digest, true}, {"previous", updateGapWriterSHA256, false},
		{"update", digest, false}, {"update", updateGapWriterSHA256, true},
	} {
		direct, _, err := mixed.pairedWriterDirectCapabilities(tc.app, tc.digest)
		if mixed.pairedWriterAllowsFreshDurableComposer(tc.app, tc.digest) != tc.want || (err == nil && direct) != tc.want {
			t.Fatalf("unexpected detached privileges for %v", tc)
		}
	}
	portalServingOrdinaryViewerReaderSHA256 = updateActiveReaderSHA256
	portalServingBoundFailedDirectReaderSHA256 = updateActiveReaderSHA256
	mixed.retainedUpdates = []string{"previous", "gap", "active", "compact", "provider"}
	mixed.retainedNatives = map[string]retainedNative{
		"previous": {"writer", digest},
		"gap":      {"gap-writer", updateGapWriterSHA256},
		"active":   {"active-writer", updateActiveWriterSHA256},
		"compact":  {"compact-writer", updateCompactWriterSHA256},
		"provider": {"provider-writer", updateProviderWriterSHA256},
	}
	mixed.updateWriter = "provider-writer"
	for _, tc := range []struct {
		app, digest string
		want        bool
	}{
		{"previous", digest, true}, {"previous", updateGapWriterSHA256, false},
		{"gap", updateGapWriterSHA256, true}, {"gap", digest, false},
		{"gap", updateActiveWriterSHA256, false}, {"update", updateGapWriterSHA256, false},
		{"active", updateActiveWriterSHA256, true}, {"active", updateGapWriterSHA256, false},
		{"active", updateCompactWriterSHA256, false}, {"update", updateCompactWriterSHA256, false},
		{"update", updateProviderWriterSHA256, true}, {"compact", updateProviderWriterSHA256, false},
		{"compact", updateCompactWriterSHA256, true}, {"compact", updateActiveWriterSHA256, false},
		{"provider", updateProviderWriterSHA256, true}, {"provider", updateCompactWriterSHA256, false},
		{"update", updateActiveWriterSHA256, false}, {"alias", updateCompactWriterSHA256, false},
	} {
		direct, _, err := mixed.pairedWriterDirectCapabilities(tc.app, tc.digest)
		if mixed.pairedWriterAllowsFreshDurableComposer(tc.app, tc.digest) != tc.want || (err == nil && direct) != tc.want {
			t.Fatalf("unexpected retained writer privileges for %v", tc)
		}
	}
	portalServingOrdinaryViewerReaderSHA256 = updatePrefixReaderSHA256
	portalServingBoundFailedDirectReaderSHA256 = updatePrefixReaderSHA256
	if !mixed.pairedWriterAllowsFreshDurableComposer("update", updateProviderWriterSHA256) ||
		mixed.pairedWriterAllowsFreshDurableComposer("update", updateGapWriterSHA256) {
		t.Fatal("wrong detached writer with incremental history reader")
	}
	portalServingOrdinaryWriterSHA256, portalServingBoundFailedDirectWriterSHA256 = imageWriterSHA256, imageWriterSHA256
	previous := portalServingOrdinaryPredecessor{writer: "previous", WriterSHA256: updateBaseWriterSHA256}
	chain := portalServingSelection{primaryWriter: "image", ordinaryPredecessors: []portalServingOrdinaryPredecessor{previous, previous, previous}}
	if chain.sharedOrdinaryWriter(0) || !chain.sharedOrdinaryWriter(1) || chain.sharedOrdinaryWriter(2) {
		t.Fatal("wrong supervisor pair")
	}
	chain.ordinaryPredecessors[1].writer = "unrelated"
	if chain.sharedOrdinaryWriter(1) {
		t.Fatal("substituted predecessor")
	}
	current := portalServingOrdinaryPredecessor{App: "retained", writer: "image", WriterSHA256: imageWriterSHA256}
	chain.ordinaryPredecessors = []portalServingOrdinaryPredecessor{current, current, previous, previous, current}
	chain.savedR = "legacy"
	if !chain.sharedOrdinaryWriter(0) || !chain.sharedOrdinaryWriter(1) || chain.sharedOrdinaryWriter(2) || !chain.sharedOrdinaryWriter(3) || chain.sharedOrdinaryWriter(4) || !chain.pairedWriterAllowsFreshDurableComposer("retained", imageWriterSHA256) {
		t.Fatal("supervisor update lost retained writer or accepted nonadjacent alias")
	}
	mixed.primaryWriter = "image"
	mixed.updateWriter = "image-update"
	if !mixed.pairedWriterAllowsFreshDurableComposer("update", imageUpdateSHA256) ||
		mixed.pairedWriterAllowsFreshDurableComposer("update", updateProviderWriterSHA256) ||
		!mixed.pairedWriterAllowsFreshDurableComposer("provider", updateProviderWriterSHA256) ||
		!mixed.pairedWriterAllowsFreshDurableComposer("previous", digest) {
		t.Fatal("wrong detached composer after image upgrade")
	}
	portalServingOrdinaryWriterSHA256, portalServingBoundFailedDirectWriterSHA256 = cycleWriterSHA256, cycleWriterSHA256
	chain.primaryWriter = "cycle"
	chain.ordinaryPredecessors = []portalServingOrdinaryPredecessor{current, current, current, previous, previous, current}
	for i, want := range []bool{false, true, true, false, true, false} {
		if chain.sharedOrdinaryWriter(i) != want {
			t.Fatalf("unexpected sharing at predecessor %d", i)
		}
	}
	if !chain.pairedWriterAllowsFreshDurableComposer("retained", imageWriterSHA256) ||
		chain.pairedWriterAllowsFreshDurableComposer("alias", imageWriterSHA256) ||
		chain.pairedWriterAllowsFreshDurableComposer("retained", cycleWriterSHA256) {
		t.Fatal("wrong retained composer after budget fix")
	}
	chain.ordinaryPredecessors[1].writer = "substitute"
	if chain.sharedOrdinaryWriter(1) || chain.sharedOrdinaryWriter(2) {
		t.Fatal("accepted substituted image writer")
	}
	mixed.primaryWriter = "cycle"
	mixed.updateWriter = "cycle-update"
	mixed.retainedUpdates = append(mixed.retainedUpdates, "image-update")
	mixed.retainedNatives["image-update"] = retainedNative{"image-update", imageUpdateSHA256}
	for _, reader := range []string{updateDeferredReaderSHA256, updatePagingReaderSHA256, updateAccountingReaderSHA256, updatePipelineReaderSHA256, updatePeerTimerReaderSHA256, updateJoinedRoomReaderSHA256, updateFrontierReaderSHA256} {
		portalServingOrdinaryViewerReaderSHA256 = reader
		portalServingBoundFailedDirectReaderSHA256 = reader
		if !mixed.pairedWriterAllowsFreshDurableComposer("update", cycleUpdateSHA256) ||
			mixed.pairedWriterAllowsFreshDurableComposer("update", imageUpdateSHA256) ||
			!mixed.pairedWriterAllowsFreshDurableComposer("image-update", imageUpdateSHA256) ||
			mixed.pairedWriterAllowsFreshDurableComposer("image-update", cycleUpdateSHA256) {
			t.Fatalf("crossed detached update identities for %s", reader)
		}
	}
	portalServingOrdinaryWriterSHA256, portalServingBoundFailedDirectWriterSHA256 = steerWriterSHA256, steerWriterSHA256
	chain.primaryWriter = "steer"
	chain.ordinaryPredecessors[1] = current
	chain.ordinaryPredecessors = append([]portalServingOrdinaryPredecessor{{App: "cycle", writer: "cycle", WriterSHA256: cycleWriterSHA256}}, chain.ordinaryPredecessors...)
	for i, want := range []bool{false, false, true, true, false, true, false} {
		if chain.sharedOrdinaryWriter(i) != want {
			t.Fatalf("unexpected retained sharing after steer repair at %d", i)
		}
	}
	if !retainedSteerUpdate(replayUpdateSHA256) || !retainedSteerUpdate(steerUpdateSHA256) || retainedSteerUpdate(cycleUpdateSHA256) {
		t.Fatal("wrong detached writer for a supervisor-only release")
	}
	mixed.primaryWriter = "steer"
	mixed.updateWriter = "steer-update"
	mixed.retainedUpdates = append(mixed.retainedUpdates, "cycle-update")
	mixed.retainedNatives["cycle-update"] = retainedNative{"cycle-update", cycleUpdateSHA256}
	if !mixed.pairedWriterAllowsFreshDurableComposer("update", replayUpdateSHA256) ||
		!mixed.pairedWriterAllowsFreshDurableComposer("update", steerUpdateSHA256) ||
		mixed.pairedWriterAllowsFreshDurableComposer("update", cycleUpdateSHA256) ||
		!mixed.pairedWriterAllowsFreshDurableComposer("cycle-update", cycleUpdateSHA256) ||
		mixed.pairedWriterAllowsFreshDurableComposer("cycle-update", steerUpdateSHA256) {
		t.Fatal("crossed interrupted host tool update identities")
	}
	portalServingOrdinaryWriterSHA256, portalServingBoundFailedDirectWriterSHA256 = digest, digest
	portalServingBoundFailedDirectReaderSHA256 = ""
	if s.pairedWriterAllowsFreshDurableComposer("update", digest) {
		t.Fatal("lost proof")
	}
}
