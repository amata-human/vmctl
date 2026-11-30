// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	ipdry "github.com/NVIDIA/vmctl/internal/clients/ip/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestAnchorReconcilerClearsProvenDeadNamespace(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", NamespacePID: 4242, NamespaceProcessStartTime: 42, NamespaceHostBootID: "old-boot"}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := (AnchorReconciler{Store: store, IP: ipdry.New()}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || current.NamespacePID != 0 || current.NamespaceProcessStartTime != 0 || current.NamespaceHostBootID != "" {
		t.Fatalf("network = %#v, %v", current, err)
	}
}

func TestAnchorReconcilerBackfillsLiveLegacyIdentity(t *testing.T) {
	store := state.MustNew(t.TempDir())
	ip := ipdry.New()
	pid, err := ip.StartNamespace(t.Context(), "network-id")
	if err != nil {
		t.Fatal(err)
	}
	network := domain.Network{ID: "network-id", Name: "lab", NamespacePID: pid}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{NICs: []domain.RuntimeNIC{{NetworkID: network.ID, NamespacePID: pid}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := (AnchorReconciler{Store: store, IP: ip}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || current.NamespaceProcessStartTime != uint64(pid) || current.NamespaceHostBootID != "dry-run-host-boot" {
		t.Fatalf("network = %#v, %v", current, err)
	}
}

func TestAnchorReconcilerStopsValidatedUnusedNamespace(t *testing.T) {
	store := state.MustNew(t.TempDir())
	ip := ipdry.New()
	pid, err := ip.StartNamespace(t.Context(), "network-id")
	if err != nil {
		t.Fatal(err)
	}
	network := domain.Network{
		ID: "network-id", Name: "lab", NamespacePID: pid,
		NamespaceProcessStartTime: uint64(pid), NamespaceHostBootID: "dry-run-host-boot",
	}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := (AnchorReconciler{Store: store, IP: ip}).Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || current.NamespacePID != 0 {
		t.Fatalf("network = %#v, %v", current, err)
	}
	if ip.Namespaces()[pid].Alive {
		t.Fatal("unused namespace anchor remained alive")
	}
}

func TestAnchorReconcilerPreservesIdentityConflict(t *testing.T) {
	store := state.MustNew(t.TempDir())
	ip := ipdry.New()
	pid, err := ip.StartNamespace(t.Context(), "network-id")
	if err != nil {
		t.Fatal(err)
	}
	network := domain.Network{ID: "network-id", Name: "lab", NamespacePID: pid, NamespaceProcessStartTime: 999, NamespaceHostBootID: "dry-run-host-boot"}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	err = (AnchorReconciler{Store: store, IP: ip}).Reconcile(t.Context())
	if err == nil || !strings.Contains(err.Error(), "process identity does not match") {
		t.Fatalf("Reconcile() error = %v", err)
	}
	current, resolveErr := store.ResolveNetwork(t.Context(), network.ID)
	if resolveErr != nil || current.NamespaceProcessStartTime != 999 {
		t.Fatalf("conflicting network = %#v, %v", current, resolveErr)
	}
}

func TestAnchorReconcilerContinuesAfterIdentityConflict(t *testing.T) {
	store := state.MustNew(t.TempDir())
	ip := ipdry.New()
	pid, err := ip.StartNamespace(t.Context(), "conflict")
	if err != nil {
		t.Fatal(err)
	}
	for _, network := range []domain.Network{
		{ID: "conflict", Name: "a-conflict", NamespacePID: pid, NamespaceProcessStartTime: 999, NamespaceHostBootID: "dry-run-host-boot"},
		{ID: "dead", Name: "z-dead", NamespacePID: 9999, NamespaceProcessStartTime: 42, NamespaceHostBootID: "old-boot"},
	} {
		if err := store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	err = (AnchorReconciler{Store: store, IP: ip}).Reconcile(t.Context())
	if err == nil || !strings.Contains(err.Error(), "identity does not match") {
		t.Fatalf("missing identity conflict: %v", err)
	}
	current, err := store.ResolveNetwork(t.Context(), "dead")
	if err != nil {
		t.Fatal(err)
	}
	if current.NamespacePID != 0 {
		t.Fatalf("dead anchor not reconciled: %#v", current)
	}
	if !ip.Namespaces()[pid].Alive {
		t.Fatal("conflicting live anchor was terminated")
	}
}

func TestAnchorRetainedForUncertainMachineConsumer(t *testing.T) {
	for _, savedRuntime := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing runtime", true: "stopped with runtime"}[savedRuntime], func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			defer func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			}()
			ip := ipdry.New()
			pid, err := ip.StartNamespace(t.Context(), "network-id")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "lab", NamespacePID: pid}); err != nil {
				t.Fatal(err)
			}
			machine := domain.Machine{ID: "node-id", Name: "node", State: domain.MachineStopped}
			if savedRuntime {
				machine.Runtime = &domain.Runtime{NICs: []domain.RuntimeNIC{{NetworkID: "network-id"}}}
			} else {
				machine.NICs = []domain.MachineNIC{{NetworkID: "network-id"}}
			}
			if err := store.Add(t.Context(), machine); err != nil {
				t.Fatal(err)
			}
			if err := (AnchorReconciler{Store: store, IP: ip}).Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !ip.Namespaces()[pid].Alive {
				t.Fatal("uncertain consumer lost its anchor")
			}
		})
	}
}

func TestValidateNetworkDoesNotMutateUnusedAnchor(t *testing.T) {
	for _, alive := range []bool{false, true} {
		t.Run(fmt.Sprint(alive), func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			defer func() {
				if err := store.Close(); err != nil {
					t.Error(err)
				}
			}()
			ip := ipdry.New()
			pid := 4242
			if alive {
				var err error
				pid, err = ip.StartNamespace(t.Context(), "network-id")
				if err != nil {
					t.Fatal(err)
				}
			}
			network := domain.Network{ID: "network-id", Name: "net", NamespacePID: pid}
			if err := store.AddNetwork(t.Context(), network); err != nil {
				t.Fatal(err)
			}
			before, err := store.ResolveNetwork(t.Context(), network.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := (AnchorReconciler{Store: store, IP: ip}).ValidateNetwork(t.Context(), network.ID); err != nil {
				t.Fatal(err)
			}
			after, err := store.ResolveNetwork(t.Context(), network.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("validation changed saved network: before=%+v after=%+v", before, after)
			}
			if alive && !ip.Namespaces()[pid].Alive {
				t.Fatal("validation stopped unused anchor")
			}
		})
	}
}
