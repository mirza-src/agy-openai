{
  description = "agy-openai: OpenAI-compatible HTTP server backed by the Antigravity CLI (agy)";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
    devenv = {
      url = "github:cachix/devenv";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    devenv-root = {
      url = "file+file:///dev/null";
      flake = false;
    };
  };

  outputs =
    {
      self,
      nixpkgs,
      devenv,
      devenv-root,
      ...
    }@inputs:
    let
      inherit (nixpkgs) lib;
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = lib.genAttrs systems;
      version = self.shortRev or self.dirtyShortRev or "dev";

      pkgsFor = forAllSystems (
        system:
        import nixpkgs {
          inherit system;
          config.allowUnfreePredicate = pkg: builtins.elem (lib.getName pkg) [ "antigravity-cli" ];
          overlays = [ self.overlays.default ];
        }
      );
    in
    {
      overlays.default = final: prev: {
        agy-openai = final.callPackage ./nix/package.nix {
          inherit version;
        };
        agy-openai-hermes-plugin = final.stdenvNoCC.mkDerivation {
          pname = "agy-openai-hermes-plugin";
          inherit version;
          src = "${self}/hermes-plugin";
          dontBuild = true;
          dontFixup = true;
          installPhase = ''
            runHook preInstall
            mkdir -p "$out"
            cp -r . "$out/"
            rm -rf "$out/__pycache__"
            runHook postInstall
          '';
        };
        hermes-plugins = (prev.hermes-plugins or { }) // {
          agy-openai = final.agy-openai-hermes-plugin;
        };
      };

      packages = forAllSystems (
        system:
        let
          pkgs = pkgsFor.${system};
        in
        {
          inherit (pkgs) agy-openai;
          hermes-plugin = pkgs.agy-openai-hermes-plugin;
          default = pkgs.agy-openai;
        }
      );

      devShells = forAllSystems (
        system:
        let
          pkgs = pkgsFor.${system};
        in
        {
          default = devenv.lib.mkShell {
            inherit inputs pkgs;
            modules = [
              (
                let
                  root = builtins.readFile devenv-root.outPath;
                in
                lib.mkIf (root != "") {
                  devenv.root = root;
                }
              )
              ./devenv.nix
            ];
          };
        }
      );

      checks = forAllSystems (
        system:
        let
          pkgs = pkgsFor.${system};
        in
        {
          agy-openai = pkgs.agy-openai;
          fmt =
            pkgs.runCommand "fmt-check"
              {
                nativeBuildInputs = [ pkgs.nixfmt ];
              }
              ''
                cd ${self}
                nixfmt --check flake.nix devenv.nix nix/*.nix
                touch $out
              '';
        }
      );

      formatter = forAllSystems (system: pkgsFor.${system}.nixfmt-tree);

      nixosModules.default = import ./nix/nixos.nix self;
      homeManagerModules.default = import ./nix/home-manager.nix self;
      darwinModules.default = import ./nix/darwin.nix self;
    };
}
