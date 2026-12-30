package sftputil

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pkg/sftp"
	"go.uber.org/zap"
	"golang.org/x/crypto/ssh"
)

// HostConfig holds OpenSSH client configuration resolved for a host or alias.
type HostConfig struct {
	HostName            string
	Port                string
	HostKeyAlias        string
	UserKnownHostsFiles []string
}

func validateHost(host string) error {
	if host == "" {
		return errors.New("host is required")
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("invalid host %q: must not start with '-'", host)
	}
	if strings.IndexFunc(host, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) != -1 {
		return fmt.Errorf("invalid host %q: contains whitespace or control characters", host)
	}
	return nil
}

func validatePort(port string) error {
	if port == "" {
		return nil
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}

// ValidateHostPort validates an SFTP host/alias and optional port string.
func ValidateHostPort(host, port string) error {
	if err := validateHost(host); err != nil {
		return err
	}
	return validatePort(port)
}

func portOrDefault(port string) string {
	if port == "" {
		return "22"
	}
	return port
}

func stripBrackets(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

func formatKnownHostsTarget(host, port string) string {
	clean := stripBrackets(host)
	if port != "" && port != "22" {
		return fmt.Sprintf("[%s]:%s", clean, port)
	}
	return clean
}

// ResolveHostConfig resolves an SSH host or .ssh/config alias using read-only `ssh -G`.
// When port is empty, any Port configured in ssh config is preserved; otherwise port
// overrides it. If `ssh -G` is unavailable or fails, it falls back to the input host/port.
func ResolveHostConfig(ctx context.Context, host, port string) (HostConfig, error) {
	if err := ValidateHostPort(host, port); err != nil {
		return HostConfig{}, err
	}

	cleanHost := stripBrackets(host)
	fallback := HostConfig{
		HostName: cleanHost,
		Port:     portOrDefault(port),
	}

	home, _ := os.UserHomeDir()
	args := []string{"-G"}
	if home != "" {
		if curUser, err := user.Current(); err != nil || curUser.HomeDir != home {
			userCfg := filepath.Join(home, ".ssh", "config")
			if info, err := os.Stat(userCfg); err == nil && !info.IsDir() {
				args = append(args, "-F", userCfg)
			} else if runtime.GOOS != "windows" {
				args = append(args, "-F", "/dev/null")
			}
		}
	}
	if port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, "--", cleanHost)

	resolveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(resolveCtx, "ssh", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		zap.S().Debugf("ssh -G %q failed (%v, stderr: %q), falling back to raw host", cleanHost, err, strings.TrimSpace(stderr.String()))
		return fallback, nil
	}

	return parseSSHConfigGOutput(stdout.String(), cleanHost, port, home), nil
}

func parseSSHConfigGOutput(output, fallbackHost, overridePort, homeDir string) HostConfig {
	cfg := HostConfig{
		HostName: fallbackHost,
		Port:     portOrDefault(overridePort),
	}

	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch strings.ToLower(key) {
		case "hostname":
			if val != "" && !strings.EqualFold(val, "none") {
				cfg.HostName = stripBrackets(val)
			}
		case "port":
			if val != "" && overridePort == "" {
				if err := validatePort(val); err == nil {
					cfg.Port = val
				}
			}
		case "hostkeyalias":
			if val != "" && !strings.EqualFold(val, "none") {
				cfg.HostKeyAlias = stripBrackets(val)
			}
		case "userknownhostsfile":
			if val == "" || strings.EqualFold(val, "none") {
				continue
			}
			// ssh -G prints unquoted space-separated paths, though a single
			// UserKnownHostsFile entry may itself contain spaces. Check if the
			// full string refers to an existing file before splitting on spaces.
			expandedWhole := expandLeadingTilde(val, homeDir)
			if info, err := os.Stat(expandedWhole); err == nil && !info.IsDir() {
				cfg.UserKnownHostsFiles = append(cfg.UserKnownHostsFiles, expandedWhole)
			} else {
				for _, f := range strings.Fields(val) {
					cfg.UserKnownHostsFiles = append(cfg.UserKnownHostsFiles, expandLeadingTilde(f, homeDir))
				}
			}
		}
	}
	return cfg
}

func expandLeadingTilde(p, homeDir string) string {
	if homeDir == "" {
		return p
	}
	if p == "~" {
		return homeDir
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(homeDir, p[2:])
	}
	return p
}

func extractKeyLines(raw []byte) []string {
	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

func findHostKeysInFile(ctx context.Context, filePath string, specs []string) []string {
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		return nil
	}
	for _, spec := range specs {
		if spec == "" {
			continue
		}
		cmd := exec.CommandContext(ctx, "ssh-keygen", "-F", spec, "-f", filePath)
		var stdout bytes.Buffer
		cmd.Stdout = &stdout
		if cmd.Run() == nil {
			if lines := extractKeyLines(stdout.Bytes()); len(lines) > 0 {
				return lines
			}
		}
	}
	return nil
}

func appendKnownHostsLines(knownHostsPath string, lines []string) error {
	f, err := os.OpenFile(knownHostsPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("failed to open known_hosts file: %w", err)
	}
	defer f.Close()

	payload := strings.Join(lines, "\n") + "\n"
	if _, err := f.WriteString(payload); err != nil {
		return fmt.Errorf("failed to write to known_hosts file: %w", err)
	}
	return nil
}

// AddHostKey adds the SFTP host key to the known_hosts file in sshDir.
func AddHostKey(host, port string, sshDir string) error {
	return AddHostKeyContext(context.Background(), host, port, sshDir)
}

// AddHostKeyContext resolves SSH config for host (including .ssh/config aliases
// and ports), checks existing known_hosts files (copying matching keys into
// sshDir/known_hosts), and falls back to ssh-keyscan if the key is not yet known.
func AddHostKeyContext(ctx context.Context, host, port string, sshDir string) error {
	cfg, err := ResolveHostConfig(ctx, host, port)
	if err != nil {
		return err
	}

	knownHostsPath := filepath.Join(sshDir, "known_hosts")
	if err := os.MkdirAll(filepath.Dir(knownHostsPath), 0700); err != nil {
		return fmt.Errorf("failed to create ssh dir: %w", err)
	}

	lookupHost := cfg.HostName
	if cfg.HostKeyAlias != "" {
		lookupHost = cfg.HostKeyAlias
	}
	primarySpec := formatKnownHostsTarget(lookupHost, cfg.Port)

	// Check sshDir/known_hosts first (including raw host spec if already recorded).
	localSpecs := []string{primarySpec}
	if rawSpec := formatKnownHostsTarget(host, cfg.Port); !slices.Contains(localSpecs, rawSpec) {
		localSpecs = append(localSpecs, rawSpec)
	}
	if lines := findHostKeysInFile(ctx, knownHostsPath, localSpecs); len(lines) > 0 {
		zap.S().Debugf("SFTP host %s already in %s", primarySpec, knownHostsPath)
		return nil
	}

	// Check UserKnownHostsFile entries from ssh config and standard ~/.ssh/known_hosts*.
	// If found, copy the matching lines into sshDir/known_hosts so passing
	// -oUserKnownHostsFile=<sshDir>/known_hosts works self-contained.
	home, _ := os.UserHomeDir()
	candidateFiles := slices.Clone(cfg.UserKnownHostsFiles)
	if home != "" {
		for _, name := range []string{"known_hosts", "known_hosts2"} {
			p := filepath.Join(home, ".ssh", name)
			if !slices.Contains(candidateFiles, p) {
				candidateFiles = append(candidateFiles, p)
			}
		}
	}
	for _, khFile := range candidateFiles {
		if khFile == knownHostsPath {
			continue
		}
		if lines := findHostKeysInFile(ctx, khFile, []string{primarySpec}); len(lines) > 0 {
			if err := appendKnownHostsLines(knownHostsPath, lines); err != nil {
				return err
			}
			zap.S().Infof("Copied SFTP host %s key from %s to %s", primarySpec, khFile, knownHostsPath)
			return nil
		}
	}

	// Key not found in any known_hosts file; scan the resolved HostName:Port.
	if err := validateHost(cfg.HostName); err != nil {
		return err
	}

	useAliasRewrite := cfg.HostKeyAlias != "" && cfg.HostKeyAlias != cfg.HostName
	keyscanArgs := make([]string, 0, 6)
	if !useAliasRewrite {
		keyscanArgs = append(keyscanArgs, "-H")
	}
	keyscanArgs = append(keyscanArgs, "-T", "10")
	if cfg.Port != "" {
		keyscanArgs = append(keyscanArgs, "-p", cfg.Port)
	}
	keyscanArgs = append(keyscanArgs, cfg.HostName)

	scanCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	keyscanCmd := exec.CommandContext(scanCtx, "ssh-keyscan", keyscanArgs...)
	var stdout, stderr bytes.Buffer
	keyscanCmd.Stdout = &stdout
	keyscanCmd.Stderr = &stderr
	if err := keyscanCmd.Run(); err != nil {
		return fmt.Errorf("ssh-keyscan for host %s failed: %w (stderr: %q)", cfg.HostName, err, strings.TrimSpace(stderr.String()))
	}

	keyLines := extractKeyLines(stdout.Bytes())
	if len(keyLines) == 0 {
		return fmt.Errorf("ssh-keyscan for host %s returned no keys (stderr: %q)", cfg.HostName, strings.TrimSpace(stderr.String()))
	}

	if useAliasRewrite {
		for i, line := range keyLines {
			if _, rest, ok := strings.Cut(line, " "); ok {
				keyLines[i] = primarySpec + " " + rest
			}
		}
	}

	if err := appendKnownHostsLines(knownHostsPath, keyLines); err != nil {
		return err
	}

	zap.S().Infof("Added SFTP host %s to known_hosts file at %s", primarySpec, knownHostsPath)
	return nil
}

var unsafeHostCharRe = regexp.MustCompile(`[^a-zA-Z0-9.-]`)

// GenerateKey generates an Ed25519 key pair and saves it to the specified directory.
// Returns the private key in OpenSSH PEM format, public key in SSH format, and the full path to the private key file.
func GenerateKey(host string, sshDir string) ([]byte, []byte, string, error) {
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		return nil, nil, "", fmt.Errorf("failed to create ssh dir: %w", err)
	}
	sanitizedHost := unsafeHostCharRe.ReplaceAllString(host, "_")

	keyPath := filepath.Join(sshDir, "id_ed25519_"+sanitizedHost)
	if privPEM, err := os.ReadFile(keyPath); err == nil {
		pubBytes, err := os.ReadFile(keyPath + ".pub")
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, nil, "", fmt.Errorf("failed to read public key: %w", err)
			}
			signer, parseErr := ssh.ParsePrivateKey(privPEM)
			if parseErr != nil {
				return nil, nil, "", fmt.Errorf("failed to derive public key from existing private key: %w", parseErr)
			}
			pubBytes = ssh.MarshalAuthorizedKey(signer.PublicKey())
			if writeErr := os.WriteFile(keyPath+".pub", pubBytes, 0644); writeErr != nil {
				zap.S().Warnf("failed to write derived public key: %v", writeErr)
			}
		}
		return privPEM, pubBytes, keyPath, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, "", fmt.Errorf("failed to read private key: %w", err)
	}

	zap.S().Debugf("Generating ED25519 key for host %s", host)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to generate key: %w", err)
	}

	// Marshal private key to OpenSSH PEM format.
	privBlock, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to marshal private key: %w", err)
	}
	privPEM := pem.EncodeToMemory(privBlock)

	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to create public key: %w", err)
	}
	pubBytes := ssh.MarshalAuthorizedKey(sshPub)

	if err := os.WriteFile(keyPath, privPEM, 0600); err != nil {
		return nil, nil, "", fmt.Errorf("failed to write private key: %w", err)
	}
	if err := os.WriteFile(keyPath+".pub", pubBytes, 0644); err != nil {
		zap.S().Warnf("failed to write public key: %v", err)
	}

	return privPEM, pubBytes, keyPath, nil
}

// InstallKey connects to the SFTP server using a password and appends the public key to authorized_keys.
func InstallKey(host, port, user, password string, pubBytes []byte) error {
	sshConfig := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{
			ssh.Password(password),
		},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // Verification assumed done via AddHostKey
		Timeout:         10 * time.Second,
	}

	conn, err := ssh.Dial("tcp", net.JoinHostPort(host, port), sshConfig)
	if err != nil {
		return fmt.Errorf("failed to connect with password: %w", err)
	}
	defer conn.Close()

	sftpClient, err := sftp.NewClient(conn)
	if err != nil {
		return fmt.Errorf("failed to create sftp client: %w", err)
	}
	defer sftpClient.Close()

	// Ensure .ssh directory exists
	if _, err := sftpClient.Stat(".ssh"); errors.Is(err, os.ErrNotExist) {
		if err := sftpClient.Mkdir(".ssh"); err != nil {
			return fmt.Errorf("failed to create .ssh directory: %w", err)
		}
		if err := sftpClient.Chmod(".ssh", 0700); err != nil {
			zap.S().Warnf("failed to chmod .ssh: %v", err)
		}
	}

	f, err := sftpClient.OpenFile(".ssh/authorized_keys", os.O_APPEND|os.O_CREATE|os.O_WRONLY)
	if err != nil {
		return fmt.Errorf("failed to open authorized_keys: %w", err)
	}
	defer f.Close()

	if err := f.Chmod(0600); err != nil {
		zap.S().Warnf("failed to chmod authorized_keys: %v", err)
	}

	if _, err := f.Write([]byte("\n")); err != nil {
		return fmt.Errorf("write error: %w", err)
	}
	if _, err := f.Write(pubBytes); err != nil {
		return fmt.Errorf("write error: %w", err)
	}
	if _, err := f.Write([]byte("\n")); err != nil {
		return fmt.Errorf("write error: %w", err)
	}

	return nil
}

// VerifyConnection attempts to connect using the provided private key.
func VerifyConnection(host, port, user string, privPEM []byte) error {
	signer, err := ssh.ParsePrivateKey(privPEM)
	if err != nil {
		return fmt.Errorf("failed to parse private key: %w", err)
	}

	clientConfig := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{
			ssh.PublicKeys(signer),
		},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	}

	conn, err := ssh.Dial("tcp", net.JoinHostPort(host, port), clientConfig)
	if err != nil {
		return fmt.Errorf("verification connection failed: %w", err)
	}
	defer conn.Close()

	return nil
}
