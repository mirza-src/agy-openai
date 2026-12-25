self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.agy-openai;
  sharedOptions = import ./options.nix {
    inherit self lib pkgs;
    defaultStateDir = "/var/lib/agy-openai";
  };
  args = [
    "--listen"
    cfg.listen
    "--state-dir"
    cfg.stateDir
    "--mode"
    cfg.mode
    "--timeout"
    cfg.timeout
  ]
  ++ lib.optionals (cfg.defaultCwd != null) [
    "--cwd"
    cfg.defaultCwd
  ]
  ++ lib.optionals (cfg.defaultsFile != null) [
    "--defaults-file"
    cfg.defaultsFile
  ]
  ++ lib.optionals (cfg.defaultModel != null) [
    "--default-model"
    cfg.defaultModel
  ]
  ++ lib.optional cfg.sandbox "--sandbox"
  ++ cfg.extraArgs;
in
{
  options.services.agy-openai = sharedOptions // {
    user = lib.mkOption {
      type = lib.types.str;
      default = "agy-openai";
      description = "User account under which agy-openai runs.";
    };
    group = lib.mkOption {
      type = lib.types.str;
      default = "agy-openai";
      description = "Group under which agy-openai runs.";
    };
  };

  config = lib.mkIf cfg.enable {
    users.users.${cfg.user} = lib.mkIf (cfg.user == "agy-openai") {
      isSystemUser = true;
      group = cfg.group;
      home = cfg.stateDir;
      createHome = true;
    };
    users.groups.${cfg.group} = lib.mkIf (cfg.group == "agy-openai") { };

    systemd.services.agy-openai = {
      description = "agy-openai OpenAI-compatible server for Antigravity CLI";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      path = lib.optional (cfg.cliPackage != null) cfg.cliPackage;
      serviceConfig = {
        Type = "simple";
        User = cfg.user;
        Group = cfg.group;
        StateDirectory = "agy-openai";
        ExecStart = "${lib.getExe cfg.package} ${lib.escapeShellArgs args}";
        Restart = "on-failure";
        RestartSec = 5;
      }
      // lib.optionalAttrs (cfg.apiKeyFile != null) {
        EnvironmentFile = cfg.apiKeyFile;
      };
    };
  };
}
