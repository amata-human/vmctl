// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"errors"
	"testing"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
)

func TestClientModelsNamespaceLinkAndExportLifecycle(t *testing.T) {
	client := New()
	pid, err := client.StartNamespace(t.Context(), "network-id")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureBridge(t.Context(), pid, toolip.Bridge{Name: "vmbtest", MTU: 1500}); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureTap(t.Context(), pid, toolip.Tap{Name: "vmttest", Bridge: "vmbtest", MTU: 1500}); err != nil {
		t.Fatal(err)
	}
	file, err := client.OpenTap(t.Context(), pid, "vmttest")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	export := toolip.Export{HostInterface: "vmxhost", NetworkInterface: "vmxpeer", HostMAC: "02:00:00:00:00:01", Bridge: "vmbtest", Alias: "vm-export:test", MTU: 1500}
	if err := client.PublishExport(t.Context(), pid, export); err != nil {
		t.Fatal(err)
	}
	observed, err := client.ObserveExport(t.Context(), pid, export)
	if err != nil || observed.State != toolip.ExportPresent {
		t.Fatalf("ObserveExport = %#v, %v", observed, err)
	}
	client.AttachExport(export.HostInterface)
	observed, err = client.ObserveExport(t.Context(), pid, export)
	if err != nil || observed.State != toolip.ExportAttached {
		t.Fatalf("attached ObserveExport = %#v, %v", observed, err)
	}
	if err := client.StopNamespace(t.Context(), pid); err != nil {
		t.Fatal(err)
	}
	observation, err := client.ObserveNamespace(pid, "network-id")
	if err != nil {
		t.Fatal(err)
	}
	if observation.Alive || observation.Owned {
		t.Fatalf("stopped namespace = %#v", observation)
	}
}

func TestBeforeEffectFaultLeavesNamespaceStateUnchanged(t *testing.T) {
	client := New()
	cause := errors.New("namespace launch failed")
	client.AddFault(Fault{Operation: toolip.OperationStartNamespace, Point: BeforeEffect, Err: cause})
	if _, err := client.StartNamespace(t.Context(), "network-id"); !errors.Is(err, cause) {
		t.Fatalf("StartNamespace error = %v", err)
	}
	if len(client.Namespaces()) != 0 {
		t.Fatalf("namespaces after before-effect fault = %#v", client.Namespaces())
	}
}

func TestObserveNamespaceReturnsInjectedFailure(t *testing.T) {
	client := New()
	cause := errors.New("namespace observation failed")
	client.AddFault(Fault{Operation: toolip.OperationObserveNamespace, Err: cause})
	if _, err := client.ObserveNamespace(4242, "network-id"); !errors.Is(err, cause) {
		t.Fatalf("ObserveNamespace() error = %v, want %v", err, cause)
	}
}

func TestObserveTapRequiresOwnedLiveNamespaceAndExactInterface(t *testing.T) {
	client := New()
	pid, err := client.StartNamespace(t.Context(), "network-id")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureTap(t.Context(), pid, toolip.Tap{Name: "vmttest"}); err != nil {
		t.Fatal(err)
	}
	present, err := client.ObserveTap(t.Context(), pid, "network-id", "vmttest")
	if err != nil || !present.NamespaceAlive || !present.NamespaceOwned || !present.Present {
		t.Fatalf("present ObserveTap() = %#v, %v", present, err)
	}
	foreign, err := client.ObserveTap(t.Context(), pid, "other-network", "vmttest")
	if err != nil || !foreign.NamespaceAlive || foreign.NamespaceOwned || foreign.Present {
		t.Fatalf("foreign ObserveTap() = %#v, %v", foreign, err)
	}
	missing, err := client.ObserveTap(t.Context(), pid, "network-id", "missing")
	if err != nil || missing.Present {
		t.Fatalf("missing ObserveTap() = %#v, %v", missing, err)
	}
}

func TestAfterEffectFaultPreservesAppliedStateForRecoveryTests(t *testing.T) {
	client := New()
	pid, err := client.StartNamespace(t.Context(), "network-id")
	if err != nil {
		t.Fatal(err)
	}
	client.AddFault(Fault{Operation: toolip.OperationEnsureBridge, Point: AfterEffect, Err: errors.New("acknowledgement lost")})
	bridge := toolip.Bridge{Name: "vmbtest", MTU: 9000}
	if err := client.EnsureBridge(t.Context(), pid, bridge); err == nil {
		t.Fatal("EnsureBridge unexpectedly succeeded")
	}
	if got := client.Namespaces()[pid].Bridges[bridge.Name]; got != bridge {
		t.Fatalf("bridge after after-effect fault = %#v", got)
	}
}
