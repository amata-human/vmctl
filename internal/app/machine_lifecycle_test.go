// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
)

func TestMachineStopAllowsSoftwareEmulatedShutdown(t *testing.T) {
	service := NewMachineService(MachineServiceConfig{
		StopResolved: func(ctx context.Context, target string) (domain.Machine, error) {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("stop context has no deadline")
			}
			if remaining := time.Until(deadline); remaining < 55*time.Second {
				t.Fatalf("stop deadline remaining = %s, want at least 55s", remaining)
			}
			return domain.Machine{ID: "machine-id", Name: target, State: domain.MachineStopped}, nil
		},
	})
	response, err := service.Stop(t.Context(), MachineTargetRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.State != domain.MachineStopped {
		t.Fatalf("stopped machine = %#v", response.Machine)
	}
}

func TestForceOperationsDoNotResumeRestartDuringPreflight(t *testing.T) {
	for _, operation := range []string{"kill", "restart"} {
		t.Run(operation, func(t *testing.T) {
			called := false
			service := NewMachineService(MachineServiceConfig{

				KillResolved: func(context.Context, string) (domain.Machine, error) {
					called = true
					return domain.Machine{State: domain.MachineStopped}, nil
				},
				RestartResolved: func(_ context.Context, _ string, force bool) (domain.Machine, error) {
					called = force
					return domain.Machine{State: domain.MachineRunning}, nil
				},
			})
			var err error
			if operation == "kill" {
				_, err = service.Kill(t.Context(), MachineTargetRequest{Target: "node"})
			} else {
				_, err = service.Restart(t.Context(), RestartMachineRequest{Target: "node", Force: true})
			}
			if err != nil || !called {
				t.Fatalf("force operation called = %t, error = %v", called, err)
			}
		})
	}
}

func TestMachineListObservesDisksOnlyWhenRequested(t *testing.T) {
	machine := domain.Machine{ID: "machine-id", Name: "node", DiskPath: "/machines/node/disk.qcow2"}
	diskless := domain.Machine{ID: "diskless-id", Name: "pxe-node"}
	observations := 0
	service := NewMachineService(MachineServiceConfig{
		ListResolved: func(context.Context) ([]domain.Machine, error) {
			return []domain.Machine{machine, diskless}, nil
		},
		ObserveDisk: func(_ context.Context, received domain.Machine) (domain.MachineDisk, error) {
			observations++
			if received.ID != machine.ID {
				t.Fatalf("observed machine = %#v, want %#v", received, machine)
			}
			return domain.MachineDisk{AllocatedSizeBytes: 3 << 30, VirtualSizeBytes: 220 << 30}, nil
		},
	})

	withoutDisk, err := service.List(t.Context(), ListMachinesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if observations != 0 || withoutDisk.Machines[0].Disk != nil {
		t.Fatalf("default list observed disks: calls=%d response=%#v", observations, withoutDisk)
	}
	withDisk, err := service.List(t.Context(), ListMachinesRequest{ObserveDisks: true})
	if err != nil {
		t.Fatal(err)
	}
	if observations != 1 || withDisk.Machines[0].Disk == nil || withDisk.Machines[0].Disk.AllocatedSizeBytes != 3<<30 || withDisk.Machines[0].Disk.VirtualSizeBytes != 220<<30 || withDisk.Machines[1].Disk != nil {
		t.Fatalf("disk list observation: calls=%d response=%#v", observations, withDisk)
	}
}

func TestMachineListReadsSavedStateWithoutBackgroundRequester(t *testing.T) {
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		ListResolved: func(context.Context) ([]domain.Machine, error) {
			actions = append(actions, "list")
			return nil, nil
		},
	})

	if _, err := service.List(t.Context(), ListMachinesRequest{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"list"}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("List() actions = %#v, want %#v", actions, want)
	}
}

func TestMachineStartOwnsStartOptions(t *testing.T) {
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		StartResolved: func(_ context.Context, target string, options ...backend.StartOptions) (domain.Machine, error) {
			actions = append(actions, "start "+target)
			if len(options) != 1 || !options[0].WaitForCloudInit || options[0].Accelerator != acceleration.TCG {
				t.Fatalf("start options = %#v", options)
			}
			return domain.Machine{ID: "machine-id", Name: target}, nil
		},
	})
	response, err := service.Start(t.Context(), StartMachineRequest{
		Target: "node", WaitForCloudInit: true, Accelerator: "tcg",
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.ID != "machine-id" || !reflect.DeepEqual(actions, []string{"start node"}) {
		t.Fatalf("response/actions = %#v %#v", response, actions)
	}
}

func TestMachineRestartDefersRelaunchPolicyToLifecycle(t *testing.T) {
	service := NewMachineService(MachineServiceConfig{
		RestartResolved: func(_ context.Context, target string, force bool) (domain.Machine, error) {
			if target != "node" || !force {
				t.Fatalf("restart target/force = %q %t", target, force)
			}
			return domain.Machine{ID: "machine-id", Name: target}, nil
		},
	})
	response, err := service.Restart(t.Context(), RestartMachineRequest{Target: "node", Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.ID != "machine-id" {
		t.Fatalf("response = %#v", response)
	}
}

func TestMachineDestroyReturnsCompletedPrefix(t *testing.T) {
	cause := errors.New("simulated second destroy failure")
	service := NewMachineService(MachineServiceConfig{
		DestroyResolved: func(_ context.Context, request lifecycle.DestructionRequest) (domain.Machine, error) {
			if request.Target == "second" {
				return domain.Machine{}, cause
			}
			if !request.Force || !request.RemovePublications {
				t.Fatalf("destroy request = %#v", request)
			}
			return domain.Machine{ID: request.Target + "-id", Name: request.Target}, nil
		},
	})
	response, err := service.Destroy(t.Context(), DestroyMachinesRequest{Targets: []string{"first", "second"}, Force: true})
	if !errors.Is(err, cause) {
		t.Fatalf("Destroy() error = %v, want %v", err, cause)
	}
	if len(response.Machines) != 1 || response.Machines[0].ID != "first-id" {
		t.Fatalf("Destroy() response = %#v", response)
	}
}
