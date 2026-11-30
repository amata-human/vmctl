// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package qemu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
)

// The helper models the external emulator's lifetime: its storage lock and
// control socket outlive the launching client. It never launches a VM or QEMU.
func TestTPMRecoveryEmulatorHelper(t *testing.T) {
	if os.Getenv("VMCTL_TEST_TPM_EMULATOR") != "1" {
		return
	}
	state := os.Getenv("VMCTL_TEST_TPM_STATE")
	socket := os.Getenv("VMCTL_TEST_TPM_SOCKET")
	pidFile := os.Getenv("VMCTL_TEST_TPM_PID")
	lock, err := os.OpenFile(filepath.Join(state, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("TPM storage is still locked by the previous emulator: %v", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	// No QEMU has connected yet; disconnect-based termination cannot run.
	connection, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
}

type tpmRecoveryEmulator struct {
	command *exec.Cmd
	done    chan struct{}
	err     error
	output  bytes.Buffer
}

type tpmRecoveryRunner struct {
	t         *testing.T
	emulators []*tpmRecoveryEmulator
}

func (r *tpmRecoveryRunner) Run(ctx context.Context, executable string, _ []*os.File, args ...string) error {
	if executable != "swtpm" {
		return fmt.Errorf("unexpected executable %q", executable)
	}
	value := func(flag, prefix string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag {
				return args[i+1][len(prefix):]
			}
		}
		return ""
	}
	state := value("--tpmstate", "dir=")
	socket := value("--ctrl", "type=unixio,path=")
	pidFile := value("--pid", "file=")
	emulator := &tpmRecoveryEmulator{done: make(chan struct{})}
	emulator.command = exec.Command(os.Args[0], "-test.run=^TestTPMRecoveryEmulatorHelper$", "-test.timeout=30s")
	emulator.command.Env = append(os.Environ(), "VMCTL_TEST_TPM_EMULATOR=1", "VMCTL_TEST_TPM_STATE="+state,
		"VMCTL_TEST_TPM_SOCKET="+socket, "VMCTL_TEST_TPM_PID="+pidFile)
	emulator.command.Stdout, emulator.command.Stderr = &emulator.output, &emulator.output
	if err := emulator.command.Start(); err != nil {
		return err
	}
	r.emulators = append(r.emulators, emulator)
	go func() {
		emulator.err = emulator.command.Wait()
		close(emulator.done)
	}()
	return waitForTPMRecoveryEmulator(ctx, emulator, pidFile, readPID)
}

func waitForTPMRecoveryEmulator(ctx context.Context, emulator *tpmRecoveryEmulator, pidFile string, read func(string) (int, error)) error {
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-emulator.done:
			return fmt.Errorf("TPM helper exited: %w\n%s", emulator.err, emulator.output.String())
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("TPM helper did not become ready")
		case <-ticker.C:
			pid, err := read(pidFile)
			if err == nil && pid == emulator.command.Process.Pid {
				return nil
			}
			// PID publication can briefly expose an empty or partial file.
			// Keep waiting, as the production waitForTPMPID path does.
			if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrInvalidPIDFile) {
				return err
			}
		}
	}
}

func TestTPMRecoveryRunnerWaitsForPIDPublication(t *testing.T) {
	for _, test := range []struct {
		name    string
		initial string
		missing bool
	}{
		{name: "missing", missing: true},
		{name: "empty"},
		{name: "partial", initial: "not-a-pid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "swtpm.pid")
			if !test.missing {
				if err := os.WriteFile(pidFile, []byte(test.initial), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pid := os.Getpid()
			emulator := &tpmRecoveryEmulator{
				command: &exec.Cmd{Process: &os.Process{Pid: pid}},
				done:    make(chan struct{}),
			}
			reads := 0
			read := func(path string) (int, error) {
				reads++
				got, err := readPID(path)
				if reads == 1 {
					// Publish only after the first read has observed the incomplete
					// state, so the regression does not depend on process timing.
					if writeErr := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o600); writeErr != nil {
						return 0, writeErr
					}
				}
				return got, err
			}
			if err := waitForTPMRecoveryEmulator(t.Context(), emulator, pidFile, read); err != nil {
				t.Fatalf("wait for PID publication: %v", err)
			}
			if reads != 2 {
				t.Fatalf("PID reads = %d, want 2", reads)
			}
		})
	}
}

func TestTPMRecoveryRunnerPreservesPIDReadErrors(t *testing.T) {
	want := errors.New("injected PID read failure")
	emulator := &tpmRecoveryEmulator{done: make(chan struct{})}
	err := waitForTPMRecoveryEmulator(t.Context(), emulator, "unused", func(string) (int, error) {
		return 0, want
	})
	if !errors.Is(err, want) {
		t.Fatalf("PID read error = %v, want %v", err, want)
	}
}

func (r *tpmRecoveryRunner) cleanup() {
	for _, emulator := range r.emulators {
		select {
		case <-emulator.done:
			// A failed retry is expected to exit because the original owns the lock.
		default:
			if err := emulator.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				r.t.Error(err)
			}
			<-emulator.done
		}
	}
}

type tpmRecoveryCancellation struct {
	*recoverymatrix.Controller
	cancel context.CancelFunc
}

func (c tpmRecoveryCancellation) After(ctx context.Context, description string, outcome action.Outcome) error {
	err := c.Controller.After(ctx, description, outcome)
	if errors.Is(err, context.Canceled) {
		c.cancel()
	}
	return err
}

func TestTPMStartRecoversAfterEmulatorLaunch(t *testing.T) {
	for _, cancelAttempt := range []bool{false, true} {
		name := "failure"
		if cancelAttempt {
			name = "cancellation"
		}
		t.Run(name, func(t *testing.T) {
			state, ca, config := newTPMFixture(t)
			if err := manufactureTPM(t.Context(), &swtpmSetupRunner{}, state, ca, config); err != nil {
				t.Fatal(err)
			}
			originalState, err := os.ReadFile(filepath.Join(state, tpmStateFile))
			if err != nil {
				t.Fatal(err)
			}
			savedLookup := lookTPMExecutable
			t.Cleanup(func() { lookTPMExecutable = savedLookup })
			lookTPMExecutable = func(name string) (string, error) { return "/test/" + name, nil }
			directory, err := os.Open(config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := directory.Close(); err != nil {
					t.Error(err)
				}
			})
			runner := &tpmRecoveryRunner{t: t}
			t.Cleanup(runner.cleanup)
			request := StartRequest{ID: "node", TPMStateDir: state, TPMCADir: ca}
			runtime := plannedRuntime(request, config)
			injected := error(recoverymatrix.ErrInjected)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if cancelAttempt {
				injected = context.Canceled
			}
			// Three stale-file removals precede the emulator-launch action. Inject
			// after the external effect has published its PID and control socket.
			controller := recoverymatrix.NewInjector(recoverymatrix.Injection{Occurrence: 4, Phase: recoverymatrix.After, Err: injected})
			client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}
			var actionController action.Controller = controller
			if cancelAttempt {
				actionController = tpmRecoveryCancellation{Controller: controller, cancel: cancel}
			}
			_, err = client.startTPM(action.WithController(ctx, actionController), request, runtime, directory, config)
			if !errors.Is(err, injected) {
				t.Fatalf("first start = %v, want %v; actions = %v", err, injected, controller.Plan())
			}
			if cancelAttempt && !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatal("injection did not cancel the attempt context")
			}
			if len(runner.emulators) != 1 {
				t.Fatalf("launched %d helpers, want one", len(runner.emulators))
			}
			originalPID := runner.emulators[0].command.Process.Pid
			t.Logf("injected %s after successful TPM launch (PID %d); retrying with a fresh client", name, originalPID)
			// Recovery must succeed while preserving the manufactured identity. This
			// runner and its subprocesses model the external world, not client memory.
			recoveredClient := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}
			_, err = recoveredClient.startTPM(t.Context(), request, runtime, directory, config)
			if err != nil {
				t.Errorf("TPM start did not recover after %s: %v", name, err)
				// Demonstrate that the retained process, rather than damaged TPM state,
				// blocks recovery. Use the exact subprocess handle owned by this test.
				orphan := runner.emulators[0]
				if killErr := orphan.command.Process.Kill(); killErr != nil {
					t.Fatal(killErr)
				}
				<-orphan.done
				if _, retryErr := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}).startTPM(t.Context(), request, runtime, directory, config); retryErr != nil {
					t.Fatalf("retry still failed after removing the orphan: %v", retryErr)
				}
				t.Log("retry succeeded after stopping the orphan; manufactured TPM state preserved")
			}
			assertManufactured(t, state)
			recoveredState, err := os.ReadFile(filepath.Join(state, tpmStateFile))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(originalState, recoveredState) {
				t.Fatal("recovery replaced manufactured TPM state")
			}
		})
	}
}

// Every start of a machine runs in a new runtime generation, so a real retry
// does not find the interrupted emulator in its own runtime directory. The
// helper still holds the TPM storage lock, and the retry must stop it.
func TestTPMStartRecoversInNewGenerationAfterEmulatorLaunch(t *testing.T) {
	for _, cancelAttempt := range []bool{false, true} {
		name := "failure"
		if cancelAttempt {
			name = "cancellation"
		}
		t.Run(name, func(t *testing.T) {
			state, ca, machineRoot := newTPMFixture(t)
			if err := manufactureTPM(t.Context(), &swtpmSetupRunner{}, state, ca, machineRoot); err != nil {
				t.Fatal(err)
			}
			originalState, err := os.ReadFile(filepath.Join(state, tpmStateFile))
			if err != nil {
				t.Fatal(err)
			}
			savedLookup := lookTPMExecutable
			t.Cleanup(func() { lookTPMExecutable = savedLookup })
			lookTPMExecutable = func(name string) (string, error) { return "/test/" + name, nil }
			request := StartRequest{ID: "node", TPMStateDir: state, TPMCADir: ca}
			first := openTPMGeneration(t, machineRoot, request, "first")
			second := openTPMGeneration(t, machineRoot, request, "second")
			runner := &tpmRecoveryRunner{t: t}
			t.Cleanup(runner.cleanup)
			injected := error(recoverymatrix.ErrInjected)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if cancelAttempt {
				injected = context.Canceled
			}
			// Three stale-file removals precede the emulator-launch action.
			controller := recoverymatrix.NewInjector(recoverymatrix.Injection{Occurrence: 4, Phase: recoverymatrix.After, Err: injected})
			var actionController action.Controller = controller
			if cancelAttempt {
				actionController = tpmRecoveryCancellation{Controller: controller, cancel: cancel}
			}
			_, err = (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}).startTPM(action.WithController(ctx, actionController), first.request, first.runtime, first.directory, first.path)
			if !errors.Is(err, injected) {
				t.Fatalf("first start = %v, want %v; actions = %v", err, injected, controller.Plan())
			}
			if len(runner.emulators) != 1 {
				t.Fatalf("launched %d helpers, want one", len(runner.emulators))
			}
			if _, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}).startTPM(t.Context(), second.request, second.runtime, second.directory, second.path); err != nil {
				t.Fatalf("TPM start in a new generation did not recover after %s: %v", name, err)
			}
			select {
			case <-runner.emulators[0].done:
			default:
				t.Fatal("the interrupted emulator is still running")
			}
			assertManufactured(t, state)
			recoveredState, err := os.ReadFile(filepath.Join(state, tpmStateFile))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(originalState, recoveredState) {
				t.Fatal("recovery replaced manufactured TPM state")
			}
		})
	}
}
