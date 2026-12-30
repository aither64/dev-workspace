package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/communication"
)

func communicationCommand(args []string) error {
	flags := flag.NewFlagSet("communication", flag.ContinueOnError)
	workspace := flags.String("workspace", "", "workspace root")
	state := flags.String("user-state-root", "", "private state root")
	name := flags.String("workspace-name", "", "registered workspace for the selected viewer")
	registry := flags.String("registry", "", "workspace registration for the selected viewer")
	authority := flags.String("authority-dir", "", "runtime authority directory")
	socket := flags.String("socket", "", "Codex socket")
	slug := flags.String("session-slug", "", "source session")
	portalSocket := flags.String("portal-socket", "", "serving portal private socket")
	portalOrigin := flags.String("portal-origin", "", "registered portal origin")
	approvalStdin := flags.Bool("approval-stdin", false, "original user approval read from request stdin")
	expected := flags.String("expected-root-thread-id", "", "bound native caller")
	expire := flags.Bool("expire", false, "lifecycle owner expires grants under its session lock")
	var admissionOptions communicationAdmissionOptions
	flags.StringVar(&admissionOptions.packageRoot, "package-root", "", "parent invocation package")
	flags.StringVar(&admissionOptions.profile, "host-profile", "", "parent invocation profile")
	flags.StringVar(&admissionOptions.lockPath, "transition-lock", "", "parent transition lock")
	flags.StringVar(&admissionOptions.descriptor, "transition-lock-fd", "", "borrowed parent transition descriptor")
	flags.StringVar(&admissionOptions.identity, "expected-profile-identity", "", "parent profile identity")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !canonicalAbsolutePath(*workspace) || !canonicalAbsolutePath(*state) {
		return errors.New("communication requires workspace and private state")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	var checkForwarder func() error
	if *name != "" || *registry != "" {
		checkForwarder, err = communicationSelectedForwarder(ctx, admissionOptions, executable,
			*name, *workspace, *registry, *state, *authority, *socket, *portalSocket, *portalOrigin)
		if err != nil {
			return err
		}
	}
	admission, err := newCommunicationAdmissionWithForwarder(admissionOptions, executable, checkForwarder)
	if err != nil {
		return err
	}
	if admission != nil {
		defer admission.expire()
	}
	native := communication.Native{Workspace: *workspace, StateRoot: *state, AuthorityDir: *authority, Socket: *socket}
	service, err := native.Service()
	if err != nil {
		return err
	}
	if admission != nil {
		service.Store.Schema2Write = admission.withWrite
	}
	if *expire {
		if checkForwarder != nil {
			return errCommunicationReportForwarder
		}
		return service.Expire(ctx, *slug)
	}
	var request communication.Request
	d := json.NewDecoder(io.LimitReader(os.Stdin, 256*1024))
	d.DisallowUnknownFields()
	if err := d.Decode(&request); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("trailing communication request")
	}
	caller, err := communication.EndpointFor(*workspace, *state, *slug, request.Action == "history" || request.Action == "list")
	if err != nil {
		return err
	}
	if *expected != "" && (caller.Codex == nil || native.RequireCurrentCaller(*caller.Codex, *expected) != nil) {
		return errors.New("calling lead identity changed")
	}
	if *expected != "" {
		service.AuthorizeEndpoint = func(_ context.Context, endpoint communication.EndpointRecord) error {
			if endpoint.Slug() == caller.Slug() {
				return native.RequireCurrentCaller(*endpoint.Codex, *expected)
			}
			return nil
		}
	}
	service.ResolveEndpoint = func(slug string) (communication.EndpointRecord, error) {
		return communication.EndpointFor(*workspace, *state, slug, false)
	}
	if request.Action == "report-pair" {
		if checkForwarder == nil || admission == nil ||
			request != (communication.Request{Action: "report-pair", Peer: request.Peer}) {
			return errCommunicationReportForwarder
		}
		if err := admission.recheck(); err != nil {
			return err
		}
		selection, err := service.ReadReportPair(ctx, caller, request.Peer)
		if err != nil {
			return err
		}
		if err := admission.recheck(); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(selection)
	}
	if checkForwarder != nil && caller.Codex != nil && *expected != "" && request.ReportPair == "" {
		view, err := native.LeadExchange(ctx, *caller.Codex, *expected, request)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(view)
	}
	if checkForwarder != nil && caller.Snajpagent == nil {
		return errCommunicationReportForwarder
	}
	if request.ReportPair != "" && (request.Action != "allow" || !*approvalStdin) {
		return communication.ErrReportSelectionChanged
	}
	if caller.Snajpagent != nil && (request.Action == "list" || request.Action == "history") {
		if admission == nil {
			return errors.New("communication parent invocation is required")
		}
		if err := admission.recheck(); err != nil {
			return err
		}
	}
	if request.Action != "list" && request.Action != "history" {
		peer, err := service.ResolveEndpoint(request.Peer)
		if err != nil {
			if request.ReportPair != "" {
				return communication.ErrReportSelectionChanged
			}
			return err
		}
		if request.ReportPair == "" && request.GrantID == "" && request.ExchangePair == "" {
			request.ExchangePair = communication.LeadPairScope(caller, peer)
		}
		reportSend := communication.IsFullCodexReportSend(caller, peer, request)
		reportAllow := request.ExchangePair == "" && request.Action == "allow" && communication.FullCodexReportPair(caller, peer)
		if (reportAllow || request.ReportPair != "") && (request.ReportPair == "" ||
			request.ReportPair != communication.ReportPairScope(*workspace, caller, peer)) {
			return communication.ErrReportSelectionChanged
		}
		if reportAllow && (!*approvalStdin || !communication.ExplicitReportApproval(request.Approval)) {
			return communication.ErrReportApproval
		}
		if reportSend && checkForwarder == nil || checkForwarder != nil && request.ExchangePair == "" && !(reportSend || reportAllow && caller.Snajpagent != nil) {
			return errCommunicationReportForwarder
		}
		if request.ExchangePair == "" && communication.IsSnajpagentLegacySend(caller, peer, request) {
			view, err := service.ReadSnajpagentLegacySend(ctx, caller, peer, request)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(view)
		}
		forward := caller.Codex == nil || peer.Codex == nil
		if request.MessageID != "" || request.ReplyTo != "" {
			previous, err := service.ReadEndpoint(ctx, caller)
			if err != nil {
				return err
			}
			for _, message := range previous.Messages {
				if (message.ID == request.MessageID || message.ID == request.ReplyTo) && (message.From.Codex == nil || message.To.Codex == nil) {
					forward = true
				}
			}
		}
		if forward {
			if admission == nil {
				return errors.New("Pi communication requires the complete parent invocation")
			}
			if err := admission.recheck(); err != nil {
				return err
			}
			return forwardCommunication(ctx, *workspace, *state, *authority, *portalSocket, *portalOrigin, caller, request, admission, os.Stdout, *expected)
		}
	}
	view, err := service.RunEndpoint(ctx, caller, request)
	if err != nil {
		return err
	}
	if request.MessageID != "" {
		messages := view.Messages[:0]
		for _, message := range view.Messages {
			if message.ID == request.MessageID {
				messages = append(messages, message)
			}
		}
		view.Messages = messages
	}
	if request.Action == "list" {
		view.Messages = nil
	}
	if len(view.Messages) > 10 {
		view.Messages = view.Messages[len(view.Messages)-10:]
	}
	return json.NewEncoder(os.Stdout).Encode(view)
}
