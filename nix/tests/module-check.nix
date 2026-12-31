{
  pkgs,
  nixpkgs,
  system,
  backrestModule,
}:
let
  inherit (pkgs) lib;

  evalNixOS =
    extraModule:
    nixpkgs.lib.nixosSystem {
      inherit system;
      modules = [
        backrestModule
        extraModule
        (
          { ... }:
          {
            boot.loader.grub.enable = false;
            fileSystems."/" = {
              device = "none";
              fsType = "tmpfs";
            };
            system.stateVersion = "25.05";
            networking.hostName = "backrest-test";
          }
        )
      ];
    };

  assertAllPass =
    name: eval:
    let
      failed = builtins.filter (a: !a.assertion) eval.config.assertions;
    in
    if failed != [ ] then
      throw "NixOS evaluation '${name}' failed assertions:\n${
        lib.concatMapStringsSep "\n" (a: "  - ${a.message}") failed
      }"
    else
      eval;

  assertHasFailure =
    name: eval:
    let
      failed = builtins.filter (a: !a.assertion) eval.config.assertions;
    in
    if failed == [ ] then
      throw "NixOS evaluation '${name}' unexpectedly passed all assertions"
    else
      true;

  minimalEval = assertAllPass "minimal" (
    evalNixOS {
      services.backrest = {
        enable = true;
        settings = {
          auth.users.admin.passwordBcryptFile = "/run/secrets/admin-bcrypt";
          repos.local = {
            local.path = "/var/backup/repo";
            passwordFile = "/run/secrets/repo-password";
          };
          plans.home = {
            repo = "local";
            paths = [ "/home" ];
            schedule = {
              cron = "0 2 * * *";
              clock = "CLOCK_LOCAL";
            };
          };
        };
      };
    }
  );

  syncAutoIdentityEval = assertAllPass "sync-auto-identity" (
    evalNixOS {
      services.backrest = {
        enable = true;
        settings = {
          auth.disabled = true;
          repos.local = {
            local.path = "/var/backup/repo";
            passwordFile = "/run/secrets/repo-password";
          };
          sync.knownHosts = [
            {
              instanceId = "hub";
              keyId = "ed25519.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
              instanceUrl = "https://hub.example.com";
              permissions = [
                {
                  type = "PERMISSION_READ_OPERATIONS";
                  scopes = [ "*" ];
                }
              ];
            }
          ];
        };
      };
    }
  );

  knownHostsFile = pkgs.writeText "known_hosts" "2001:db8::1 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleKey\n";

  fullEval = assertAllPass "full" (
    evalNixOS {
      services.backrest = {
        enable = true;
        user = "root";
        group = "root";
        listenAddress = "0.0.0.0:9899";
        openFirewall = true;
        credentials.discord-hook = "/run/secrets/discord-hook";

        settings = {
          instance = "override-host";
          auth.users.admin.passwordBcryptFile = "/run/secrets/admin-bcrypt";

          repos = {
            a-local = {
              local.path = "/srv/backups/local";
              passwordFile = "/run/secrets/local-pw";
              flags = [ "-o local.layout=default" ];
              prunePolicy = {
                schedule = {
                  cron = "0 0 1 * *";
                  clock = "CLOCK_LAST_RUN_TIME";
                };
                maxUnusedBytes = 104857600;
              };
              checkPolicy = {
                schedule = {
                  cron = "0 0 1 * *";
                  clock = "CLOCK_LAST_RUN_TIME";
                };
                readDataSubsetPercent = 5;
              };
            };

            b-s3 = {
              s3 = {
                endpoint = "https://s3.us-west-004.backblazeb2.com/";
                bucket = "my-bucket";
                prefix = "/backrest/host1/";
                region = "us-west-004";
                accessKeyIdFile = "/run/secrets/s3-id";
                secretAccessKeyFile = "/run/secrets/s3-key";
              };
              passwordFile = "/run/secrets/s3-pw";
              flags = [
                "-o s3.connections=8"
                "-o s3.bucket-lookup=path"
              ];
            };

            c-rclone = {
              rclone = {
                remote = "b2";
                path = "backups/host1";
                configFile = "/run/secrets/rclone.conf";
                config = {
                  type = "b2";
                  hard_delete = true;
                };
                configFiles.key = "/run/secrets/b2-key";
                options.bwlimit = "20M";
              };
              passwordFile = "/run/secrets/rclone-pw";
              flags = [
                "-o rclone.connections=4"
                "--option=rclone.args='--transfers 8'"
              ];
            };

            d-sftp = {
              sftp = {
                host = "2001:db8::1";
                user = "backup";
                port = 2222;
                path = "/backups/host1";
                identityFile = "/run/secrets/id_ed25519";
                inherit knownHostsFile;
              };
              passwordFile = "/run/secrets/sftp-pw";
              flags = [ "-o sftp.connections=4" ];
            };

            e-custom = {
              uriFile = "/run/secrets/custom-uri";
              passwordFile = "/run/secrets/custom-pw";
              envFiles.REST_USER = "/run/secrets/rest-user";
              prunePolicy = null;
              checkPolicy = null;
              hooks = [
                {
                  # Keep one legacy conditions-based hook to cover backwards-compatible schema emission.
                  conditions = [ "CONDITION_ANY_ERROR" ];
                  actionDiscord.webhookUrl = "\${file:\${CREDENTIALS_DIRECTORY}/discord-hook}";
                }
              ];
            };
          };

          plans = {
            daily = {
              repo = "b-s3";
              paths = [
                "/var/lib"
                "/home"
              ];
              excludes = [ "*.tmp" ];
              backup_flags = [ "--one-file-system" ];
              schedule = {
                cron = "0 3 * * *";
                clock = "CLOCK_LOCAL";
              };
              retention.policyTimeBucketed = {
                hourly = 24;
                daily = 14;
                monthly = 6;
              };
              hooks = [
                {
                  triggers = [
                    {
                      scope = "SCOPE_TASK_BACKUP";
                      edges = [ "EDGE_EXIT" ];
                    }
                  ];
                  actionCommand.command = "echo done";
                }
              ];
            };

            docker-plan = {
              repo = "a-local";
              schedule = {
                maxFrequencyHours = 12;
                clock = "CLOCK_LAST_RUN_TIME";
              };
              retention.policyKeepLastN = 7;
              docker.containers = [
                {
                  containerName = "postgres";
                  autoSyncMounts = true;
                }
              ];
              hooks = [
                {
                  triggers = [ { scope = "SCOPE_TASK_BACKUP"; } ];
                  onError = "ON_ERROR_FATAL";
                  actionDockerLifecycle = {
                    mode = "MODE_STOP_AND_RESTART";
                    onlyRestoreAffected = true;
                  };
                }
              ];
            };
          };

          sync = {
            identityKeyFile = "/run/secrets/ed25519-seed";
            knownHosts = [
              {
                instanceId = "hub";
                keyId = "ed25519.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
                instanceUrl = "https://hub.example.com";
                permissions = [
                  {
                    type = "PERMISSION_READ_OPERATIONS";
                    scopes = [ "*" ];
                  }
                ];
              }
            ];
            authorizedClients = [
              {
                instanceId = "laptop";
                keyId = "ed25519.BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB";
                permissions = [
                  {
                    type = "PERMISSION_READ_CONFIG";
                    scopes = [ "repo:b-s3" ];
                  }
                ];
              }
            ];
          };
        };
      };
    }
  );

  negativeAssertionsOk =
    assertHasFailure "both-password-and-file" (
      evalNixOS {
        services.backrest = {
          enable = true;
          settings = {
            auth.disabled = true;
            repos.r = {
              local.path = "/var/backup";
              password = "plain";
              passwordFile = "/run/secrets/pw";
            };
          };
        };
      }
    )
    && assertHasFailure "multiple-backends" (
      evalNixOS {
        services.backrest = {
          enable = true;
          settings = {
            auth.disabled = true;
            repos.r = {
              local.path = "/var/backup";
              s3.bucket = "b";
              passwordFile = "/run/secrets/pw";
            };
          };
        };
      }
    )
    && assertHasFailure "invalid-firewall-listen-address" (
      evalNixOS {
        services.backrest = {
          enable = true;
          listenAddress = "127.0.0.1";
          openFirewall = true;
          settings.auth.disabled = true;
        };
      }
    )
    && assertHasFailure "rclone-normalized-duplicate-key" (
      evalNixOS {
        services.backrest = {
          enable = true;
          settings = {
            auth.disabled = true;
            repos.r = {
              rclone = {
                remote = "b2";
                config.hard_delete = true;
                configFiles."hard-delete" = "/run/secrets/hd";
              };
              passwordFile = "/run/secrets/pw";
            };
          };
        };
      }
    );

  customDataDirEval = assertAllPass "custom-datadir" (
    evalNixOS {
      services.backrest = {
        enable = true;
        dataDir = "/srv/my backups/100%backrest";
        validateConfig = false;
        settings.auth.disabled = true;
      };
    }
  );

  minimalJson = minimalEval.config.environment.etc."backrest/config.json".source;
  syncAutoJson = syncAutoIdentityEval.config.environment.etc."backrest/config.json".source;
  fullJson = fullEval.config.environment.etc."backrest/config.json".source;

  fullServicePath = fullEval.config.systemd.services.backrest.path;
  fullServiceCreds = fullEval.config.systemd.services.backrest.serviceConfig.LoadCredential;
  fullFirewallPorts = fullEval.config.networking.firewall.allowedTCPPorts;

  invalidEmptyAuthEval = evalNixOS {
    services.backrest = {
      enable = true;
      validateConfig = false;
      settings.repos.local = {
        local.path = "/var/backup";
        passwordFile = "/run/secrets/pw";
      };
    };
  };
  invalidUnknownRepoEval = evalNixOS {
    services.backrest = {
      enable = true;
      validateConfig = false;
      settings = {
        auth.disabled = true;
        plans.p = {
          repo = "does-not-exist";
          paths = [ "/home" ];
        };
      };
    };
  };
in
assert negativeAssertionsOk;
assert minimalEval.config.systemd.services.backrest.environment.BACKREST_EXTERNAL_CONFIG == "/etc/backrest/config.json";
assert minimalEval.config.systemd.services.backrest.reloadTriggers == [ minimalJson ];
assert minimalEval.config.systemd.services.backrest.serviceConfig.ExecReload == "${pkgs.coreutils}/bin/kill -HUP $MAINPID";
assert lib.elem pkgs.rclone fullServicePath;
assert lib.elem fullEval.config.programs.ssh.package fullServicePath;
assert fullFirewallPorts == [ 9899 ];
assert builtins.length fullServiceCreds >= 11;
assert lib.elem
  ''d "/srv/my backups/100%%backrest" 0700 backrest backrest -''
  customDataDirEval.config.systemd.tmpfiles.rules;
{
  nixos-module =
    pkgs.runCommand "backrest-nixos-module-check"
      {
        nativeBuildInputs = [
          pkgs.jq
          fullEval.config.services.backrest.package
        ];
      }
      ''
        # Note: building minimalJson, syncAutoJson, and fullJson already ran
        # `backrest --validate-config --external-config` at Nix build time.
        jq -e '
          .instance == "backrest-test" and
          (.repos | length) == 1 and
          .repos[0].id == "local" and
          .repos[0].uri == "/var/backup/repo" and
          .repos[0].autoInitialize == true and
          .repos[0].prunePolicy.schedule.cron == "0 0 1 * *" and
          .repos[0].prunePolicy.maxUnusedPercent == 10 and
          .repos[0].checkPolicy.structureOnly == true and
          (.repos[0].password | startswith("''${file:''${CREDENTIALS_DIRECTORY}/")) and
          .auth.users[0].name == "admin" and
          (.auth.users[0].passwordBcrypt | startswith("''${file:''${CREDENTIALS_DIRECTORY}/"))
        ' "${minimalJson}" > /dev/null

        # Sync without explicit identityKeyFile leaves identity omitted for auto-generation.
        jq -e '
          (.sync | has("identity") | not) and
          .sync.knownHosts[0].instanceId == "hub"
        ' "${syncAutoJson}" > /dev/null

        # Full multi-backend, freeform, hooks, and sync config checks.
        jq -e '
          .instance == "override-host" and
          (.repos | length) == 5 and
          (.repos[] | select(.id == "a-local") |
            .uri == "/srv/backups/local" and
            .prunePolicy.maxUnusedBytes == 104857600 and
            (.prunePolicy | has("maxUnusedPercent") | not) and
            .checkPolicy.readDataSubsetPercent == 5 and
            (.checkPolicy | has("structureOnly") | not)
          ) and
          (.repos[] | select(.id == "b-s3") |
            .uri == "s3:https://s3.us-west-004.backblazeb2.com/my-bucket/backrest/host1" and
            (.env | any(. == "AWS_DEFAULT_REGION=us-west-004")) and
            (.env | any(startswith("AWS_ACCESS_KEY_ID=''${file:''${CREDENTIALS_DIRECTORY}/"))) and
            (.env | any(startswith("AWS_SECRET_ACCESS_KEY=''${file:''${CREDENTIALS_DIRECTORY}/"))) and
            (.flags | index("-o s3.connections=8") != null) and
            (.flags | index("-o s3.bucket-lookup=path") != null)
          ) and
          (.repos[] | select(.id == "c-rclone") |
            .uri == "rclone:b2:backups/host1" and
            (.env | any(startswith("RCLONE_CONFIG=''${CREDENTIALS_DIRECTORY}/"))) and
            (.env | any(. == "RCLONE_CONFIG_B2_TYPE=b2")) and
            (.env | any(. == "RCLONE_CONFIG_B2_HARD_DELETE=true")) and
            (.env | any(startswith("RCLONE_CONFIG_B2_KEY=''${file:''${CREDENTIALS_DIRECTORY}/"))) and
            (.env | any(. == "RCLONE_BWLIMIT=20M")) and
            (.flags | index("--option=rclone.args=\u0027--transfers 8\u0027") != null)
          ) and
          (.repos[] | select(.id == "d-sftp") |
            .uri == "sftp://backup@[2001:db8::1]:2222//backups/host1" and
            (.flags | any(startswith("--option=sftp.args=\u0027-oBatchMode=yes -i ''${CREDENTIALS_DIRECTORY}/")))
          ) and
          (.repos[] | select(.id == "e-custom") |
            (.uri | startswith("''${file:''${CREDENTIALS_DIRECTORY}/")) and
            (.env | any(startswith("REST_USER=''${file:''${CREDENTIALS_DIRECTORY}/"))) and
            (has("prunePolicy") | not) and
            (has("checkPolicy") | not) and
            (.hooks[0].actionDiscord.webhookUrl == "''${file:''${CREDENTIALS_DIRECTORY}/discord-hook}")
          ) and
          (.plans[] | select(.id == "daily") |
            .backup_flags == ["--one-file-system"] and
            .hooks[0].triggers[0].scope == "SCOPE_TASK_BACKUP" and
            .hooks[0].triggers[0].edges == ["EDGE_EXIT"] and
            .hooks[0].actionCommand.command == "echo done"
          ) and
          (.plans[] | select(.id == "docker-plan") |
            .docker.containers[0].containerName == "postgres" and
            .docker.containers[0].autoSyncMounts == true and
            .hooks[0].triggers[0].scope == "SCOPE_TASK_BACKUP" and
            .hooks[0].actionDockerLifecycle.mode == "MODE_STOP_AND_RESTART"
          ) and
          (.sync.identity.ed25519priv | startswith("''${file:''${CREDENTIALS_DIRECTORY}/")) and
          .sync.knownHosts[0].instanceId == "hub" and
          .sync.authorizedClients[0].instanceId == "laptop"
        ' "${fullJson}" > /dev/null

        # Verify Backrest's built-in validator catches invalid configs directly.
        if backrest --validate-config --external-config "${invalidEmptyAuthEval.config.environment.etc."backrest/config.json".source}" 2>/dev/null; then
          echo "expected empty auth users to fail --validate-config"
          exit 1
        fi
        if backrest --validate-config --external-config "${invalidUnknownRepoEval.config.environment.etc."backrest/config.json".source}" 2>/dev/null; then
          echo "expected unknown plan repo to fail --validate-config"
          exit 1
        fi

        touch "$out"
      '';
}
