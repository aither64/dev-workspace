//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/supervisor"
	portalweb "github.com/aither64/dev-workspace/portal/internal/web"
)

const snajpagentDirectAuthorityPath = "/etc/dev-workspaces/snajpagent-direct.json"

const snajpagentDirectRolePath = "/etc/dev-workspaces/snajpagent-direct-roles-v1.json"

type snajpagentCompanionMenus struct {
	Direct, Gateway *providerconfig.LaunchMenu
}

func resolveSnajpagentCompanionMenus(data []byte, authority snajpagentNewAuthority) (snajpagentCompanionMenus, error) {
	var menus snajpagentCompanionMenus
	var companion struct {
		Schema               int                     `json:"schema"`
		WorkspaceName        string                  `json:"workspace_name"`
		SelectionMenu        snajpagentSelectionMenu `json:"selection_menu"`
		GatewaySelectionMenu snajpagentSelectionMenu `json:"gateway_selection_menu"`
		Fallback             json.RawMessage         `json:"fallback"`
	}
	fields := []string{"schema", "workspace_name", "selection_menu"}
	if authority.Schema != snajpagentGatewayTurnsSchema || decodeSnajpagentInstalledValue(data, &companion) != nil ||
		companion.Schema != 1 || companion.WorkspaceName != authority.WorkspaceName {
		return menus, errSnajpagentNewAuthority
	}
	newFallback := len(companion.Fallback) != 0 || companion.GatewaySelectionMenu != ""
	if newFallback {
		fields = append(fields, "fallback", "gateway_selection_menu")
	}
	if requireSnajpagentInstalledFields(data, fields) != nil {
		return menus, errSnajpagentNewAuthority
	}
	legacy, err := authority.SelectionMenu.wire()
	if err != nil || len(legacy.Profiles) != 2 {
		return menus, errSnajpagentNewAuthority
	}
	direct, err := companion.SelectionMenu.wire()
	if err != nil || len(direct.Profiles) != 2 || direct.Fallback != nil ||
		direct.Initial != (snajpagentSelectionWire{Provider: "openai", Model: "gpt-6-luna", Effort: "low"}) ||
		!snajpagentDirectGatewayMatches(legacy.Profiles[0], direct.Profiles[0], direct.Profiles[1], newFallback) {
		return menus, errSnajpagentNewAuthority
	}
	menus.Direct, err = resolveSnajpagentLaunchMenu(companion.SelectionMenu, authority.GatewayProvider, 1)
	if err != nil || !newFallback {
		return menus, err
	}
	gateway, err := companion.GatewaySelectionMenu.wire()
	var fallback snajpagentSelectionFallbackWire
	if err != nil || len(gateway.Profiles) != 2 || gateway.Fallback != nil || gateway.Initial != legacy.Initial ||
		!reflect.DeepEqual(gateway.Profiles[0], legacy.Profiles[0]) ||
		decodeSnajpagentInstalledObject(companion.Fallback, &fallback, "daybreak", "effort", "model") != nil ||
		fallback != (snajpagentSelectionFallbackWire{Daybreak: true, Effort: "original", Model: "gpt-6-sol"}) {
		return snajpagentCompanionMenus{}, errSnajpagentNewAuthority
	}
	menus.Gateway, err = resolveSnajpagentLaunchMenu(companion.GatewaySelectionMenu, authority.GatewayProvider, 0)
	if err != nil {
		return snajpagentCompanionMenus{}, err
	}
	menu := menus.Gateway
	revision := sha256.Sum256([]byte(menu.AuthorityRevision + "\x00gpt-6-sol\x00original\x00daybreak"))
	menu.AuthorityRevision = hex.EncodeToString(revision[:])
	menu.FallbackOriginalEffort = true
	menu.Fallback = &providerconfig.SubscriptionFallback{Model: providerconfig.Model{ID: fallback.Model}, Daybreak: fallback.Daybreak}
	// Every offered gateway effort must also be authorized for the exact fallback.
	var fallbackEfforts []string
	for _, row := range menu.Profiles[1].Models {
		if row.ID == fallback.Model {
			fallbackEfforts = row.Efforts
			break
		}
	}
	for _, row := range menu.Profiles[0].Models {
		if slices.ContainsFunc(row.Efforts, func(effort string) bool { return !slices.Contains(fallbackEfforts, effort) }) {
			return snajpagentCompanionMenus{}, errSnajpagentNewAuthority
		}
	}
	return menus, nil
}

func snajpagentDirectGatewayMatches(legacy, direct, subscription snajpagentSelectionProfileWire, newFallback bool) bool {
	if reflect.DeepEqual(legacy, direct) {
		return true
	}
	if !newFallback || legacy.Provider != direct.Provider || len(direct.Models) <= len(legacy.Models) ||
		!reflect.DeepEqual(legacy.Models, direct.Models[:len(legacy.Models)]) {
		return false
	}
	sol := direct.Models[len(legacy.Models)]
	if sol.Model != "gpt-6-sol" || len(sol.Efforts) == 0 || slices.ContainsFunc(sol.Efforts, func(effort string) bool {
		return effort != "high" && effort != "xhigh"
	}) {
		return false
	}
	// Additional private IRC pairs must be declared by the direct subscription too.
	for _, extra := range direct.Models[len(legacy.Models)+1:] {
		matched := false
		for _, row := range subscription.Models {
			if reflect.DeepEqual(row, extra) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func loadSnajpagentCompanionMenus(authority snajpagentNewAuthority) (snajpagentCompanionMenus, error) {
	data, err := readSnajpagentAuthorityFile(snajpagentDirectAuthorityPath, 0)
	if err != nil {
		return snajpagentCompanionMenus{}, err
	}
	return resolveSnajpagentCompanionMenus(data, authority)
}

// A separate offers file leaves the original supervisor authorities unchanged.
// It can select models, never endpoints, credentials or fallback policy.
func loadSnajpagentModels(authority snajpagentNewAuthority) ([]*providerconfig.LaunchMenu, error) {
	data, err := readSnajpagentAuthorityFile("/etc/dev-workspaces/snajpagent-models.json", 0)
	if err != nil {
		return nil, err
	}
	return resolveSnajpagentModels(data, authority.GatewayProvider)
}

func resolveSnajpagentModels(data []byte, gateway string) ([]*providerconfig.LaunchMenu, error) {
	var rows []snajpagentSelectionMenu
	if json.Unmarshal(data, &rows) != nil || len(rows) == 0 {
		return nil, errSnajpagentNewAuthority
	}
	menus := make([]*providerconfig.LaunchMenu, 0, len(rows))
	for _, row := range rows {
		menu, err := resolveSnajpagentLaunchMenu(row, gateway, 0)
		if err != nil || menu.Fallback != nil {
			return nil, errSnajpagentNewAuthority
		}
		menus = append(menus, menu)
	}
	return menus, nil
}

// Only mapped Daybreak starts use this additional declaration. Never
// substitute it for the original menu, even if it is a strict superset.
func loadSnajpagentDirectRoleMenu(authority snajpagentNewAuthority) (*providerconfig.LaunchMenu, error) {
	data, err := readSnajpagentAuthorityFile(snajpagentDirectRolePath, 0)
	if err != nil {
		return nil, err
	}
	menus, err := resolveSnajpagentCompanionMenus(data, authority)
	if err != nil || menus.Gateway == nil {
		return nil, errSnajpagentNewAuthority
	}
	return menus.Direct, nil
}

func checkSnajpagentRoleMenu(authority snajpagentNewAuthority, menu *providerconfig.LaunchMenu) func(context.Context) error {
	return func(ctx context.Context) error {
		current, err := loadSnajpagentDirectRoleMenu(authority)
		if err != nil || !reflect.DeepEqual(current, menu) {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
}

// Passive reads reprove the original package. New and covered Resume also
// recheck the separate direct declaration and catalog before effects.
func configureSnajpagentDirect(services *portalweb.SnajpagentNewServices, app string, authority snajpagentNewAuthority) {
	if !services.ManagedSessionV1 {
		return
	}
	services.CheckFixedPrimarySelection = func(ctx context.Context, writerApp string) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return supervisor.ReadFixedPrimarySelectionMarker(writerApp)
	}
	services.CheckNativeDirect = newSnajpagentNativeDirectCheck(app, services.CheckAuthority)
	menus, err := loadSnajpagentCompanionMenus(authority)
	if err != nil {
		return
	}
	if services.CheckNativeDirect != nil {
		services.DirectSelectionMenu = menus.Direct
		services.ReadDirectProvider = func() (*providerconfig.LaunchMenu, error) {
			current, err := loadSnajpagentCompanionMenus(authority)
			return current.Direct, err
		}
		if roles, err := loadSnajpagentDirectRoleMenu(authority); err == nil {
			services.DirectRoleMenu = roles
			services.CheckDirectRoleMenu = checkSnajpagentRoleMenu(authority, roles)
		}
		services.CheckDirectProviderMenu = checkSnajpagentCompanionMenu(authority, services.CheckNativeDirect, menus.Direct, true)
	}
	if menus.Gateway != nil {
		services.OriginalEffortFallbackMenu = menus.Gateway
		if models, err := loadSnajpagentModels(authority); err == nil {
			services.WorkspaceModels = models
			services.CheckWorkspaceModels = func(ctx context.Context) error {
				current, err := loadSnajpagentModels(authority)
				if err != nil || !reflect.DeepEqual(models, current) {
					return errSnajpagentNewAuthority
				}
				return ctx.Err()
			}
		}
		services.CheckOriginalEffortFallbackMenu = checkSnajpagentCompanionMenu(authority, services.CheckAuthority, menus.Gateway, false)
	}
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

func bindSnajpagentDirectMenu(authority snajpagentNewAuthority, checkNativeDirect func(context.Context) error) func(context.Context) error {
	if checkNativeDirect == nil {
		return nil
	}
	menus, err := loadSnajpagentCompanionMenus(authority)
	if err != nil {
		return nil
	}
	base := checkSnajpagentCompanionMenu(authority, checkNativeDirect, menus.Direct, true)
	// Supervisors bind the declarations present when they start. Retained
	// supervisors from before the additional declaration keep their original check.
	roles, err := loadSnajpagentDirectRoleMenu(authority)
	if err != nil {
		return base
	}
	check := checkSnajpagentRoleMenu(authority, roles)
	return func(ctx context.Context) error {
		if err := base(ctx); err != nil {
			return err
		}
		return check(ctx)
	}
}

func checkSnajpagentCompanionMenu(authority snajpagentNewAuthority, checkAuthority func(context.Context) error,
	menu *providerconfig.LaunchMenu, direct bool,
) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := checkAuthority(ctx); err != nil {
			return err
		}
		current, err := loadSnajpagentCompanionMenus(authority)
		selected := current.Gateway
		if direct {
			selected = current.Direct
		}
		if err != nil || !reflect.DeepEqual(selected, menu) {
			return errSnajpagentNewAuthority
		}
		return ctx.Err()
	}
}
