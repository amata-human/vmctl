// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func mediaBootRequest() StartRequest {
	return StartRequest{ID: "machine", Name: "node", Architecture: "x86_64", DiskPath: "/root.qcow2",
		BootOnceVolumeID: "installer", Volumes: []Volume{
			{ID: "data", Path: "/data.raw", Serial: "data"},
			{ID: "installer", Path: "/installer.raw", Serial: "media-slot", ReadOnly: true},
		}}
}

func TestCommandBootsExactMediaRegardlessOfVolumeOrder(t *testing.T) {
	for _, arch := range []string{"x86_64", "aarch64"} {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reverse=%t", arch, reverse), func(t *testing.T) {
				request := mediaBootRequest()
				request.Architecture = arch
				selectedIndex := 1
				if reverse {
					slices.Reverse(request.Volumes)
					selectedIndex = 0
				}
				_, args, err := commandForHost(request, Runtime{}, "amd64")
				if err != nil {
					t.Fatal(err)
				}
				joined := strings.Join(args, " ")
				for _, want := range []string{
					fmt.Sprintf("virtio-blk-pci,id=vm-volume-device-%d,drive=vm-volume-%d,serial=media-slot,bootindex=0", selectedIndex, selectedIndex),
					"id=vm-root-device,drive=vm-root-disk,bootindex=1", "-boot strict=on", "-S", "readonly=on",
				} {
					if !strings.Contains(joined, want) {
						t.Fatalf("missing %q in %s", want, joined)
					}
				}
				if strings.Count(joined, "bootindex=0") != 1 || strings.Contains(joined, "serial=data,bootindex") {
					t.Fatal(joined)
				}
				request.BootOnceVolumeID = ""
				_, normal, err := commandForHost(request, Runtime{}, "amd64")
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(normal, "-S") || strings.Contains(strings.Join(normal, " "), "bootindex=0") {
					t.Fatal(normal)
				}
			})
		}
	}
}

func TestMediaBootRejectsInvalidAttachmentBeforeLaunching(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		mutate     func(*StartRequest)
	}{
		{"missing", "selected boot media attachment is missing", func(r *StartRequest) { r.BootOnceVolumeID = "missing" }},
		{"writable", "selected boot media attachment is invalid", func(r *StartRequest) { r.Volumes[1].ReadOnly = false }},
		{"duplicate", "selected boot media attachment is invalid", func(r *StartRequest) { r.Volumes = append(r.Volumes, r.Volumes[1]) }},
		{"no root", "media boot requires a primary disk and no simultaneous network override", func(r *StartRequest) { r.DiskPath = "" }},
		{"conflict", "media boot requires a primary disk and no simultaneous network override", func(r *StartRequest) { r.BootOnceNetwork = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := mediaBootRequest()
			tc.mutate(&request)
			_, _, err := commandForHost(request, Runtime{}, "amd64")
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

type mediaBootMonitor struct {
	recordingBootIndexMonitor
	indexes              map[string]int
	disarmErr, resumeErr error
}

func (m *mediaBootMonitor) SetBootIndex(ctx context.Context, socket, device string, index int) error {
	if err := m.recordingBootIndexMonitor.SetBootIndex(ctx, socket, device, index); err != nil {
		return err
	}
	if m.indexes == nil {
		m.indexes = map[string]int{}
	}
	m.indexes[device] = index
	return m.disarmErr
}
func (m *mediaBootMonitor) Execute(ctx context.Context, socket, command string) error {
	if err := m.recordingBootIndexMonitor.Execute(ctx, socket, command); err != nil {
		return err
	}
	return m.resumeErr
}

func TestMediaBootDisarmsAndCommitsBeforeExecution(t *testing.T) {
	failure := errors.New("injected failure")
	for _, stage := range []string{"success", "disarm", "commit", "resume"} {
		t.Run(stage, func(t *testing.T) {
			monitor := &mediaBootMonitor{}
			request := mediaBootRequest()
			runner := &argumentRunner{}
			parent := t.TempDir()
			if err := os.Chmod(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Runner: runner, Monitor: monitor}
			if stage == "disarm" {
				monitor.disarmErr = failure
			}
			if stage == "resume" {
				monitor.resumeErr = failure
			}
			request.BeforeGuestStart = func(context.Context) error {
				monitor.commands = append(monitor.commands, "commit")
				if stage == "commit" {
					return failure
				}
				return nil
			}
			_, err := client.Start(t.Context(), request)
			want := []string{"set-boot-index", "commit", "cont"}
			if stage == "disarm" {
				want = want[:1]
			}
			if stage == "commit" {
				want = want[:2]
			}
			if !reflect.DeepEqual(monitor.commands, want) {
				t.Fatalf("commands = %v, want %v; error = %v", monitor.commands, want, err)
			}
			if stage == "success" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, failure) {
				t.Fatalf("cause lost: %v", err)
			}
			if monitor.deviceID != "vm-volume-device-1" || monitor.bootIndex != -1 || !slices.Contains(runner.arguments, "-S") {
				t.Fatalf("monitor = %#v args = %v", monitor, runner.arguments)
			}
		})
	}
}

func TestMediaBootClearsCompanionMediaBeforeExecution(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	monitor := &mediaBootMonitor{}
	runner := &argumentRunner{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Runner: runner, Monitor: monitor}
	request := mediaBootRequest()
	request.Volumes[1].Media = true
	request.Volumes = append(request.Volumes, Volume{ID: "config", Path: "/config.raw", Serial: "config-slot", ReadOnly: true, Media: true})
	request.BeforeGuestStart = func(context.Context) error {
		monitor.commands = append(monitor.commands, "commit")
		return nil
	}
	if _, err := client.Start(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(runner.arguments, " ")
	if !strings.Contains(joined, "id=vm-volume-device-2,drive=vm-volume-2,serial=config-slot,bootindex=12") {
		t.Fatalf("companion is not in the initial boot order: %s", joined)
	}
	if want := map[string]int{"vm-volume-device-1": -1, "vm-volume-device-2": -1}; !reflect.DeepEqual(monitor.indexes, want) {
		t.Fatalf("runtime boot indexes = %v, want %v", monitor.indexes, want)
	}
	if want := []string{"set-boot-index", "set-boot-index", "commit", "cont"}; !reflect.DeepEqual(monitor.commands, want) {
		t.Fatalf("commands = %v, want %v", monitor.commands, want)
	}
}

func TestMediaBootDoesNotReuseExistingRuntime(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	monitor := &mediaBootMonitor{}
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: filepath.Join(parent, "vm"), HostArchitecture: "amd64", Monitor: monitor, Process: fixedProcess{alive: true}}
	request := mediaBootRequest()
	committed := false
	request.BeforeGuestStart = func(context.Context) error { committed = true; return nil }
	if _, err := client.Start(t.Context(), request); !errors.Is(err, ErrRuntimeAlreadyPresent) {
		t.Fatalf("existing runtime error = %v", err)
	}
	if committed || len(monitor.commands) != 0 {
		t.Fatal("media selection changed an existing runtime")
	}
}
