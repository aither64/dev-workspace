package supervisor

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestGracefulUpdateMarkerRequiresExactSchemaAndScope(t *testing.T) {
	target := "/nix/store/" + strings.Repeat("a", 32) + "-target"
	source := "/nix/store/" + strings.Repeat("b", 32) + "-source"
	otherSource := "/nix/store/" + strings.Repeat("c", 32) + "-other-source"
	reader := "/nix/store/" + strings.Repeat("d", 32) + "-reader/bin/snajpagent"
	wire := fmt.Sprintf(`{"schema":2,"sources":[%q],"reader":%q}`, source, reader)
	marker, err := decodeGracefulUpdateMarker([]byte(wire), target)
	if err != nil || marker.Reader != reader || !slices.Equal(marker.Sources, []string{source}) {
		t.Fatalf("qualified update marker: %+v, %v", marker, err)
	}

	primary := "/nix/store/" + strings.Repeat("e", 32) + "-primary"
	current := fmt.Sprintf(`{"schema":3,"primary":%q,"sources":[%q,%q],"reader":%q}`, primary, source, otherSource, reader)
	marker, err = decodeGracefulUpdateMarker([]byte(current), target)
	if err != nil || marker.Primary != primary || marker.Reader != reader || !slices.Equal(marker.Sources, []string{source, otherSource}) {
		t.Fatalf("current primary: %+v, %v", marker, err)
	}
	for name, data := range map[string]string{
		"primary as target":   strings.Replace(current, primary, target, 1),
		"primary as source":   strings.Replace(current, primary, source, 1),
		"primary as reader":   strings.Replace(current, reader, primary+"/bin/snajpagent", 1),
		"duplicate ordinary":  strings.Replace(current, otherSource, source, 1),
		"legacy with primary": strings.TrimSuffix(wire, "}") + fmt.Sprintf(`,"primary":%q}`, primary),
		"idle-only schema":    strings.Replace(wire, "schema\":2", "schema\":1", 1),
		"unknown schema":      strings.Replace(wire, "schema\":2", "schema\":3", 1),
		"duplicate key":       strings.Replace(wire, "schema\":2", "schema\":1,\"schema\":2", 1),
		"case alias":          strings.Replace(wire, "schema", "Schema", 1),
		"unknown field":       strings.TrimSuffix(wire, "}") + `,"extra":false}`,
		"trailing value":      wire + " null",
		"missing reader":      fmt.Sprintf(`{"schema":2,"sources":[%q]}`, source),
		"external reader":     strings.Replace(wire, reader, "/tmp/bin/snajpagent", 1),
		"target as reader":    strings.Replace(wire, reader, target+"/bin/snajpagent", 1),
		"source as reader":    strings.Replace(wire, reader, source+"/bin/snajpagent", 1),
		"duplicate source":    fmt.Sprintf(`{"schema":2,"sources":[%q,%q],"reader":%q}`, source, source, reader),
		"second source":       fmt.Sprintf(`{"schema":2,"sources":[%q,%q],"reader":%q}`, source, otherSource, reader),
		"target as source":    strings.Replace(wire, source, target, 1),
		"no sources":          fmt.Sprintf(`{"schema":2,"sources":[],"reader":%q}`, reader),
		"oversized":           wire + strings.Repeat(" ", gracefulUpdateMarkerLimit),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeGracefulUpdateMarker([]byte(data), target); err == nil {
				t.Fatal("unsupported update marker admitted")
			}
		})
	}
}
