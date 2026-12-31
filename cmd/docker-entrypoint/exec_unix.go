//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func execCommand(subcommand string, args []string) error {
	bin, err := exec.LookPath(subcommand)
	if err != nil {
		return fmt.Errorf("look up %q: %w", subcommand, err)
	}
	argv := append([]string{subcommand}, args...)
	return syscall.Exec(bin, argv, os.Environ())
}
