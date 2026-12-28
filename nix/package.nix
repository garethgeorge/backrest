{
  lib,
  stdenv,
  fetchFromGitHub,
  buildGoModule,
  nodejs,
  pnpm_11,
  fetchPnpmDeps,
  pnpmConfigHook,
  restic,
  util-linux,
  libredirect,
  makeBinaryWrapper,
  versionCheckHook,
  version,
  commit ? "v${version}",
  srcHash,
  vendorHash,
  pnpmDepsHash,
}:
let
  pnpm = pnpm_11;

  src = fetchFromGitHub {
    owner = "garethgeorge";
    repo = "backrest";
    tag = "v${version}";
    hash = srcHash;
  };

  frontend = stdenv.mkDerivation (finalAttrs: {
    pname = "backrest-webui";
    inherit version src;
    sourceRoot = "${finalAttrs.src.name}/webui";

    __structuredAttrs = true;
    strictDeps = true;

    nativeBuildInputs = [
      nodejs
      pnpmConfigHook
      pnpm
    ];

    pnpmDeps = fetchPnpmDeps {
      inherit (finalAttrs) pname version src sourceRoot;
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
buildGoModule (finalAttrs: {
  pname = "backrest";
  inherit version src;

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
