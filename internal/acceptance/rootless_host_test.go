// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package acceptance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	vmbackend "github.com/NVIDIA/vmctl/internal/backend"
	qemubackend "github.com/NVIDIA/vmctl/internal/backend/qemu"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestRootlessQEMUsUsePerNetworkNamespaces(t *testing.T) {
	if os.Getenv("VM_ROOTLESS_INTEGRATION") != "1" {
		t.Skip("set VM_ROOTLESS_INTEGRATION=1 under the installed vm AppArmor profile")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := state.MustNew(t.TempDir())
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	network := vmnetwork.NewRuntimeServices(store).Attachments
	backend := qemubackend.New(runtimeDir)
	if err := store.AddNetwork(t.Context(), domain.Network{ID: "data-network", Name: "data", Bridge: "vmbdata", MTU: 1400, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	start := func(id, name string, nics []domain.MachineNIC) domain.Machine {
		machine := domain.Machine{
			ID: id, Name: name, Arch: "x86_64", CPUs: 1, MemoryMiB: 128,
			NICs: nics, State: domain.MachineStopped, CreatedAt: time.Now(),
		}
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
		attachment, err := network.Prepare(ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		runtime, err := backend.Start(ctx, machine, attachment, vmbackend.StartOptions{})
		if err != nil {
			t.Fatal(errors.Join(err, network.Release(ctx, attachment)))
		}
		machine.Runtime = runtime
		machine.State = domain.MachineRunning
		if _, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
			*current = machine
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			pid, err := pidFromFile(runtime.PIDFile)
			if err != nil {
				t.Errorf("read VM PID during cleanup: %v", err)
			} else if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Errorf("kill VM during cleanup: %v", err)
			}
			if _, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
				current.State = domain.MachineStopped
				current.Runtime = nil
				return nil
			}); err != nil {
				t.Errorf("update VM state during cleanup: %v", err)
			}

			attachment := domain.NetworkAttachment{NamespacePID: runtime.NamespacePID}
			for _, nic := range runtime.NICs {
				attachment.NICs = append(attachment.NICs, domain.NICAttachment{NetworkID: nic.NetworkID, Tap: nic.Tap, NamespacePID: nic.NamespacePID})
			}
			if err := network.Release(t.Context(), attachment); err != nil {
				t.Errorf("release network during cleanup: %v", err)
			}
		})
		return machine
	}

	first := start("aaaaaaaa-0000-4000-8000-000000000000", "first", []domain.MachineNIC{{NetworkName: "default"}, {NetworkID: "data-network", NetworkName: "data"}})
	second := start("bbbbbbbb-0000-4000-8000-000000000000", "second", []domain.MachineNIC{{NetworkName: "default"}})
	if len(first.Runtime.NICs) != 2 || first.Runtime.NICs[0].Tap == first.Runtime.NICs[1].Tap {
		t.Fatalf("multi-NIC runtime = %#v", first.Runtime.NICs)
	}
	if first.Runtime.NICs[0].NamespacePID == first.Runtime.NICs[1].NamespacePID || second.Runtime.NICs[0].NamespacePID != first.Runtime.NICs[0].NamespacePID {
		t.Fatalf("per-network namespace assignment: first=%#v second=%#v", first.Runtime.NICs, second.Runtime.NICs)
	}
	firstPID, err := pidFromFile(first.Runtime.PIDFile)
	if err != nil {
		t.Fatal(err)
	}
	secondPID, err := pidFromFile(second.Runtime.PIDFile)
	if err != nil {
		t.Fatal(err)
	}
	firstQEMUNamespace, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", firstPID))
	if err != nil {
		t.Fatal(err)
	}
	secondQEMUNamespace, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", secondPID))
	if err != nil {
		t.Fatal(err)
	}
	hostNamespace, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defaultNamespace, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", first.Runtime.NICs[0].NamespacePID))
	if err != nil {
		t.Fatal(err)
	}
	dataNamespace, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", first.Runtime.NICs[1].NamespacePID))
	if err != nil {
		t.Fatal(err)
	}
	if firstQEMUNamespace != hostNamespace || secondQEMUNamespace != hostNamespace || defaultNamespace == hostNamespace || dataNamespace == hostNamespace || dataNamespace == defaultNamespace {
		t.Fatalf("network namespaces: host=%q qemu-first=%q qemu-second=%q default=%q data=%q", hostNamespace, firstQEMUNamespace, secondQEMUNamespace, defaultNamespace, dataNamespace)
	}
}

func pidFromFile(path string) (int, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		return 0, fmt.Errorf("invalid PID file %q", path)
	}
	return pid, nil
}
