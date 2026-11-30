// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	qemudry "github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/reconcile"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

const unresolvedPIDQEMUHelperMode = "VM_RECOVERY_TEST_UNRESOLVED_PID_QEMU"

type unresolvedPIDQEMURunner struct {
	mu          sync.Mutex
	done        chan struct{}
	launcherErr error
	publication *os.File
}

func (r *unresolvedPIDQEMURunner) Run(ctx context.Context, name string, _ []*os.File, arguments ...string) error {
	r.mu.Lock()
	if r.done != nil {
		r.mu.Unlock()
		return errors.New("fake QEMU launcher started more than once")
	}
	r.mu.Unlock()
	publicationReader, publicationWriter, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create fake QEMU PID publication gate: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return errors.Join(fmt.Errorf("locate recovery test executable: %w", err), publicationReader.Close(), publicationWriter.Close())
	}
	commandArguments := append([]string{"-test.run=^TestUnresolvedPIDQEMUHelper$", "--"}, arguments...)
	command := exec.Command(executable, commandArguments...) // #nosec G204 -- this launches the current recovery-test binary as a fake QEMU process
	command.Args[0] = name
	command.Env = unresolvedPIDQEMUHelperEnvironment("launcher")
	command.ExtraFiles = []*os.File{publicationReader}
	if err := command.Start(); err != nil {
		return errors.Join(fmt.Errorf("start fake QEMU launcher: %w", err), publicationReader.Close(), publicationWriter.Close())
	}
	if err := publicationReader.Close(); err != nil {
		killErr := command.Process.Kill()
		waitErr := command.Wait()
		return errors.Join(fmt.Errorf("close parent copy of fake QEMU PID publication gate: %w", err), killErr, waitErr, publicationWriter.Close())
	}

	r.mu.Lock()
	r.done = make(chan struct{})
	r.publication = publicationWriter
	done := r.done
	r.mu.Unlock()
	go func() {
		waitErr := command.Wait()
		r.mu.Lock()
		r.launcherErr = waitErr
		close(done)
		r.mu.Unlock()
	}()

	return action.Do(ctx, "wait for fake QEMU PID publication", func() error {
		return r.Wait(ctx)
	})
}

func (r *unresolvedPIDQEMURunner) PublishPID() error {
	r.mu.Lock()
	publication := r.publication
	r.publication = nil
	r.mu.Unlock()
	if publication == nil {
		return nil
	}
	_, writeErr := publication.Write([]byte{1})
	closeErr := publication.Close()
	if writeErr != nil {
		writeErr = fmt.Errorf("release fake QEMU PID publication: %w", writeErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("close fake QEMU PID publication gate: %w", closeErr)
	}
	return errors.Join(writeErr, closeErr)
}

func (r *unresolvedPIDQEMURunner) Wait(ctx context.Context) error {
	r.mu.Lock()
	done := r.done
	r.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.launcherErr
	}
}

type unresolvedPIDQEMUMonitor struct {
	pidFile string
}

func (m unresolvedPIDQEMUMonitor) Execute(_ context.Context, _ string, command string) error {
	if command != "quit" {
		return fmt.Errorf("unexpected fake QEMU monitor command %q", command)
	}
	pid, err := unresolvedPIDQEMUPID(m.pidFile)
	if err != nil {
		return err
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop fake QEMU process %d: %w", pid, err)
	}
	return nil
}

func (unresolvedPIDQEMUMonitor) HumanMonitorCommand(context.Context, string, string) (string, error) {
	return "", nil
}

func unresolvedPIDQEMUPID(pidFile string) (int, error) {
	data, err := os.ReadFile(pidFile) // #nosec G304 -- the path belongs to this test's private temporary directory
	if err != nil {
		return 0, fmt.Errorf("read fake QEMU PID file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("parse fake QEMU PID file %q: %w", pidFile, err)
	}
	if pid < 1 {
		return 0, fmt.Errorf("parse fake QEMU PID file %q: PID must be positive", pidFile)
	}
	return pid, nil
}

func unresolvedPIDQEMUHelperEnvironment(mode string) []string {
	prefix := unresolvedPIDQEMUHelperMode + "="
	environment := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, prefix) {
			environment = append(environment, entry)
		}
	}
	return append(environment, prefix+mode)
}

func unresolvedPIDQEMUArgument(name string) (string, error) {
	for index := 0; index+1 < len(os.Args); index++ {
		if os.Args[index] == name {
			return os.Args[index+1], nil
		}
	}
	return "", fmt.Errorf("fake QEMU argument %q is missing", name)
}

func TestUnresolvedPIDQEMUHelper(t *testing.T) {
	mode := os.Getenv(unresolvedPIDQEMUHelperMode)
	if mode == "" {
		return
	}
	pidFile, err := unresolvedPIDQEMUArgument("-pidfile")
	if err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "launcher":
		unresolvedPIDQEMULaunchDaemon(t)
	case "daemon":
		publication := os.NewFile(3, "fake-qemu-pid-publication")
		if publication == nil {
			t.Fatal("fake QEMU PID publication descriptor is unavailable")
		}
		gate := []byte{0}
		if _, err := io.ReadFull(publication, gate); err != nil {
			t.Fatal(err)
		}
		if err := publication.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ready := os.NewFile(4, "fake-qemu-ready")
		if ready == nil {
			t.Fatal("fake QEMU readiness descriptor is unavailable")
		}
		if _, err := ready.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if err := ready.Close(); err != nil {
			t.Fatal(err)
		}
		select {}
	default:
		t.Fatalf("unknown fake QEMU helper mode %q", mode)
	}
}

func unresolvedPIDQEMULaunchDaemon(t *testing.T) {
	t.Helper()
	publication := os.NewFile(3, "fake-qemu-pid-publication")
	if publication == nil {
		t.Fatal("fake QEMU PID publication descriptor is unavailable")
	}
	executable, err := os.Executable()
	if err != nil {
		if closeErr := publication.Close(); closeErr != nil {
			t.Errorf("close fake QEMU PID publication descriptor: %v", closeErr)
		}
		t.Fatal(err)
	}
	readyReader, readyWriter, err := os.Pipe()
	if err != nil {
		if closeErr := publication.Close(); closeErr != nil {
			t.Errorf("close fake QEMU PID publication descriptor: %v", closeErr)
		}
		t.Fatal(err)
	}
	arguments := append([]string{"-test.run=^TestUnresolvedPIDQEMUHelper$"}, os.Args[2:]...)
	command := exec.Command(executable, arguments...) // #nosec G204 -- this launches the current recovery-test binary as a fake QEMU daemon
	command.Args[0] = os.Args[0]
	command.Env = unresolvedPIDQEMUHelperEnvironment("daemon")
	command.ExtraFiles = []*os.File{publication, readyWriter}
	if err := command.Start(); err != nil {
		if closeErr := errors.Join(publication.Close(), readyReader.Close(), readyWriter.Close()); closeErr != nil {
			t.Errorf("close fake QEMU helper descriptors: %v", closeErr)
		}
		t.Fatal(err)
	}
	if err := errors.Join(publication.Close(), readyWriter.Close()); err != nil {
		if killErr := command.Process.Kill(); killErr != nil {
			t.Errorf("kill fake QEMU daemon: %v", killErr)
		}
		if closeErr := readyReader.Close(); closeErr != nil {
			t.Errorf("close fake QEMU readiness reader: %v", closeErr)
		}
		t.Fatal(err)
	}
	ready := []byte{0}
	_, readErr := io.ReadFull(readyReader, ready)
	closeErr := readyReader.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		t.Fatal(err)
	}
}

func cleanupUnresolvedPIDQEMU(pidFile string) error {
	identity, alive, err := toolqemu.InspectProcess(pidFile)
	if err != nil {
		return err
	}
	var killErr error
	if alive {
		if err := syscall.Kill(identity.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			killErr = err
		}
	}
	removeErr := os.Remove(pidFile)
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	return errors.Join(killErr, removeErr)
}

type pendingRuntimePromotionObserver struct {
	store    *state.Store
	identity domain.ProcessIdentity
	kills    int
}

func (o *pendingRuntimePromotionObserver) Alive(context.Context, domain.Machine) (bool, error) {
	return true, nil
}

func (o *pendingRuntimePromotionObserver) RuntimeIdentity(ctx context.Context, machine domain.Machine) (domain.ProcessIdentity, bool, error) {
	_, err := o.store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		current.State = domain.MachineRunning
		current.Runtime.Phase = domain.RuntimeRunning
		return nil
	})
	return o.identity, true, err
}

func (o *pendingRuntimePromotionObserver) Kill(context.Context, domain.Machine) error {
	o.kills++
	return nil
}

func TestReconcileDoesNotKillPendingRuntimePromotedWhileItWasObserved(t *testing.T) {
	directory := t.TempDir()
	reconcileStore := state.MustNew(directory)
	promotionStore := state.MustNew(directory)
	t.Cleanup(func() {
		if err := errors.Join(promotionStore.Close(), reconcileStore.Close()); err != nil {
			t.Error(err)
		}
	})
	machine := domain.Machine{
		ID: "promoted-pending-machine", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{
			Generation: "runtime-generation", Phase: domain.RuntimeLaunching,
			PIDFile: "/runtime/pending/qemu.pid", QMPPath: "/runtime/pending/qmp.sock",
		},
	}
	if err := reconcileStore.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	observer := &pendingRuntimePromotionObserver{
		store: promotionStore,
		identity: domain.ProcessIdentity{
			PID: 4242, StartTime: 73, HostBootID: "host-boot",
		},
	}

	if err := newMachineRecovery(reconcileStore, nil, observer).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	stored, err := reconcileStore.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != domain.MachineRunning || stored.Runtime == nil || stored.Runtime.Phase != domain.RuntimeRunning {
		t.Fatalf("promoted runtime after reconciliation = %#v, want running runtime", stored)
	}
	if observer.kills != 0 {
		t.Fatalf("reconciliation killed a runtime promoted while it was observed %d times", observer.kills)
	}
}

func TestReconcileCleansPendingRuntimeAfterWorkerCrash(t *testing.T) {
	const machineID = "pending-machine"
	runtimeDir := t.TempDir()
	store := state.MustNew(t.TempDir())
	machine := domain.Machine{
		ID: machineID, Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{
			PIDFile: filepath.Join(runtimeDir, machineID, "qemu.pid"),
			QMPPath: filepath.Join(runtimeDir, machineID, "qmp.sock"),
			LogPath: filepath.Join(runtimeDir, machineID, "qemu.log"),
			NICs: []domain.RuntimeNIC{{
				AttachmentID: "network-id", NetworkID: "network-id", Tap: "vmtap0",
				NamespacePID: 41, Phase: domain.RuntimeNICPrepared,
			}},
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	client := qemudry.New(runtimeDir)
	injector := recoverymatrix.NewInjector(recoverymatrix.Injection{Occurrence: 1, Phase: recoverymatrix.After})
	_, err := client.Start(action.WithController(t.Context(), injector), toolqemu.StartRequest{
		ID: machineID, Name: machine.Name, Architecture: "x86_64", CPUs: 1, MemoryMiB: 512,
	})
	if !errors.Is(err, recoverymatrix.ErrInjected) {
		t.Fatalf("Start() error = %v, want injected post-launch failure", err)
	}
	if want := []string{"start QEMU process"}; !reflect.DeepEqual(injector.Plan(), want) {
		t.Fatalf("injected action plan = %#v, want %#v", injector.Plan(), want)
	}
	if runtime := client.Machines()[machineID]; runtime.State != toolqemu.RuntimeRunning {
		t.Fatalf("QEMU runtime after simulated worker crash = %#v, want running", runtime)
	}

	backend := qemubackend.NewWithClient(client)
	network := &recordingNetwork{}
	if err := newMachineRecovery(store, network, backend).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	reconciled, err := store.Resolve(t.Context(), machineID)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.State != domain.MachineStopped || reconciled.Runtime != nil {
		t.Fatalf("reconciled machine = %#v, want stopped machine without pending runtime", reconciled)
	}
	if runtime := client.Machines()[machineID]; runtime.State != toolqemu.RuntimeStopped {
		t.Fatalf("QEMU runtime after reconciliation = %#v, want stopped", runtime)
	}
	if len(network.released) != 1 || len(network.released[0].NICs) != 1 || network.released[0].NICs[0].Tap != "vmtap0" || network.released[0].NICs[0].NamespacePID != 41 {
		t.Fatalf("released pending runtime networking = %#v", network.released)
	}
}

func TestReconcileDoesNotForgetQEMUBeforePIDPublication(t *testing.T) {
	const machineID = "unresolved-pid-machine"
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &unresolvedPIDQEMURunner{}
	request := toolqemu.StartRequest{
		ID: machineID, Name: "node", Architecture: "x86_64", MachineType: "q35,accel=tcg",
		CPUs: 1, MemoryMiB: 512,
	}
	client := &toolqemu.Live{
		RuntimeDir: runtimeDir, HostArchitecture: "amd64", Runner: runner,
		NativeExecutable: func(name string) (string, error) { return name, nil },
		InspectProcess:   toolqemu.InspectProcess,
	}
	planned, err := client.PlanStart(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	client.Monitor = unresolvedPIDQEMUMonitor{pidFile: planned.PIDFile}
	t.Cleanup(func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := errors.Join(runner.PublishPID(), runner.Wait(waitCtx), cleanupUnresolvedPIDQEMU(planned.PIDFile)); err != nil {
			t.Errorf("clean up unresolved-PID fake QEMU: %v", err)
		}
	})

	stateDirectory := t.TempDir()
	store := state.MustNew(stateDirectory)
	machine := domain.Machine{
		ID: machineID, Name: request.Name, State: domain.MachineStopped,
		Runtime: &domain.Runtime{
			PIDFile: planned.PIDFile, QMPPath: planned.QMPPath, LogPath: planned.LogPath,
			SerialPath: planned.SerialPath,
			NICs: []domain.RuntimeNIC{{
				AttachmentID: "network-id", NetworkID: "network-id", Tap: "vmtap0",
				NamespacePID: 41, Phase: domain.RuntimeNICPrepared,
			}},
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	wantPlan := []string{
		"create QEMU runtime directory",
		"remove stale QEMU PID file",
		"remove stale QEMU QMP socket",
		"remove stale QEMU lifecycle socket",
		"remove stale QEMU QEMU log",
		"remove stale QEMU serial console log",
		"remove stale QEMU serial console socket",
		"start QEMU process",
		"wait for fake QEMU PID publication",
	}
	injector := recoverymatrix.NewInjector(recoverymatrix.Injection{Occurrence: len(wantPlan), Phase: recoverymatrix.Before})
	_, err = client.Start(action.WithController(t.Context(), injector), request)
	if !errors.Is(err, recoverymatrix.ErrInjected) {
		t.Fatalf("Start() error = %v, want injected failure after the fake QEMU launcher starts", err)
	}
	if !reflect.DeepEqual(injector.Plan(), wantPlan) {
		t.Fatalf("injected action plan = %#v, want static plan %#v", injector.Plan(), wantPlan)
	}
	if _, err := os.Stat(planned.PIDFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fake QEMU PID file before reconciliation: %v, want not created yet", err)
	}

	network := &recordingNetwork{}
	backend := qemubackend.NewWithClient(client)
	startup := reconcile.StartupService{
		Registry: recoveryStartupRegistry{directories: []string{stateDirectory}},
		Open: func(directory string, config vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
			restartedStore, openErr := state.New(directory, config)
			if openErr != nil {
				return reconcile.StartupRuntime{}, openErr
			}
			reconciler := newMachineRecovery(restartedStore, network, backend)
			return reconcile.StartupRuntime{Reconcile: reconciler.Reconcile, Close: restartedStore.Close}, nil
		},
	}
	report, err := startup.Reconcile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Reconciled != 1 || len(report.Warnings) != 0 {
		t.Fatalf("daemon startup reconciliation report = %#v, want one reconciled state directory without warnings", report)
	}
	if err := runner.PublishPID(); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := runner.Wait(waitCtx); err != nil {
		t.Fatalf("fake QEMU launcher: %v", err)
	}
	identity, alive, err := toolqemu.InspectProcess(planned.PIDFile)
	if err != nil {
		t.Fatal(err)
	}
	if !alive {
		t.Fatal("fake QEMU process did not publish its PID file after the recovery boundary")
	}
	restartedStore, err := state.New(stateDirectory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := restartedStore.Close(); err != nil {
			t.Errorf("close restarted state store: %v", err)
		}
	})
	reconciled, err := restartedStore.Resolve(t.Context(), machineID)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.Runtime == nil {
		t.Fatalf("reconciliation forgot live fake QEMU process %d after restarting before PID publication", identity.PID)
	}
	if len(network.released) != 0 {
		t.Fatalf("reconciliation released pending runtime networking before PID publication: %#v", network.released)
	}

	if err := newMachineRecovery(restartedStore, network, backend).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	reconciled, err = restartedStore.Resolve(t.Context(), machineID)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.State != domain.MachineStopped || reconciled.Runtime != nil {
		t.Fatalf("reconciled machine = %#v, want stopped machine without pending runtime", reconciled)
	}
	if _, alive, err := toolqemu.InspectProcess(planned.PIDFile); err != nil || alive {
		t.Fatalf("fake QEMU process after second reconciliation alive/error = %t/%v, want false/nil", alive, err)
	}
	if len(network.released) != 1 {
		t.Fatalf("released pending runtime networking = %#v, want one release", network.released)
	}
}

type recoveryStartupRegistry struct{ directories []string }

func (r recoveryStartupRegistry) Directories() ([]string, error) { return r.directories, nil }
