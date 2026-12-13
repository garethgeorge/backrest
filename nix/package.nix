{
  lib,
  stdenv,
  buildGo127Module,
  nodejs_24,
  pnpm_11,
  fetchPnpmDeps,
  pnpmConfigHook,
  restic,
  util-linux,
  iana-etc,
  libredirect,
  makeBinaryWrapper,
  versionCheckHook,
  version ? (lib.importJSON ../.release-please-manifest.json).".",
  commit ? "unknown",
  vendorHash ? "sha256-b87O6sTBDBvIazF25C6hC+3JAwUOlrWDntk4AYtmZp8=",
  pnpmDepsHash ? "sha256-TUZ6adZ7TaI8B7vy1Doxq1Lk7eO0RdMr2thYMto16Y4=",
}:
let
  pnpm = pnpm_11;

  frontendSrc = lib.fileset.toSource {
    root = ../webui;
    fileset = lib.fileset.unions [
      ../webui/assets
      ../webui/gen
      ../webui/messages
      ../webui/project.inlang
      ../webui/src
      ../webui/index.html
      ../webui/package.json
      ../webui/pnpm-lock.yaml
      ../webui/tsconfig.json
      ../webui/vite.config.ts
    ];
  };

  backendSrc = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../gen
      ../internal
      ../pkg
      ../test
      ../webui/webui.go
      ../webui/webuinix.go
      ../webui/webuiwin.go
      ../webui/webui_test.go
    ];
  };

  frontend = stdenv.mkDerivation (finalAttrs: {
    pname = "backrest-webui";
    inherit version;
    src = frontendSrc;

    __structuredAttrs = true;
    strictDeps = true;

    nativeBuildInputs = [
      nodejs_24
      pnpmConfigHook
      pnpm
    ];

    pnpmDeps = fetchPnpmDeps {
      inherit (finalAttrs) pname version src;
      inherit pnpm;
      fetcherVersion = 4;
      hash = pnpmDepsHash;
    };

    buildPhase = ''
      runHook preBuild
      export BACKREST_BUILD_VERSION=${version}
      pnpm build
      runHook postBuild
    '';

    installPhase = ''
      runHook preInstall
      mv dist $out
      runHook postInstall
    '';
  });
in
buildGo127Module (finalAttrs: {
  pname = "backrest";
  inherit version;
  src = backendSrc;

  __structuredAttrs = true;
  strictDeps = true;

  proxyVendor = true;
  inherit vendorHash;

  subPackages = [ "cmd/backrest" ];

  nativeBuildInputs = [
    makeBinaryWrapper
  ];

  tags = [
    "tray"
    "no_auto_install"
  ];

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${finalAttrs.version}"
    "-X main.commit=${commit}"
  ];

  preBuild = ''
    mkdir -p ./webui/dist
    cp -r ${finalAttrs.passthru.frontend}/* ./webui/dist
  '';

  nativeCheckInputs = [
    util-linux
  ]
  ++ lib.optionals stdenv.hostPlatform.isDarwin [ libredirect.hook ];

  checkFlags =
    let
      skippedTests = [
        # These tests invoke external network / restic-over-HTTP / host command assumptions
        # that do not work inside the offline Nix build sandbox.
        "TestMultihostIndexSnapshots"
        "TestRunCommand"
        "TestSnapshot"
      ]
      ++ lib.optionals stdenv.hostPlatform.isDarwin [
        "TestBackup" # relies on ionice
        "TestCancelBackup"
        "TestFirstRun" # e2e test requires networking
      ];
    in
    [ "-skip=^${builtins.concatStringsSep "$|^" skippedTests}$" ];

  # Use restic from nixpkgs, otherwise auto-download is disabled by no_auto_install.
  preCheck = ''
    export BACKREST_RESTIC_COMMAND="${lib.getExe restic}"
    export HOME=$(mktemp -d)
  ''
  + lib.optionalString stdenv.hostPlatform.isDarwin ''
    export NIX_REDIRECTS=/etc/protocols=${iana-etc}/etc/protocols:/etc/services=${iana-etc}/etc/services
  '';

  doCheck = true;

  postInstall = ''
    wrapProgram $out/bin/backrest \
      --set-default BACKREST_RESTIC_COMMAND "${lib.getExe restic}"
    makeBinaryWrapper $out/bin/backrest $out/bin/backrest-tray \
      --add-flags "-tray"
  '';

  doInstallCheck = true;
  versionCheckProgramArg = "-version";
  nativeInstallCheckInputs = [ versionCheckHook ];

  passthru = {
    inherit frontend;
  };

  meta = {
    description = "Web UI and orchestrator for restic backup";
    homepage = "https://github.com/garethgeorge/backrest";
    changelog = "https://github.com/garethgeorge/backrest/releases/tag/v${finalAttrs.version}";
    license = lib.licenses.gpl3Only;
    mainProgram = "backrest";
    platforms = lib.platforms.unix;
  };
})
