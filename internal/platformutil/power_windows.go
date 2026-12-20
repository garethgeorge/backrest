//go:build windows
// +build windows

package platformutil

import (
	"context"
	"encoding/binary"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"go.uber.org/zap"
	"golang.org/x/sys/windows"
)

// PowerEfficiencyLevel represents the desired CPU/power scheduling profile.
type PowerEfficiencyLevel int

const (
	PowerEfficiencyNormal PowerEfficiencyLevel = iota
	// PowerEfficiencyEco enables Windows 11 EcoQoS and prefers hybrid efficiency cores
	// (AMD Zen 5c / Zen 4c compact cores, Intel E-cores / LP E-cores).
	PowerEfficiencyEco
	// PowerEfficiencyLowPower applies full Windows 11 Efficiency Mode (EcoQoS +
	// IDLE_PRIORITY_CLASS + timer-resolution throttling + efficiency CPU sets)
	// when Windows 11 Energy Saver / Battery Saver or low-power mode is active.
	PowerEfficiencyLowPower
)

// EffectivePowerMode mirrors Windows 10/11 EFFECTIVE_POWER_MODE values.
type EffectivePowerMode uint32

const (
	EffectivePowerModeBatterySaver    EffectivePowerMode = 0
	EffectivePowerModeBetterBattery   EffectivePowerMode = 1
	EffectivePowerModeBalanced        EffectivePowerMode = 2
	EffectivePowerModeHighPerformance EffectivePowerMode = 3
	EffectivePowerModeMaxPerformance  EffectivePowerMode = 4
	EffectivePowerModeGameMode        EffectivePowerMode = 5
	EffectivePowerModeMixedReality    EffectivePowerMode = 6
	EffectivePowerModeUnknown         EffectivePowerMode = 0xFFFFFFFF
)

func (m EffectivePowerMode) String() string {
	switch m {
	case EffectivePowerModeBatterySaver:
		return "BatterySaver"
	case EffectivePowerModeBetterBattery:
		return "BetterBattery"
	case EffectivePowerModeBalanced:
		return "Balanced"
	case EffectivePowerModeHighPerformance:
		return "HighPerformance"
	case EffectivePowerModeMaxPerformance:
		return "MaxPerformance"
	case EffectivePowerModeGameMode:
		return "GameMode"
	case EffectivePowerModeMixedReality:
		return "MixedReality"
	default:
		return "Unknown"
	}
}

// PowerState represents the current Windows power and energy-saving status.
type PowerState struct {
	OnBattery          bool
	EnergySaver        bool
	EffectivePowerMode EffectivePowerMode
}

// IsLowPower reports whether Windows is currently in a low-power or energy-saving state
// (Windows 11 Energy Saver / Battery Saver, Better Battery mode, or running on battery).
func (p PowerState) IsLowPower() bool {
	if p.EnergySaver || p.OnBattery {
		return true
	}
	return p.EffectivePowerMode == EffectivePowerModeBatterySaver ||
		p.EffectivePowerMode == EffectivePowerModeBetterBattery
}

// DesiredEfficiencyLevel returns the recommended scheduling profile for the current power state.
func (p PowerState) DesiredEfficiencyLevel() PowerEfficiencyLevel {
	if p.IsLowPower() {
		return PowerEfficiencyLowPower
	}
	return PowerEfficiencyEco
}

const (
	processPowerThrottlingClass                 = 4
	processPowerThrottlingCurrentVersion        = 1
	processPowerThrottlingExecutionSpeed        = 0x1
	processPowerThrottlingIgnoreTimerResolution = 0x4
	idlePriorityClass                           = 0x00000040
	belowNormalPriorityClass                    = 0x00004000
	normalPriorityClass                         = 0x00000020
	effectivePowerModeV1                        = 1
	effectivePowerModeV2                        = 2
	deviceNotifyCallback                        = 2
	cpuSetInformationType                       = 0
	processSetLimitedInformationAccess          = 0x2000
)

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte // bit 0 = 1 when Windows 11 Energy Saver / Battery Saver is active
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

type processPowerThrottlingState struct {
	Version     uint32
	ControlMask uint32
	StateMask   uint32
}

type deviceNotifySubscribeParameters struct {
	Callback uintptr
	Context  uintptr
}

var (
	kernel32DLL = windows.NewLazySystemDLL("kernel32.dll")
	powrprofDLL = windows.NewLazySystemDLL("powrprof.dll")

	procGetSystemPowerStatus       = kernel32DLL.NewProc("GetSystemPowerStatus")
	procSetProcessInformation      = kernel32DLL.NewProc("SetProcessInformation")
	procGetSystemCpuSetInformation = kernel32DLL.NewProc("GetSystemCpuSetInformation")
	procSetProcessDefaultCpuSets   = kernel32DLL.NewProc("SetProcessDefaultCpuSets")
	procSetPriorityClass           = kernel32DLL.NewProc("SetPriorityClass")

	procPowerRegisterForEffectivePowerModeNotifications    = powrprofDLL.NewProc("PowerRegisterForEffectivePowerModeNotifications")
	procPowerUnregisterFromEffectivePowerModeNotifications = powrprofDLL.NewProc("PowerUnregisterFromEffectivePowerModeNotifications")
	procPowerSettingRegisterNotification                   = powrprofDLL.NewProc("PowerSettingRegisterNotification")
	procPowerSettingUnregisterNotification                 = powrprofDLL.NewProc("PowerSettingUnregisterNotification")

	// GUID_POWER_SAVING_STATUS: {E00958C0-C213-4ACE-AC77-FECCED2EEEA5}
	guidPowerSavingStatus = windows.GUID{
		Data1: 0xE00958C0,
		Data2: 0xC213,
		Data3: 0x4ACE,
		Data4: [8]byte{0xAC, 0x77, 0xFE, 0xCC, 0xED, 0x2E, 0xEE, 0xA5},
	}

	// GUID_ACDC_POWER_SOURCE: {5D3E9A59-E9D5-4B00-A6BD-FF34FF516548}
	guidACDCPowerSource = windows.GUID{
		Data1: 0x5D3E9A59,
		Data2: 0xE9D5,
		Data3: 0x4B00,
		Data4: [8]byte{0xA6, 0xBD, 0xFF, 0x34, 0xFF, 0x51, 0x65, 0x48},
	}
)

var (
	efficiencyCpuSetsOnce sync.Once
	efficiencyCpuSetIDs   []uint32

	effectivePowerModeAtomic atomic.Uint32

	trackedProcsMu sync.Mutex
	trackedProcs   = make(map[int]struct{})

	powerMonitorOnce sync.Once
	powerNotifyCh    = make(chan struct{}, 1)

	// Package-level callback references so the Go GC never collects them while
	// registered with Windows powrprof.dll.
	effectivePowerModeCallback = syscall.NewCallback(onEffectivePowerModeCallback)
	powerSettingCallback       = syscall.NewCallback(onPowerSettingCallback)
	powerSavingSubParams       = deviceNotifySubscribeParameters{Callback: powerSettingCallback}
	acdcSubParams              = deviceNotifySubscribeParameters{Callback: powerSettingCallback}
)

func init() {
	effectivePowerModeAtomic.Store(uint32(EffectivePowerModeUnknown))
}

func onEffectivePowerModeCallback(mode uintptr, _ uintptr) uintptr {
	effectivePowerModeAtomic.Store(uint32(mode))
	signalPowerChange()
	return 0
}

func onPowerSettingCallback(_ uintptr, _ uint32, _ uintptr) uintptr {
	signalPowerChange()
	return 0
}

func signalPowerChange() {
	select {
	case powerNotifyCh <- struct{}{}:
	default:
	}
}

// GetEfficiencyCpuSetIDs queries Windows hybrid CPU topology via GetSystemCpuSetInformation
// and returns the CPU Set IDs belonging to the lowest EfficiencyClass (e.g. AMD Zen 5c / Zen 4c
// compact cores or Intel E-cores / LP E-cores).
// Returns nil on homogeneous CPUs where all cores share the same EfficiencyClass.
func GetEfficiencyCpuSetIDs() []uint32 {
	efficiencyCpuSetsOnce.Do(func() {
		efficiencyCpuSetIDs = detectEfficiencyCpuSetIDs()
	})
	return efficiencyCpuSetIDs
}

func detectEfficiencyCpuSetIDs() []uint32 {
	if err := procGetSystemCpuSetInformation.Find(); err != nil {
		return nil
	}

	var requiredLen uint32
	procGetSystemCpuSetInformation.Call(
		0,
		0,
		uintptr(unsafe.Pointer(&requiredLen)),
		0,
		0,
	)
	if requiredLen == 0 {
		return nil
	}

	buf := make([]byte, requiredLen)
	r1, _, _ := procGetSystemCpuSetInformation.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(requiredLen),
		uintptr(unsafe.Pointer(&requiredLen)),
		0,
		0,
	)
	if r1 == 0 {
		return nil
	}

	type cpuEntry struct {
		id              uint32
		efficiencyClass byte
	}

	var entries []cpuEntry
	minClass := byte(255)
	maxClass := byte(0)

	for offset := 0; offset+20 <= int(requiredLen); {
		entrySize := int(binary.LittleEndian.Uint32(buf[offset : offset+4]))
		if entrySize <= 0 || offset+entrySize > int(requiredLen) {
			break
		}
		infoType := binary.LittleEndian.Uint32(buf[offset+4 : offset+8])
		if infoType == cpuSetInformationType && entrySize >= 20 {
			id := binary.LittleEndian.Uint32(buf[offset+8 : offset+12])
			effClass := buf[offset+18]
			entries = append(entries, cpuEntry{id: id, efficiencyClass: effClass})
			if effClass < minClass {
				minClass = effClass
			}
			if effClass > maxClass {
				maxClass = effClass
			}
		}
		offset += entrySize
	}

	// Only restrict to efficiency CPU sets on heterogeneous (hybrid) CPUs
	// such as AMD Zen 5 + Zen 5c or Intel P-core + E-core / LP E-core.
	if len(entries) == 0 || minClass == maxClass {
		return nil
	}

	var effIDs []uint32
	for _, e := range entries {
		if e.efficiencyClass == minClass {
			effIDs = append(effIDs, e.id)
		}
	}
	return effIDs
}

// QueryPowerState queries the current Windows power and Energy Saver state.
func QueryPowerState() PowerState {
	state := PowerState{
		EffectivePowerMode: EffectivePowerMode(effectivePowerModeAtomic.Load()),
	}

	if err := procGetSystemPowerStatus.Find(); err == nil {
		var sps systemPowerStatus
		r1, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&sps)))
		if r1 != 0 {
			state.OnBattery = sps.ACLineStatus == 0
			state.EnergySaver = (sps.SystemStatusFlag & 1) != 0
		}
	}

	return state
}

// ApplyProcessEfficiencyMode configures Windows 11 EcoQoS (ProcessPowerThrottling),
// hybrid efficiency-core CPU sets (Zen 5c / Intel E-cores), and process priority class
// on the given process handle.
func ApplyProcessEfficiencyMode(hProcess windows.Handle, level PowerEfficiencyLevel) error {
	// 1. Apply Windows 11 EcoQoS (ProcessPowerThrottling).
	if err := procSetProcessInformation.Find(); err == nil {
		var throttling processPowerThrottlingState
		throttling.Version = processPowerThrottlingCurrentVersion

		switch level {
		case PowerEfficiencyLowPower:
			throttling.ControlMask = processPowerThrottlingExecutionSpeed | processPowerThrottlingIgnoreTimerResolution
			throttling.StateMask = processPowerThrottlingExecutionSpeed | processPowerThrottlingIgnoreTimerResolution
		case PowerEfficiencyEco:
			throttling.ControlMask = processPowerThrottlingExecutionSpeed
			throttling.StateMask = processPowerThrottlingExecutionSpeed
		default:
			throttling.ControlMask = processPowerThrottlingExecutionSpeed | processPowerThrottlingIgnoreTimerResolution
			throttling.StateMask = 0
		}

		procSetProcessInformation.Call(
			uintptr(hProcess),
			processPowerThrottlingClass,
			uintptr(unsafe.Pointer(&throttling)),
			unsafe.Sizeof(throttling),
		)
	}

	// 2. Apply soft CPU set preference for efficiency cores (Zen 5c / Intel E-cores) on hybrid CPUs.
	if err := procSetProcessDefaultCpuSets.Find(); err == nil {
		effIDs := GetEfficiencyCpuSetIDs()
		if len(effIDs) > 0 && (level == PowerEfficiencyEco || level == PowerEfficiencyLowPower) {
			procSetProcessDefaultCpuSets.Call(
				uintptr(hProcess),
				uintptr(unsafe.Pointer(&effIDs[0])),
				uintptr(len(effIDs)),
			)
		} else if level == PowerEfficiencyNormal {
			procSetProcessDefaultCpuSets.Call(uintptr(hProcess), 0, 0)
		}
	}

	// 3. Apply process priority class.
	if err := procSetPriorityClass.Find(); err == nil {
		var prio uintptr
		switch level {
		case PowerEfficiencyLowPower:
			prio = idlePriorityClass
		case PowerEfficiencyEco:
			prio = belowNormalPriorityClass
		default:
			prio = normalPriorityClass
		}
		procSetPriorityClass.Call(uintptr(hProcess), prio)
	}

	return nil
}

// applyEfficiencyToPID opens a child process by PID and applies the requested efficiency profile.
func applyEfficiencyToPID(pid int, level PowerEfficiencyLevel) {
	hProc, err := windows.OpenProcess(
		windows.PROCESS_SET_INFORMATION|processSetLimitedInformationAccess,
		false,
		uint32(pid),
	)
	if err != nil {
		return
	}
	defer windows.CloseHandle(hProc)
	_ = ApplyProcessEfficiencyMode(hProc, level)
}

// InitPowerOptimization applies Windows 11 EcoQoS and hybrid efficiency-core scheduling
// to the current Backrest process and starts listening for Windows 11 power-saving
// API notifications to dynamically adapt Backrest and running restic child processes.
func InitPowerOptimization(ctx context.Context) {
	powerMonitorOnce.Do(func() {
		state := QueryPowerState()
		level := state.DesiredEfficiencyLevel()

		_ = ApplyProcessEfficiencyMode(windows.CurrentProcess(), level)

		effCores := len(GetEfficiencyCpuSetIDs())
		zap.L().Info("initialized Windows 11 power and efficiency-core optimization",
			zap.Bool("on_battery", state.OnBattery),
			zap.Bool("energy_saver", state.EnergySaver),
			zap.String("effective_power_mode", state.EffectivePowerMode.String()),
			zap.Int("hybrid_efficiency_cores", effCores),
		)

		go runPowerMonitor(ctx, state)
	})
}

func runPowerMonitor(ctx context.Context, lastState PowerState) {
	var effModeHandle uintptr
	if err := procPowerRegisterForEffectivePowerModeNotifications.Find(); err == nil {
		hr, _, _ := procPowerRegisterForEffectivePowerModeNotifications.Call(
			effectivePowerModeV2,
			effectivePowerModeCallback,
			0,
			uintptr(unsafe.Pointer(&effModeHandle)),
		)
		if hr != 0 {
			// Fallback to V1 on older Windows builds.
			hr, _, _ = procPowerRegisterForEffectivePowerModeNotifications.Call(
				effectivePowerModeV1,
				effectivePowerModeCallback,
				0,
				uintptr(unsafe.Pointer(&effModeHandle)),
			)
		}
		if hr == 0 && effModeHandle != 0 {
			defer procPowerUnregisterFromEffectivePowerModeNotifications.Call(effModeHandle)
		}
	}

	var powerSavingHandle uintptr
	var acdcHandle uintptr
	if err := procPowerSettingRegisterNotification.Find(); err == nil {
		if r1, _, _ := procPowerSettingRegisterNotification.Call(
			uintptr(unsafe.Pointer(&guidPowerSavingStatus)),
			deviceNotifyCallback,
			uintptr(unsafe.Pointer(&powerSavingSubParams)),
			uintptr(unsafe.Pointer(&powerSavingHandle)),
		); r1 == 0 && powerSavingHandle != 0 {
			defer procPowerSettingUnregisterNotification.Call(powerSavingHandle)
		}

		if r1, _, _ := procPowerSettingRegisterNotification.Call(
			uintptr(unsafe.Pointer(&guidACDCPowerSource)),
			deviceNotifyCallback,
			uintptr(unsafe.Pointer(&acdcSubParams)),
			uintptr(unsafe.Pointer(&acdcHandle)),
		); r1 == 0 && acdcHandle != 0 {
			defer procPowerSettingUnregisterNotification.Call(acdcHandle)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-powerNotifyCh:
			cur := QueryPowerState()
			if cur == lastState {
				continue
			}
			lastState = cur
			level := cur.DesiredEfficiencyLevel()

			zap.L().Info("Windows power state changed, updating process efficiency mode",
				zap.Bool("on_battery", cur.OnBattery),
				zap.Bool("energy_saver", cur.EnergySaver),
				zap.String("effective_power_mode", cur.EffectivePowerMode.String()),
				zap.Bool("low_power", cur.IsLowPower()),
			)

			_ = ApplyProcessEfficiencyMode(windows.CurrentProcess(), level)

			trackedProcsMu.Lock()
			pids := make([]int, 0, len(trackedProcs))
			for pid := range trackedProcs {
				pids = append(pids, pid)
			}
			trackedProcsMu.Unlock()

			for _, pid := range pids {
				applyEfficiencyToPID(pid, level)
			}
		}
	}
}

// ApplyEnvOptions caps GOMAXPROCS for child restic processes to the number of hybrid
// efficiency cores when Windows 11 Energy Saver / low-power mode is active, unless
// GOMAXPROCS is already explicitly configured.
func ApplyEnvOptions(cmd *exec.Cmd) {
	if !QueryPowerState().IsLowPower() {
		return
	}
	effCores := len(GetEfficiencyCpuSetIDs())
	if effCores <= 0 {
		return
	}
	for _, env := range cmd.Env {
		if strings.HasPrefix(strings.ToUpper(env), "GOMAXPROCS=") {
			return
		}
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("GOMAXPROCS=%s", strconv.Itoa(effCores)))
}

// OnChildProcessStart applies Windows 11 EcoQoS, hybrid efficiency-core CPU sets,
// and priority class to a newly started child process and registers it for live
// power-state updates.
func OnChildProcessStart(pid int) {
	if pid <= 0 {
		return
	}
	trackedProcsMu.Lock()
	trackedProcs[pid] = struct{}{}
	trackedProcsMu.Unlock()

	level := QueryPowerState().DesiredEfficiencyLevel()
	applyEfficiencyToPID(pid, level)
}

// OnChildProcessExit unregisters a child process from live power-state tracking.
func OnChildProcessExit(pid int) {
	if pid <= 0 {
		return
	}
	trackedProcsMu.Lock()
	delete(trackedProcs, pid)
	trackedProcsMu.Unlock()
}
