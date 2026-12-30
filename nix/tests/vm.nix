{
  pkgs,
  backrestModule,
}:
pkgs.testers.runNixOSTest {
  name = "backrest";

  nodes.machine =
    { pkgs, ... }:
    {
      imports = [ backrestModule ];

      systemd.tmpfiles.rules = [
        "d /run/secrets 0700 root root -"
        "d /var/lib/backrest-repo 0700 backrest backrest -"
        "d /var/lib/sample-data 0755 backrest backrest -"
        "f /var/lib/sample-data/hello.txt 0644 backrest backrest - hello-backrest"
      ];

      systemd.services.backrest-test-secrets = {
        description = "Provision test secrets for Backrest VM test";
        before = [ "backrest.service" ];
        requiredBy = [ "backrest.service" ];
        serviceConfig = {
          Type = "oneshot";
          RemainAfterExit = true;
        };
        script = ''
          install -d -m 0700 /run/secrets
          printf 'test-repo-password\n' > /run/secrets/repo-password
          chmod 0600 /run/secrets/repo-password
          # Standard bcrypt test hash
          printf '$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy\n' > /run/secrets/admin-bcrypt
          chmod 0600 /run/secrets/admin-bcrypt
        '';
      };

      services.backrest = {
        enable = true;
        listenAddress = "127.0.0.1:9898";
        settings = {
          instance = "vm-test";
          auth.users.admin.passwordBcryptFile = "/run/secrets/admin-bcrypt";
          repos.local = {
            local.path = "/var/lib/backrest-repo";
            passwordFile = "/run/secrets/repo-password";
          };
          plans.sample = {
            repo = "local";
            paths = [ "/var/lib/sample-data" ];
            schedule = {
              cron = "0 3 * * *";
              clock = "CLOCK_LOCAL";
            };
          };
        };
      };
    };

  testScript = ''
    machine.wait_for_unit("backrest.service")
    machine.wait_for_open_port(9898)

    # /readyz is unauthenticated and confirms oplog is queryable
    ready = machine.succeed("curl -fsS http://127.0.0.1:9898/readyz")
    assert "READY" in ready, f"unexpected /readyz response: {ready}"

    # WebUI root is served
    machine.succeed("curl -fsS http://127.0.0.1:9898/ | grep -qi backrest")

    # External config mode initializes the local restic repo using the LoadCredential password
    machine.wait_until_succeeds("test -f /var/lib/backrest-repo/config")

    # Local overlay state file must exist and must not contain plaintext secrets
    machine.succeed("test -f /var/lib/backrest/config.json")
    machine.fail("grep -q 'test-repo-password' /var/lib/backrest/config.json")

    # SIGHUP reload keeps the same MainPID alive and healthy
    pid_before = machine.succeed("systemctl show -p MainPID --value backrest.service").strip()
    machine.succeed("systemctl reload backrest.service")
    ready_after = machine.succeed("curl -fsS http://127.0.0.1:9898/readyz")
    assert "READY" in ready_after, f"unexpected /readyz after reload: {ready_after}"
    pid_after = machine.succeed("systemctl show -p MainPID --value backrest.service").strip()
    assert pid_before == pid_after, f"expected SIGHUP reload to keep PID {pid_before}, got {pid_after}"
  '';
}
