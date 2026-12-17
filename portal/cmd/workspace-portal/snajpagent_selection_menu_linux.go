package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/aither64/dev-workspace/portal/internal/codexproviders"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
)

type snajpagentSelectionMenu string

type snajpagentSelectionMenuWire struct {
	Initial  snajpagentSelectionWire          `json:"initial"`
	Profiles []snajpagentSelectionProfileWire `json:"profiles"`
	Fallback *snajpagentSelectionFallbackWire `json:"fallback,omitempty"`
}

type snajpagentSelectionWire struct {
	Effort   string `json:"effort"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
}

type snajpagentSelectionProfileWire struct {
	Models   []snajpagentSelectionModelWire `json:"models"`
	Provider string                         `json:"provider"`
}

type snajpagentSelectionModelWire struct {
	Efforts []string `json:"efforts"`
	Model   string   `json:"model"`
}

type snajpagentSelectionFallbackWire struct {
	Daybreak bool   `json:"daybreak"`
	Effort   string `json:"effort"`
	Model    string `json:"model"`
}

func (m *snajpagentSelectionMenu) UnmarshalJSON(data []byte) error {
	if len(data) > 8*1024 {
		return errSnajpagentNewAuthority
	}
	var wire snajpagentSelectionMenuWire
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&wire) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return errSnajpagentNewAuthority
	}
	canonical, err := json.Marshal(wire)
	if err != nil {
		return errSnajpagentNewAuthority
	}
	if !bytes.Equal(data, canonical) {
		if wire.Fallback == nil {
			return errSnajpagentNewAuthority
		}
		// Nix sorts object keys. Keep the existing fallback-last encoding too.
		generated, err := json.Marshal(struct {
			Fallback *snajpagentSelectionFallbackWire `json:"fallback"`
			Initial  snajpagentSelectionWire          `json:"initial"`
			Profiles []snajpagentSelectionProfileWire `json:"profiles"`
		}{Fallback: wire.Fallback, Initial: wire.Initial, Profiles: wire.Profiles})
		if err != nil || !bytes.Equal(data, generated) {
			return errSnajpagentNewAuthority
		}
	}
	*m = snajpagentSelectionMenu(data)
	return nil
}

func (m snajpagentSelectionMenu) MarshalJSON() ([]byte, error) {
	if m == "" {
		return []byte("null"), nil
	}
	return []byte(m), nil
}

func (m snajpagentSelectionMenu) wire() (snajpagentSelectionMenuWire, error) {
	var wire snajpagentSelectionMenuWire
	if m == "" || json.Unmarshal([]byte(m), &wire) != nil {
		return wire, errSnajpagentNewAuthority
	}
	return wire, nil
}

func resolveSnajpagentSelectionMenu(authority snajpagentNewAuthority) (*providerconfig.LaunchMenu, error) {
	if authority.SelectionMenu == "" {
		return nil, nil
	}
	return resolveSnajpagentLaunchMenu(authority.SelectionMenu, authority.GatewayProvider, 0)
}

func resolveSnajpagentLaunchMenu(declaration snajpagentSelectionMenu, gateway string, initialProfile int) (*providerconfig.LaunchMenu, error) {
	wire, err := declaration.wire()
	if err != nil || len(wire.Profiles) != 2 ||
		wire.Profiles[0].Provider != gateway || wire.Profiles[1].Provider != "openai" ||
		wire.Initial.Provider != wire.Profiles[initialProfile].Provider {
		return nil, errSnajpagentNewAuthority
	}
	catalog, err := codexproviders.ReadCatalog(codexproviders.CatalogPath())
	if err != nil {
		return nil, errSnajpagentNewAuthority
	}
	menu := providerconfig.LaunchMenu{Profiles: make([]providerconfig.LaunchProfile, 0, len(wire.Profiles))}
	for _, declared := range wire.Profiles {
		provider, err := catalog.Find(declared.Provider)
		if err != nil {
			return nil, errSnajpagentNewAuthority
		}
		profile := providerconfig.LaunchProfile{HostProvider: provider.ID, Label: provider.Label,
			BaseURL: provider.BaseURL, KeyFile: provider.TokenFile}
		switch {
		case provider.ID == gateway && provider.Kind == "codex-lb":
			profile.Native, profile.Protocol = providerconfig.Gateway, providerconfig.ProtocolResponses
		case provider.ID == "openai" && provider.Kind == "subscription":
			profile.Native, profile.Protocol = providerconfig.Subscription, providerconfig.ProtocolCodex
			profile.BaseURL = "https://chatgpt.com/backend-api/codex"
		default:
			return nil, errSnajpagentNewAuthority
		}
		endpoint := sha256.Sum256([]byte(profile.BaseURL))
		profile.EndpointSHA256 = hex.EncodeToString(endpoint[:])
		for _, model := range declared.Models {
			profile.Models = append(profile.Models, providerconfig.LaunchModel{ID: model.Model, Efforts: slices.Clone(model.Efforts)})
		}
		menu.Profiles = append(menu.Profiles, profile)
	}
	menu.Initial = providerconfig.Selection{Profile: menu.Profiles[initialProfile].Native,
		Model: providerconfig.Model{ID: wire.Initial.Model, Effort: wire.Initial.Effort}}
	if wire.Fallback != nil {
		menu.Fallback = &providerconfig.SubscriptionFallback{
			Model: providerconfig.Model{ID: wire.Fallback.Model, Effort: wire.Fallback.Effort}, Daybreak: wire.Fallback.Daybreak,
		}
	}
	revision := sha256.Sum256([]byte(string(declaration) + "\x00" + catalog.Digest))
	menu.AuthorityRevision = hex.EncodeToString(revision[:])
	if err := menu.Validate(); err != nil {
		return nil, errors.Join(errSnajpagentNewAuthority, err)
	}
	return &menu, nil
}
