//go:build linux

package providerconfig

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeConfigParsing(t *testing.T) {
	for _, target := range []struct {
		name    string
		env     string
		version string
	}{
		{"master", "SNAJPAGENT_CONFIG_MASTER_BIN", "snajpagent 0.99.9-a7c2d628"},
		{"daybreak", "SNAJPAGENT_CONFIG_DAYBREAK_BIN", ""},
	} {
		t.Run(target.name, func(t *testing.T) {
			executable := os.Getenv(target.env)
			if executable == "" {
				t.Skipf("set %s to the pinned native executable", target.env)
			}
			root := t.TempDir()
			dotdir := filepath.Join(root, "native")
			if err := os.Mkdir(dotdir, 0o700); err != nil {
				t.Fatal(err)
			}
			config := sampleConfig()
			config.GatewayKeyFile = filepath.Join(root, "gateway key")
			const syntheticKey = "fixture-provider-config-key"
			if err := os.WriteFile(config.GatewayKeyFile, []byte(syntheticKey+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) (string, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, executable, args...)
				cmd.Env = []string{"HOME=" + root, "SHELL=/bin/sh", "LC_ALL=C.UTF-8"}
				cmd.Dir = root
				out, err := cmd.CombinedOutput()
				if strings.Contains(string(out), syntheticKey) {
					t.Fatal("native login status exposed the synthetic key")
				}
				return string(out), err
			}
			if version, err := run("-V"); err != nil ||
				(target.version != "" && strings.TrimSpace(version) != target.version) {
				t.Fatalf("native version %q, error %v", version, err)
			}
			status := func(daybreak bool) (string, error) {
				config.Fallback.Daybreak = daybreak
				prepared, err := Prepare(config)
				if err != nil {
					t.Fatal(err)
				}
				configPath := filepath.Join(root, "config.ini")
				if err := os.WriteFile(configPath, prepared.INI, 0o600); err != nil {
					t.Fatal(err)
				}
				return run("--dotdir", dotdir, "--config", configPath, "login", "status")
			}
			const expected = "codex: chatgpt (not logged in)\ncodex-lb: file (available)\n"
			if out, err := status(false); err != nil || out != expected {
				t.Fatalf("native login status = %q, error %v", out, err)
			}
			config.GatewayExactTokenCountOff = true
			if out, err := status(false); err != nil || out != expected {
				t.Fatalf("native login status with gateway token count off = %q, error %v", out, err)
			}
			config.GatewayExactTokenCountOff = false
			out, err := status(true)
			if target.name == "master" {
				if err == nil || !strings.Contains(out, "invalid configuration at line") {
					t.Fatalf("master accepted the patched config or failed unexpectedly: %q, error %v", out, err)
				}
			} else if err != nil || out != expected {
				t.Fatalf("patched native login status = %q, error %v", out, err)
			}
		})
	}
}
