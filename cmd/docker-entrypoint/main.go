package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// dockerEnvVarDefaults are applied when a variable is unset/empty (or when
// BACKREST_PORT is polluted by a Kubernetes service-link URL such as
// tcp://...), keeping user-supplied Docker values and --bind-address intact.
var dockerEnvVarDefaults = map[string]string{
	"BACKREST_PORT":   "0.0.0.0:9898",
	"BACKREST_DATA":   "/data",
	"BACKREST_CONFIG": "/config/config.json",
	"XDG_CACHE_HOME":  "/cache",
	"TMPDIR":          "/tmp",
}

func applyDockerEnvDefaults(getenv func(string) string, setenv func(string, string) error, stderr io.Writer) error {
	keys := make([]string, 0, len(dockerEnvVarDefaults))
	for k := range dockerEnvVarDefaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var defaultedVariables []string
	for _, key := range keys {
		value := dockerEnvVarDefaults[key]
		cur := getenv(key)
		if key == "BACKREST_PORT" && strings.Contains(cur, "://") {
			fmt.Fprintf(
				stderr,
				"Warning: ignoring %s=%q because it contains a URL scheme (commonly caused by Kubernetes service-link collision for a Service named \"backrest\"); defaulting to %q (use --bind-address or set %s to a host:port or port to override)\n",
				key, cur, value, key,
			)
			cur = ""
		}
		if cur == "" {
			if err := setenv(key, value); err != nil {
				return fmt.Errorf("set %s: %w", key, err)
			}
			defaultedVariables = append(defaultedVariables, fmt.Sprintf("%s=%q", key, value))
		}
	}
	if len(defaultedVariables) > 0 {
		fmt.Fprintln(stderr, "Setting docker defaults for env variables:")
		for _, entry := range defaultedVariables {
			fmt.Fprintf(stderr, " - %s\n", entry)
		}
	}
	return nil
}

// fileEnvExcluded lists *_FILE variables that restic/rustic already read
// natively; they must not be rewritten into the base variable, which would
// make the tool see both a password and a password file.
var fileEnvExcluded = map[string]bool{
	"RESTIC_PASSWORD_FILE": true,
	"RUSTIC_PASSWORD_FILE": true,
}

// applyFileEnvVars implements the docker "_FILE" convention: for each
// VARIABLE_FILE=/path in environ, when VARIABLE is unset or empty it is set to
// the file's contents (with trailing CR/LF removed). An explicitly set VARIABLE
// takes precedence. A path that does not exist is skipped rather than treated
// as an error, so unrelated variables that happen to end in _FILE (for example
// SSL_CERT_FILE pointing at a path absent from the image) do not stop startup.
func applyFileEnvVars(environ []string, readFile func(string) (string, error), setenv func(string, string) error, getenv func(string) string) error {
	for _, kv := range environ {
		name, path, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasSuffix(name, "_FILE") || fileEnvExcluded[name] {
			continue
		}
		base := strings.TrimSuffix(name, "_FILE")
		if base == "" || path == "" || getenv(base) != "" {
			continue
		}
		value, err := readFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if err := setenv(base, strings.TrimRight(value, "\r\n")); err != nil {
			return fmt.Errorf("set %s: %w", base, err)
		}
	}
	return nil
}

func readFileContents(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func main() {
	// Order matters: *_FILE values are applied before the docker defaults so a
	// secret supplied via a file counts as "set" and is not overwritten by a default.
	if err := applyFileEnvVars(os.Environ(), readFileContents, os.Setenv, os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "Error applying *_FILE variables: %v\n", err)
		os.Exit(1)
	}
	if err := applyDockerEnvDefaults(os.Getenv, os.Setenv, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "Error applying docker defaults: %v\n", err)
		os.Exit(1)
	}
	if len(os.Args) < 2 {
		os.Stderr.WriteString("No command provided to run.\n")
		os.Exit(1)
	}
	subcommand := os.Args[1]
	args := os.Args[2:]
	os.Stderr.WriteString("Running command: " + subcommand + " " + fmt.Sprint(args) + "\n")

	cmd := exec.Command(subcommand, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	if err := cmd.Run(); err != nil {
		if exitError, ok := err.(*exec.ExitError); ok {
			os.Exit(exitError.ExitCode())
		}
		panic(err)
	}
}
