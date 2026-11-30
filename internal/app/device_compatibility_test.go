// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/clients/deviceregistry"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
)

type versionWarningBackend struct {
	backend.VM
	events *[]string
}

func (b versionWarningBackend) Start(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	*b.events = append(*b.events, "start")
	return &domain.Runtime{QMPPath: "/unused/qmp.sock"}, nil
}

func TestRuntimeDeviceQEMUVersionWarningBeforeLaunch(t *testing.T) {
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://")+"/simple:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := devicetest.Bundle("amd64")
	if err != nil {
		t.Fatal(err)
	}
	client := deviceregistry.Client{}
	if _, err := client.Push(t.Context(), ref, []deviceartifact.Bundle{bundle}, false); err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("warning output failed")
	for _, tc := range []struct {
		name, version string
		emitErr       error
		want          []string
	}{
		{"match", "9.2.4", nil, []string{"probe", "start"}},
		{"mismatch", "10.0.0", nil, []string{"probe", "warning", "start"}},
		{"output failure", "10.0.0", writeErr, []string{"probe", "warning"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			factory := NewRuntimeFactory(RuntimeDependencies{
				HostArchitecture: "amd64", Backend: versionWarningBackend{events: &events},
				QEMUVersion: func(_ context.Context, arch string) (string, error) {
					if arch != "x86_64" {
						t.Fatalf("probed architecture = %q", arch)
					}
					events = append(events, "probe")
					return tc.version, nil
				},
			})
			runtime, err := factory(t.Context(), Scope{StateDir: t.TempDir(), Emit: func(_ context.Context, event Event) error {
				if event.Kind != EventDeviceQEMUVersionMismatch || event.Err == nil || !strings.Contains(event.Err.Error(), "selected QEMU version: "+tc.version) {
					t.Fatalf("unexpected event: %#v", event)
				}
				events = append(events, "warning")
				return tc.emitErr
			}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := runtime.Close(); err != nil {
					t.Error(err)
				}
			})
			runtime.DevicePackages.Registry = client
			runtime.DevicePackages.Platform = bundle.Metadata.Platform
			d, err := runtime.Devices.EnsureImage(t.Context(), "lab", "simple0", ref.Name())
			if err != nil {
				t.Fatal(err)
			}
			machine := domain.Machine{ID: "machine-id", Name: "lab/host0", Stack: "lab", Arch: "x86_64", State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "simple", DeviceID: d.ID, Source: d.Name, Port: "left", Library: d.Library, Descriptor: d.Descriptor, Policy: d.Ports[0].Policy}}}
			if err := runtime.Devices.Store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			response, err := runtime.Machines.Start(t.Context(), StartMachineRequest{Target: machine.ID})
			if !errors.Is(err, tc.emitErr) {
				t.Fatalf("start error = %v, want %v", err, tc.emitErr)
			}
			if err == nil && response.Machine.State != domain.MachineRunning {
				t.Fatalf("warning blocked startup: %#v", response.Machine)
			}
			if !reflect.DeepEqual(events, tc.want) {
				t.Fatalf("events = %v, want %v", events, tc.want)
			}
		})
	}
}
