# agy-openai

OpenAI-compatible HTTP server (`GET /v1/models`, `POST /v1/chat/completions` with SSE streaming, `GET /healthz`) backed by the local Antigravity CLI (`agy`).

## Features

- **Zero LLM relay hop:** Translates OpenAI Chat Completions requests directly to `agy -p --output-format stream-json`.
- **Persistent sessions:** Tracks `conversation_id` and `cwd` per session key (`X-Session-ID`, `X-Hermes-Session-ID`, `user`, or `cwd`) under `~/.local/state/agy-openai/sessions/`.
- **Session controls:** Send `/new` or `/reset` (or `X-Agy-New: true`) to start fresh, `X-Agy-Conversation: <id>` to resume, `X-Agy-Continue: true` to continue the latest workspace thread, and `X-Agy-Cwd: <dir>` to switch workspaces.
- **Defaults integration:** Reads `~/.config/agy-delegate/defaults.json` when present (`model`, `effort`, `mode`) while preventing conflicting `--effort` + effort-suffixed `--model` flags.

## Usage

```bash
agy-openai --listen 127.0.0.1:8089 --mode auto
```

## Nix

Exposes `packages.default`, `overlays.default`, `devShells.default` (via `devenv.nix` + `.envrc`), `nixosModules.default`, `homeManagerModules.default`, and `darwinModules.default`.
