package web

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionview"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
)

func TestReleasedResumeUsesOnlyExactIssuedMixedCut(t *testing.T) {
	f := newArchiveFixture(t)
	prior := f.services
	launch, err := prior.launch(f.lead.Spec.InstanceDirectory, f.lead.Supervisor, f.lead.Worker, f.lead.Owner,
		f.stopped.Executable, prior.authDirectory)
	if err != nil {
		t.Fatal(err)
	}
	seal := sessionlaunch.SealedResumeWriter{Worker: launch.Predecessor, Journal: f.stopped, ReadySHA256: planDigest("ready")}
	seal.Journal.Executable = filepath.Join(seal.Worker.Host.Descriptor.AppStorePath, "bin", "snajpagent")
	if !seal.Worker.Valid() {
		t.Fatal("invalid fixture predecessor")
	}
	host := seal.Worker.Host
	host.Descriptor.ReplacesRequestID, host.Descriptor.RequestID = host.Descriptor.RequestID, "22222222-2222-4222-8222-222222222222"
	host.BootID, host.InvocationID, host.Digest = "44444444-4444-4444-8444-444444444444", strings.Repeat("3", 32), planDigest("new host")
	request := launch.Request
	request.ID, request.PreviousRequestID = "55555555-5555-4555-8555-555555555555", seal.Worker.Worker.RequestID
	request.Action, request.Name, request.SessionID = supervisor.WorkerResume, "", seal.Journal.Owner.SessionID
	request.NativeTeamFallback, request.FixedPrimarySelection, request.IRCControl = true, true, true
	request.HostContext, request.HostContextSHA256, err = supervisor.TeamHostContext("fixture", []string{"lead", "implementer0"})
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.Repeat("a", 32) + ".1.2.3.4"
	cut, err := encodeSnajpagentResumeCut(seal.Journal, f.lead.Input.Sequence, f.lead.Input.RequestID, sessionview.StartupAnchor{}, revision)
	if err != nil {
		t.Fatal(err)
	}
	request.ManagedResume = supervisor.ManagedResumeProjection{
		Predecessor: seal.Worker, Owner: seal.Journal.Owner, ReadySHA256: seal.ReadySHA256, Cut: cut,
	}
	ref, err := supervisor.LeadStageRef(host, request)
	if err != nil {
		t.Fatal(err)
	}
	p := seal.Journal
	p.Owner.InstanceID = strings.Repeat("c", 32)
	p.Sequence, p.End, p.SHA256 = 4, 600, planDigest("P")
	b := sessionview.DirectWatermark{Sequence: 5, End: 700, SHA256: planDigest("B")}
	selected := sessionlaunch.ReleasedRecovery{
		Source: sessionlaunch.ManagedRecoveryResumeSource{TargetApp: host.Descriptor.AppStorePath},
		Arm: sessionlaunch.ManagedResumeRecord{Request: sessionlaunch.ManagedResumeSpec{
			Recovery: &sessionlaunch.ManagedRecoveryResumeLink{},
		}},
		Writers: sessionlaunch.WriterContinuity{Owner: seal.Journal.Owner, FirstInput: f.lead.Input, Incoming: &p,
			Intervals: []sessionlaunch.WriterInterval{{Owner: p.Owner}, {
				Owner: seal.Journal.Owner, Worker: seal.Worker.Worker, Supervisor: seal.Worker.Host, Incoming: &p,
				Outgoing: &seal.Journal, RecoveryBoundary: &b,
			}}},
	}
	progress := sessionlaunch.ManagedResumeProgress{Phase: sessionlaunch.WorkerIssued, Supervisor: host, Worker: ref,
		Request: sessionlaunch.ManagedResumeSpec{Spec: sessionlaunch.Spec{Descriptor: host.Descriptor, Worker: request},
			Cold: &sessionlaunch.ManagedColdResumeLink{}, Cohort: &sessionlaunch.ManagedResumeCohort{}}}
	check := func(ctx context.Context) error { return ctx.Err() }
	got, err := snajpagentReleasedResumePredecessor(t.Context(), selected, progress, host, request, seal, revision, check)
	if err != nil || got != seal.Journal.Owner.InstanceID || got == p.Owner.InstanceID {
		t.Fatalf("issued mixed lead did not select its immediate predecessor: %v", err)
	}
	for name, change := range map[string]func(*sessionlaunch.ManagedResumeProgress, *supervisor.Observation, *supervisor.WorkerRequest, *sessionlaunch.SealedResumeWriter){
		"not issued": func(p *sessionlaunch.ManagedResumeProgress, _ *supervisor.Observation, _ *supervisor.WorkerRequest, _ *sessionlaunch.SealedResumeWriter) {
			p.Phase = sessionlaunch.HostReady
		},
		"already completed": func(p *sessionlaunch.ManagedResumeProgress, _ *supervisor.Observation, _ *supervisor.WorkerRequest, _ *sessionlaunch.SealedResumeWriter) {
			p.Phase = sessionlaunch.Ready
		},
		"same boot": func(p *sessionlaunch.ManagedResumeProgress, h *supervisor.Observation, _ *supervisor.WorkerRequest, s *sessionlaunch.SealedResumeWriter) {
			h.BootID, p.Supervisor.BootID = s.Journal.Owner.BootID, s.Journal.Owner.BootID
		},
		"crossed stopped cut": func(_ *sessionlaunch.ManagedResumeProgress, _ *supervisor.Observation, _ *supervisor.WorkerRequest, s *sessionlaunch.SealedResumeWriter) {
			s.Journal.End++
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, h, r, s := progress, host, request, seal
			change(&p, &h, &r, &s)
			if predecessor, err := snajpagentReleasedResumePredecessor(t.Context(), selected, p, h, r, s, revision, check); err == nil || predecessor != "" {
				t.Fatal("ineligible issue got native Resume authority")
			}
		})
	}
	checks := 0
	deny := func(context.Context) error {
		checks++
		if checks > 1 {
			return sessionlaunch.ErrHeld
		}
		return nil
	}
	if predecessor, err := snajpagentReleasedResumePredecessor(t.Context(), selected, progress, host, request, seal, revision, deny); err == nil || predecessor != "" {
		t.Fatal("authority changed after matching the issue and still got native argv")
	}
}
