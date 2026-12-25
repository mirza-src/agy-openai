# agy-openai Handoff & Autonomous Execution Plan

## Current State

- **Implemented in `/home/mirza/src/personal/agy-openai`:**
  - Go server (`cmd/agy-openai/main.go`, `internal/config/config.go`, `internal/session/store.go`, `internal/agy/runner.go`, `internal/openai/{types,handler}.go`).
  - Initial unit tests (`internal/session/store_test.go`, `internal/agy/runner_test.go`, `internal/openai/handler_test.go`).
  - Nix flake & modules (`flake.nix`, `devenv.nix`, `.envrc`, `nix/{package,options,nixos,home-manager,darwin}.nix`).
  - Verified manually: `nix build`, `GET /v1/models`, and non-streaming `POST /v1/chat/completions`.
- **Hermes config updated:**
  - `Antigravity (CLI)` (`http://127.0.0.1:8089/v1`) added to `~/.dotfiles/modules/home-manager/ai/agents.nix` and `~/.hermes/config.yaml`.
  - `~/.hermes/profiles/agy/config.yaml` pointed at `http://127.0.0.1:8089/v1` (`default: auto`).

---

## Step 1: Run & Expand Automated Go Tests

1. **Run existing suite:**
   ```bash
   go test -race -v ./...
   ```
2. **Add missing unit tests:**
   - `internal/config/config_test.go`:
     - Test `ParseFlags` defaults and `AGY_OPENAI_*` / `AGY_BIN` environment variable overrides.
     - Test `LoadDefaults` for missing file, malformed JSON, and valid `defaults.json`.
   - `internal/agy/runner_test.go`:
     - Test `CLIRunner.Run` against a fake `agy` shell script in `t.TempDir()`:
       - `stream-json` `step_update` deltas + terminal `result` event + `usage` mapping.
       - Flat JSON fallback event.
       - Non-zero exit code and non-`SUCCESS` status error propagation.
       - `CLIRunner.Models` output parsing and `"auto"` deduplication.
   - `internal/openai/handler_test.go`:
     - `/new`, `/reset`, `/new <prompt>`, and `X-Agy-New: true` session reset behavior.
     - `X-Agy-Cwd` workspace switching (verifies `conversation_id` is cleared when switching `cwd` unless `X-Agy-Conversation` is set; invalid `cwd` returns `400`).
     - `X-Agy-Continue: true`, `X-Agy-Conversation`, `X-Agy-Mode`, and `X-Agy-Effort`.
     - `stream: true` with `stream_options.include_usage: true` and streaming error handling.
     - Validation & method errors (`400` on empty `messages` or invalid JSON, `405` on wrong HTTP method).
3. **Re-run full suite:**
   ```bash
   go test -race -cover ./...
   ```

---

## Step 2: Nix Flake Checks, Git Init, and Build Verification

1. **Enable Go tests in Nix build:**
   - Verify `nix/package.nix` runs `go test ./...` during `nix build` (`doCheck = true` is default in `buildGoModule`; confirm checkPhase passes in sandbox).
2. **Add `checks` to `flake.nix`:**
   - Add a `checks.${system}` output (e.g. `agy-openai` package build/tests + `nixfmt --check` / `statix` / `deadnix` if desired).
3. **Initialize git & lock flake:**
   ```bash
   git init
   nix flake lock
   nix flake check
   nix build .#default
   ```
4. **Commit with Conventional Commits:**
   ```bash
   git add .
   git commit -m "feat: add agy-openai server, tests, and nix modules"
   ```

---

## Step 3: Wire `services.agy-openai` into `~/.dotfiles`

1. **Add flake input** in `/home/mirza/.dotfiles/flake.nix` (using `github:mirza-src/agy-openai` once pushed, or `path:/home/mirza/src/personal/agy-openai` locally).
2. **Enable Home Manager module** in `/home/mirza/.dotfiles/modules/home-manager/ai/agents.nix`:
   - Import `inputs.agy-openai.homeManagerModules.default`.
   - Enable `services.agy-openai`:
     - `enable = true;`
     - `listen = "127.0.0.1:8089";`
     - `defaultsFile = "${config.xdg.configHome}/agy-delegate/defaults.json";`
     - `mode = "auto";`
3. **Apply & verify service:**
   - Run `home-manager switch` (or `nixos-rebuild` / `darwin-rebuild`).
   - Confirm `agy-openai` is running (`systemctl --user status agy-openai` on Linux or `launchctl` on macOS).
   - Verify `curl -s http://127.0.0.1:8089/healthz` and `curl -s http://127.0.0.1:8089/v1/models`.

---

## Step 4: End-to-End Hermes Verification & Cleanup

1. Test the `agy` profile in Hermes (multi-turn conversation, `/new` reset, and streaming) and confirm requests hit `127.0.0.1:8089` directly without invoking `qwen3.5-9b`.
2. Once verified, optionally remove the earlier relay artifacts (`/home/mirza/.hermes/profiles/agy/agy_relay.py` and relay instructions in `/home/mirza/.hermes/profiles/agy/SOUL.md`) if `agy` profile no longer uses the `terminal` tool relay.
