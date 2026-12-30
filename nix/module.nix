{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.backrest;
  settingsFormat = pkgs.formats.json { };

  mkCredName =
    prefix: key:
    let
      cleanKey = builtins.replaceStrings [ "/" "." ":" "@" " " ] [ "-" "-" "-" "-" "-" ] key;
      sanitized = lib.strings.sanitizeDerivationName "${prefix}-${cleanKey}";
      shortPrefix = builtins.substring 0 24 sanitized;
      hash = builtins.substring 0 8 (builtins.hashString "sha256" "${prefix}:${key}");
    in
    "${shortPrefix}-${hash}";

  credSecretRef = credName: "\${file:\${CREDENTIALS_DIRECTORY}/${credName}}";
  credPathRef = credName: "\${CREDENTIALS_DIRECTORY}/${credName}";

  stripLeadingTrailingSlashes =
    s:
    let
      m = builtins.match "^/*([^/].*[^/]|[^/])?/*$" s;
    in
    if m == null || builtins.head m == null then "" else builtins.head m;

  stripTrailingSlashes =
    s:
    let
      m = builtins.match "^(.*[^/])/*$" s;
    in
    if m == null then "" else builtins.head m;

  rcloneAttrToOpt = v: "RCLONE_" + lib.toUpper (builtins.replaceStrings [ "-" ] [ "_" ] v);
  rcloneAttrToConf =
    remote: v:
    "RCLONE_CONFIG_" + lib.toUpper (builtins.replaceStrings [ "-" "." ] [ "_" "_" ] "${remote}_${v}");
  toRcloneVal = v: if lib.isBool v then lib.boolToString v else toString v;

  listenPortMatch = builtins.match "^(([^:]*|\\[[0-9a-zA-Z:%._-]+]):)?([1-9][0-9]*)$" cfg.listenAddress;
  listenPortParsed =
    if listenPortMatch != null then lib.toInt (builtins.elemAt listenPortMatch 2) else null;
  listenPort =
    if listenPortParsed != null && listenPortParsed >= 1 && listenPortParsed <= 65535 then
      listenPortParsed
    else
      null;

  repoSubmodule = lib.types.submodule {
    freeformType = settingsFormat.type;
    options = {
      local = lib.mkOption {
        type = lib.types.nullOr (
          lib.types.submodule {
            options.path = lib.mkOption {
              type = lib.types.str;
              example = "/mnt/backup/backrest-repo";
              description = "Local filesystem directory path for the repository.";
            };
          }
        );
        default = null;
        description = "Local filesystem repository preset.";
      };

      s3 = lib.mkOption {
        type = lib.types.nullOr (
          lib.types.submodule {
            options = {
              endpoint = lib.mkOption {
                type = lib.types.nullOr lib.types.str;
                default = null;
                example = "https://s3.us-west-004.backblazeb2.com";
                description = "S3-compatible endpoint host or URL. Defaults to `s3.amazonaws.com`.";
              };
              bucket = lib.mkOption {
                type = lib.types.str;
                example = "my-backup-bucket";
                description = "S3 bucket name.";
              };
              prefix = lib.mkOption {
                type = lib.types.nullOr lib.types.str;
                default = null;
                example = "backrest/host1";
                description = "Optional key prefix inside the bucket.";
              };
              region = lib.mkOption {
                type = lib.types.nullOr lib.types.str;
                default = null;
                example = "us-west-2";
                description = "Optional `AWS_DEFAULT_REGION` value.";
              };
              accessKeyIdFile = lib.mkOption {
                type = lib.types.nullOr lib.types.externalPath;
                default = null;
                description = "External path to file containing `AWS_ACCESS_KEY_ID`, wired via systemd `LoadCredential`.";
              };
              secretAccessKeyFile = lib.mkOption {
                type = lib.types.nullOr lib.types.externalPath;
                default = null;
                description = "External path to file containing `AWS_SECRET_ACCESS_KEY`, wired via systemd `LoadCredential`.";
              };
            };
          }
        );
        default = null;
        description = "S3 / S3-compatible repository preset.";
      };

      rclone = lib.mkOption {
        type = lib.types.nullOr (
          lib.types.submodule {
            options = {
              remote = lib.mkOption {
                type = lib.types.str;
                example = "b2-remote";
                description = "Configured rclone remote name.";
              };
              path = lib.mkOption {
                type = lib.types.str;
                default = "";
                example = "backrest/backups";
                description = "Path inside the rclone remote.";
              };
              configFile = lib.mkOption {
                type = lib.types.nullOr lib.types.externalPath;
                default = null;
                description = "External path to rclone config file, wired via `LoadCredential` to `RCLONE_CONFIG`.";
              };
              config = lib.mkOption {
                type = lib.types.attrsOf (
                  lib.types.oneOf [
                    lib.types.str
                    lib.types.bool
                    lib.types.int
                  ]
                );
                default = { };
                example = {
                  type = "b2";
                  hard_delete = true;
                };
                description = "Non-secret rclone remote options rendered as `RCLONE_CONFIG_<REMOTE>_<OPT>` env vars.";
              };
              configFiles = lib.mkOption {
                type = lib.types.attrsOf lib.types.externalPath;
                default = { };
                example = {
                  account = "/run/secrets/b2-account-id";
                  key = "/run/secrets/b2-app-key";
                };
                description = "Secret rclone remote options loaded from external files via `LoadCredential`.";
              };
              options = lib.mkOption {
                type = lib.types.attrsOf (
                  lib.types.oneOf [
                    lib.types.str
                    lib.types.bool
                    lib.types.int
                  ]
                );
                default = { };
                example = {
                  bwlimit = "10M";
                };
                description = "Global rclone options rendered as `RCLONE_<OPT>` environment variables.";
              };
            };
          }
        );
        default = null;
        description = "Rclone repository preset. Automatically adds `rclonePackage` to the service `PATH`.";
      };

      sftp = lib.mkOption {
        type = lib.types.nullOr (
          lib.types.submodule {
            options = {
              host = lib.mkOption {
                type = lib.types.str;
                example = "backup.example.com";
                description = "SFTP server hostname or IP address.";
              };
              user = lib.mkOption {
                type = lib.types.nullOr lib.types.str;
                default = null;
                example = "restic";
                description = "Optional SSH username.";
              };
              port = lib.mkOption {
                type = lib.types.nullOr lib.types.port;
                default = null;
                description = "Optional SSH port.";
              };
              path = lib.mkOption {
                type = lib.types.str;
                example = "/srv/backups/host1";
                description = "Remote filesystem path on the SFTP server.";
              };
              identityFile = lib.mkOption {
                type = lib.types.nullOr lib.types.externalPath;
                default = null;
                description = "External path to SSH private key file, wired via `LoadCredential` into `sftp.args`.";
              };
              knownHostsFile = lib.mkOption {
                type = lib.types.nullOr lib.types.path;
                default = null;
                description = "Path to SSH `known_hosts` file, wired via `LoadCredential` into `sftp.args`.";
              };
            };
          }
        );
        default = null;
        description = "SFTP repository preset. Automatically adds SSH to the service `PATH`.";
      };

      uri = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        description = "Explicit repository URI when not using a backend preset.";
      };

      uriFile = lib.mkOption {
        type = lib.types.nullOr lib.types.externalPath;
        default = null;
        description = "External path to file containing the repository URI, wired via `LoadCredential`.";
      };

      password = lib.mkOption {
        type = lib.types.nullOr lib.types.str;
        default = null;
        description = "Repository encryption password (prefer `passwordFile` to avoid secrets in the Nix store).";
      };

      passwordFile = lib.mkOption {
        type = lib.types.nullOr lib.types.externalPath;
        default = null;
        description = "External path to file containing the repository encryption password, wired via `LoadCredential`.";
      };

      env = lib.mkOption {
        type = lib.types.attrsOf lib.types.str;
        default = { };
        description = "Extra environment variables (`KEY = VALUE`) for repository commands; overrides preset defaults.";
      };

      envFiles = lib.mkOption {
        type = lib.types.attrsOf lib.types.externalPath;
        default = { };
        description = "Environment variables loaded from external files via `LoadCredential`.";
      };

      flags = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Extra CLI flags passed to the backup engine, appended after preset flags.";
      };

      autoInitialize = lib.mkOption {
        type = lib.types.bool;
        default = true;
        description = "Automatically initialize the restic repository on startup if it does not yet exist.";
      };

      prunePolicy = lib.mkOption {
        type = lib.types.nullOr settingsFormat.type;
        default = {
          schedule = {
            cron = "0 0 1 * *";
            clock = "CLOCK_LAST_RUN_TIME";
          };
          maxUnusedPercent = 10;
        };
        description = "Prune policy JSON object (defaults to monthly prune at 10% max unused). Set to `null` to omit.";
      };

      checkPolicy = lib.mkOption {
        type = lib.types.nullOr settingsFormat.type;
        default = {
          schedule = {
            cron = "0 0 1 * *";
            clock = "CLOCK_LAST_RUN_TIME";
          };
          structureOnly = true;
        };
        description = "Check policy JSON object (defaults to monthly structure-only check). Set to `null` to omit.";
      };
    };
  };

  planSubmodule = lib.types.submodule {
    freeformType = settingsFormat.type;
    options = {
      repo = lib.mkOption {
        type = lib.types.str;
        description = "ID of the target repository in `services.backrest.settings.repos`.";
      };
      paths = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        example = [
          "/var/lib"
          "/home"
        ];
        description = "Filesystem paths to include in backups.";
      };
      excludes = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        description = "Case-sensitive glob patterns to exclude.";
      };
      schedule = lib.mkOption {
        type = lib.types.nullOr settingsFormat.type;
        default = null;
        example = {
          cron = "0 */6 * * *";
          clock = "CLOCK_LOCAL";
        };
        description = "Backup schedule JSON object (e.g. `cron`, `maxFrequencyHours`, `maxFrequencyDays`, or `disabled`).";
      };
      retention = lib.mkOption {
        type = lib.types.nullOr settingsFormat.type;
        default = null;
        example = {
          policyTimeBucketed = {
            hourly = 24;
            daily = 14;
            monthly = 6;
          };
        };
        description = "Snapshot retention policy JSON object.";
      };
    };
  };

  authSubmodule = lib.types.submodule {
    freeformType = settingsFormat.type;
    options = {
      disabled = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = "Disable WebUI/API authentication.";
      };
      users = lib.mkOption {
        type = lib.types.attrsOf (
          lib.types.submodule {
            options = {
              passwordBcrypt = lib.mkOption {
                type = lib.types.nullOr lib.types.str;
                default = null;
                description = "Bcrypt password hash (prefer `passwordBcryptFile` to keep hashes out of the Nix store).";
              };
              passwordBcryptFile = lib.mkOption {
                type = lib.types.nullOr lib.types.externalPath;
                default = null;
                description = "External path to file containing the user's bcrypt hash, wired via `LoadCredential`.";
              };
            };
          }
        );
        default = { };
        description = "WebUI/API users keyed by username.";
      };
    };
  };

  syncSubmodule = lib.types.submodule {
    freeformType = settingsFormat.type;
    options = {
      identityKeyFile = lib.mkOption {
        type = lib.types.nullOr lib.types.externalPath;
        default = null;
        description = ''
          Optional external path to a file containing the base64-encoded 32-byte
          Ed25519 private seed for deterministic multihost identity, wired via
          `LoadCredential`. When omitted, Backrest generates and persists an
          identity in `config.json`.
        '';
      };
    };
  };

  settingsSubmodule = lib.types.submodule {
    freeformType = settingsFormat.type;
    options = {
      instance = lib.mkOption {
        type = lib.types.str;
        default = config.networking.hostName;
        defaultText = lib.literalExpression "config.networking.hostName";
        description = "Unique instance identifier for this Backrest installation.";
      };
      auth = lib.mkOption {
        type = authSubmodule;
        default = { };
        description = "Authentication settings.";
      };
      repos = lib.mkOption {
        type = lib.types.attrsOf repoSubmodule;
        default = { };
        description = "Declarative backup repositories keyed by repository ID.";
      };
      plans = lib.mkOption {
        type = lib.types.attrsOf planSubmodule;
        default = { };
        description = "Declarative backup plans keyed by plan ID.";
      };
      sync = lib.mkOption {
        type = lib.types.nullOr syncSubmodule;
        default = null;
        description = "Optional multihost sync configuration (`knownHosts`, `authorizedClients`, optional `identityKeyFile`).";
      };
    };
  };

  repoConfiguredBackends =
    repo:
    lib.optional (repo.local != null) "local"
    ++ lib.optional (repo.s3 != null) "s3"
    ++ lib.optional (repo.rclone != null) "rclone"
    ++ lib.optional (repo.sftp != null) "sftp"
    ++ lib.optional (repo.uri != null || repo.uriFile != null) "uri";

  processRepo =
    id: repo:
    let
      uriCredName = mkCredName "repo-uri" id;
      pwCredName = mkCredName "repo-pw" id;
      s3KeyCredName = mkCredName "s3-keyid" id;
      s3SecretCredName = mkCredName "s3-secret" id;
      rcloneCfgCredName = mkCredName "rclone-cfg" id;
      sftpIdCredName = mkCredName "sftp-id" id;
      sftpKhCredName = mkCredName "sftp-kh" id;

      s3Prefix =
        if repo.s3 != null && repo.s3.prefix != null then
          stripLeadingTrailingSlashes repo.s3.prefix
        else
          "";
      s3Endpoint =
        if repo.s3 != null && repo.s3.endpoint != null then
          stripTrailingSlashes repo.s3.endpoint
        else
          "s3.amazonaws.com";

      sftpHostPart =
        if repo.sftp != null then
          (
            if lib.hasInfix ":" repo.sftp.host && !(lib.hasPrefix "[" repo.sftp.host) then
              "[${repo.sftp.host}]"
            else
              repo.sftp.host
          )
        else
          "";

      backendUri =
        if repo.local != null then
          repo.local.path
        else if repo.s3 != null then
          "s3:${s3Endpoint}/${repo.s3.bucket}" + lib.optionalString (s3Prefix != "") "/${s3Prefix}"
        else if repo.rclone != null then
          "rclone:${repo.rclone.remote}:${repo.rclone.path}"
        else if repo.sftp != null then
          "sftp://${lib.optionalString (repo.sftp.user != null) "${repo.sftp.user}@"}${sftpHostPart}${lib.optionalString (repo.sftp.port != null) ":${toString repo.sftp.port}"}/${repo.sftp.path}"
        else if repo.uriFile != null then
          credSecretRef uriCredName
        else
          repo.uri;

      backendEnv =
        if repo.s3 != null then
          lib.optionalAttrs (repo.s3.region != null) { AWS_DEFAULT_REGION = repo.s3.region; }
          // lib.optionalAttrs (repo.s3.accessKeyIdFile != null) {
            AWS_ACCESS_KEY_ID = credSecretRef s3KeyCredName;
          }
          // lib.optionalAttrs (repo.s3.secretAccessKeyFile != null) {
            AWS_SECRET_ACCESS_KEY = credSecretRef s3SecretCredName;
          }
        else if repo.rclone != null then
          lib.optionalAttrs (repo.rclone.configFile != null) {
            RCLONE_CONFIG = credPathRef rcloneCfgCredName;
          }
          // lib.mapAttrs' (
            k: v: lib.nameValuePair (rcloneAttrToOpt k) (toRcloneVal v)
          ) repo.rclone.options
          // lib.mapAttrs' (
            k: v: lib.nameValuePair (rcloneAttrToConf repo.rclone.remote k) (toRcloneVal v)
          ) repo.rclone.config
          // lib.mapAttrs' (
            k: _:
            lib.nameValuePair (rcloneAttrToConf repo.rclone.remote k) (
              credSecretRef (mkCredName "rclone-${id}" k)
            )
          ) repo.rclone.configFiles
        else
          { };

      envFileAttrs = lib.mapAttrs (
        k: _: credSecretRef (mkCredName "repo-env-${id}" k)
      ) repo.envFiles;
      envList = lib.mapAttrsToList (k: v: "${k}=${v}") (backendEnv // repo.env // envFileAttrs);

      sftpArgParts =
        if repo.sftp != null then
          lib.optionals (repo.sftp.identityFile != null) [
            "-i"
            (credPathRef sftpIdCredName)
          ]
          ++ lib.optional (
            repo.sftp.knownHostsFile != null
          ) "-oUserKnownHostsFile=${credPathRef sftpKhCredName}"
        else
          [ ];

      backendFlags = lib.optional (
        sftpArgParts != [ ]
      ) "--option=sftp.args=${lib.escapeShellArg (lib.concatStringsSep " " ([ "-oBatchMode=yes" ] ++ sftpArgParts))}";

      allFlags = backendFlags ++ repo.flags;

      freeformRepo = removeAttrs repo [
        "local"
        "s3"
        "rclone"
        "sftp"
        "uri"
        "uriFile"
        "password"
        "passwordFile"
        "env"
        "envFiles"
        "flags"
        "autoInitialize"
        "prunePolicy"
        "checkPolicy"
        "_module"
      ];

      json =
        freeformRepo
        // {
          inherit id;
          inherit (repo) autoInitialize;
        }
        // lib.optionalAttrs (backendUri != null) { uri = backendUri; }
        // lib.optionalAttrs (repo.password != null) { inherit (repo) password; }
        // lib.optionalAttrs (repo.passwordFile != null) { password = credSecretRef pwCredName; }
        // lib.optionalAttrs (envList != [ ]) { env = envList; }
        // lib.optionalAttrs (allFlags != [ ]) { flags = allFlags; }
        // lib.optionalAttrs (repo.prunePolicy != null) { inherit (repo) prunePolicy; }
        // lib.optionalAttrs (repo.checkPolicy != null) { inherit (repo) checkPolicy; };

      credentials =
        lib.optional (repo.uriFile != null) "${uriCredName}:${toString repo.uriFile}"
        ++ lib.optional (repo.passwordFile != null) "${pwCredName}:${toString repo.passwordFile}"
        ++ lib.optional (
          repo.s3 != null && repo.s3.accessKeyIdFile != null
        ) "${s3KeyCredName}:${toString repo.s3.accessKeyIdFile}"
        ++ lib.optional (
          repo.s3 != null && repo.s3.secretAccessKeyFile != null
        ) "${s3SecretCredName}:${toString repo.s3.secretAccessKeyFile}"
        ++ lib.optional (
          repo.rclone != null && repo.rclone.configFile != null
        ) "${rcloneCfgCredName}:${toString repo.rclone.configFile}"
        ++ lib.optionals (repo.rclone != null) (
          lib.mapAttrsToList (
            k: v: "${mkCredName "rclone-${id}" k}:${toString v}"
          ) repo.rclone.configFiles
        )
        ++ lib.optional (
          repo.sftp != null && repo.sftp.identityFile != null
        ) "${sftpIdCredName}:${toString repo.sftp.identityFile}"
        ++ lib.optional (
          repo.sftp != null && repo.sftp.knownHostsFile != null
        ) "${sftpKhCredName}:${toString repo.sftp.knownHostsFile}"
        ++ lib.mapAttrsToList (k: v: "${mkCredName "repo-env-${id}" k}:${toString v}") repo.envFiles;
    in
    {
      inherit json credentials;
      usesRclone = repo.rclone != null || (backendUri != null && lib.hasPrefix "rclone:" backendUri);
      usesSftp = repo.sftp != null || (backendUri != null && lib.hasPrefix "sftp:" backendUri);
    };

  processPlan =
    id: plan:
    let
      freeformPlan = removeAttrs plan [
        "repo"
        "paths"
        "excludes"
        "schedule"
        "retention"
        "_module"
      ];
    in
    freeformPlan
    // {
      inherit id;
      inherit (plan) repo;
    }
    // lib.optionalAttrs (plan.paths != [ ]) { inherit (plan) paths; }
    // lib.optionalAttrs (plan.excludes != [ ]) { inherit (plan) excludes; }
    // lib.optionalAttrs (plan.schedule != null) { inherit (plan) schedule; }
    // lib.optionalAttrs (plan.retention != null) { inherit (plan) retention; };

  sortedIds = attrs: lib.sort builtins.lessThan (builtins.attrNames attrs);

  processedRepos = map (id: processRepo id cfg.settings.repos.${id}) (sortedIds cfg.settings.repos);
  processedPlans = map (id: processPlan id cfg.settings.plans.${id}) (sortedIds cfg.settings.plans);

  processedUsers = map (
    name:
    let
      u = cfg.settings.auth.users.${name};
      credName = mkCredName "auth-user" name;
    in
    {
      json =
        {
          inherit name;
        }
        // lib.optionalAttrs (u.passwordBcrypt != null) { inherit (u) passwordBcrypt; }
        // lib.optionalAttrs (u.passwordBcryptFile != null) {
          passwordBcrypt = credSecretRef credName;
        };
      credentials = lib.optional (u.passwordBcryptFile != null) "${credName}:${toString u.passwordBcryptFile}";
    }
  ) (sortedIds cfg.settings.auth.users);

  syncIdentityCredName = mkCredName "sync" "identity";

  processedSync =
    if cfg.settings.sync == null then
      null
    else
      let
        s = cfg.settings.sync;
        freeformSync = removeAttrs s [
          "identityKeyFile"
          "_module"
        ];
      in
      {
        json =
          if s.identityKeyFile != null then
            lib.recursiveUpdate freeformSync {
              identity.ed25519priv = credSecretRef syncIdentityCredName;
            }
          else
            freeformSync;
        credentials = lib.optional (s.identityKeyFile != null) "${syncIdentityCredName}:${toString s.identityKeyFile}";
      };

  freeformAuth = removeAttrs cfg.settings.auth [
    "disabled"
    "users"
    "_module"
  ];

  freeformRoot = removeAttrs cfg.settings [
    "instance"
    "auth"
    "sync"
    "repos"
    "plans"
    "_module"
  ];

  finalConfig =
    freeformRoot
    // {
      inherit (cfg.settings) instance;
      auth =
        freeformAuth
        // {
          inherit (cfg.settings.auth) disabled;
        }
        // lib.optionalAttrs (processedUsers != [ ]) {
          users = map (u: u.json) processedUsers;
        };
    }
    // lib.optionalAttrs (processedRepos != [ ]) {
      repos = map (r: r.json) processedRepos;
    }
    // lib.optionalAttrs (processedPlans != [ ]) {
      plans = processedPlans;
    }
    // lib.optionalAttrs (processedSync != null) {
      sync = processedSync.json;
    };

  rawConfigFile = settingsFormat.generate "backrest-external-config-raw.json" finalConfig;

  validatedConfigFile =
    if cfg.validateConfig && pkgs.stdenv.buildPlatform.canExecute pkgs.stdenv.hostPlatform then
      pkgs.runCommand "backrest-config.json"
        {
          nativeBuildInputs = [ cfg.package ];
        }
        ''
          cp ${rawConfigFile} "$out"
          backrest --validate-config --external-config "$out"
        ''
    else
      rawConfigFile;

  allCredentials = lib.unique (
    lib.sort builtins.lessThan (
      lib.mapAttrsToList (k: v: "${k}:${toString v}") cfg.credentials
      ++ lib.concatMap (u: u.credentials) processedUsers
      ++ lib.concatMap (r: r.credentials) processedRepos
      ++ lib.optionals (processedSync != null) processedSync.credentials
    )
  );

  needsRclone = lib.any (r: r.usesRclone) processedRepos;
  needsSsh = lib.any (r: r.usesSftp) processedRepos;
in
{
  options.services.backrest = {
    enable = lib.mkEnableOption "Backrest web UI and orchestrator for restic backup";

    package = lib.mkPackageOption pkgs "backrest" { };

    resticPackage = lib.mkPackageOption pkgs "restic" { };

    rclonePackage = lib.mkPackageOption pkgs "rclone" { };

    extraPackages = lib.mkOption {
      type = lib.types.listOf lib.types.package;
      default = [ ];
      description = "Additional packages added to the Backrest service `PATH` (for example, `rustic` or tools used by command hooks).";
    };

    listenAddress = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1:9898";
      example = "0.0.0.0:9898";
      description = "Address and port for the Backrest HTTP server (`BACKREST_PORT`).";
    };

    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Whether to open the TCP port parsed from `listenAddress` in the NixOS firewall.";
    };

    dataDir = lib.mkOption {
      type = lib.types.externalPath;
      default = "/var/lib/backrest";
      description = "Directory where Backrest stores its operation log, sparse overlay `config.json`, and process logs.";
    };

    user = lib.mkOption {
      type = lib.types.str;
      default = "backrest";
      description = ''
        User account under which Backrest runs. An unprivileged user can only
        back up files it can read; set `user = "root"; group = "root";` or grant
        supplementary groups / ACLs when backing up root-owned paths.
      '';
    };

    group = lib.mkOption {
      type = lib.types.str;
      default = "backrest";
      description = "Group under which Backrest runs.";
    };

    environment = lib.mkOption {
      type = lib.types.attrsOf lib.types.str;
      default = { };
      description = "Extra environment variables passed to the Backrest systemd service.";
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.externalPath;
      default = null;
      description = "Optional systemd `EnvironmentFile` containing secrets referenced via `\${VAR}` in Backrest configuration.";
    };

    credentials = lib.mkOption {
      type = lib.types.attrsOf lib.types.externalPath;
      default = { };
      example = {
        discord-hook = "/run/secrets/discord-webhook";
      };
      description = ''
        Additional systemd `LoadCredential` entries (`name -> external path`)
        usable in freeform configuration (such as hooks) via
        `''${file:''${CREDENTIALS_DIRECTORY}/<name>}`.
      '';
    };

    validateConfig = lib.mkOption {
      type = lib.types.bool;
      default = true;
      description = "Validate the generated external configuration at build time with `backrest --validate-config --external-config`.";
    };

    settings = lib.mkOption {
      type = settingsSubmodule;
      default = { };
      description = ''
        Declarative Backrest external configuration (`BACKREST_EXTERNAL_CONFIG`).
        See <https://garethgeorge.github.io/backrest/cookbooks/declarative-config>
        for all supported `config.proto` JSON fields.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions =
      [
        {
          assertion = !(cfg.openFirewall && listenPort == null);
          message = "services.backrest: `openFirewall = true` requires `listenAddress` (`${cfg.listenAddress}`) to end with a numeric port.";
        }
      ]
      ++ lib.mapAttrsToList (name: u: {
        assertion = !(u.passwordBcrypt != null && u.passwordBcryptFile != null);
        message = "services.backrest.settings.auth.users.${name}: cannot set both `passwordBcrypt` and `passwordBcryptFile`.";
      }) cfg.settings.auth.users
      ++ lib.flatten (
        lib.mapAttrsToList (
          id: repo:
          let
            configured = repoConfiguredBackends repo;
          in
          [
            {
              assertion = builtins.length configured <= 1;
              message = "services.backrest.settings.repos.${id}: configure at most one backend (`local`, `s3`, `rclone`, `sftp`, or `uri`/`uriFile`), got: ${builtins.concatStringsSep ", " configured}.";
            }
            {
              assertion = !(repo.uri != null && repo.uriFile != null);
              message = "services.backrest.settings.repos.${id}: cannot set both `uri` and `uriFile`.";
            }
            {
              assertion = !(repo.password != null && repo.passwordFile != null);
              message = "services.backrest.settings.repos.${id}: cannot set both `password` and `passwordFile`.";
            }
            {
              assertion = !(lib.any (k: repo.env ? ${k}) (builtins.attrNames repo.envFiles));
              message = "services.backrest.settings.repos.${id}: duplicate key between `env` and `envFiles`.";
            }
            {
              assertion =
                repo.rclone == null
                || (
                  let
                    norm = k: rcloneAttrToConf repo.rclone.remote k;
                    allKeys =
                      map norm (builtins.attrNames repo.rclone.config)
                      ++ map norm (builtins.attrNames repo.rclone.configFiles);
                  in
                  builtins.length allKeys == builtins.length (lib.unique allKeys)
                );
              message = "services.backrest.settings.repos.${id}.rclone: duplicate normalized key in `config` / `configFiles`.";
            }
          ]
        ) cfg.settings.repos
      );

    users.users = lib.mkIf (cfg.user == "backrest") {
      backrest = {
        isSystemUser = true;
        group = cfg.group;
        home = cfg.dataDir;
        createHome = true;
        description = "Backrest backup service user";
      };
    };

    users.groups = lib.mkIf (cfg.group == "backrest") {
      backrest = { };
    };

    networking.firewall.allowedTCPPorts = lib.mkIf (cfg.openFirewall && listenPort != null) [
      listenPort
    ];

    systemd.tmpfiles.rules = lib.mkIf (cfg.dataDir != "/var/lib/backrest") [
      ''d "${builtins.replaceStrings [ "\\" "\"" "%" ] [ "\\\\" "\\\"" "%%" ] (toString cfg.dataDir)}" 0700 ${cfg.user} ${cfg.group} -''
    ];

    environment.etc."backrest/config.json".source = validatedConfigFile;

    systemd.services.backrest = {
      description = "Backrest web UI and orchestrator for restic backup";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      reloadTriggers = [ validatedConfigFile ];

      path =
        [
          pkgs.util-linux
          pkgs.coreutils
        ]
        ++ lib.optional needsRclone cfg.rclonePackage
        ++ lib.optional needsSsh config.programs.ssh.package
        ++ cfg.extraPackages;

      environment = {
        BACKREST_DATA = cfg.dataDir;
        BACKREST_CONFIG = "${cfg.dataDir}/config.json";
        BACKREST_EXTERNAL_CONFIG = "/etc/backrest/config.json";
        BACKREST_PORT = cfg.listenAddress;
        BACKREST_RESTIC_COMMAND = lib.getExe cfg.resticPackage;
        XDG_CACHE_HOME = "/var/cache/backrest";
      }
      // cfg.environment;

      serviceConfig =
        {
          Type = "simple";
          User = cfg.user;
          Group = cfg.group;
          ExecStart = lib.getExe cfg.package;
          ExecReload = "${pkgs.coreutils}/bin/kill -HUP $MAINPID";
          Restart = "on-failure";
          RestartSec = 5;
          CacheDirectory = "backrest";
          CacheDirectoryMode = "0700";
          PrivateTmp = true;
        }
        // lib.optionalAttrs (cfg.dataDir == "/var/lib/backrest") {
          StateDirectory = "backrest";
          StateDirectoryMode = "0700";
        }
        // lib.optionalAttrs (cfg.environmentFile != null) {
          EnvironmentFile = cfg.environmentFile;
        }
        // lib.optionalAttrs (allCredentials != [ ]) {
          LoadCredential = allCredentials;
        };
    };
  };

  meta.maintainers = [ ];
}
