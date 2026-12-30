//go:build !unix

package main

import (
	"os"
	"os/exec"
)

func execCommand(subcommand string, args []string) error {
	cmd := exec.Command(subcommand, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		if exitError, ok := err.(*exec.ExitError); ok {
			os.Exit(exitError.ExitCode())
		}
		return err
	}
	return nil
}
