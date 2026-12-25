//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnajpagentHostToolsVersion(t *testing.T) {
	for _, tc := range []struct {
		modern, old string
		want        int
	}{
		{"", "", 0}, {"2\n", "", 2}, {"", "1\n", 1}, {"2\n", "1\n", -1},
		{"2", "", -1}, {"", "2\n", -1}, {"invalid", "1\n", -1},
	} {
		root := t.TempDir()
		dir := filepath.Join(root, "share/snajpagent")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"host-tools": tc.modern, "host-tasks": tc.old} {
			if value != "" {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := snajpagentHostToolsVersion(filepath.Join(root, "bin/snajpagent"))
		if tc.want < 0 && err == nil || tc.want >= 0 && (err != nil || got != tc.want) {
			t.Fatalf("markers %+v: %d %v", tc, got, err)
		}
	}
}
