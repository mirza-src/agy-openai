self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.agy-openai;
  home = config.home.homeDirectory;
  sharedOptions = import ./options.nix {
    inherit self lib pkgs;
    defaultStateDir = "${config.xdg.stateHome}/agy-openai";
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
  ++ [
    "--cwd"
    (if cfg.defaultCwd != null then cfg.defaultCwd else home)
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
  exe = lib.getExe cfg.package;
  pathEntries = (lib.optional (cfg.cliPackage != null) "${cfg.cliPackage}/bin") ++ [
    "${config.home.profileDirectory}/bin"
    "/run/current-system/sw/bin"
    "/usr/local/bin"
    "/usr/bin"
    "/bin"
  ];
in
{
  options.services.agy-openai = sharedOptions;

  config = lib.mkIf cfg.enable (
    lib.mkMerge [
      {
        home.packages = [ cfg.package ] ++ lib.optional (cfg.cliPackage != null) cfg.cliPackage;
      }
      (lib.mkIf pkgs.stdenv.hostPlatform.isLinux {
        systemd.user.services.agy-openai = {
          Unit = {
            Description = "agy-openai OpenAI-compatible server for Antigravity CLI";
            After = [ "network.target" ];
          };
          Service = {
            ExecStart = "${exe} ${lib.escapeShellArgs args}";
            Restart = "on-failure";
            RestartSec = 5;
            Environment = [
              "PATH=${lib.concatStringsSep ":" pathEntries}"
            ];
          }
          // lib.optionalAttrs (cfg.apiKeyFile != null) {
            EnvironmentFile = cfg.apiKeyFile;
          };
          Install.WantedBy = [ "default.target" ];
        };
      })
      (lib.mkIf pkgs.stdenv.hostPlatform.isDarwin {
        launchd.agents.agy-openai = {
          enable = true;
          config = {
            ProgramArguments = [ exe ] ++ args;
            KeepAlive = true;
            RunAtLoad = true;
            EnvironmentVariables.PATH = lib.concatStringsSep ":" pathEntries;
            StandardOutPath = "${home}/Library/Logs/agy-openai.log";
            StandardErrorPath = "${home}/Library/Logs/agy-openai.err.log";
          };
        };
      })
    ]
  );
}
