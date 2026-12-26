package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/aither64/dev-workspace/portal/internal/agentbackend"
	"github.com/aither64/dev-workspace/portal/internal/session"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

func runInstalledTeamCommand(ctx context.Context, binding session.BackendBinding, options piTeamCommandOptions, output io.Writer) error {
	if binding.Backend == agentbackend.Pi {
		return runPiTeamCommand(ctx, options, output)
	}
	scope := portalweb.SnajpagentTeamScopeKey(binding)
	if scope == "" {
		return errors.New("Team roster is unavailable.")
	}
	if options.From != "" && options.From != "lead" {
		return errors.New("The Team command requires the operator.")
	}
	origin, err := url.Parse(options.Origin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return errors.New("Invalid workspace portal origin.")
	}
	method := http.MethodPost
	fields := map[string]any{"action": options.Command, "messageId": options.MessageID}
	switch options.Command {
	case "list":
		method = http.MethodGet
		fields = nil
	case "configure":
		if options.Address == "" || options.Address == "lead" || options.Model == "" || options.Effort == "" {
			return errors.New("Choose a team member, model and reasoning effort.")
		}
		fields = map[string]any{"action": "configure", "address": options.Address, "model": options.Model, "reasoningEffort": options.Effort}
	case "assign":
		fields["to"], fields["message"] = options.To, options.Message
	case "add":
		fields["role"] = options.Role
		if options.Model != "" || options.Effort != "" {
			fields["model"], fields["reasoningEffort"] = options.Model, options.Effort
		}
	case "irc-enable", "irc-disable":
		fields["address"] = options.Address
		if options.Command == "irc-enable" {
			fields["confirmIRC"] = true
		}
	default:
		return errors.New("Unsupported Team operation.")
	}
	var body io.Reader
	if fields != nil {
		encoded, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	client, closeClient, err := privatePiPortalClient(options.Socket)
	if err != nil {
		return err
	}
	defer closeClient()
	request, err := http.NewRequestWithContext(ctx, method, "http://"+origin.Host+"/api/sessions/"+url.PathEscape(options.Slug)+"/team", body)
	if err != nil {
		return err
	}
	request.Header.Set("Origin", origin.String())
	request.Header.Set(portalweb.SnajpagentTeamScopeHeader, scope)
	request.Header.Set("Accept", "application/json")
	if fields != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		if options.Command == "configure" {
			return errors.New("Change unconfirmed. Check the member with dev-session team list.")
		}
		return errors.New("Team request is unconfirmed. Keep the same message ID.")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if options.Command == "configure" {
			var failure struct{ Error string }
			if json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&failure) == nil && failure.Error != "" {
				return errors.New(failure.Error)
			}
			return fmt.Errorf("Change unconfirmed (HTTP %d). Check the member with dev-session team list.", response.StatusCode)
		}
		return fmt.Errorf("Team request returned HTTP %d. Keep the same message ID.", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 || !json.Valid(data) {
		return errors.New("Team response is unavailable.")
	}
	_, err = output.Write(data)
	return err
}
