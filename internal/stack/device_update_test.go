// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type deviceUpdateRuntime struct {
	*recordingRuntime
	t         *testing.T
	updates   []domain.DeviceImageUpdate
	startErr  error
	stopAt    string
	stopAtErr error
}

func (r *deviceUpdateRuntime) StopMachine(ctx context.Context, id string) (domain.Machine, error) {
	if id == r.stopAt {
		return domain.Machine{}, r.stopAtErr
	}
	return r.recordingRuntime.StopMachine(ctx, id)
}

func (r *deviceUpdateRuntime) StartMachine(ctx context.Context, id string, wait bool, accelerator acceleration.Policy) (domain.Machine, error) {
	// Every replacement must be committed before the first consumer starts.
	devices, err := r.store.ListDevices(ctx)
	if err != nil {
		return domain.Machine{}, err
	}
	for _, update := range r.updates {
		found := false
		for _, d := range devices {
			if d.ID == update.Desired.ID {
				found = d.ImageDigest == update.Desired.ImageDigest && maps.Equal(d.Parameters, update.Desired.Parameters)
			}
		}
		if !found {
			r.t.Fatal("machine started before all device images switched")
		}
	}
	if r.startErr != nil {
		return domain.Machine{}, r.startErr
	}
	return r.recordingRuntime.StartMachine(ctx, id, wait, accelerator)
}

func deviceUpdateFixture(t *testing.T, status domain.MachineState) (StackService, Config, UpTargets, UpRequest, *deviceUpdateRuntime) {
	t.Helper()
	return deviceUpdateFixtureFrom(t, status, "")
}

// deviceUpdateFixtureFrom selects a legacy source-built device without a
// package digest when source is nonempty, otherwise an image-backed device.
func deviceUpdateFixtureFrom(t *testing.T, status domain.MachineState, source string) (StackService, Config, UpTargets, UpRequest, *deviceUpdateRuntime) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	d := domain.VirtualDevice{ID: "device", Name: "demo/shared", Stack: "demo", Image: "registry.example.com/device:1", ImageDigest: "sha256:" + strings.Repeat("a", 64), Library: "/old.so",
		Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "simple", Ports: map[string]device.PCIInterface{"left": {}, "right": {}}}, Ports: []domain.DevicePort{{Name: "left", BindingID: "left"}, {Name: "right", BindingID: "right"}}}
	declaration := DeviceConfig{Image: "registry.example.com/device:2"}
	if source != "" {
		d.Image, d.ImageDigest, d.Build = "", "", source
		declaration = DeviceConfig{Build: source}
	}
	if err := store.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	config := Config{Name: "demo", Devices: map[string]DeviceConfig{"shared": declaration}, VMs: map[string]VMConfig{"a": {}, "b": {DependsOn: []string{"a"}}}}
	request := UpRequest{Config: config, Machines: make(map[string]ResolvedMachine)}
	for i, name := range []string{"a", "b"} {
		m := matchingStackMachine(status, nil)
		m.ID, m.Name = name, name
		m.DiskPath = "/retained-" + name
		if status != domain.MachineStopped {
			m.Runtime = &domain.Runtime{QMPPath: "/qmp-" + name, BootID: name}
		}
		m.Devices = []domain.DeviceAttachment{{Name: "dev", DeviceID: d.ID, Source: d.Name, Port: d.Ports[i].Name, Library: d.Library, Descriptor: d.Descriptor}}
		if err := store.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		m, err := store.Resolve(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		resolved := matchingResolvedStackMachine(m, nil)
		resolved.Devices = append([]domain.DeviceAttachment(nil), m.Devices...)
		resolved.Devices[0].Library = "/new.so"
		request.Machines[name] = resolved
	}
	devices, err := store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	expected := devices[0]
	desired := expected
	desired.Image, desired.Build, desired.ImageDigest, desired.Library = declaration.Image, declaration.Build, "sha256:"+strings.Repeat("b", 64), "/new.so"
	request.DeviceUpdates = []domain.DeviceImageUpdate{{Expected: expected, Desired: desired}}
	runtime := &deviceUpdateRuntime{recordingRuntime: &recordingRuntime{store: store}, t: t, updates: request.DeviceUpdates}
	service := NewStackService(store, runtime)
	targets, err := service.ResolveUp(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	return service, config, targets, request, runtime
}

func TestStackDeviceUpdateStopsAllConsumersBeforeSwitch(t *testing.T) {
	for _, status := range []domain.MachineState{domain.MachineRunning, domain.MachineFrozen, domain.MachineStopped} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/force=%t", status, force), func(t *testing.T) {
				s, c, targets, request, r := deviceUpdateFixture(t, status)
				_, err := s.Up(t.Context(), c, targets, request)
				if status != domain.MachineStopped {
					var restart *GuestRestartRequiredError
					if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"a", "b"}) {
						t.Fatalf("restart=%v", err)
					}
					if len(r.events) != 0 {
						t.Fatalf("unauthorized effects: %v", r.events)
					}
					saved, err := r.store.ListDevices(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(saved[0], request.DeviceUpdates[0].Expected) {
						t.Fatal("authorization changed device")
					}
					request.RestartAuthorized, request.ForceRestart = true, force
					if _, err := s.Up(t.Context(), c, targets, request); err != nil {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				want := []string{"start:a", "start:b", "inspect-exports:demo"}
				if status != domain.MachineStopped {
					stop := "stop:"
					if force {
						stop = "kill:"
					}
					want = append([]string{stop + "b", stop + "a"}, want...)
				}
				if !reflect.DeepEqual(r.events, want) {
					t.Fatalf("events=%v want %v", r.events, want)
				}
				for _, id := range []string{"a", "b"} {
					m, err := r.store.Resolve(t.Context(), id)
					if err != nil {
						t.Fatal(err)
					}
					if m.DiskPath != "/retained-"+id || m.Devices[0].Library != "/new.so" {
						t.Fatal("disk or device metadata incorrect")
					}
				}
			})
		}
	}
}

func TestStackDeviceSourceRebuildRestartsConsumersLikeTagUpdate(t *testing.T) {
	source := t.TempDir()
	s, c, targets, request, r := deviceUpdateFixtureFrom(t, domain.MachineRunning, source)
	var restart *GuestRestartRequiredError
	if _, err := s.Up(t.Context(), c, targets, request); !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"a", "b"}) {
		t.Fatalf("restart=%v", err)
	}
	request.RestartAuthorized = true
	if _, err := s.Up(t.Context(), c, targets, request); err != nil {
		t.Fatal(err)
	}
	if want := []string{"stop:b", "stop:a", "start:a", "start:b", "inspect-exports:demo"}; !reflect.DeepEqual(r.events, want) {
		t.Fatalf("events=%v want %v", r.events, want)
	}
	saved, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if saved[0].Build != source || saved[0].Image != "" || saved[0].ImageDigest != request.DeviceUpdates[0].Desired.ImageDigest || saved[0].Library != "/new.so" {
		t.Fatalf("saved=%+v", saved[0])
	}
}

func TestStackDeviceUpdateFailureAndRetry(t *testing.T) {
	for _, phase := range []string{"stop", "start"} {
		t.Run(phase, func(t *testing.T) {
			s, c, targets, request, r := deviceUpdateFixture(t, domain.MachineRunning)
			request.RestartAuthorized = true
			failure := errors.New("injected " + phase + " failure")
			if phase == "stop" {
				r.stopErr = failure
			} else {
				r.startErr = failure
			}
			if _, err := s.Up(t.Context(), c, targets, request); !errors.Is(err, failure) {
				t.Fatalf("error=%v", err)
			}
			saved, err := r.store.ListDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := request.DeviceUpdates[0].Expected.ImageDigest
			if phase == "start" {
				want = request.DeviceUpdates[0].Desired.ImageDigest
			}
			if saved[0].ImageDigest != want {
				t.Fatal("incorrect package after failure")
			}
			r.stopErr, r.startErr = nil, nil
			targets, err = s.ResolveUp(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "start" {
				request.DeviceUpdates = nil
			}
			if _, err := s.Up(t.Context(), c, targets, request); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStackDeviceUpdateRejectsOrphanBeforeStopping(t *testing.T) {
	s, c, _, request, r := deviceUpdateFixture(t, domain.MachineRunning)
	delete(c.VMs, "b")
	delete(request.Machines, "b")
	targets, err := s.ResolveUp(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	request.RestartAuthorized = true
	_, err = s.Up(t.Context(), c, targets, request)
	want := "device image update has an undeclared attached machine\n  device: demo/shared\n  machine ID: b\n  hint: restore the attached machine to the stack file or remove it before updating the device"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v want %s", err, want)
	}
	if len(r.events) != 0 {
		t.Fatalf("effects: %v", r.events)
	}
}

func TestDeviceImageUpdateFencesActiveRuntimeAndStalePlans(t *testing.T) {
	for _, scenario := range []string{"running", "runtime", "stale", "identity", "bindings", "ineligible"} {
		t.Run(scenario, func(t *testing.T) {
			_, _, _, request, r := deviceUpdateFixture(t, domain.MachineStopped)
			updates := request.DeviceUpdates
			reason := ""
			switch scenario {
			case "running":
				if _, err := r.store.Update(t.Context(), "a", func(m *domain.Machine) error { m.State = domain.MachineRunning; return nil }); err != nil {
					t.Fatal(err)
				}
				reason = "an attached machine is not fully stopped"
			case "runtime":
				if _, err := r.store.Update(t.Context(), "a", func(m *domain.Machine) error { m.Runtime = &domain.Runtime{QMPPath: "/qmp"}; return nil }); err != nil {
					t.Fatal(err)
				}
				reason = "an attached machine is not fully stopped"
			case "stale":
				updates[0].Expected.Image = "registry.example.com/device:stale"
				reason = "saved device or bindings changed"
			case "ineligible":
				updates[0].Desired.Image = ""
				reason = "device is not eligible for an image update"
			case "identity":
				updates[0].Desired.ID = "replacement"
				reason = "device identity, descriptor, or bindings changed"
			case "bindings":
				if _, err := r.store.Update(t.Context(), "a", func(m *domain.Machine) error { m.Devices = nil; return nil }); err != nil {
					t.Fatal(err)
				}
				reason = "saved device or bindings changed"
			}
			err := r.store.UpdateDeviceImages(t.Context(), "demo", updates)
			want := "device image update cannot be applied\n  device: demo/shared\n  reason: " + reason + "\n  hint: inspect the stack and retry 'vm stack up'"
			if err == nil || err.Error() != want {
				t.Fatalf("error=%v want %s", err, want)
			}
			saved, err := r.store.ListDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if saved[0].Library != "/old.so" {
				t.Fatal("failed update changed package")
			}
		})
	}
}

func TestStackDeviceTagAliasDoesNotRestartGuests(t *testing.T) {
	s, c, targets, request, r := deviceUpdateFixture(t, domain.MachineRunning)
	update := &request.DeviceUpdates[0]
	update.Desired.ImageDigest, update.Desired.Library = update.Expected.ImageDigest, update.Expected.Library
	for name, resolved := range request.Machines {
		resolved.Devices[0].Library = update.Expected.Library
		request.Machines[name] = resolved
	}
	if _, err := s.Up(t.Context(), c, targets, request); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.events, []string{"inspect-exports:demo"}) {
		t.Fatalf("alias caused restart: %v", r.events)
	}
	saved, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if saved[0].Image != update.Desired.Image {
		t.Fatal("alias was not saved")
	}
}

func TestDeviceImageUpdateWaitsForLifecycleClaim(t *testing.T) {
	_, _, _, request, r := deviceUpdateFixture(t, domain.MachineStopped)
	release, err := r.store.ClaimMachineOperation(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := r.store.UpdateDeviceImages(ctx, "demo", request.DeviceUpdates); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("update bypassed lifecycle claim: %v", err)
	}
	saved, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if saved[0].Library != "/old.so" {
		t.Fatal("blocked update changed package")
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := r.store.UpdateDeviceImages(t.Context(), "demo", request.DeviceUpdates); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceImageUpdatesAreAtomic(t *testing.T) {
	_, _, _, request, r := deviceUpdateFixture(t, domain.MachineStopped)
	second := domain.VirtualDevice{ID: "second", Name: "demo/second", Stack: "demo", Image: "registry.example.com/device:1", ImageDigest: "sha256:" + strings.Repeat("c", 64), Library: "/second-old.so"}
	if err := r.store.AddDevice(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	devices, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		if d.ID == second.ID {
			second = d
		}
	}
	desired := second
	desired.Image = "registry.example.com/device:2"
	desired.ImageDigest = "sha256:" + strings.Repeat("d", 64)
	desired.Library = "/second-new.so"
	updates := append(request.DeviceUpdates, domain.DeviceImageUpdate{Expected: second, Desired: desired})
	updates[1].Expected.Image = "registry.example.com/device:stale"
	if err := r.store.UpdateDeviceImages(t.Context(), "demo", updates); err == nil {
		t.Fatal("stale second device accepted")
	}
	devices, err = r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		if d.Library == "/new.so" || d.Library == "/second-new.so" {
			t.Fatal("partially applied image set")
		}
	}
	updates[1].Expected = second
	if err := r.store.UpdateDeviceImages(t.Context(), "demo", updates); err != nil {
		t.Fatal(err)
	}
	devices, err = r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		if d.Library != "/new.so" && d.Library != "/second-new.so" {
			t.Fatal("image set was not fully applied")
		}
	}
}

func TestStackDeviceUpdateRecoversAfterPartialStop(t *testing.T) {
	s, c, targets, request, r := deviceUpdateFixture(t, domain.MachineRunning)
	request.RestartAuthorized = true
	failure := errors.New("second stop failed")
	r.stopAt, r.stopAtErr = "a", failure
	if _, err := s.Up(t.Context(), c, targets, request); !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	if !reflect.DeepEqual(r.events, []string{"stop:b"}) {
		t.Fatalf("unexpected effects: %v", r.events)
	}
	saved, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if saved[0].ImageDigest != request.DeviceUpdates[0].Expected.ImageDigest {
		t.Fatal("partial stop switched package")
	}
	r.stopAt = ""
	targets, err = s.ResolveUp(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Up(t.Context(), c, targets, request); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop:b", "stop:a", "start:a", "start:b", "inspect-exports:demo"}
	if !reflect.DeepEqual(r.events, want) {
		t.Fatalf("retry effects=%v want %v", r.events, want)
	}
}

func TestStackDeviceAndResourceUpdateRestartsEachGuestOnce(t *testing.T) {
	s, c, targets, request, r := deviceUpdateFixture(t, domain.MachineRunning)
	request.RestartAuthorized = true
	resolved := request.Machines["a"]
	resolved.Spec.CPUs = 4
	request.Machines["a"] = resolved
	if _, err := s.Up(t.Context(), c, targets, request); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop:b", "stop:a", "update-resources:a:4:0", "start:a", "start:b", "inspect-exports:demo"}
	if !reflect.DeepEqual(r.events, want) {
		t.Fatalf("effects=%v want %v", r.events, want)
	}
}

func TestStackDeviceImageUpdatePreservesLifecycleAuthority(t *testing.T) {
	s, c, _, request, r := deviceUpdateFixture(t, domain.MachineRunning)
	for _, id := range []string{"a", "b"} {
		machine, err := r.store.Update(t.Context(), id, func(m *domain.Machine) error {
			m.Devices[0].Lifecycle = []string{"observe", "ensure_on"}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		resolved := request.Machines[id]
		resolved.Devices[0].Lifecycle = machine.Devices[0].Lifecycle
		request.Machines[id] = resolved
	}
	if err := r.store.SetStackDeviceLifecycle(t.Context(), c.Name, true); err != nil {
		t.Fatal(err)
	}
	devices, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	update := &request.DeviceUpdates[0]
	update.Expected = devices[0]
	update.Desired.LifecycleEpoch = devices[0].LifecycleEpoch
	update.Desired.Ports = devices[0].Ports
	targets, err := s.ResolveUp(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	request.RestartAuthorized = true
	if _, err := s.Up(t.Context(), c, targets, request); err != nil {
		t.Fatal(err)
	}
	devices, err = r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(devices[0], update.Desired) {
		t.Fatal("image update changed lifecycle authority or bindings")
	}
	for _, port := range devices[0].Ports {
		if _, err := r.store.DeviceLifecyclePort(t.Context(), devices[0].ID, devices[0].LifecycleEpoch, port.Name, "ensure_on"); err != nil {
			t.Fatal(err)
		}
	}
}
