//go:build linux

package main

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/ownerlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

type prepareSnajpagentWriter func(context.Context, ownerlaunch.JournalSnapshot, string, sessionview.PrepareShutdownRequest, bool,
	func(context.Context, sessionview.PrepareShutdownRequest) error) (sessionview.PrepareShutdownRequest, sessionview.PrepareShutdownReceipt, error)

// prepareSnajpagentCohort proceeds in frozen order. A bound request is always
// looked up on its original writer. Only the first issue can bind a generation.
// The caller rechecks the entire final cut before entering this stage.
func prepareSnajpagentCohort(ctx context.Context, pair *snajpagentArchivePair, check func(context.Context) error, prepare prepareSnajpagentWriter, verifyProjection bool) error {
	record := pair.journal.record
	if record.Cohort == nil || !record.Valid(record.OperationID, record.Sample.Target.Session.Workspace, record.Sample.Target.Session.Slug) ||
		record.Phase != "quiescing" && record.Phase != "bound" || record.Cohort.ReleaseGeneration() != "" && record.Cohort.Final == nil || check(ctx) != nil {
		return errSnajpagentArchive
	}
	for i := 0; i <= len(record.Cohort.Members); i++ {
		record = pair.journal.record
		request, receipt, journal := record.Request, record.Receipt, record.LeadCut().Journal
		if i > 0 {
			member := record.Cohort.Members[i-1]
			request, receipt, journal = member.Request, member.Receipt, member.Sampled
			if record.Cohort.Final != nil {
				journal = record.Cohort.Final.Members[i-1]
			}
		}
		if receipt != nil {
			if receipt.Status != sessionview.Prepared && !(verifyProjection && record.ProjectionRefusal(receipt)) {
				return errSnajpagentArchive
			}
			continue
		}
		if check(ctx) != nil {
			return errSnajpagentArchive
		}
		fresh := request.Generation == 0
		save := func(request sessionview.PrepareShutdownRequest, receipt *sessionview.PrepareShutdownReceipt) error {
			next := pair.journal.record
			next.Phase = "bound"
			if i == 0 {
				next.Request, next.Receipt = request, receipt
			} else {
				cohort := *next.Cohort
				cohort.Members = slices.Clone(cohort.Members)
				cohort.Members[i-1].Request, cohort.Members[i-1].Receipt = request, receipt
				next.Cohort = &cohort
			}
			if receipt != nil && receipt.Status == sessionview.Rejected && !(verifyProjection && record.ProjectionRefusal(receipt)) {
				next.Phase = "rejected"
			}
			return pair.persist(next)
		}
		var bind func(context.Context, sessionview.PrepareShutdownRequest) error
		if fresh {
			bind = func(ctx context.Context, bound sessionview.PrepareShutdownRequest) error {
				if check(ctx) != nil {
					return errSnajpagentArchive
				}
				if err := save(bound, nil); err != nil {
					return err
				}
				request = bound
				return nil
			}
		}
		bound, prepared, err := prepare(ctx, journal.JournalSnapshot, record.Sample.ControlGroup, request, fresh, bind)
		if err != nil || check(ctx) != nil || bound != request ||
			prepared.Status != sessionview.Prepared && prepared.Status != sessionview.Rejected {
			return errSnajpagentArchive
		}
		if err := save(bound, &prepared); err != nil {
			return err
		}
		if prepared.Status == sessionview.Rejected && !(verifyProjection && record.ProjectionRefusal(&prepared)) {
			return errSnajpagentArchive
		}
	}
	if check(ctx) != nil {
		return errSnajpagentArchive
	}
	record = pair.journal.record
	record.Phase = "prepared"
	return pair.persist(record)
}

func continueSnajpagentCohortShutdown(scope *snajpagentArchiveCommandScope, pair *snajpagentArchivePair) error {
	record := pair.journal.record
	options := scope.preflightOptions(nil)
	if options.ArchivedFrom != "" {
		if record.Phase != "drained" || portalweb.ProveSnajpagentCohortDrain(scope.ctx, options, record) != nil {
			return errSnajpagentArchive
		}
		return json.NewEncoder(os.Stdout).Encode(record)
	}
	// Retain the original refusal and request. The bound phase repeats the
	// full live check before touching another writer, and again before Stop.
	verifyProjection := options.Operation == "archive" && options.ArchiveVerifier != ""
	if record.Phase == "rejected" && verifyProjection && record.NeedsArchiveVerifier() {
		record.Phase = "bound"
		if scope.check(scope.ctx) != nil || pair.persist(record) != nil {
			return errSnajpagentArchive
		}
	}
	if record.Phase == "sampled" {
		if !archiveCohortFitsTerminalPair(pair) || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		record.Phase = "quiescing"
		if err := pair.persist(record); err != nil {
			return err
		}
	}
	if record.Phase == "quiescing" || record.Phase == "bound" {
		for {
			next, err := portalweb.RecheckSnajpagentArchiveCohort(scope.ctx, options, record)
			if err != nil || scope.check(scope.ctx) != nil {
				return errSnajpagentArchive
			}
			if reflect.DeepEqual(next, record) {
				break
			}
			if record.Cohort.Final != nil || next.Cohort == nil || next.Cohort.Final == nil || pair.persist(next) != nil {
				return errSnajpagentArchive
			}
			record = next
		}
		if err := prepareSnajpagentCohort(scope.ctx, pair, scope.check, ownerlaunch.PrepareShutdown, verifyProjection); err != nil {
			return err
		}
		record = pair.journal.record
	}
	fresh := record.Phase == "prepared"
	if fresh {
		if _, err := portalweb.RecheckSnajpagentArchiveCohort(scope.ctx, options, record); err != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		record.Phase = "draining"
		if err := pair.persist(record); err != nil {
			return err
		}
	}
	switch record.Phase {
	case "draining":
		if portalweb.DrainSnajpagentArchiveCohort(scope.ctx, options, record, fresh) != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
		record.Phase, record.Drained = "drained", &record.Sample.Target
		if err := pair.persist(record); err != nil {
			return err
		}
	case "drained":
		if portalweb.ProveSnajpagentCohortDrain(scope.ctx, options, record) != nil || scope.check(scope.ctx) != nil {
			return errSnajpagentArchive
		}
	default:
		return errSnajpagentArchive
	}
	return json.NewEncoder(os.Stdout).Encode(record)
}

// archiveCohortFitsTerminalPair reserves space in both enclosing documents
// before consent is withdrawn. It models the largest final W and generation,
// plus a bounded refusal for each possible prepare outcome.
func archiveCohortFitsTerminalPair(pair *snajpagentArchivePair) bool {
	record := pair.journal.record
	var cohort portalweb.SnajpagentArchiveCohort
	if record.Cohort != nil {
		cohort = *record.Cohort
		cohort.Members = slices.Clone(cohort.Members)
		record.Cohort = &cohort
	}
	record.Phase, record.Drained = "drained", &record.Sample.Target
	watermark := sessionview.DirectWatermark{Sequence: math.MaxInt64, End: math.MaxInt64, SHA256: strings.Repeat("a", 64)}
	finalCut := func(j ownerlaunch.StoppedJournalSnapshot) ownerlaunch.StoppedJournalSnapshot {
		j.Sequence, j.End, j.SHA256 = watermark.Sequence, watermark.End, watermark.SHA256
		return j
	}
	if gen := cohort.ReleaseGeneration(); gen != "" {
		cohort.Final = &portalweb.SnajpagentArchiveCohortCut{RosterSHA256: cohort.RosterSHA256,
			ReleasedGeneration: gen, Lead: finalCut(record.Sample.Journal)}
	}
	prepare := func(request *sessionview.PrepareShutdownRequest) *sessionview.PrepareShutdownReceipt {
		request.Generation, request.Watermark = math.MaxInt64, watermark
		return &sessionview.PrepareShutdownReceipt{Request: *request, Scoped: true, Status: sessionview.Prepared,
			Proof: sessionview.PrepareShutdownProof{Watermark: watermark, DirectCovered: true, InitialSequence: math.MaxInt64,
				InitialRequestID: strings.Repeat("a", 32), AuthRevision: strings.Repeat("a", 64)}}
	}
	record.Receipt = prepare(&record.Request)
	for i := range cohort.Members {
		member := &cohort.Members[i]
		member.Receipt = prepare(&member.Request)
		member.Receipt.Proof.Startup = member.Startup
		if cohort.Final != nil {
			cohort.Final.Members = append(cohort.Final.Members, finalCut(member.Sampled))
		}
	}
	for _, current := range []snajpagentArchiveDocument{pair.journal, pair.sidecar} {
		limit := 64 << 10
		schema := current.value["schema"]
		if schema == json.Number("5") && current.path == pair.sidecar.path ||
			record.Cohort != nil && (record.Schema == 4 || record.Schema == 5) &&
				(schema == json.Number("6") || schema == json.Number("3")) {
			limit = snajpagentArchivePairLimit
		}
		document := maps.Clone(current.value)
		document["snajpagent"] = record
		data, err := json.MarshalIndent(document, "", "  ")
		// Count the newline and reserve space for phase and terminal metadata.
		if err != nil || len(data)+1 > limit-2048 {
			return false
		}
	}
	return true
}
