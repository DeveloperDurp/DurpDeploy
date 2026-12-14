package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMetricsConfigValidation(t *testing.T) {
	valid := []string{"", "127.0.0.1:9090", ":9090", "0.0.0.0:0", "[::1]:9090"}
	for _, addr := range valid {
		if err := (Metrics{ListenAddr: addr}).Validate(); err != nil {
			t.Fatalf("Validate(%q) unexpected error: %v", addr, err)
		}
	}

	invalid := []string{
		"9090",
		"localhost",
		"localhost:abc",
		"localhost:70000",
		"localhost:-1",
		"127.0.0.1:9090 extra",
	}
	for _, addr := range invalid {
		if err := (Metrics{ListenAddr: addr}).Validate(); err == nil {
			t.Fatalf("Validate(%q) expected error, got nil", addr)
		}
	}
}

func TestMetricsConfigYAMLAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "metrics:\n  listen_addr: \"127.0.0.1:9090\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadWithLookup(func(key string) (string, bool) {
		if key == FileEnv {
			return path, true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("LoadWithLookup YAML: %v", err)
	}
	if cfg.Metrics.ListenAddr != "127.0.0.1:9090" {
		t.Fatalf("got %q, want 127.0.0.1:9090", cfg.Metrics.ListenAddr)
	}
	if got, ok := cfg.LookupEnv("DURPDEPLOY_METRICS_LISTEN_ADDR"); !ok ||
		got != "127.0.0.1:9090" {
		t.Fatalf("LookupEnv = (%q, %v), want (127.0.0.1:9090, true)", got, ok)
	}

	// Environment variable overrides YAML, including empty string to disable.
	cfg, err = LoadWithLookup(func(key string) (string, bool) {
		switch key {
		case FileEnv:
			return path, true
		case "DURPDEPLOY_METRICS_LISTEN_ADDR":
			return "", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("LoadWithLookup env override: %v", err)
	}
	if cfg.Metrics.ListenAddr != "" {
		t.Fatalf("got %q, want empty override", cfg.Metrics.ListenAddr)
	}
}
