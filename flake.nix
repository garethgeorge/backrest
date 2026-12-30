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
        in
        {
          backrest = backrestPkg;
          default = backrestPkg;
        }
        // nixpkgs.lib.optionalAttrs (sources.beta != null) {
          backrest-beta = mkBackrest pkgs sources.beta;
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
          # Protobuf/buf compilers and plugins (shared by proto and default shells).
          protoPackages = with pkgs; [
            protobuf
            buf
            protoc-gen-go
            protoc-gen-go-grpc
            protoc-gen-connect-go
            protoc-gen-es
          ];

          # Core runtime and build dependencies for tests and builds.
          corePackages = with pkgs; [
            # Go backend
            (pkgs.go_1_27 or go)
            gotestsum

            # Backup engines and remotes
            restic
            rustic
            rclone

            # Frontend
            nodejs_24
            pnpm_11

            # Utilities
            jq
          ];

          # Additional tools for local development and releases.
          localDevPackages = with pkgs; [
            goreleaser
            gnumake
            git
          ];

          # Full local development environment (union of all sets above).
          defaultPackages = corePackages ++ protoPackages ++ localDevPackages;
        in
        {
          default = pkgs.mkShell {
            packages = defaultPackages;
          };

          # Minimal shell with only protobuf/buf compilers for fast proto generation & CI checks.
          proto = pkgs.mkShellNoCC {
            packages = protoPackages;
          };

          # Opt-in shell with Playwright browsers and local GitHub Actions tooling.
          # Keep webui's @playwright/test pinned to pkgs.playwright-driver.version.
          e2e = pkgs.mkShell {
            packages = defaultPackages ++ (with pkgs; [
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
