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
  exe = lib.getExe cfg.package;
  pathEntries = (lib.optional (cfg.cliPackage != null) "${cfg.cliPackage}/bin") ++ [
    "/run/current-system/sw/bin"
    "/opt/homebrew/bin"
    "/usr/local/bin"
    "/usr/bin"
    "/bin"
  ];
in
{
  options.services.agy-openai = sharedOptions;

  config = lib.mkIf cfg.enable {
    environment.systemPackages = [
      cfg.package
    ]
    ++ lib.optional (cfg.cliPackage != null) cfg.cliPackage;

    launchd.user.agents.agy-openai = {
      serviceConfig = {
        ProgramArguments = [ exe ] ++ args;
        KeepAlive = true;
        RunAtLoad = true;
        EnvironmentVariables.PATH = lib.concatStringsSep ":" pathEntries;
        StandardOutPath = "/tmp/agy-openai.log";
        StandardErrorPath = "/tmp/agy-openai.err.log";
      };
    };
  };
}
