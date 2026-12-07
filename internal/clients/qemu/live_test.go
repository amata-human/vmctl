// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/logging"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
)

type immediateRunner struct{}

func (immediateRunner) Run(context.Context, string, []*os.File, ...string) error { return nil }

type failingRunner struct{ err error }

func (r failingRunner) Run(context.Context, string, []*os.File, ...string) error { return r.err }

type argumentRunner struct {
	executable string
	arguments  []string
}

type kvmFallbackRunner struct {
	calls         [][]string
	cause         error
	logWasRemoved bool
}

type fixedProcess struct{ alive bool }

func (p fixedProcess) Alive(string) (bool, error)       { return p.alive, nil }
func (fixedProcess) Wait(context.Context, string) error { return nil }

type recordingControlMonitor struct{ commands []string }

func (m *recordingControlMonitor) Execute(_ context.Context, _, command string) error {
	m.commands = append(m.commands, command)
	return nil
}

func (*recordingControlMonitor) HumanMonitorCommand(context.Context, string, string) (string, error) {
	return "", nil
}

type recordingBootIndexMonitor struct {
	commands  []string
	socket    string
	deviceID  string
	bootIndex int
}

func (m *recordingBootIndexMonitor) SetBootIndex(_ context.Context, socket, deviceID string, bootIndex int) error {
	m.commands = append(m.commands, "set-boot-index")
	m.socket, m.deviceID, m.bootIndex = socket, deviceID, bootIndex
	return nil
}

func (m *recordingBootIndexMonitor) Execute(_ context.Context, socket, command string) error {
	m.commands = append(m.commands, command)
	m.socket = socket
	return nil
}

func (*recordingBootIndexMonitor) HumanMonitorCommand(context.Context, string, string) (string, error) {
	return "", nil
}

func (r *argumentRunner) Run(_ context.Context, executable string, _ []*os.File, arguments ...string) error {
	r.executable = executable
	r.arguments = append([]string(nil), arguments...)
	return nil
}

func (r *kvmFallbackRunner) Run(_ context.Context, _ string, _ []*os.File, arguments ...string) error {
	r.calls = append(r.calls, append([]string(nil), arguments...))
	logPath := argumentValue(arguments, "-D")
	if len(r.calls) == 1 {
		if err := os.WriteFile(logPath, []byte("qemu-system-aarch64: failed to create scratch VCPU with SVE enabled\n"), 0o600); err != nil {
			return errors.Join(r.cause, err)
		}
		return r.cause
	}
	if _, err := os.Stat(logPath); errors.Is(err, os.ErrNotExist) {
		r.logWasRemoved = true
	} else if err != nil {
		return err
	}
	serialArgument := ""
	for _, argument := range arguments {
		if strings.HasPrefix(argument, "socket,id=serial-console,") {
			serialArgument = argument
			break
		}
	}
	serialPath := ""
	for _, option := range strings.Split(serialArgument, ",") {
		if strings.HasPrefix(option, "logfile=") {
			serialPath = strings.TrimPrefix(option, "logfile=")
			break
		}
	}
	if serialPath == "" {
		return errors.New("serial console path is missing")
	}
	return os.WriteFile(serialPath, nil, 0o600)
}

func argumentValue(arguments []string, name string) string {
	for index := 0; index+1 < len(arguments); index++ {
		if arguments[index] == name {
			return arguments[index+1]
		}
	}
	return ""
}

func TestPlanStartValidatesWithoutCreatingRuntimeDirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: runtimeDir}
	runtime, err := client.PlanStart(t.Context(), StartRequest{ID: "machine-id", Architecture: "x86_64"})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.PIDFile != filepath.Join(runtimeDir, "machine-id", "qemu.pid") || runtime.QMPPath != filepath.Join(runtimeDir, "machine-id", "qmp.sock") {
		t.Fatalf("planned runtime = %#v", runtime)
	}
	if _, err := os.Stat(runtimeDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PlanStart created or could not inspect runtime directory: %v", err)
	}
}

func TestDiscoverRuntimesFindsLiveGeneratedRuntime(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	generation := "runtime-generation"
	generationDir := filepath.Join(runtimeDir, "machine-id", generation)
	if err := os.MkdirAll(generationDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantPIDFile := filepath.Join(generationDir, "qemu.pid")
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: runtimeDir,
		InspectProcess: func(pidFile string) (runtimeprocess.Identity, bool, error) {
			if pidFile != wantPIDFile {
				return runtimeprocess.Identity{}, false, nil
			}
			return runtimeprocess.Identity{PID: 4242, StartTime: 73, HostBootID: "host-boot"}, true, nil
		},
	}
	discovered, err := client.DiscoverRuntimes(t.Context(), "machine-id")
	if err != nil {
		t.Fatal(err)
	}
	if len(discovered) != 1 {
		t.Fatalf("discovered runtimes = %#v, want one generated runtime", discovered)
	}
	runtime := discovered[0].Runtime
	if !discovered[0].Alive || discovered[0].LaunchPresent || runtime.Generation != generation ||
		runtime.PIDFile != wantPIDFile || runtime.QMPPath != filepath.Join(generationDir, "qmp.sock") ||
		runtime.PID != 4242 || runtime.ProcessStartTime != 73 || runtime.HostBootID != "host-boot" {
		t.Fatalf("discovered runtime = %#v", discovered[0])
	}
}

func TestPlanStartRejectsUnsafeRuntimeParent(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: filepath.Join(parent, "vm")}
	_, err := client.PlanStart(t.Context(), StartRequest{ID: "machine-id", Architecture: "x86_64"})
	want := "validate-runtime-directory " + parent + ": directory permissions are 0755; expected 0700"
	if err == nil || err.Error() != want || !errors.Is(err, ErrUnsafeRuntimeDirectory) {
		t.Fatalf("PlanStart() error = %q, want %q", err, want)
	}
}

func TestStartAdoptsMatchingLiveRuntimeBeforeRemovingArtifacts(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &argumentRunner{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), Runner: runner, Process: fixedProcess{alive: true},
		Now: func() time.Time { return time.Unix(123, 0) },
	}
	runtime, err := client.Start(t.Context(), StartRequest{ID: "machine-id", Architecture: "x86_64"})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.PIDFile != filepath.Join(parent, "vm", "machine-id", "qemu.pid") || runtime.QMPPath == "" {
		t.Fatalf("adopted runtime = %#v", runtime)
	}
	if runner.executable != "" {
		t.Fatalf("adopted runtime launched %q", runner.executable)
	}
}

func TestStartFallsBackToTCGWhenNativeKVMIsUnavailable(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	probeErr := errors.New("KVM device is missing")
	runner := &argumentRunner{}
	var warning error
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Runner: runner,
		KVMProbe: func() error { return probeErr }, Warn: func(err error) { warning = err },
	}
	_, err := client.Start(t.Context(), StartRequest{ID: "machine-id", Name: "node", Architecture: "host", CPUs: 1, MemoryMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(warning, probeErr) {
		t.Fatalf("fallback warning = %v, want KVM probe error", warning)
	}
	joined := strings.Join(runner.arguments, " ")
	if !strings.Contains(joined, "accel=tcg") || !strings.Contains(joined, "-cpu qemu64") {
		t.Fatalf("fallback QEMU arguments = %q", joined)
	}
}

func TestStartForcesTCGWithoutProbingKVM(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &argumentRunner{}
	probed := false
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Runner: runner,
		KVMProbe: func() error { probed = true; return nil },
		Warn:     func(err error) { t.Fatalf("forced TCG warning = %v", err) },
	}
	_, err := client.Start(t.Context(), StartRequest{
		ID: "machine-id", Name: "node", Architecture: "host", CPUs: 1, MemoryMiB: 512, Accelerator: acceleration.TCG,
	})
	if err != nil {
		t.Fatal(err)
	}
	if probed {
		t.Fatal("forced TCG probed KVM")
	}
	joined := strings.Join(runner.arguments, " ")
	if !strings.Contains(joined, "-machine q35,accel=tcg") || !strings.Contains(joined, "-cpu qemu64") {
		t.Fatalf("forced TCG arguments = %q", joined)
	}
}

func TestStartRequiresAvailableKVM(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	probeErr := errors.New("KVM device is missing")
	runner := &argumentRunner{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Runner: runner,
		KVMProbe: func() error { return probeErr },
		Warn:     func(err error) { t.Fatalf("required KVM warning = %v", err) },
	}
	_, err := client.Start(t.Context(), StartRequest{
		ID: "machine-id", Name: "node", Architecture: "host", CPUs: 1, MemoryMiB: 512, Accelerator: acceleration.KVM,
	})
	if !errors.Is(err, ErrKVMUnavailable) || !errors.Is(err, probeErr) {
		t.Fatalf("required KVM error = %v", err)
	}
	if runner.executable != "" {
		t.Fatalf("required KVM launched %q", runner.executable)
	}
}

func TestStartUsesConfiguredHostArchitecture(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &argumentRunner{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "arm64", Runner: runner,
		KVMProbe: func() error { return nil },
	}
	_, err := client.Start(t.Context(), StartRequest{ID: "machine-id", Name: "node", Architecture: "host", CPUs: 1, MemoryMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
	if runner.executable != "qemu-system-aarch64" {
		t.Fatalf("QEMU executable = %q, want configured arm64 host executable", runner.executable)
	}
	joined := strings.Join(runner.arguments, " ")
	if !strings.Contains(joined, "-machine virt,accel=kvm") || !strings.Contains(joined, "-cpu host") {
		t.Fatalf("configured-host QEMU arguments = %q", joined)
	}
}

func TestStartRecordsDurableProcessIdentity(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Runner: immediateRunner{},
		KVMProbe: func() error { return nil },
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{PID: 4242, StartTime: 77, HostBootID: "host-boot"}, true, nil
		},
	}
	runtime, err := client.Start(t.Context(), StartRequest{ID: "machine-id", Name: "node", Architecture: "host", CPUs: 1, MemoryMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.PID != 4242 || runtime.ProcessStartTime != 77 || runtime.HostBootID != "host-boot" {
		t.Fatalf("runtime identity = %#v", runtime)
	}
}

func TestStartConfiguresNextAArch64RebootForDisk(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &argumentRunner{}
	monitor := &recordingBootIndexMonitor{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: architecture.X86_64,
		Runner: runner, Monitor: monitor,
	}
	runtime, err := client.Start(t.Context(), StartRequest{
		ID: "machine-id", Name: "dpu", Architecture: architecture.AArch64, CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/dpu.qcow2", BootOnceNetwork: true, NICs: []NIC{{Tap: "vmtdpu"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runner.arguments, "-S") {
		t.Fatalf("QEMU arguments = %#v, want paused launch", runner.arguments)
	}
	if !reflect.DeepEqual(monitor.commands, []string{"set-boot-index", "cont"}) {
		t.Fatalf("QMP commands = %#v, want boot-index change before resume", monitor.commands)
	}
	if monitor.socket != runtime.QMPPath || monitor.deviceID != "nic-device-0" || monitor.bootIndex != -1 {
		t.Fatalf("boot-index update = socket %q, device %q, index %d", monitor.socket, monitor.deviceID, monitor.bootIndex)
	}
}

func TestStartConfiguresNextX86RebootForDisk(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &argumentRunner{}
	monitor := &recordingBootIndexMonitor{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: architecture.X86_64,
		Runner: runner, Monitor: monitor,
	}
	runtime, err := client.Start(t.Context(), StartRequest{
		ID: "machine-id", Name: "host", Architecture: architecture.X86_64, CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/host.qcow2", BootOnceNetwork: true,
		NICs: []NIC{{Slot: 0, DeviceID: "nic-device-0", NetdevID: "nic-netdev-0", Tap: "vmthost"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(runner.arguments, "-S") {
		t.Fatalf("QEMU arguments = %#v, want paused launch", runner.arguments)
	}
	if !reflect.DeepEqual(monitor.commands, []string{"set-boot-index", "cont"}) {
		t.Fatalf("QMP commands = %#v, want boot-index change before resume", monitor.commands)
	}
	if monitor.socket != runtime.QMPPath || monitor.deviceID != "nic-device-0" || monitor.bootIndex != -1 {
		t.Fatalf("boot-index update = socket %q, device %q, index %d", monitor.socket, monitor.deviceID, monitor.bootIndex)
	}
}

func TestObserveRejectsReusedSavedPID(t *testing.T) {
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		Process: fixedProcess{alive: true},
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{PID: 4242, StartTime: 88, HostBootID: "host-boot"}, true, nil
		},
	}
	_, err := client.Observe(t.Context(), Target{Runtime: Runtime{
		PIDFile: "/runtime/qemu.pid", PID: 4242, ProcessStartTime: 77, HostBootID: "host-boot",
	}})
	if !errors.Is(err, ErrProcessIdentityMismatch) {
		t.Fatalf("Observe() error = %v, want process identity mismatch", err)
	}
}

func TestObserveUsesSavedIdentityAfterPIDFileDisappears(t *testing.T) {
	identity := runtimeprocess.Identity{PID: 4242, StartTime: 77, HostBootID: "host-boot"}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		Process: fixedProcess{alive: false},
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{}, false, nil
		},
		InspectIdentity: func(int) (runtimeprocess.Identity, error) {
			return identity, nil
		},
	}
	observation, err := client.Observe(t.Context(), Target{Runtime: Runtime{
		PIDFile: "/runtime/qemu.pid", PID: identity.PID, ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if observation.State != RuntimeRunning {
		t.Fatalf("Observe() state = %s, want running", observation.State)
	}
}

func TestKillWaitsForSavedIdentityAfterPIDFileDisappears(t *testing.T) {
	identity := runtimeprocess.Identity{PID: 4242, StartTime: 77, HostBootID: "host-boot"}
	monitor := &recordingControlMonitor{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		Monitor: monitor, Process: fixedProcess{alive: false},
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{}, false, nil
		},
		InspectIdentity: func(int) (runtimeprocess.Identity, error) {
			return identity, nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := client.Kill(ctx, Target{Runtime: Runtime{
		PIDFile: "/runtime/qemu.pid", PID: identity.PID, ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID,
		QMPPath: "/runtime/qmp.sock",
	}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Kill() error = %v, want context deadline exceeded", err)
	}
	if len(monitor.commands) != 1 || monitor.commands[0] != "quit" {
		t.Fatalf("QMP commands = %#v, want [quit]", monitor.commands)
	}
}

func TestObserveDebugLogsSavedAndObservedRuntimeIdentities(t *testing.T) {
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelDebug)
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithLogger(t.Context(), logger)
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		Process: fixedProcess{alive: true},
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{PID: 4243, StartTime: 88, HostBootID: "host-boot"}, true, nil
		},
	}
	_, err = client.Observe(ctx, Target{ID: "machine-id", Name: "node", Runtime: Runtime{
		PIDFile: "/runtime/qemu.pid", PID: 4242, ProcessStartTime: 77, HostBootID: "host-boot",
	}})
	if !errors.Is(err, ErrProcessIdentityMismatch) {
		t.Fatalf("Observe() error = %v, want process identity mismatch", err)
	}
	for _, want := range []string{
		"msg=\"saved QEMU process identity mismatched\"", "pid_file=/runtime/qemu.pid",
		"saved_pid=4242", "saved_process_start_time=77", "observed_pid=4243", "observed_process_start_time=88",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("debug output missing %q: %s", want, output.String())
		}
	}
}

func TestControlRejectsReusedSavedPIDBeforeQMP(t *testing.T) {
	monitor := &recordingControlMonitor{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		Monitor: monitor,
		InspectProcess: func(string) (runtimeprocess.Identity, bool, error) {
			return runtimeprocess.Identity{PID: 4242, StartTime: 88, HostBootID: "host-boot"}, true, nil
		},
	}
	target := Target{Runtime: Runtime{
		PIDFile: "/runtime/qemu.pid", PID: 4242, ProcessStartTime: 77, HostBootID: "host-boot", QMPPath: "/runtime/qmp.sock",
	}}
	err := client.Kill(t.Context(), target)
	if !errors.Is(err, ErrProcessIdentityMismatch) {
		t.Fatalf("Kill() error = %v, want process identity mismatch", err)
	}
	if len(monitor.commands) != 0 {
		t.Fatalf("QMP commands = %#v, want none", monitor.commands)
	}
}

func TestStartFallsBackToTCGWhenArmKVMHostCPUProbeFails(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("QEMU launcher failed")
	runner := &kvmFallbackRunner{cause: cause}
	var warning error
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "arm64", Runner: runner,
		KVMProbe: func() error { return nil }, Warn: func(err error) { warning = err },
	}
	_, err := client.Start(t.Context(), StartRequest{
		ID: "machine-id", Name: "node", Architecture: "aarch64", CPUs: 1, MemoryMiB: 512, WaitForCloudInit: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(warning, ErrKVMInitialization) {
		t.Fatalf("fallback warning = %v, want KVM initialization error", warning)
	}
	if !errors.Is(warning, cause) {
		t.Fatalf("fallback warning = %v, want QEMU launcher failure", warning)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("QEMU calls = %d, want 2", len(runner.calls))
	}
	first, second := strings.Join(runner.calls[0], " "), strings.Join(runner.calls[1], " ")
	if !strings.Contains(first, "-machine virt,accel=kvm") || !strings.Contains(first, "-cpu host") {
		t.Fatalf("initial QEMU arguments = %q", first)
	}
	if !strings.Contains(second, "-machine virt,accel=tcg") || !strings.Contains(second, "-cpu cortex-a72") {
		t.Fatalf("fallback QEMU arguments = %q", second)
	}
	if !runner.logWasRemoved {
		t.Fatal("KVM failure log was not removed before TCG retry")
	}
}

func TestShouldFallbackFromKVMRecognizesHostCPUProbeFailures(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   bool
	}{
		{name: "SVE scratch VCPU", output: "failed to create scratch VCPU with SVE enabled", want: true},
		{name: "host CPU features", output: "Failed to retrieve host CPU features", want: true},
		{name: "unrelated launch failure", output: "could not open disk image"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fallback, err := shouldFallbackFromKVM("qemu.log", func(string) ([]byte, error) {
				return []byte(test.output), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if fallback != test.want {
				t.Fatalf("shouldFallbackFromKVM() = %t, want %t", fallback, test.want)
			}
		})
	}
}

func TestStartDoesNotProbeKVMForExplicitTCG(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), Runner: &argumentRunner{},
		KVMProbe: func() error { t.Fatal("KVM probe called for explicit TCG"); return nil },
	}
	_, err := client.Start(t.Context(), StartRequest{ID: "machine-id", Name: "node", Architecture: "host", MachineType: "q35,accel=tcg", CPUs: 1, MemoryMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStartReturnsRunnerFailureEvenWhenSerialLogExists(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("QEMU launcher failed")
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), Runner: failingRunner{err: cause},
		Stat: func(string) (os.FileInfo, error) { return nil, nil },
	}
	_, err := client.Start(t.Context(), StartRequest{ID: "machine-id", Architecture: "x86_64", WaitForCloudInit: true})
	if !errors.Is(err, cause) {
		t.Fatalf("Start() error = %v, want runner failure", err)
	}
}

func TestStartReportsSerialLogInspectionFailure(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	inspectionErr := errors.New("console metadata unavailable")
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
		RuntimeDir: filepath.Join(parent, "vm"), Runner: immediateRunner{},
		Stat: func(string) (os.FileInfo, error) { return nil, inspectionErr },
	}
	_, err := client.Start(t.Context(), StartRequest{
		ID: "machine-id", Architecture: "x86_64", WaitForCloudInit: true,
	})
	if !errors.Is(err, inspectionErr) {
		t.Fatalf("Start error = %v, want console inspection failure", err)
	}
	if got, want := err.Error(), "start qemu-system-x86_64: inspect serial console log: console metadata unavailable"; got != want {
		t.Fatalf("Start error = %q, want %q", got, want)
	}
}

func TestLegacyPublishPortIPv6RequiresManagedEgress(t *testing.T) {
	directory := t.TempDir()
	client := NewLive(directory)
	target := Target{Name: "node", Runtime: Runtime{QMPPath: filepath.Join(directory, "qmp.sock")}}
	forward := PortForward{ListenAddress: "::1", HostPort: 8443, GuestPort: 443, Protocol: "tcp"}
	err := client.PublishPort(t.Context(), target, forward)
	var forwardErr *ForwardError
	if !errors.As(err, &forwardErr) || forwardErr.Operation != "publish" || forwardErr.Forward != forward {
		t.Fatalf("publish error = %v, want the rejected port forward", err)
	}
	var detail *diagnostic.Error
	if !errors.As(err, &detail) || detail.Code != diagnostic.CodeUnavailable {
		t.Fatalf("publish error = %v, want an unavailable diagnostic", err)
	}
	const want = "IPv6 listeners require managed passt egress\n  hint: stop and start the machine to upgrade its runtime"
	if got := detail.Error(); got != want {
		t.Fatalf("diagnostic = %q, want %q", got, want)
	}
}

func TestUsernetHasForwardMatchesExactPublication(t *testing.T) {
	output := "Hub -1 (egress):\r\n" +
		"  Protocol[State]    FD  Source Address  Port   Dest. Address  Port RecvQ SendQ\r\n" +
		"  TCP[HOST_FORWARD]  13       127.0.0.1 18080       10.0.2.15    80     0     0\r\n" +
		"  UDP[HOST_FORWARD]  14               * 15353       10.0.2.15    53     0     0\r\n"
	cases := []struct {
		name    string
		forward PortForward
		want    bool
	}{
		{name: "exact", forward: PortForward{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 18080, GuestPort: 80}, want: true},
		{name: "wildcard", forward: PortForward{Protocol: "udp", ListenAddress: "0.0.0.0", HostPort: 15353, GuestPort: 53}, want: true},
		{name: "different guest", forward: PortForward{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 18080, GuestPort: 81}},
		{name: "different protocol", forward: PortForward{Protocol: "udp", ListenAddress: "127.0.0.1", HostPort: 18080, GuestPort: 80}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := usernetHasForward(output, test.forward); got != test.want {
				t.Fatalf("usernetHasForward() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestGracefulStopWakePreservesQMPCommandContext(t *testing.T) {
	identity := runtimeprocess.Identity{PID: 4242, StartTime: 77, HostBootID: "host-boot"}
	monitor := &recordingControlMonitor{}
	client := &Live{Monitor: monitor, InspectProcess: func(string) (runtimeprocess.Identity, bool, error) { return identity, true, nil }, InspectIdentity: func(int) (runtimeprocess.Identity, error) { return identity, nil }}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	wait, wake := context.WithCancelCause(ctx)
	wake(invocation.ErrShutdownWaitInterrupted)
	err := client.Stop(invocation.WithShutdownWait(ctx, wait), Target{Runtime: Runtime{PIDFile: "/runtime/qemu.pid", PID: identity.PID, ProcessStartTime: identity.StartTime, HostBootID: identity.HostBootID, QMPPath: "/runtime/qmp.sock"}})
	if !errors.Is(err, context.Canceled) || ctx.Err() != nil || !slices.Equal(monitor.commands, []string{"system_powerdown"}) {
		t.Fatalf("commands=%v operation=%v wait=%v", monitor.commands, ctx.Err(), err)
	}
}
