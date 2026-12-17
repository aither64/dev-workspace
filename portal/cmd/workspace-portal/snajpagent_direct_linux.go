//go:build linux

package main

import (
	"context"
	"reflect"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

const snajpagentDirectAuthorityPath = "/etc/dev-workspaces/snajpagent-direct.json"

func resolveSnajpagentDirectMenu(data []byte, authority snajpagentNewAuthority) (*providerconfig.LaunchMenu, error) {
	var companion struct {
		Schema        int                     `json:"schema"`
		WorkspaceName string                  `json:"workspace_name"`
		SelectionMenu snajpagentSelectionMenu `json:"selection_menu"`
	}
	if authority.Schema != snajpagentGatewayTurnsSchema ||
		decodeSnajpagentInstalledObject(data, &companion, "schema", "workspace_name", "selection_menu") != nil ||
		companion.Schema != 1 || companion.WorkspaceName != authority.WorkspaceName {
		return nil, errSnajpagentNewAuthority
	}
	legacy, err := authority.SelectionMenu.wire()
	if err != nil || len(legacy.Profiles) != 2 {
		return nil, errSnajpagentNewAuthority
	}
	direct, err := companion.SelectionMenu.wire()
	if err != nil || len(direct.Profiles) != 2 || direct.Fallback != nil ||
		!reflect.DeepEqual(direct.Profiles[0], legacy.Profiles[0]) ||
		direct.Initial != (snajpagentSelectionWire{Provider: "openai", Model: "gpt-6-luna", Effort: "low"}) {
		return nil, errSnajpagentNewAuthority
	}
	return resolveSnajpagentLaunchMenu(companion.SelectionMenu, authority.GatewayProvider, 1)
}

func loadSnajpagentDirectMenu(authority snajpagentNewAuthority) (*providerconfig.LaunchMenu, error) {
	data, err := readSnajpagentAuthorityFile(snajpagentDirectAuthorityPath, 0)
	if err != nil {
		return nil, err
	}
	return resolveSnajpagentDirectMenu(data, authority)
}

// Passive reads reprove the original package. New and covered Resume also
// recheck the separate direct declaration and catalog before effects.
func configureSnajpagentDirect(services *portalweb.SnajpagentNewServices, app string, authority snajpagentNewAuthority) {
	if !services.ManagedSessionV1 {
		return
	}
	services.CheckNativeDirect = newSnajpagentNativeDirectCheck(app, services.CheckAuthority)
	services.DirectSelectionMenu, services.CheckDirectProviderMenu = bindSnajpagentDirectMenu(authority, services.CheckNativeDirect)
}

func newSnajpagentNativeDirectCheck(app string, checkAuthority func(context.Context) error) func(context.Context) error {
	if supported, err := supervisor.ReadNativeDirectMarker(app); err != nil || !supported {
		return nil
	}
	return func(ctx context.Context) error {
		if err := checkAuthority(ctx); err != nil {
			return err
		}
		if supported, err := supervisor.ReadNativeDirectMarker(app); err != nil || !supported {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
}

func bindSnajpagentDirectMenu(authority snajpagentNewAuthority, checkNativeDirect func(context.Context) error) (*providerconfig.LaunchMenu, func(context.Context) error) {
	if checkNativeDirect == nil {
		return nil, nil
	}
	menu, err := loadSnajpagentDirectMenu(authority)
	if err != nil {
		return nil, nil
	}
	return menu, func(ctx context.Context) error {
		if err := checkNativeDirect(ctx); err != nil {
			return err
		}
		current, err := loadSnajpagentDirectMenu(authority)
		if err != nil || !reflect.DeepEqual(current, menu) {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
}
