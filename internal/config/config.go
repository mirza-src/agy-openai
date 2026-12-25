package config

import (
	"encoding/json"
	"flag"
	"os"
	"os/user"
	"path/filepath"
	"time"
)

// Defaults mirrors ~/.config/agy-delegate/defaults.json.
type Defaults struct {
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Mode   string `json:"mode,omitempty"`
}

// Config holds runtime configuration for agy-openai.
type Config struct {
	Listen       string
	AgyBin       string
	DefaultCwd   string
	StateDir     string
	DefaultsFile string
	DefaultModel string
	Mode         string
	Sandbox      bool
	Timeout      time.Duration
	APIKey       string
}

func resolveHome() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return "/tmp"
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// ParseFlags parses CLI flags with environment variable fallbacks.
func ParseFlags(args []string) (Config, error) {
	home := resolveHome()
	xdgState := envOr("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	xdgConfig := envOr("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	timeoutDefault := 10 * time.Minute
	if raw := os.Getenv("AGY_OPENAI_TIMEOUT"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil {
			timeoutDefault = d
		}
	}

	var cfg Config
	fs := flag.NewFlagSet("agy-openai", flag.ContinueOnError)
	fs.StringVar(&cfg.Listen, "listen", envOr("AGY_OPENAI_LISTEN", "127.0.0.1:8089"), "HTTP listen address")
	fs.StringVar(&cfg.AgyBin, "agy-bin", envOr("AGY_BIN", "agy"), "Path or binary name for agy CLI")
	fs.StringVar(&cfg.DefaultCwd, "cwd", envOr("AGY_OPENAI_CWD", home), "Default working directory for agy")
	fs.StringVar(&cfg.StateDir, "state-dir", envOr("AGY_OPENAI_STATE_DIR", filepath.Join(xdgState, "agy-openai")), "Directory for persistent session state")
	fs.StringVar(&cfg.DefaultsFile, "defaults-file", envOr("AGY_OPENAI_DEFAULTS_FILE", filepath.Join(xdgConfig, "agy-delegate", "defaults.json")), "Optional agy-delegate defaults.json path")
	fs.StringVar(&cfg.DefaultModel, "default-model", envOr("AGY_OPENAI_DEFAULT_MODEL", ""), "Fallback agy model slug")
	fs.StringVar(&cfg.Mode, "mode", envOr("AGY_OPENAI_MODE", "auto"), "Execution mode (default, accept-edits, auto, plan, sandbox)")
	fs.BoolVar(&cfg.Sandbox, "sandbox", os.Getenv("AGY_OPENAI_SANDBOX") == "true" || os.Getenv("AGY_OPENAI_SANDBOX") == "1", "Run agy with --sandbox")
	fs.DurationVar(&cfg.Timeout, "timeout", timeoutDefault, "Print-mode timeout for agy")
	fs.StringVar(&cfg.APIKey, "api-key", os.Getenv("AGY_OPENAI_API_KEY"), "Optional Bearer API key (empty disables auth)")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadDefaults reads defaults.json if present; missing or invalid files return empty Defaults.
func (c Config) LoadDefaults() Defaults {
	if c.DefaultsFile == "" {
		return Defaults{}
	}
	data, err := os.ReadFile(c.DefaultsFile)
	if err != nil {
		return Defaults{}
	}
	var d Defaults
	if err := json.Unmarshal(data, &d); err != nil {
		return Defaults{}
	}
	return d
}
