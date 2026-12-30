{
  description = "Backrest web UI and orchestrator for restic backup";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
  };

  outputs =
    { self, nixpkgs }:
    let
      supportedSystems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = nixpkgs.lib.genAttrs supportedSystems;
      linuxSystems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      sources = builtins.fromJSON (builtins.readFile ./nix/sources.json);
      mkBackrest =
        pkgs: entry:
        pkgs.callPackage ./nix/package.nix {
          inherit (entry)
            version
            srcHash
            vendorHash
            pnpmDepsHash
            ;
          commit = entry.commit or "v${entry.version}";
        };
      mkStableBackrest =
        pkgs: if sources.stable != null then mkBackrest pkgs sources.stable else pkgs.backrest;
      mkToolSets =
        pkgs:
        let
          pnpmPkg = pkgs.pnpm_11.override { nodejs-slim = pkgs.nodejs_24; };
        in
        rec {
          # Protobuf / ConnectRPC codegen toolchain (used by devShells.proto and default).
          protoPackages = with pkgs; [
            protobuf
            buf
            protoc-gen-go
            protoc-gen-go-grpc
            protoc-gen-connect-go
            protoc-gen-es
          ];
          # Core Go/WebUI/backup engine toolchain shared by local dev and the :core CI image.
          corePackages = with pkgs; [
            (pkgs.go_1_27 or go)
            gotestsum
            restic
            rustic
            rclone
            nodejs_24
            pnpmPkg
            jq
          ];
          # Additional tools for local development (not needed in the :core CI image).
          localDevPackages = with pkgs; [
            goreleaser
            gnumake
            git
          ];
          # Full day-to-day local dev environment (excludes Playwright browsers, act, and docker).
          defaultPackages = corePackages ++ protoPackages ++ localDevPackages;
        };
    in
    {
      overlays.default =
        final: _prev:
        nixpkgs.lib.optionalAttrs (sources.stable != null) {
          backrest = mkBackrest final sources.stable;
        }
        // nixpkgs.lib.optionalAttrs (sources.beta != null) {
          backrest-beta = mkBackrest final sources.beta;
        };

      packages = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          backrestPkg = mkStableBackrest pkgs;
          tools = mkToolSets pkgs;
        in
        {
          backrest = backrestPkg;
          default = backrestPkg;
        }
        // nixpkgs.lib.optionalAttrs (sources.beta != null) {
          backrest-beta = mkBackrest pkgs sources.beta;
        }
        // nixpkgs.lib.optionalAttrs (builtins.elem system linuxSystems) {
          # Linux-only closure baked into ghcr.io/garethgeorge/backrest-ci:core.
          # Includes gcc (for `go test -race` against Nix glibc) and openssh
          # (kept out of Darwin devShells so macOS UseKeychain continues working).
          ci-env-core = pkgs.buildEnv {
            name = "backrest-ci-env-core";
            paths = tools.corePackages ++ [
              pkgs.gcc
              pkgs.openssh
            ];
            pathsToLink = [ "/bin" ];
          };
        }
      );

      nixosModules = {
        backrest =
          { pkgs, lib, ... }:
          {
            imports = [ ./nix/module.nix ];
            services.backrest.package = lib.mkDefault self.packages.${pkgs.stdenv.hostPlatform.system}.backrest;
          };
        default = self.nixosModules.backrest;
      };

      checks = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          baseChecks =
            nixpkgs.lib.optionalAttrs (sources.stable != null) {
              backrest = self.packages.${system}.backrest;
            }
            // nixpkgs.lib.optionalAttrs (sources.beta != null) {
              backrest-beta = self.packages.${system}.backrest-beta;
            };
          moduleChecks =
            if builtins.elem system linuxSystems then
              (import ./nix/tests/module-check.nix {
                inherit pkgs nixpkgs system;
                backrestModule = self.nixosModules.default;
              })
              // {
                nixos-vm = import ./nix/tests/vm.nix {
                  inherit pkgs;
                  backrestModule = self.nixosModules.default;
                };
              }
            else
              { };
        in
        baseChecks // moduleChecks
      );

      devShells = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          tools = mkToolSets pkgs;
        in
        {
          default = pkgs.mkShell {
            packages = tools.defaultPackages;
          };

          # Minimal shell (no C compiler) for fast proto generation & CI checks.
          proto = pkgs.mkShellNoCC {
            packages = tools.protoPackages;
          };

          # Opt-in shell with Playwright browsers and local GitHub Actions tooling.
          # Keep webui's @playwright/test pinned to pkgs.playwright-driver.version.
          e2e = pkgs.mkShell {
            packages = tools.defaultPackages ++ (with pkgs; [
              act
              docker
            ]);

            PLAYWRIGHT_BROWSERS_PATH = "${pkgs.playwright-driver.browsers}";
            PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS = "true";
          };
        }
      );
    };
}
