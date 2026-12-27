package providerconfig

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// TeamModels carries only the model and effort rows of an update package.
// Provider credentials, initial selection, consent and fallback remain in
// the original launch commitment.
type TeamModels []struct {
	Provider string
	Models   []LaunchModel
}

var errTeamModels = errors.New("incompatible team model choices")

func ParseTeamModels(data []byte) (TeamModels, error) {
	var rows TeamModels
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&rows) != nil || decoder.Decode(new(any)) != io.EOF || len(rows) != 2 ||
		!hostProviderID.MatchString(rows[0].Provider) || rows[0].Provider == "openai" || rows[1].Provider != "openai" {
		return nil, errTeamModels
	}
	for _, row := range rows {
		if validateModels(row.Models) != nil {
			return nil, errTeamModels
		}
	}
	return rows, nil
}

func (rows TeamModels) Menu(original *LaunchMenu) *LaunchMenu {
	if rows == nil || original == nil {
		return original
	}
	next := original.Clone()
	if len(rows) != 2 || len(next.Profiles) != 2 {
		return nil
	}
	for i, row := range rows {
		if row.Provider != next.Profiles[i].HostProvider {
			return nil
		}
		next.Profiles[i].Models = row.Models
	}
	if next.Validate() != nil {
		return nil
	}
	return &next
}

// Expand only the two canonical model-limit blocks. Refuse a missing old
// pair since any earlier selection can occur in the journal during replay.
func (rows TeamModels) Expand(original []byte) ([]byte, error) {
	if rows == nil {
		return original, nil
	}
	header, _, _ := strings.Cut(string(original), "\n")
	encoded, ok := strings.CutPrefix(header, "# dev-workspace-selection-v1 ")
	raw, err := hex.DecodeString(encoded)
	var meta selectionPrologue
	if !ok || err != nil || json.Unmarshal(raw, &meta) != nil || meta.Schema != 1 || len(meta.Profiles) != 2 || len(rows) != 2 {
		return nil, errTeamModels
	}
	var out strings.Builder
	rest := string(original)
	for i, native := range []ProfileID{Gateway, Subscription} {
		if meta.Profiles[i].Native != string(native) || meta.Profiles[i].HostProvider != rows[i].Provider {
			return nil, errTeamModels
		}
		prefix := "\n[model-limit " + string(native) + "/"
		before, _, ok := strings.Cut(rest, prefix)
		if !ok || strings.Contains(before, "[model-limit ") {
			return nil, errTeamModels
		}
		out.WriteString(before)
		rest = rest[len(before):]
		for strings.HasPrefix(rest, prefix) {
			id, values, ok := strings.Cut(rest[len(prefix):], "]\nreasoning_efforts = ")
			line, tail, end := strings.Cut(values, "\n")
			var efforts []string
			if !ok || !end || json.Unmarshal([]byte(line), &efforts) != nil || !slices.ContainsFunc(rows[i].Models, func(m LaunchModel) bool {
				return m.ID == id && !slices.ContainsFunc(efforts, func(e string) bool { return !slices.Contains(m.Efforts, e) })
			}) {
				return nil, errTeamModels
			}
			rest = tail
		}
		writeLimits(&out, native, rows[i].Models)
	}
	out.WriteString(rest)
	if strings.Contains(rest, "[model-limit ") || out.Len() > maxINIBytes {
		return nil, errTeamModels
	}
	return []byte(out.String()), nil
}
