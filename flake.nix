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
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = nixpkgs.lib.genAttrs supportedSystems;
      linuxSystems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      commit = self.rev or self.dirtyRev or "unknown";
    in
    {
      overlays.default = final: _prev: {
        backrest = final.callPackage ./nix/package.nix { inherit commit; };
      };

      packages = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          backrestPkg = pkgs.callPackage ./nix/package.nix { inherit commit; };
        in
        {
          backrest = backrestPkg;
          default = backrestPkg;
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
          baseChecks = {
            backrest = self.packages.${system}.backrest;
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
          basePackages = with pkgs; [
            # Go backend
            (pkgs.go_1_27 or go)
            goreleaser

            # Frontend
            nodejs_24
            pnpm_11

            # Protobuf / code generation
            protobuf
            buf
            protoc-gen-go
            protoc-gen-go-grpc
            protoc-gen-connect-go

            # General build tools
            gnumake
            git

            # Runtime dependencies (for local testing)
            restic
            rclone
          ];
        in
        {
          default = pkgs.mkShell {
            packages = basePackages;
          };

          # Opt-in shell with Playwright browsers and local GitHub Actions tooling.
          # Keep webui's @playwright/test pinned to pkgs.playwright-driver.version.
          e2e = pkgs.mkShell {
            packages = basePackages ++ (with pkgs; [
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
