{
  self,
  lib,
  pkgs,
  defaultStateDir,
}:
let
  inherit (lib) mkEnableOption mkOption types;
in
{
  enable = mkEnableOption "agy-openai OpenAI-compatible HTTP server for Antigravity CLI";

  package = mkOption {
    type = types.package;
    default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
    description = "The agy-openai package to run.";
  };

  cliPackage = mkOption {
    type = types.nullOr types.package;
    default = pkgs.antigravity-cli or null;
    description = "Optional antigravity-cli package added to the service PATH at runtime.";
  };

  listen = mkOption {
    type = types.str;
    default = "127.0.0.1:8089";
    description = "HTTP listen address.";
  };

  defaultCwd = mkOption {
    type = types.nullOr types.str;
    default = null;
    description = "Default working directory passed to `agy`.";
  };

  stateDir = mkOption {
    type = types.str;
    default = defaultStateDir;
    description = "Directory where persistent session state is stored.";
  };

  defaultsFile = mkOption {
    type = types.nullOr types.str;
    default = null;
    description = "Optional path to agy-delegate defaults.json.";
  };

  defaultModel = mkOption {
    type = types.nullOr types.str;
    default = null;
    description = "Fallback agy model slug.";
  };

  mode = mkOption {
    type = types.enum [
      "default"
      "accept-edits"
      "auto"
      "plan"
      "sandbox"
    ];
    default = "auto";
    description = "Default agy execution mode.";
  };

  sandbox = mkOption {
    type = types.bool;
    default = false;
    description = "Run agy with --sandbox.";
  };

  timeout = mkOption {
    type = types.str;
    default = "10m";
    description = "Print-mode timeout passed to agy.";
  };

  apiKeyFile = mkOption {
    type = types.nullOr types.path;
    default = null;
    description = "Optional environment file containing AGY_OPENAI_API_KEY.";
  };

  extraArgs = mkOption {
    type = types.listOf types.str;
    default = [ ];
    description = "Extra CLI flags passed to agy-openai.";
  };
}
