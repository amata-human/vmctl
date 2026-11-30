// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"github.com/NVIDIA/vmctl/internal/domain"
	"maps"
	"reflect"
	"testing"
)

func parameterUpdateFixture(t *testing.T, status domain.MachineState) (StackService, Config, UpTargets, UpRequest, *deviceUpdateRuntime) {
	t.Helper()
	s, c, targets, request, r := deviceUpdateFixture(t, status)
	update := &request.DeviceUpdates[0]
	update.Desired = update.Expected
	update.Desired.Parameters = map[string]string{"mac": "02:00:00:01:00:02"}
	for name, resolved := range request.Machines {
		resolved.Devices[0].Library = update.Desired.Library
		resolved.Devices[0].Parameters = maps.Clone(update.Desired.Parameters)
		request.Machines[name] = resolved
	}
	r.updates = request.DeviceUpdates
	return s, c, targets, request, r
}
func TestParameterUpdateRestartsAllAttachments(t *testing.T) {
	for _, status := range []domain.MachineState{domain.MachineRunning, domain.MachineFrozen, domain.MachineStopped} {
		t.Run(string(status), func(t *testing.T) {
			s, c, targets, request, r := parameterUpdateFixture(t, status)
			_, err := s.Up(t.Context(), c, targets, request)
			if status != domain.MachineStopped {
				var restart *GuestRestartRequiredError
				if !errors.As(err, &restart) || !reflect.DeepEqual(restart.Machines, []string{"a", "b"}) {
					t.Fatalf("restart set: %v", err)
				}
				if len(r.events) != 0 {
					t.Fatal("changed state before restart authorization")
				}
				request.RestartAuthorized = true
				if _, err = s.Up(t.Context(), c, targets, request); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			want := []string{"start:a", "start:b", "inspect-exports:demo"}
			if status != domain.MachineStopped {
				want = append([]string{"stop:b", "stop:a"}, want...)
			}
			if !reflect.DeepEqual(r.events, want) {
				t.Fatalf("events: %v", r.events)
			}
			for _, name := range []string{"a", "b"} {
				machine, err := r.store.Resolve(t.Context(), name)
				if err != nil {
					t.Fatal(err)
				}
				if machine.Devices[0].Parameters["mac"] != "02:00:00:01:00:02" || machine.DiskPath != "/retained-"+name {
					t.Fatal("update lost parameters or disk")
				}
			}
		})
	}
}
func TestParameterUpdateRejectsRunningAttachmentAndStaleSnapshot(t *testing.T) {
	_, _, _, request, r := parameterUpdateFixture(t, domain.MachineRunning)
	if err := r.store.UpdateDeviceImages(t.Context(), "demo", request.DeviceUpdates); err == nil {
		t.Fatal("changed parameters with live consumers")
	}
	saved, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(saved[0].Parameters) != 0 {
		t.Fatal("failed update mutated parameters")
	}
	request.DeviceUpdates[0].Expected.Parameters = map[string]string{"stale": "yes"}
	if err := r.store.ValidateDeviceImageUpdates(t.Context(), "demo", request.DeviceUpdates); err == nil {
		t.Fatal("stale snapshot accepted")
	}
}
func TestParameterUpdateStopFailureKeepsSavedValues(t *testing.T) {
	s, c, targets, request, r := parameterUpdateFixture(t, domain.MachineRunning)
	request.RestartAuthorized = true
	r.stopErr = errors.New("stop failed")
	if _, err := s.Up(t.Context(), c, targets, request); err == nil {
		t.Fatal("failed stop accepted")
	}
	saved, err := r.store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(saved[0].Parameters) != 0 {
		t.Fatal("failed stop applied parameters")
	}
}
