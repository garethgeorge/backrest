package sftputil

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGenerateKey_ReuseAndSanitization(t *testing.T) {
	// Create a temporary directory for SSH keys
	tempDir, err := os.MkdirTemp("", "sftp_test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	host := "example.com"

	// First call: should generate new keys
	priv1, pub1, path1, err := GenerateKey(host, tempDir)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	if priv1 == nil || pub1 == nil {
		t.Fatal("GenerateKey returned nil keys")
	}

	// Verify file existence
	expectedFilename := "id_ed25519_example.com"
	if filepath.Base(path1) != expectedFilename {
		t.Errorf("expected filename %s, got %s", expectedFilename, filepath.Base(path1))
	}
	if _, err := os.Stat(path1); os.IsNotExist(err) {
		t.Errorf("private key file does not exist at %s", path1)
	}
	if _, err := os.Stat(path1 + ".pub"); os.IsNotExist(err) {
		t.Errorf("public key file does not exist at %s.pub", path1)
	}

	// Second call: should reuse existing keys
	priv2, pub2, path2, err := GenerateKey(host, tempDir)
	if err != nil {
		t.Fatalf("GenerateKey (2nd call) failed: %v", err)
	}

	// Verify keys are identical
	if !bytes.Equal(priv1, priv2) {
		t.Error("GenerateKey did not reuse the private key")
	}
	if !bytes.Equal(pub1, pub2) {
		t.Error("GenerateKey did not reuse the public key")
	}
	if path1 != path2 {
		t.Errorf("GenerateKey returned different paths: %s vs %s", path1, path2)
	}

	// Removing .pub must not break reuse: GenerateKey should derive and rewrite .pub.
	if err := os.Remove(path1 + ".pub"); err != nil {
		t.Fatalf("remove .pub: %v", err)
	}
	priv3, pub3, path3, err := GenerateKey(host, tempDir)
	if err != nil {
		t.Fatalf("GenerateKey (missing .pub) failed: %v", err)
	}
	if !bytes.Equal(priv1, priv3) || !bytes.Equal(pub1, pub3) || path1 != path3 {
		t.Errorf("GenerateKey did not derive matching keypair from existing private key")
	}
	if _, err := os.Stat(path1 + ".pub"); err != nil {
		t.Errorf("expected derived .pub file to be recreated: %v", err)
	}
}

func TestGenerateKey_Sanitization(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "sftp_retry_test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// Host with special characters
	unsafeHost := "bad/host:name!@#"
	_, _, keyPath, err := GenerateKey(unsafeHost, tempDir)
	if err != nil {
		t.Fatalf("GenerateKey failed for unsafe host: %v", err)
	}

	// Expected sanitization: bad_host_name___
	// characters allowed: a-z, A-Z, 0-9, ., -
	// '/' -> '_'
	// ':' -> '_'
	// '!' -> '_'
	// '@' -> '_'
	// '#' -> '_'
	expectedFilename := "id_ed25519_bad_host_name___"
	if filepath.Base(keyPath) != expectedFilename {
		t.Errorf("Sanitization failed. Expected %s, got %s", expectedFilename, filepath.Base(keyPath))
	}
}

func TestParseSSHConfigGOutput(t *testing.T) {
	homeDir := "/home/alice"
	tmpDir := t.TempDir()
	spacedKnownHosts := filepath.Join(tmpDir, "my known_hosts")
	if err := os.WriteFile(spacedKnownHosts, []byte{}, 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("resolves alias hostname port hostkeyalias and userknownhostsfile", func(t *testing.T) {
		out := strings.Join([]string{
			"user u123456",
			"hostname u123456.your-storagebox.de",
			"port 23",
			"hostkeyalias storagebox-key",
			"userknownhostsfile ~/.ssh/known_hosts /etc/ssh/known_hosts2",
		}, "\n")

		cfg := parseSSHConfigGOutput(out, "storagebox", "", homeDir)
		if cfg.HostName != "u123456.your-storagebox.de" {
			t.Errorf("HostName = %q, want u123456.your-storagebox.de", cfg.HostName)
		}
		if cfg.Port != "23" {
			t.Errorf("Port = %q, want 23", cfg.Port)
		}
		if cfg.HostKeyAlias != "storagebox-key" {
			t.Errorf("HostKeyAlias = %q, want storagebox-key", cfg.HostKeyAlias)
		}
		wantFiles := []string{filepath.Join(homeDir, ".ssh", "known_hosts"), "/etc/ssh/known_hosts2"}
		if len(cfg.UserKnownHostsFiles) != len(wantFiles) {
			t.Fatalf("UserKnownHostsFiles = %v, want %v", cfg.UserKnownHostsFiles, wantFiles)
		}
		for i := range wantFiles {
			if cfg.UserKnownHostsFiles[i] != wantFiles[i] {
				t.Errorf("UserKnownHostsFiles[%d] = %q, want %q", i, cfg.UserKnownHostsFiles[i], wantFiles[i])
			}
		}
	})

	t.Run("explicit port override takes precedence over ssh config port", func(t *testing.T) {
		out := "hostname 192.0.2.10\nport 23\nhostkeyalias none\n"
		cfg := parseSSHConfigGOutput(out, "alias", "2222", homeDir)
		if cfg.Port != "2222" {
			t.Errorf("Port = %q, want 2222", cfg.Port)
		}
		if cfg.HostKeyAlias != "" {
			t.Errorf("HostKeyAlias = %q, want empty for 'none'", cfg.HostKeyAlias)
		}
	})

	t.Run("preserves existing userknownhostsfile path containing spaces", func(t *testing.T) {
		out := "hostname example.com\nport 22\nuserknownhostsfile " + spacedKnownHosts + "\n"
		cfg := parseSSHConfigGOutput(out, "example.com", "", homeDir)
		if len(cfg.UserKnownHostsFiles) != 1 || cfg.UserKnownHostsFiles[0] != spacedKnownHosts {
			t.Errorf("UserKnownHostsFiles = %v, want [%q]", cfg.UserKnownHostsFiles, spacedKnownHosts)
		}
	})
}

func TestAddHostKey_Validation(t *testing.T) {
	sshDir := t.TempDir()
	cases := []struct {
		name string
		host string
		port string
	}{
		{name: "empty host", host: "", port: "22"},
		{name: "leading dash", host: "-oProxyCommand=id", port: "22"},
		{name: "whitespace in host", host: "host name", port: "22"},
		{name: "invalid port zero", host: "example.com", port: "0"},
		{name: "invalid port alpha", host: "example.com", port: "abc"},
		{name: "invalid port negative", host: "example.com", port: "-1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AddHostKeyContext(context.Background(), tc.host, tc.port, sshDir); err == nil {
				t.Fatalf("expected validation error for host=%q port=%q, got nil", tc.host, tc.port)
			}
		})
	}
}

func TestValidateHostPort(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		port    string
		wantErr bool
	}{
		{name: "valid host and empty port", host: "example.com", port: ""},
		{name: "valid host and port", host: "storagebox", port: "23"},
		{name: "valid ipv6 bracketed", host: "[::1]", port: "2222"},
		{name: "empty host", host: "", port: "22", wantErr: true},
		{name: "leading dash host", host: "-oProxyCommand=id", port: "22", wantErr: true},
		{name: "whitespace in host", host: "bad host", port: "22", wantErr: true},
		{name: "control char in host", host: "bad\nhost", port: "22", wantErr: true},
		{name: "port zero", host: "example.com", port: "0", wantErr: true},
		{name: "port too high", host: "example.com", port: "65536", wantErr: true},
		{name: "port negative", host: "example.com", port: "-1", wantErr: true},
		{name: "port non-numeric", host: "example.com", port: "ssh", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateHostPort(tc.host, tc.port)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateHostPort(%q, %q) err = %v, wantErr = %v", tc.host, tc.port, err, tc.wantErr)
			}
		})
	}
}

func findExecutable(name string) (string, bool) {
	if p, err := exec.LookPath(name); err == nil {
		return p, true
	}
	for _, dir := range []string{"/etc/current-system-sw/bin", "/run/current-system/sw/bin", "/usr/sbin", "/sbin", "/usr/local/sbin"} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, true
		}
	}
	return "", false
}

type testSSHServer struct {
	port          string
	hostKeyPub    []byte
	clientKeyPath string
	root          string
	cmd           *exec.Cmd
}

func startTestSFTPOnlySSHD(t *testing.T) *testSSHServer {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("OpenSSH daemon integration test requires Unix")
	}
	sshdBin, ok := findExecutable("sshd")
	if !ok {
		t.Skip("sshd not installed")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen not installed")
	}
	if _, err := exec.LookPath("ssh-keyscan"); err != nil {
		t.Skip("ssh-keyscan not installed")
	}

	root := t.TempDir()
	hostKeyPath := filepath.Join(root, "host_key")
	clientKeyPath := filepath.Join(root, "client_key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", hostKeyPath).CombinedOutput(); err != nil {
		t.Fatalf("generate host key: %v (%s)", err, string(out))
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", clientKeyPath).CombinedOutput(); err != nil {
		t.Fatalf("generate client key: %v (%s)", err, string(out))
	}
	hostPub, err := os.ReadFile(hostKeyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	clientPub, err := os.ReadFile(clientKeyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	authKeys := filepath.Join(root, "authorized_keys")
	if err := os.WriteFile(authKeys, clientPub, 0600); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprintf("%d", ln.Addr().(*net.TCPAddr).Port)
	ln.Close()

	sshdCfg := filepath.Join(root, "sshd_config")
	cfgContent := strings.Join([]string{
		"Port " + port,
		"ListenAddress 127.0.0.1",
		"HostKey " + hostKeyPath,
		"PidFile none",
		"PubkeyAuthentication yes",
		"PasswordAuthentication no",
		"KbdInteractiveAuthentication no",
		"UsePAM no",
		"StrictModes no",
		"AuthorizedKeysFile " + authKeys,
		"Subsystem sftp internal-sftp",
		"ForceCommand internal-sftp",
	}, "\n") + "\n"
	if err := os.WriteFile(sshdCfg, []byte(cfgContent), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(sshdBin, "-D", "-e", "-f", sshdCfg)
	var logBuf bytes.Buffer
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sshd: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return &testSSHServer{
				port:          port,
				hostKeyPub:    bytes.TrimSpace(hostPub),
				clientKeyPath: clientKeyPath,
				root:          root,
				cmd:           cmd,
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("sshd failed to listen on port %s:\n%s", port, logBuf.String())
	return nil
}

func TestAddHostKey_SSHConfigAliasAndExistingKnownHosts(t *testing.T) {
	srv := startTestSFTPOnlySSHD(t)

	fakeHome := t.TempDir()
	dotSSH := filepath.Join(fakeHome, ".ssh")
	if err := os.MkdirAll(dotSSH, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)

	// Configure a host alias in $HOME/.ssh/config pointing to 127.0.0.1 on the
	// non-default sshd port (mimicking e.g. Hetzner Storage Box Host alias on Port 23).
	sshCfgPath := filepath.Join(dotSSH, "config")
	sshCfg := fmt.Sprintf("Host storagebox\n    HostName 127.0.0.1\n    Port %s\n    IdentityFile %s\n", srv.port, srv.clientKeyPath)
	if err := os.WriteFile(sshCfgPath, []byte(sshCfg), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("resolves alias and port from ssh config and scans key", func(t *testing.T) {
		sshDir := filepath.Join(t.TempDir(), ".backrest-ssh")
		if err := AddHostKeyContext(context.Background(), "storagebox", "", sshDir); err != nil {
			t.Fatalf("AddHostKeyContext() error = %v", err)
		}

		khPath := filepath.Join(sshDir, "known_hosts")
		spec := fmt.Sprintf("[127.0.0.1]:%s", srv.port)
		if out, err := exec.Command("ssh-keygen", "-F", spec, "-f", khPath).CombinedOutput(); err != nil {
			t.Fatalf("expected host key for %s in %s: %v (%s)", spec, khPath, err, string(out))
		}

		// Calling AddHostKeyContext again should be idempotent.
		before, err := os.ReadFile(khPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := AddHostKeyContext(context.Background(), "storagebox", "", sshDir); err != nil {
			t.Fatalf("second AddHostKeyContext() error = %v", err)
		}
		after, err := os.ReadFile(khPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("second AddHostKeyContext modified known_hosts")
		}
	})

	t.Run("copies hashed entry from default known_hosts when already trusted", func(t *testing.T) {
		defaultKH := filepath.Join(dotSSH, "known_hosts")
		entry := fmt.Sprintf("[127.0.0.1]:%s %s\n", srv.port, string(srv.hostKeyPub))
		if err := os.WriteFile(defaultKH, []byte(entry), 0600); err != nil {
			t.Fatal(err)
		}
		// Hash default known_hosts to match OpenSSH's HashKnownHosts=yes format.
		if out, err := exec.Command("ssh-keygen", "-H", "-f", defaultKH).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen -H failed: %v (%s)", err, string(out))
		}
		_ = os.Remove(defaultKH + ".old")

		// Point alias at an unreachable port in ssh_config, or test copy by
		// verifying the copied hashed entry is present in sshDir/known_hosts.
		sshDir := filepath.Join(t.TempDir(), ".backrest-ssh")
		if err := AddHostKeyContext(context.Background(), "storagebox", "", sshDir); err != nil {
			t.Fatalf("AddHostKeyContext() error = %v", err)
		}

		khPath := filepath.Join(sshDir, "known_hosts")
		spec := fmt.Sprintf("[127.0.0.1]:%s", srv.port)
		out, err := exec.Command("ssh-keygen", "-F", spec, "-f", khPath).CombinedOutput()
		if err != nil {
			t.Fatalf("expected copied host key in %s: %v (%s)", khPath, err, string(out))
		}
		if !strings.Contains(string(out), "|1|") {
			t.Errorf("expected hashed key copied from %s, got %q", defaultKH, string(out))
		}
	})

	t.Run("copies known_hosts entry offline without calling ssh-keyscan", func(t *testing.T) {
		offlineHome := t.TempDir()
		offlineSSH := filepath.Join(offlineHome, ".ssh")
		if err := os.MkdirAll(offlineSSH, 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", offlineHome)

		// Port 1 is unreachable; if ssh-keyscan were invoked this would fail.
		cfg := "Host offline-alias\n    HostName 127.0.0.1\n    Port 1\n"
		if err := os.WriteFile(filepath.Join(offlineSSH, "config"), []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
		entry := fmt.Sprintf("[127.0.0.1]:1 %s\n", string(srv.hostKeyPub))
		if err := os.WriteFile(filepath.Join(offlineSSH, "known_hosts"), []byte(entry), 0600); err != nil {
			t.Fatal(err)
		}

		sshDir := filepath.Join(t.TempDir(), ".backrest-ssh")
		if err := AddHostKeyContext(context.Background(), "offline-alias", "", sshDir); err != nil {
			t.Fatalf("AddHostKeyContext() error = %v", err)
		}
		khPath := filepath.Join(sshDir, "known_hosts")
		if out, err := exec.Command("ssh-keygen", "-F", "[127.0.0.1]:1", "-f", khPath).CombinedOutput(); err != nil {
			t.Fatalf("expected copied host key for [127.0.0.1]:1 in %s: %v (%s)", khPath, err, string(out))
		}
	})
}
