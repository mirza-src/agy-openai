package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseFlagsDefaults(t *testing.T) {
	for _, k := range []string{
		"AGY_OPENAI_LISTEN",
		"AGY_BIN",
		"AGY_OPENAI_CWD",
		"AGY_OPENAI_STATE_DIR",
		"AGY_OPENAI_DEFAULTS_FILE",
		"AGY_OPENAI_DEFAULT_MODEL",
		"AGY_OPENAI_MODE",
		"AGY_OPENAI_SANDBOX",
		"AGY_OPENAI_TIMEOUT",
		"AGY_OPENAI_API_KEY",
		"XDG_STATE_HOME",
		"XDG_CONFIG_HOME",
	} {
		t.Setenv(k, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg, err := ParseFlags(nil)
	if err != nil {
		t.Fatalf("ParseFlags error: %v", err)
	}
	if cfg.Listen != "127.0.0.1:8089" {
		t.Fatalf("Listen = %q", cfg.Listen)
	}
	if cfg.AgyBin != "agy" {
		t.Fatalf("AgyBin = %q", cfg.AgyBin)
	}
	if cfg.DefaultCwd != home {
		t.Fatalf("DefaultCwd = %q, want %q", cfg.DefaultCwd, home)
	}
	if cfg.StateDir != filepath.Join(home, ".local", "state", "agy-openai") {
		t.Fatalf("StateDir = %q", cfg.StateDir)
	}
	if cfg.DefaultsFile != filepath.Join(home, ".config", "agy-delegate", "defaults.json") {
		t.Fatalf("DefaultsFile = %q", cfg.DefaultsFile)
	}
	if cfg.DefaultModel != "" {
		t.Fatalf("DefaultModel = %q", cfg.DefaultModel)
	}
	if cfg.Mode != "auto" {
		t.Fatalf("Mode = %q", cfg.Mode)
	}
	if cfg.Sandbox {
		t.Fatalf("Sandbox = true, want false")
	}
	if cfg.Timeout != 10*time.Minute {
		t.Fatalf("Timeout = %v", cfg.Timeout)
	}
	if cfg.APIKey != "" {
		t.Fatalf("APIKey = %q", cfg.APIKey)
	}
}

func TestParseFlagsEnvOverrides(t *testing.T) {
	t.Setenv("AGY_OPENAI_LISTEN", "127.0.0.1:9999")
	t.Setenv("AGY_BIN", "/custom/bin/agy")
	t.Setenv("AGY_OPENAI_CWD", "/tmp/work")
	t.Setenv("AGY_OPENAI_STATE_DIR", "/tmp/state")
	t.Setenv("AGY_OPENAI_DEFAULTS_FILE", "/tmp/defaults.json")
	t.Setenv("AGY_OPENAI_DEFAULT_MODEL", "gemini-4-neon-medium")
	t.Setenv("AGY_OPENAI_MODE", "plan")
	t.Setenv("AGY_OPENAI_SANDBOX", "1")
	t.Setenv("AGY_OPENAI_TIMEOUT", "45s")
	t.Setenv("AGY_OPENAI_API_KEY", "top-secret")

	cfg, err := ParseFlags(nil)
	if err != nil {
		t.Fatalf("ParseFlags error: %v", err)
	}
	if cfg.Listen != "127.0.0.1:9999" ||
		cfg.AgyBin != "/custom/bin/agy" ||
		cfg.DefaultCwd != "/tmp/work" ||
		cfg.StateDir != "/tmp/state" ||
		cfg.DefaultsFile != "/tmp/defaults.json" ||
		cfg.DefaultModel != "gemini-4-neon-medium" ||
		cfg.Mode != "plan" ||
		!cfg.Sandbox ||
		cfg.Timeout != 45*time.Second ||
		cfg.APIKey != "top-secret" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}

	// Explicit CLI flags override environment variables.
	cfg2, err := ParseFlags([]string{"--listen", "127.0.0.1:7777", "--sandbox=false", "--timeout", "2m"})
	if err != nil {
		t.Fatalf("ParseFlags flag override error: %v", err)
	}
	if cfg2.Listen != "127.0.0.1:7777" || cfg2.Sandbox || cfg2.Timeout != 2*time.Minute {
		t.Fatalf("unexpected flag-overridden cfg: %+v", cfg2)
	}
}

func TestParseFlagsSandboxTrueAndInvalidTimeoutEnv(t *testing.T) {
	t.Setenv("AGY_OPENAI_SANDBOX", "true")
	t.Setenv("AGY_OPENAI_TIMEOUT", "not-a-duration")

	cfg, err := ParseFlags(nil)
	if err != nil {
		t.Fatalf("ParseFlags error: %v", err)
	}
	if !cfg.Sandbox {
		t.Fatalf("expected Sandbox=true")
	}
	if cfg.Timeout != 10*time.Minute {
		t.Fatalf("expected default timeout on invalid env, got %v", cfg.Timeout)
	}
}

func TestLoadDefaults(t *testing.T) {
	dir := t.TempDir()

	// Empty path
	if got := (Config{}).LoadDefaults(); got != (Defaults{}) {
		t.Fatalf("empty path: got %+v", got)
	}

	// Missing file
	if got := (Config{DefaultsFile: filepath.Join(dir, "missing.json")}).LoadDefaults(); got != (Defaults{}) {
		t.Fatalf("missing file: got %+v", got)
	}

	// Malformed JSON
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (Config{DefaultsFile: bad}).LoadDefaults(); got != (Defaults{}) {
		t.Fatalf("malformed json: got %+v", got)
	}

	// Valid JSON
	good := filepath.Join(dir, "defaults.json")
	if err := os.WriteFile(good, []byte(`{"model":"gemini-4-neon-high","effort":"high","mode":"accept-edits"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := (Config{DefaultsFile: good}).LoadDefaults()
	want := Defaults{Model: "gemini-4-neon-high", Effort: "high", Mode: "accept-edits"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
