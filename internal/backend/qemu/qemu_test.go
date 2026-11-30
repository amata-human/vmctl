// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	vmbackend "github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/clients/passt"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestAliveReturnsRuntimeObservationFailure(t *testing.T) {
	cause := errors.New("runtime observation failed")
	client := qemudry.New(t.TempDir())
	client.AddFault(qemudry.Fault{Operation: toolqemu.OperationObserve, Err: cause})
	backend := newTestBackendWithClient(client)
	alive, err := backend.Alive(t.Context(), domain.Machine{
		ID: "id", Name: "node", Runtime: &domain.Runtime{QMPPath: "/runtime/qmp.sock"},
	})
	if alive || !errors.Is(err, cause) {
		t.Fatalf("Alive() = %t, %v; want observation cause", alive, err)
	}
}

func TestConnectConsoleExplainsHowToUpgradeAnExistingRuntime(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	if err := os.MkdirAll(filepath.Join(runtimeDir, "machine-id"), 0o700); err != nil {
		t.Fatal(err)
	}
	backend := newTestBackend(runtimeDir)
	_, err := backend.ConnectConsole(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{Generation: domain.LegacyRuntimeGeneration, QMPPath: filepath.Join(runtimeDir, "machine-id", "qmp.sock")}})
	want := "machine interactive console is unavailable\n" +
		"  machine: node\n" +
		"  expected path: " + filepath.Join(runtimeDir, "machine-id", "console.sock") + "\n" +
		"  hint: start or restart the machine to create a managed interactive console"
	if err == nil || err.Error() != want || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ConnectConsole() error = %q, want %q", err, want)
	}
}

func TestProcessIdentityDiagnosticReportsSavedAndObservedRuntime(t *testing.T) {
	cause := &toolqemu.ProcessIdentityError{
		SavedPID: 41, SavedStartTime: 51, SavedHostBootID: "saved-boot",
		ObservedPID: 42, ObservedStartTime: 52, ObservedHostBootID: "observed-boot",
	}
	err := processIdentityDiagnostic(domain.Machine{
		ID: "machine-id", Name: "node", Runtime: &domain.Runtime{
			PIDFile: "/run/user/1000/vm/machine-id/qemu.pid",
			PID:     41, ProcessStartTime: 51, HostBootID: "saved-boot",
		},
	}, cause)
	want := "machine runtime process identity does not match saved state\n" +
		"  machine: node\n" +
		"  machine ID: machine-id\n" +
		"  PID file: /run/user/1000/vm/machine-id/qemu.pid\n" +
		"  saved PID: 41\n" +
		"  saved process start time: 51\n" +
		"  saved host boot ID: saved-boot\n" +
		"  observed PID: 42\n" +
		"  observed process start time: 52\n" +
		"  observed host boot ID: observed-boot\n" +
		"  hint: inspect the saved QEMU runtime before retrying"
	if err.Error() != want || !errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
		t.Fatalf("process identity diagnostic = %q", err)
	}
}

func TestTransitionReobservesWithFreshContextAfterDeadline(t *testing.T) {
	base := qemudry.New(t.TempDir())
	scripted := qemudry.NewScripted(base, qemudry.ResponseScript{})
	backend := newTestBackendWithClient(scripted)
	machine := domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}
	runtime, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	machine.State = domain.MachineRunning
	machine.Runtime = runtime
	scripted.AddResponses(qemudry.ResponseScript{
		Stop: []qemudry.StopResponse{
			func(ctx context.Context, target toolqemu.Target, next func(context.Context, toolqemu.Target) error) error {
				<-ctx.Done()
				return errors.Join(ctx.Err(), next(context.WithoutCancel(ctx), target))
			},
		},
		RuntimeState: []qemudry.RuntimeStateResponse{
			func(ctx context.Context, _ toolqemu.Target, _ func(context.Context, toolqemu.Target) (toolqemu.RuntimeState, error)) (toolqemu.RuntimeState, error) {
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return toolqemu.RuntimeStopped, nil
			},
		},
	})

	stopCtx, cancelStop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	err = backend.Stop(stopCtx, machine)
	cancelStop()
	if err != nil {
		t.Fatalf("Stop() after confirmed deadline-boundary exit = %v, want applied transition", err)
	}
	if err := scripted.VerifyResponsesConsumed(); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareStartMatchesLaunchedRuntimeWithoutClaimingProcessIdentity(t *testing.T) {
	client := qemudry.New(t.TempDir())
	backend := newTestBackendWithClient(client)
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512,
		NICs: []domain.MachineNIC{{AttachmentID: "network-id", NetworkID: "network-id", Slot: 0}},
	}
	attachment := domain.NetworkAttachment{NICs: []domain.NICAttachment{{
		AttachmentID: "network-id", Slot: 0, NetworkID: "network-id", Tap: "vmtap0", NamespacePID: 41,
	}}}
	options := vmbackend.StartOptions{Accelerator: acceleration.TCG}
	prepared, err := backend.PrepareStart(t.Context(), machine, attachment, options)
	if err != nil {
		t.Fatal(err)
	}
	if prepared == nil || prepared.Generation == "" || prepared.Phase != domain.RuntimePrepared || prepared.PIDFile == "" || prepared.QMPPath == "" || prepared.PID != 0 || prepared.ProcessStartTime != 0 || prepared.HostBootID != "" || prepared.BootID == "" {
		t.Fatalf("prepared runtime = %#v, want durable locators and boot ID without process identity", prepared)
	}
	if len(prepared.NICs) != 1 || prepared.NICs[0].Phase != domain.RuntimeNICPrepared {
		t.Fatalf("prepared runtime NICs = %#v", prepared.NICs)
	}
	if prepared.Accelerator != acceleration.TCG {
		t.Fatalf("prepared runtime accelerator = %q, want %q", prepared.Accelerator, acceleration.TCG)
	}
	next, err := backend.PrepareStart(t.Context(), machine, attachment, options)
	if err != nil {
		t.Fatal(err)
	}
	if next.Generation == prepared.Generation || filepath.Dir(next.PIDFile) == filepath.Dir(prepared.PIDFile) {
		t.Fatalf("prepared generations share a runtime directory: first = %#v, next = %#v", prepared, next)
	}
	machine.Runtime = prepared
	started, err := backend.Start(t.Context(), machine, attachment, options)
	if err != nil {
		t.Fatal(err)
	}
	if started == nil || started.PIDFile != prepared.PIDFile || started.QMPPath != prepared.QMPPath || started.PID == 0 || started.ProcessStartTime == 0 || started.HostBootID == "" || started.BootID == "" {
		t.Fatalf("started runtime = %#v, prepared = %#v", started, prepared)
	}
	if len(started.NICs) != 1 || started.NICs[0].Phase != domain.RuntimeNICAttached {
		t.Fatalf("started runtime NICs = %#v", started.NICs)
	}
	if started.Accelerator != acceleration.TCG {
		t.Fatalf("started runtime accelerator = %q, want %q", started.Accelerator, acceleration.TCG)
	}
}

func TestPrepareStartKeepsUUIDConsoleSocketWithinLinuxPathLimit(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "v-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	const runtimeRootLength = len("/tmp/vm-library-test.XXXXXX")
	componentLength := runtimeRootLength - len(base) - 1
	if componentLength < 1 {
		t.Fatalf("temporary base is too long for runtime path fixture: %s", base)
	}
	runtimeRoot := filepath.Join(base, strings.Repeat("r", componentLength))
	if err := os.Mkdir(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(runtimeRoot, "vm")
	const machineID = "00000000-0000-4000-8000-000000000000"
	backend := newTestBackend(runtimeDir)
	prepared, err := backend.PrepareStart(t.Context(), domain.Machine{
		ID: machineID, Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512,
	}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	consolePath := filepath.Join(filepath.Dir(prepared.PIDFile), "console.sock")
	if len(consolePath) > 107 {
		t.Fatalf("console socket path length = %d, want at most 107: %s", len(consolePath), consolePath)
	}
	if len(prepared.Generation) != 22 {
		t.Fatalf("runtime generation length = %d, want 22: %q", len(prepared.Generation), prepared.Generation)
	}
	legacyPath := filepath.Join(runtimeDir, machineID, "00000000-0000-4000-8000-000000000000", "console.sock")
	if len(legacyPath) <= 107 {
		t.Fatalf("legacy UUID fixture path length = %d, want more than 107: %s", len(legacyPath), legacyPath)
	}
	if err := os.MkdirAll(filepath.Dir(consolePath), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: consolePath, Net: "unix"})
	if err != nil {
		t.Fatalf("open compact-generation console socket: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStartRequestCarriesAcceleratorPolicy(t *testing.T) {
	request := startRequest(domain.Machine{ID: "id", Name: "node"}, domain.NetworkAttachment{}, vmbackend.StartOptions{
		Accelerator: acceleration.TCG,
	})
	if request.Accelerator != acceleration.TCG {
		t.Fatalf("start request accelerator = %q, want %q", request.Accelerator, acceleration.TCG)
	}
}

func TestQEMUStartErrorHidesRawLog(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "qemu.log")
	if err := os.WriteFile(logPath, []byte("earlier detail\nqemu-system: failed to open /dev/example: Permission denied\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("exit status 1")
	err := qemuStartError(domain.Machine{Name: "client"}, logPath, cause)
	want := "machine could not be started\n" +
		"  machine: client\n" +
		"  executable: qemu-system-x86_64\n" +
		"  QEMU log: " + logPath + "\n" +
		"  system error: exit status 1"
	if err.Error() != want || !errors.Is(err, cause) || strings.Contains(err.Error(), "failed to open") {
		t.Fatalf("start error = %q, want %q", err.Error(), want)
	}
}

func TestRequiredKVMFailureIsActionable(t *testing.T) {
	cause := errors.New("open /dev/kvm: no such file or directory")
	err := startDiagnostic(domain.Machine{Name: "node"}, &toolqemu.AccelerationError{
		Policy: acceleration.KVM, Reason: "KVM device could not be opened", Kind: toolqemu.ErrKVMUnavailable, Cause: cause,
	})
	want := "machine accelerator policy cannot be satisfied\n" +
		"  machine: node\n" +
		"  requested accelerator: kvm\n" +
		"  reason: KVM device could not be opened\n" +
		"  hint: enable KVM on this host or retry with '--accelerator auto' or '--accelerator tcg'"
	if err.Error() != want || !errors.Is(err, cause) || !errors.Is(err, toolqemu.ErrKVMUnavailable) {
		t.Fatalf("start diagnostic = %q, want %q", err, want)
	}
}

func TestQEMUStartErrorShowsOriginalErrorWhenRequested(t *testing.T) {
	t.Setenv("VM_SHOW_ORIGINAL_ERROR", "1")
	err := qemuStartError(domain.Machine{Name: "client"}, "", errors.New("exit status 1"))
	if !strings.Contains(err.Error(), "original error: exit status 1") {
		t.Fatalf("verbose start error = %q", err)
	}
}

func TestQEMUStartMissingExecutableIsClassified(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(subprocess.DebugDirectoryEnvironment, directory)
	t.Setenv("PATH", t.TempDir())
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	backend := newTestBackend(runtimeDir)
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err == nil || !strings.HasPrefix(err.Error(), "QEMU is not installed\n") {
		t.Fatalf("start error = %v", err)
	}
}

type recordingRunner struct {
	name  string
	args  []string
	files []*os.File
}

type staleRuntimeFailureRunner struct {
	cause            error
	artifactsPresent bool
}

type unrelatedPIDFailureRunner struct{ cause error }

type immediateFailureRunner struct{ cause error }

func (r immediateFailureRunner) Run(context.Context, string, []*os.File, ...string) error {
	return r.cause
}

func (r unrelatedPIDFailureRunner) Run(_ context.Context, _ string, _ []*os.File, args ...string) error {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == "-pidfile" {
			if err := os.WriteFile(args[index+1], []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
				return err
			}
			break
		}
	}
	return r.cause
}

func (r *staleRuntimeFailureRunner) Run(_ context.Context, _ string, _ []*os.File, args ...string) error {
	for index := 0; index+1 < len(args); index++ {
		var path string
		switch args[index] {
		case "-pidfile":
			path = args[index+1]
		case "-qmp":
			path = strings.TrimSuffix(strings.TrimPrefix(args[index+1], "unix:"), ",server=on,wait=off")
		case "-D":
			path = args[index+1]
		}
		if path != "" {
			if _, err := os.Lstat(path); err == nil {
				r.artifactsPresent = true
			}
		}
	}
	return r.cause
}

func TestWaitForExitAcceptsExitedProcess(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "qemu.pid")
	if err := os.WriteFile(pidFile, []byte("4194303\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitForExit(t.Context(), pidFile); err != nil {
		t.Fatal(err)
	}
}

func TestWaitForExitTreatsUnrelatedLivePIDAsExited(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "qemu.pid")
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := waitForExit(ctx, pidFile); err != nil {
		t.Fatalf("waitForExit() = %v, want unrelated process treated as exited", err)
	}
}

func TestStartClearsStaleRuntimeBeforeLaunch(t *testing.T) {
	runtimeDir := t.TempDir()
	machineDir := filepath.Join(runtimeDir, "id")
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machineDir, "qemu.pid"), []byte("4194303\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machineDir, "qemu.log"), []byte("stale log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(machineDir, "qmp.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	cause := errors.New("launch failed")
	runner := &staleRuntimeFailureRunner{cause: cause}
	backend := testBackend(t, runtimeDir, runner, &recordingQMP{})
	_, err = backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err == nil || !errors.Is(err, cause) {
		t.Fatalf("Start() error = %v, want launch failure", err)
	}
	if runner.artifactsPresent {
		t.Fatal("Start() left stale PID, QMP, or log artifacts in place before launch")
	}
}

func TestStartRejectsRuntimeParentWithOpenPermissions(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "xdg-runtime")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	backend := testBackend(t, filepath.Join(parent, "vm"), runner, &recordingQMP{})
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	want := "machine runtime directory is unsafe\n" +
		"  machine: node\n" +
		"  expected path: " + parent + "\n" +
		"  reason: directory permissions are 0755; expected 0700\n" +
		"  hint: set XDG_RUNTIME_DIR to an absolute directory owned by the current user with permissions 0700"
	if err == nil || err.Error() != want || !errors.Is(err, toolqemu.ErrUnsafeRuntimeDirectory) {
		t.Fatalf("Start() error = %q, want %q", err, want)
	}
	if runner.name != "" {
		t.Fatalf("unsafe runtime directory launched %q", runner.name)
	}
	if _, statErr := os.Stat(filepath.Join(parent, "vm")); !os.IsNotExist(statErr) {
		t.Fatalf("unsafe parent was mutated: %v", statErr)
	}
}

func TestStartRejectsSymlinkedRuntimeDirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	runtimeDir := filepath.Join(parent, "vm")
	if err := os.Symlink(target, runtimeDir); err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	backend := testBackend(t, runtimeDir, runner, &recordingQMP{})
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	want := "machine runtime directory is unsafe\n" +
		"  machine: node\n" +
		"  expected path: " + runtimeDir + "\n" +
		"  reason: expected a directory; found symbolic link\n" +
		"  hint: set XDG_RUNTIME_DIR to an absolute directory owned by the current user with permissions 0700"
	if err == nil || err.Error() != want || !errors.Is(err, toolqemu.ErrUnsafeRuntimeDirectory) {
		t.Fatalf("Start() error = %q, want %q", err, want)
	}
	if runner.name != "" {
		t.Fatalf("symlinked runtime directory launched %q", runner.name)
	}
	if _, statErr := os.Stat(filepath.Join(target, "id")); !os.IsNotExist(statErr) {
		t.Fatalf("symlink target was mutated: %v", statErr)
	}
}

func TestStartRejectsSymlinkedMachineRuntimeDirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	machineDir := filepath.Join(runtimeDir, "id")
	if err := os.Symlink(target, machineDir); err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	backend := testBackend(t, runtimeDir, runner, &recordingQMP{})
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	want := "machine runtime directory is unsafe\n" +
		"  machine: node\n" +
		"  expected path: " + machineDir + "\n" +
		"  reason: expected a directory; found symbolic link\n" +
		"  hint: set XDG_RUNTIME_DIR to an absolute directory owned by the current user with permissions 0700"
	if err == nil || err.Error() != want || !errors.Is(err, toolqemu.ErrUnsafeRuntimeDirectory) {
		t.Fatalf("Start() error = %q, want %q", err, want)
	}
	if runner.name != "" {
		t.Fatalf("symlinked machine runtime directory launched %q", runner.name)
	}
	if _, statErr := os.Stat(filepath.Join(target, "qemu.pid")); !os.IsNotExist(statErr) {
		t.Fatalf("symlink target was mutated: %v", statErr)
	}
}

func TestStartFailureRejectsUnrelatedLivePID(t *testing.T) {
	cause := errors.New("launch failed")
	backend := testBackend(t, t.TempDir(), unrelatedPIDFailureRunner{cause: cause}, &recordingQMP{})
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err == nil || !errors.Is(err, cause) {
		t.Fatalf("Start() error = %v, want launch failure", err)
	}
}

func TestStartDiagnosesStaleRuntimePathRemoval(t *testing.T) {
	runtimeDir := t.TempDir()
	qmpPath := filepath.Join(runtimeDir, "id", "qmp.sock")
	if err := os.MkdirAll(qmpPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qmpPath, "entry"), []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := testBackend(t, runtimeDir, &recordingRunner{}, &recordingQMP{})
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	want := "stale machine runtime path cannot be removed\n" +
		"  machine: node\n" +
		"  runtime artifact: QMP socket\n" +
		"  expected path: " + qmpPath + "\n" +
		"  reason: filesystem error\n" +
		"  system error: is a directory"
	if err == nil || err.Error() != want {
		t.Fatalf("Start() error = %q, want %q", err, want)
	}
}

func (r *recordingRunner) Run(_ context.Context, name string, files []*os.File, args ...string) error {
	r.name, r.args, r.files = name, args, files
	return nil
}

type recordingQMP struct {
	socket      string
	command     string
	nic         *toolqemu.NIC
	output      string
	err         error
	observation toolqemu.NICObservation
	removed     *toolqemu.NIC
	bootDevice  string
	bootIndex   int
}

func (q *recordingQMP) SetBootIndex(_ context.Context, socket, deviceID string, bootIndex int) error {
	q.socket, q.bootDevice, q.bootIndex = socket, deviceID, bootIndex
	return q.err
}

func (q *recordingQMP) AttachNIC(_ context.Context, socket string, nic toolqemu.NIC) error {
	q.socket = socket
	q.nic = &nic
	return q.err
}

func (q *recordingQMP) ObserveNIC(_ context.Context, socket string, nic toolqemu.NIC) (toolqemu.NICObservation, error) {
	q.socket = socket
	q.nic = &nic
	return q.observation, q.err
}

func (q *recordingQMP) RemoveNICBackend(_ context.Context, socket string, nic toolqemu.NIC) error {
	q.socket = socket
	q.removed = &nic
	return q.err
}

func testBackend(t *testing.T, runtimeDir string, runner toolqemu.Runner, monitor toolqemu.Monitor) *Backend {
	t.Helper()
	if info, err := os.Lstat(runtimeDir); err == nil && info.IsDir() {
		if err := os.Chmod(runtimeDir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	live := toolqemu.NewLive(runtimeDir)
	live.NativeExecutable = func(name string) (string, error) { return name, nil }
	live.Egress = &recordingEgress{}
	live.VersionOutput = func(context.Context, subprocess.Spec) ([]byte, error) {
		return []byte("QEMU emulator version 10.2.1\n"), nil
	}
	live.HostArchitecture = "amd64"
	live.KVMProbe = func() error { return nil }
	live.InspectProcess = nil
	if runner != nil {
		live.Runner = runner
	}
	if monitor != nil {
		live.Monitor = monitor
	}
	if _, ok := runner.(*recordingRunner); ok {
		return newTestBackendWithClient(commandRecordingClient{Live: live})
	}
	return newTestBackendWithClient(live)
}

func (q *recordingQMP) HumanMonitorCommand(_ context.Context, socket, command string) (string, error) {
	q.socket, q.command = socket, command
	return q.output, nil
}

func (q *recordingQMP) Execute(_ context.Context, socket, command string) error {
	q.socket, q.command = socket, command
	return q.err
}

func TestStartRequestUsesOnlySelectedNetworkBoot(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		for _, testCase := range []struct {
			name    string
			image   bool
			pending bool
		}{
			{name: "disk image"},
			{name: "initial image request", image: true, pending: true},
			{name: "consumed image request", image: true},
			{name: "explicit disk selection", image: true},
			{name: "explicit network request", pending: true},
			{name: "new network request after installation", image: true, pending: true},
		} {
			t.Run(arch+"/"+testCase.name, func(t *testing.T) {
				request := startRequest(domain.Machine{
					Arch: arch, BootOnceNetwork: testCase.image,
					BootSetting: testNetworkSetting(testCase.pending),
				}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
				if request.BootOnceNetwork != testCase.pending {
					t.Fatalf("launch network boot = %t, want selected request %t (image default %t)",
						request.BootOnceNetwork, testCase.pending, testCase.image)
				}
			})
		}
	}
}

func TestStartBuildsDirectQEMUCommand(t *testing.T) {
	runner := &recordingRunner{}
	monitor := &recordingQMP{}
	backend := testBackend(t, t.TempDir(), runner, monitor)
	machine := domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 4, MemoryMiB: 4096, DiskPath: "/images/node.qcow2", ConfigDrivePath: "/machines/id/config-drive.img", BootSetting: testNetworkSetting(true), VsockCID: 42,
		Volumes: []domain.VolumeAttachment{
			{VolumeID: "aa000000-0000-4000-8000-000000000031", Type: domain.VolumeTypeData, Path: "/volumes/data.raw"},
			{VolumeID: "bb000000-0000-4000-8000-000000000031", Type: domain.VolumeTypeMedia, Path: "/volumes/media.raw", ReadOnly: true, OwnerBMCID: "bmc-id", OwnerTargetID: "target-id"},
		}}
	attachment := domain.NetworkAttachment{NICs: []domain.NICAttachment{{Tap: "vmtabcdef"}}, AllowEgress: true}
	runtime, err := backend.Start(t.Context(), machine, attachment, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if runner.name != "qemu-system-x86_64" {
		t.Fatalf("executable = %q", runner.name)
	}
	joined := strings.Join(runner.args, " ")
	for _, want := range []string{"q35,accel=kvm", "-smp 4", "-m 4096", "/images/node.qcow2", "file=/machines/id/config-drive.img,if=none,id=vm-config-disk,format=raw,readonly=on", "file=/volumes/data.raw,if=none,id=vm-volume-0,format=raw", "serial=aa000000000040008000", "file=/volumes/media.raw,if=none,id=vm-volume-1,format=raw,readonly=on", "serial=" + domain.MediaVolumeSerial("bmc-id", "target-id", 0), runtime.QMPPath, "ifname=vmtabcdef", "stream,id=egress", "bootindex=2", "bootindex=1", "strict=on", "pcie-root-port,id=vm-pci-bus-5", "id=nic-device-0,bus=vm-pci-bus-5,addr=0x0.0", "bus=vm-pci-bus-6,addr=0x0.0,multifunction=on,netdev=egress", "bus=vm-pci-bus-7,addr=0x0.0,multifunction=on,guest-cid=42"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("QEMU args missing %q: %s", want, joined)
		}
	}
	if !strings.Contains(joined, " -S") {
		t.Fatal("x86 one-shot network boot was not prepared for QMP disarm")
	}
	if monitor.bootDevice != "nic-device-0" || monitor.bootIndex != -1 || monitor.command != "cont" {
		t.Fatalf("one-shot boot QMP state = device %q, index %d, command %q", monitor.bootDevice, monitor.bootIndex, monitor.command)
	}
}

func TestStartReappliesPortPublicationsToEgress(t *testing.T) {
	runner := &recordingRunner{}
	backend := testBackend(t, t.TempDir(), runner, &recordingQMP{})
	machine := domain.Machine{
		ID: "id", Name: "web", Arch: "x86_64", CPUs: 1, MemoryMiB: 512, AllowEgress: true,
		Publications: []domain.PortPublication{{ListenAddress: "127.0.0.1", HostPort: 8888, GuestPort: 80, Protocol: "tcp"}},
	}
	if _, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{AllowEgress: true}, vmbackend.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	live := backend.Client.(commandRecordingClient).Live
	forwards := live.Egress.(*recordingEgress).forwards
	if len(forwards) != 1 || forwards[0].HostPort != 8888 || forwards[0].GuestPort != 80 {
		t.Fatalf("passt publications = %+v", forwards)
	}
	if strings.Contains(strings.Join(runner.args, " "), "hostfwd=") {
		t.Fatal("SLIRP publication leaked into passt QEMU command")
	}

}

func TestPublishAndUnpublishUseEgressHMPCommands(t *testing.T) {
	q := &recordingQMP{output: "host forwarding rule for tcp:127.0.0.1:8888 removed\r\n"}
	backend := testBackend(t, "", nil, q)
	machine := domain.Machine{Name: "web", Runtime: &domain.Runtime{QMPPath: "/qmp"}}
	publication := domain.PortPublication{ListenAddress: "127.0.0.1", HostPort: 8888, GuestPort: 80, Protocol: "tcp"}
	q.output = ""
	if err := backend.Publish(t.Context(), machine, publication); err != nil {
		t.Fatal(err)
	}
	if q.command != "hostfwd_add egress tcp:127.0.0.1:8888-:80" {
		t.Fatalf("publish command = %q", q.command)
	}
	q.output = "host forwarding rule for tcp:127.0.0.1:8888 removed\r\n"
	if err := backend.Unpublish(t.Context(), machine, publication); err != nil {
		t.Fatal(err)
	}
	if q.command != "hostfwd_remove egress tcp:127.0.0.1:8888" {
		t.Fatalf("unpublish command = %q", q.command)
	}
}

func TestStartPassesTapFileDescriptorAndPersistsNetworkNamespace(t *testing.T) {
	runner := &recordingRunner{}
	backend := testBackend(t, t.TempDir(), runner, &recordingQMP{})
	machine := domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}
	tap, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{NICs: []domain.NICAttachment{{NetworkID: "network-id", Tap: "vmttest", NamespacePID: 4242, TapFile: tap}}}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if runner.name != "qemu-system-x86_64" {
		t.Fatalf("executable = %q, want direct QEMU", runner.name)
	}
	joined := strings.Join(runner.args, " ")
	for _, want := range []string{"tap,id=nic-netdev-0,fd=3", "id=nic-device-0,bus=vm-pci-bus-1,addr=0x0.0,multifunction=on,netdev=nic-netdev-0"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("namespaced QEMU args missing %q: %s", want, joined)
		}
	}
	if len(runner.files) != 1 || runtime.NamespacePID != 4242 || len(runtime.NICs) != 1 || runtime.NICs[0].NamespacePID != 4242 || runtime.NetworkTopologyVersion != toolqemu.NetworkTopologyVersion {
		t.Fatalf("runtime/files = %#v/%d, want one TAP and per-network namespace", runtime, len(runner.files))
	}
}

func TestStartRetainsTapCloseFailureAfterLaunchFailure(t *testing.T) {
	launchErr := errors.New("launch failed")
	backend := testBackend(t, t.TempDir(), immediateFailureRunner{cause: launchErr}, &recordingQMP{})
	tap, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	if err := tap.Close(); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}
	_, err = backend.Start(t.Context(), machine, domain.NetworkAttachment{NICs: []domain.NICAttachment{{Tap: "vmttest", TapFile: tap}}}, vmbackend.StartOptions{})
	if !errors.Is(err, launchErr) || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Start error = %v, want launch and TAP close failures", err)
	}
}

func TestStartPassesOrderedMultiNICFileDescriptors(t *testing.T) {
	runner := &recordingRunner{}
	backend := testBackend(t, t.TempDir(), runner, &recordingQMP{})
	machine := domain.Machine{
		ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512, AllowEgress: true,
		NICs: []domain.MachineNIC{
			{NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:11"},
			{NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:12"},
		},
	}
	first, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	attachment := domain.NetworkAttachment{
		NICs: []domain.NICAttachment{
			{NetworkID: "admin-id", Tap: "tap-admin", NamespacePID: 4242, TapFile: first},
			{NetworkID: "data-id", Tap: "tap-data", NamespacePID: 4343, TapFile: second},
		},
		AllowEgress: true,
	}
	runtime, err := backend.Start(t.Context(), machine, attachment, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.args, " ")
	for _, want := range []string{
		"tap,id=nic-netdev-0,fd=3", "id=nic-device-0,bus=vm-pci-bus-1,addr=0x0.0,multifunction=on,netdev=nic-netdev-0,mac=02:00:00:00:00:11",
		"tap,id=nic-netdev-1,fd=4", "id=nic-device-1,bus=vm-pci-bus-2,addr=0x0.0,multifunction=on,netdev=nic-netdev-1,mac=02:00:00:00:00:12", "bus=vm-pci-bus-3,addr=0x0.0,multifunction=on,netdev=egress",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("multi-NIC QEMU args missing %q: %s", want, joined)
		}
	}
	if len(runner.files) != 2 || len(runtime.NICs) != 2 || runtime.NICs[1].Tap != "tap-data" || runtime.NICs[0].NamespacePID != 4242 || runtime.NICs[1].NamespacePID != 4343 {
		t.Fatalf("files/runtime = %d %#v", len(runner.files), runtime)
	}
}

func TestAttachNetworkPassesStableSlotAndTapDescriptorToQMP(t *testing.T) {
	q := &recordingQMP{}
	backend := testBackend(t, "", nil, q)
	tap, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Arch: "x86_64", Runtime: &domain.Runtime{QMPPath: "/run/qmp.sock", NetworkTopologyVersion: 1},
	}
	nic := domain.MachineNIC{AttachmentID: "data-id", Slot: 2, NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02"}
	planned, planErr := toolqemu.PlanHardware(toolqemu.StartRequest{Name: machine.Name, NICs: []toolqemu.NIC{{AttachmentID: nic.AttachmentID, Slot: nic.Slot}}})
	if planErr != nil {
		t.Fatal(planErr)
	}
	machine.Runtime.NetworkTopologyVersion = toolqemu.NetworkTopologyVersion
	machine.Runtime.Hardware = planned.Hardware

	runtimeNIC, err := backend.AttachNetwork(t.Context(), machine, nic, domain.NICAttachment{
		AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID, Tap: "tap-data", NamespacePID: 4242, TapFile: tap,
	})
	if err != nil {
		t.Fatal(err)
	}
	if q.socket != "/run/qmp.sock" || q.nic == nil || q.nic.Slot != 2 || q.nic.DeviceID != "nic-device-2" || q.nic.NetdevID != "nic-netdev-2" || q.nic.File != tap {
		t.Fatalf("QMP attach = socket %q NIC %#v", q.socket, q.nic)
	}
	if runtimeNIC.Phase != domain.RuntimeNICAttached || runtimeNIC.Tap != "tap-data" || runtimeNIC.NamespacePID != 4242 {
		t.Fatalf("runtime NIC = %#v", runtimeNIC)
	}
	if _, err := tap.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("TAP descriptor after attach = %v, want closed", err)
	}
}

func TestNetworkAttachmentObservationAndCleanupUseSavedQMPIdentity(t *testing.T) {
	q := &recordingQMP{observation: toolqemu.NICObservation{DevicePresent: true, NetdevID: "nic-netdev-2"}}
	backend := testBackend(t, "", nil, q)
	machine := domain.Machine{ID: "machine-id", Name: "node", Runtime: &domain.Runtime{QMPPath: "/run/qmp.sock"}}
	nic := domain.RuntimeNIC{Slot: 2, DeviceID: "nic-device-2", NetdevID: "nic-netdev-2"}
	observation, err := backend.ObserveNetworkAttachment(t.Context(), machine, nic)
	if err != nil {
		t.Fatal(err)
	}
	if !observation.DevicePresent || observation.NetdevID != nic.NetdevID || q.nic == nil || q.nic.DeviceID != nic.DeviceID {
		t.Fatalf("observation/QMP NIC = %#v, %#v", observation, q.nic)
	}
	if err := backend.RemoveNetworkAttachmentBackend(t.Context(), machine, nic); err != nil {
		t.Fatal(err)
	}
	if q.removed == nil || q.removed.NetdevID != nic.NetdevID || q.socket != machine.Runtime.QMPPath {
		t.Fatalf("removed QMP NIC/socket = %#v, %q", q.removed, q.socket)
	}
}

func TestLifecycleUsesQMP(t *testing.T) {
	q := &recordingQMP{}
	backend := testBackend(t, "", nil, q)
	machine := domain.Machine{Name: "node", Runtime: &domain.Runtime{QMPPath: "/run/qmp.sock"}}
	if err := backend.Freeze(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if q.socket != "/run/qmp.sock" || q.command != "stop" {
		t.Fatalf("QMP call = %q %q", q.socket, q.command)
	}
	if err := backend.Unfreeze(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if q.command != "cont" {
		t.Fatalf("unfreeze QMP command = %q", q.command)
	}
	pidFile := filepath.Join(t.TempDir(), "qemu.pid")
	if err := os.WriteFile(pidFile, []byte("4194303\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	machine.Runtime.PIDFile = pidFile
	if err := backend.Stop(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if q.command != "system_powerdown" {
		t.Fatalf("stop QMP command = %q", q.command)
	}
}

func TestLifecycleQMPFailuresAreStructured(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "missing", err: os.ErrNotExist, want: "control socket was not found"},
		{name: "permission", err: os.ErrPermission, want: "control socket cannot be opened"},
		{name: "timeout", err: context.DeadlineExceeded, want: "operation timed out"},
		{name: "other", err: errors.New("transport failed"), want: "control channel is unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend := testBackend(t, "", nil, &recordingQMP{err: test.err})
			machine := domain.Machine{Name: "node", Runtime: &domain.Runtime{QMPPath: "/state/qmp.sock"}}
			err := backend.Unfreeze(t.Context(), machine)
			if err == nil || !strings.Contains(err.Error(), test.want) || !errors.Is(err, test.err) {
				t.Fatalf("Unfreeze error = %v", err)
			}
		})
	}
	backend := testBackend(t, "", nil, &recordingQMP{})
	if err := backend.Unfreeze(t.Context(), domain.Machine{Name: "node"}); err == nil || !strings.Contains(err.Error(), "runtime information is incomplete") {
		t.Fatalf("missing runtime error = %v", err)
	}
}

func TestKillImmediatelyQuitsQEMU(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "qemu.pid")
	if err := os.WriteFile(pidFile, []byte("4194303\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := &recordingQMP{}
	backend := testBackend(t, "", nil, q)
	machine := domain.Machine{Name: "node", Runtime: &domain.Runtime{PIDFile: pidFile, QMPPath: "/run/qmp.sock"}}
	if err := backend.Kill(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if q.socket != "/run/qmp.sock" || q.command != "quit" {
		t.Fatalf("QMP call = %q %q, want quit", q.socket, q.command)
	}
}

func TestCommandAppliesHardwareProfile(t *testing.T) {
	runner := &recordingRunner{}
	backend := testBackend(t, t.TempDir(), runner, &recordingQMP{})
	machine := domain.Machine{
		ID: "id", Name: "arm", Arch: "aarch64", MachineType: "virt", CPUModel: "max",
		NICModel: "e1000", Firmware: "/firmware/aavmf.fd", CPUs: 2, MemoryMiB: 1024,
	}
	runtime, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{NICs: []domain.NICAttachment{{Tap: "vmttest"}}}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.SerialPath == "" || !strings.Contains(strings.Join(runner.args, " "), "chardev:serial-console") || !strings.Contains(strings.Join(runner.args, " "), "console.sock") {
		t.Fatalf("ordinary runtime does not record its serial console: runtime=%#v args=%q", runtime, runner.args)
	}
	joined := strings.Join(runner.args, " ")
	for _, want := range []string{"virt,accel=tcg", "-cpu max", "-bios /firmware/aavmf.fd", "e1000,id=nic-device-0,bus=vm-pci-bus-1,addr=0x0.0"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("profiled QEMU args missing %q: %s", want, joined)
		}
	}
}

func TestStartExposesOnlyRegisteredProbeTransports(t *testing.T) {
	runner := &recordingRunner{}
	runtimeDir := t.TempDir()
	machineDir := filepath.Join(runtimeDir, "id")
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"guest-agent.sock", "serial.log", "console.sock"} {
		if err := os.WriteFile(filepath.Join(machineDir, name), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	backend := testBackend(t, runtimeDir, runner, &recordingQMP{})
	machine := domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512, Probes: &domain.ProbeRegistration{
		Readiness: &domain.ProbeSpec{Provider: "cloud-init"}, Health: &domain.ProbeSpec{Provider: "guest-agent"},
	}}
	runtime, err := backend.Start(t.Context(), machine, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.BootID == "" || runtime.GuestAgentPath == "" || runtime.SerialPath == "" {
		t.Fatalf("runtime = %#v", runtime)
	}
	joined := strings.Join(runner.args, " ")
	for _, want := range []string{"org.qemu.guest_agent.0", runtime.GuestAgentPath, "chardev:serial-console", runtime.SerialPath, "console.sock"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("QEMU args missing %q: %s", want, joined)
		}
	}
	for _, path := range []string{runtime.GuestAgentPath, runtime.SerialPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("stale socket %q not removed: %v", path, err)
		}
	}
}

// Command tests replace process creation; execution observation is supplied by
// the fixture rather than consulting a PID file that the runner never creates.
type commandRecordingClient struct{ *toolqemu.Live }

func (c commandRecordingClient) RuntimeState(context.Context, toolqemu.Target) (toolqemu.RuntimeState, error) {
	return toolqemu.RuntimeRunning, nil
}

func TestStartDoesNotCompleteWhileObservedRuntimeIsPaused(t *testing.T) {
	client := qemudry.NewScripted(qemudry.New(t.TempDir()), qemudry.ResponseScript{
		RuntimeState: []qemudry.RuntimeStateResponse{
			func(context.Context, toolqemu.Target, func(context.Context, toolqemu.Target) (toolqemu.RuntimeState, error)) (toolqemu.RuntimeState, error) {
				return toolqemu.RuntimePaused, nil
			},
		},
	})
	runtime, err := NewWithClient(client).Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{}, vmbackend.StartOptions{})
	want := "machine launch has not begun executing\n  machine: node\n  observed execution state: paused"
	if runtime != nil || err == nil || err.Error() != want {
		t.Fatalf("runtime=%+v error=%v, want %q", runtime, err, want)
	}
	if err := client.VerifyResponsesConsumed(); err != nil {
		t.Fatal(err)
	}
}

type recordingEgress struct {
	forwards      []passt.Forward
	starts, stops int
}

func (e *recordingEgress) Start(_ context.Context, _ string, f []passt.Forward) error {
	e.starts++
	e.forwards = f
	return nil
}
func (e *recordingEgress) Stop(context.Context, string) error                      { e.stops++; return nil }
func (*recordingEgress) Managed(string) (bool, error)                              { return false, nil }
func (*recordingEgress) Update(context.Context, string, passt.Forward, bool) error { return nil }
func (*recordingEgress) Present(context.Context, string, passt.Forward) (bool, error) {
	return false, nil
}

func TestFailedQEMULaunchStopsPasst(t *testing.T) {
	cause := errors.New("QEMU launch failed")
	backend := testBackend(t, t.TempDir(), immediateFailureRunner{cause: cause}, &recordingQMP{})
	live := backend.Client.(*toolqemu.Live)
	manager := live.Egress.(*recordingEgress)
	_, err := backend.Start(t.Context(), domain.Machine{ID: "id", Name: "node", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}, domain.NetworkAttachment{AllowEgress: true}, vmbackend.StartOptions{})
	if !errors.Is(err, cause) {
		t.Fatalf("lost launch cause: %v", err)
	}
	if manager.starts != 1 || manager.stops != 1 {
		t.Fatalf("helper starts=%d stops=%d", manager.starts, manager.stops)
	}
}

func newTestBackend(dir string, configs ...vmdconfig.VMDConfig) *Backend {
	b := New(dir, configs...)
	b.resolveRuntime = func(context.Context, *domain.QEMURuntime) (*domain.QEMURuntime, error) { return nil, nil }
	b.Client.(*toolqemu.Live).NativeExecutable = func(name string) (string, error) { return name, nil }
	return b
}
func newTestBackendWithClient(client toolqemu.Client, configs ...vmdconfig.VMDConfig) *Backend {
	b := NewWithClient(client, configs...)
	b.resolveRuntime = func(context.Context, *domain.QEMURuntime) (*domain.QEMURuntime, error) { return nil, nil }
	return b
}
