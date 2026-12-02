// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/tpmclear"
)

func TestStartTPMRestorePreservesPendingClear(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("paused=%t", paused), func(t *testing.T) {
			directory, request, runtime, config := newTPMStartFixture(t)
			request.RestoreExecution = filepath.Join(config, "execution")
			request.LeavePaused = paused
			statePath := filepath.Join(request.TPMStateDir, tpmStateFile)
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if err := tpmclear.StageClear(request.TPMStateDir); err != nil {
				t.Fatal(err)
			}
			runner := &swtpmDaemonRunner{t: t}
			live := &Live{Runner: runner, Stat: func(string) (os.FileInfo, error) { return os.Stat(config) }}
			stop, err := live.startTPM(t.Context(), request, runtime, directory, config)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			if len(runner.calls) != 1 {
				t.Fatalf("restore did not start the TPM emulator: %v", runner.calls)
			}
			if _, err := os.Stat(tpmclear.PendingPath(request.TPMStateDir)); err != nil {
				t.Fatalf("restore lost the pending clear: %v", err)
			}
			after, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("restore changed TPM state: %v", err)
			}
		})
	}
}

func TestStartTPMColdStartBlocksOnFailedClear(t *testing.T) {
	directory, request, runtime, config := newTPMStartFixture(t)
	if err := tpmclear.StageClear(request.TPMStateDir); err != nil {
		t.Fatal(err)
	}
	// The fixture supplies an existing state directory and bypasses tool
	// discovery. Only the actual offline-clear executable is unavailable.
	t.Setenv("PATH", t.TempDir())
	runner := &recordingRunner{}
	live := &Live{Runner: runner}
	_, err := live.startTPM(t.Context(), request, runtime, directory, config)
	if err == nil || !strings.Contains(err.Error(), "pending TPM clear could not be applied") {
		t.Fatalf("cold start did not report its failed clear: %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("started an emulator after failed clear: %v", runner.calls)
	}
	if _, err := os.Stat(tpmclear.PendingPath(request.TPMStateDir)); err != nil {
		t.Fatalf("failed clear lost its pending request: %v", err)
	}
}

type clearBeforeLaunchRunner struct {
	*swtpmDaemonRunner
	marker string
}

func (r clearBeforeLaunchRunner) Run(ctx context.Context, name string, files []*os.File, args ...string) error {
	if _, err := os.Stat(r.marker); !os.IsNotExist(err) {
		return fmt.Errorf("pending clear was not consumed before emulator startup: %v", err)
	}
	return r.swtpmDaemonRunner.Run(ctx, name, files, args...)
}

func TestStartTPMColdStartClearsBeforeEmulatorLaunch(t *testing.T) {
	for _, tool := range []string{"swtpm", "swtpm_setup"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " unavailable")
		}
	}
	directory, request, runtime, config := newTPMStartFixture(t)
	// Replace the fixture's placeholder with real emulator state. Keep its
	// manufacturing record so startTPM does not invoke certificate setup.
	if err := os.Remove(filepath.Join(request.TPMStateDir, tpmStateFile)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "swtpm_setup", "--tpm2", "--tpmstate", request.TPMStateDir, "--createek")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialize TPM state: %v: %s", err, output)
	}
	if err := tpmclear.StageClear(request.TPMStateDir); err != nil {
		t.Fatal(err)
	}
	// A fresh boot may start paused, too; only saved execution defers a clear.
	request.LeavePaused = true
	runner := clearBeforeLaunchRunner{&swtpmDaemonRunner{t: t}, tpmclear.PendingPath(request.TPMStateDir)}
	live := &Live{Runner: runner, Stat: func(string) (os.FileInfo, error) { return os.Stat(config) }}
	stop, err := live.startTPM(t.Context(), request, runtime, directory, config)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if len(runner.calls) != 1 {
		t.Fatalf("cold start did not launch its emulator: %v", runner.calls)
	}
}

func TestTPMStartWithCommaStatePath(t *testing.T) {
	for _, tool := range []string{"swtpm", "swtpm_setup"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " unavailable")
		}
	}
	// Keep the real emulator's Unix socket path below its length limit.
	root, err := os.MkdirTemp("", "tpm-start-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	state, config := filepath.Join(root, "state,with-comma"), filepath.Join(root, "run")
	for _, dir := range []string{state, config} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "swtpm_setup", "--tpm2", "--tpmstate", ".", "--createek")
	cmd.Dir = state
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("initialize TPM state: %v: %s", err, output)
	}
	if err := os.WriteFile(filepath.Join(state, tpmManufacturedFile), []byte(`{"version":1,"ek_certificate":true,"platform_certificate":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := tpmclear.StageClear(state); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	})
	request := StartRequest{ID: "host", TPMStateDir: state}
	runtime := plannedRuntime(request, config)
	live := &Live{Runner: execRunner{}}
	stop, err := live.startTPM(t.Context(), request, runtime, directory, config)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := os.Stat(tpmclear.PendingPath(state)); !os.IsNotExist(err) {
		t.Fatalf("pending clear was not consumed: %v", err)
	}
	if _, err := os.Stat(runtime.TPMSocketPath); err != nil {
		t.Fatalf("TPM emulator did not publish its socket: %v", err)
	}
}
