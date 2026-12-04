//go:build !windows
// +build !windows

package platformutil

import (
	"context"
	"os/exec"
)

// PowerEfficiencyLevel represents the desired CPU/power scheduling profile.
type PowerEfficiencyLevel int

const (
	PowerEfficiencyNormal PowerEfficiencyLevel = iota
	PowerEfficiencyEco
	PowerEfficiencyLowPower
)

// PowerState represents the current OS power and energy-saving status.
type PowerState struct {
	OnBattery   bool
	EnergySaver bool
}

// IsLowPower reports whether the system is currently in a low-power or energy-saving state.
func (p PowerState) IsLowPower() bool {
	return p.EnergySaver || p.OnBattery
}

// QueryPowerState returns the current system power state.
func QueryPowerState() PowerState {
	return PowerState{}
}

// InitPowerOptimization initializes platform-specific power and efficiency-core optimizations.
// On non-Windows platforms this is a no-op.
func InitPowerOptimization(ctx context.Context) {}

// ApplyEnvOptions applies platform-specific environment optimizations to a child command.
// On non-Windows platforms this is a no-op.
func ApplyEnvOptions(cmd *exec.Cmd) {}

// OnChildProcessStart applies power and efficiency-core optimizations to a newly started child process.
// On non-Windows platforms this is a no-op.
func OnChildProcessStart(pid int) {}

// OnChildProcessExit unregisters a child process from live power-state tracking.
// On non-Windows platforms this is a no-op.
func OnChildProcessExit(pid int) {}
