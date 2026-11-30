// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
)

type nativeLaunchRunner struct {
	check func() error
	calls int
}

func (r *nativeLaunchRunner) Run(context.Context, string, []*os.File, ...string) error {
	r.calls++
	return r.check()
}

func TestMultipleDeviceLaunchCleanup(t *testing.T) {
	launchFailure := errors.New("test launch failure")
	for _, outcome := range []string{"success", "launch failure", "second configuration invalid"} {
		t.Run(outcome, func(t *testing.T) {
			parent := t.TempDir()
			if err := os.Chmod(parent, 0700); err != nil {
				t.Fatal(err)
			}
			request := StartRequest{ID: "node", Architecture: "x86_64", Accelerator: acceleration.TCG, CPUs: 1, MemoryMiB: 512, Devices: multipleNativeDevices(2)}
			client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Process: fixedProcess{}}
			planned, err := client.PlanStart(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			directory := filepath.Dir(planned.PIDFile)
			runner := &nativeLaunchRunner{check: func() error {
				for i, device := range request.Devices {
					path := filepath.Join(directory, nativeConfigName(i))
					info, err := os.Stat(path)
					if err != nil {
						return err
					}
					if info.Mode().Perm() != 0600 {
						t.Errorf("configuration %d permissions=%v", i, info.Mode())
					}
					data, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					var got transport.Configuration
					if err := json.Unmarshal(data, &got); err != nil {
						return err
					}
					if !reflect.DeepEqual(got, device.Configuration) {
						t.Errorf("configuration %d contains another device's launch data", i)
					}
				}
				if outcome == "launch failure" {
					return launchFailure
				}
				return nil
			}}
			client.Runner = runner
			if outcome == "second configuration invalid" {
				request.Devices[1].Configuration.Port = ""
			}
			_, err = client.Start(t.Context(), request)
			switch outcome {
			case "success":
				if err != nil {
					t.Fatal(err)
				}
			case "launch failure":
				if !errors.Is(err, launchFailure) {
					t.Fatalf("launch error=%v", err)
				}
			case "second configuration invalid":
				if err == nil || !strings.Contains(err.Error(), "device attachment port is missing") {
					t.Fatalf("configuration error=%v", err)
				}
			}
			wantCalls := 1
			if outcome == "second configuration invalid" {
				wantCalls = 0
			}
			if runner.calls != wantCalls {
				t.Fatalf("launch calls=%d; want %d", runner.calls, wantCalls)
			}
			for i := range request.Devices {
				if _, err := os.Lstat(filepath.Join(directory, nativeConfigName(i))); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("configuration %d remains after %s: %v", i, outcome, err)
				}
			}
		})
	}
}
