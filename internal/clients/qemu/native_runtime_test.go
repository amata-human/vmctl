// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestManagedQEMUSelectedForEveryLaunch(t *testing.T) {
	for _, hasDevices := range []bool{false, true} {
		parent := t.TempDir()
		if err := os.Chmod(parent, 0700); err != nil {
			t.Fatal(err)
		}
		request := StartRequest{ID: "node", Architecture: "x86_64", Accelerator: acceleration.TCG, CPUs: 1, MemoryMiB: 512}
		if hasDevices {
			request.Devices = multipleNativeDevices(2)
		}
		runner := &argumentRunner{}
		resolved := 0
		client := &Live{RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Process: fixedProcess{}, Runner: runner,
			NativeExecutable: func(name string) (string, error) { resolved++; return "/managed/bin/" + name, nil },
		}
		if _, err := client.Start(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		want, calls := "/managed/bin/qemu-system-x86_64", 1
		if runner.executable != want || resolved != calls {
			t.Fatalf("launch = %q, resolution count = %d", runner.executable, resolved)
		}
	}
}

func TestNativeVersionProbeUsesManagedExecutable(t *testing.T) {
	for _, guest := range []string{"x86_64", "aarch64"} {
		want := "/managed/bin/qemu-system-" + guest
		version, err := readVersionWithResolver(t.Context(), guest, "amd64", func(_ context.Context, spec subprocess.Spec) ([]byte, error) {
			if spec.Executable != want {
				t.Fatalf("version executable = %q, want %q", spec.Executable, want)
			}
			return []byte("QEMU emulator version 9.2.4\n"), nil
		}, func(name string) (string, error) { return "/managed/bin/" + name, nil })
		if err != nil || version != "9.2.4" {
			t.Fatalf("version = %q, %v", version, err)
		}
	}
	cause := errors.New("broken managed installation")
	_, err := readVersionWithResolver(t.Context(), "x86_64", "amd64", func(context.Context, subprocess.Spec) ([]byte, error) {
		t.Fatal("probed PATH despite broken installation")
		return nil, nil
	}, func(string) (string, error) { return "", cause })
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v", err)
	}
}

type nativeFallbackRunner struct {
	base        kvmFallbackRunner
	executables []string
}

func (r *nativeFallbackRunner) Run(ctx context.Context, executable string, files []*os.File, arguments ...string) error {
	r.executables = append(r.executables, executable)
	return r.base.Run(ctx, executable, files, arguments...)
}

func TestNativeKVMFallbackRetainsManagedExecutable(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	runner := &nativeFallbackRunner{base: kvmFallbackRunner{cause: errors.New("KVM initialization failed")}}
	client := &Live{
		RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "arm64", Process: fixedProcess{}, Runner: runner,
		KVMProbe: func() error { return nil }, Warn: func(err error) {
			if !errors.Is(err, ErrKVMInitialization) {
				t.Errorf("unexpected warning: %v", err)
			}
		},
		NativeExecutable: func(name string) (string, error) { return "/managed/bin/" + name, nil },
	}
	request := StartRequest{ID: "node", Architecture: "aarch64", CPUs: 1, MemoryMiB: 512, Devices: multipleNativeDevices(2)}
	if _, err := client.Start(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if len(runner.executables) != 2 {
		t.Fatalf("executables = %v", runner.executables)
	}
	for _, executable := range runner.executables {
		if executable != "/managed/bin/qemu-system-aarch64" {
			t.Fatalf("fallback used %q", executable)
		}
	}
}
