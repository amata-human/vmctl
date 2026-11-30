// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/device"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

type deviceTeardownFixture struct {
	store   *state.Store
	devices device.Service
	stacks  StackService
	source  string
	sources devicetest.Sources
	device  domain.VirtualDevice
}

func newDeviceTeardownFixture(t *testing.T) *deviceTeardownFixture {
	t.Helper()
	f := &deviceTeardownFixture{store: state.MustNew(t.TempDir()), sources: devicetest.Sources{}}
	t.Cleanup(func() {
		if err := f.store.Close(); err != nil {
			t.Error(err)
		}
	})
	f.source, _ = f.sources.Add(t, devicetest.Simple())
	f.compose()
	d, err := f.devices.PrepareBuild(t.Context(), "lab", "device", f.source)
	if err != nil {
		t.Fatal(err)
	}
	// Device-owned artifacts, such as filesystem state, live beside the identity.
	if err := os.MkdirAll(filepath.Join(f.artifacts(d), "files"), 0700); err != nil {
		t.Fatal(err)
	}
	f.device = d
	if err := f.store.UpsertStackRegistration(t.Context(), domain.StackRegistration{Name: "lab", Source: "/missing/stack.yaml"}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *deviceTeardownFixture) compose() {
	f.devices = device.Service{Store: f.store, Packages: &devicepackage.Service{Store: f.store, Platform: devicepackage.HostPlatform(), Compiler: f.sources}}
	f.stacks = NewStackService(f.store, &recordingRuntime{})
	f.stacks.RemoveDevice = f.devices.Remove
}

func (f *deviceTeardownFixture) artifacts(d domain.VirtualDevice) string {
	return filepath.Join(f.store.Dir(), "devices", d.ID)
}

func (f *deviceTeardownFixture) reopen(t *testing.T) {
	t.Helper()
	dir := f.store.Dir()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	f.store = state.MustNew(dir)
	f.compose()
}

func TestDeviceTeardownRetainsStackAndResumesWithoutManifest(t *testing.T) {
	f := newDeviceTeardownFixture(t)
	directory := f.artifacts(f.device)
	if err := os.Chmod(directory, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(directory, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
	if _, err := f.stacks.DownRegistered(t.Context(), "lab", DownOptions{Force: true}); err == nil {
		t.Fatal("expected cleanup failure")
	}
	d, err := f.devices.Resolve(t.Context(), f.device.ID)
	if err != nil || d.Phase != "deleting" {
		t.Fatalf("pending device=%+v, %v", d, err)
	}
	deployment, err := f.stacks.InspectDeployment(t.Context(), "lab")
	if err != nil || !deployment.Registered || deployment.Teardown == nil {
		t.Fatalf("lost stack cleanup intent: %+v, %v", deployment, err)
	}
	if _, err := f.devices.PrepareBuild(t.Context(), "lab", "another", f.source); err == nil {
		t.Fatal("built a new child during teardown")
	}
	if err := os.RemoveAll(f.source); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.stacks.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("artifacts remain: %v", err)
	}
	if _, err := f.store.StackRegistration(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("registration remains: %v", err)
	}
	if _, err := f.store.StackTeardown(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("intent remains: %v", err)
	}
}

func TestBuildOnlyDeviceCanBeTornDownByName(t *testing.T) {
	f := newDeviceTeardownFixture(t)
	if err := f.store.RemoveStackRegistration(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.source); err != nil {
		t.Fatal(err)
	}
	if _, err := f.stacks.DownRegistered(t.Context(), "lab", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.artifacts(f.device)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("artifacts remain: %v", err)
	}
}

func TestStackCannotFinishWhenCleanupProviderLeavesDevice(t *testing.T) {
	f := newDeviceTeardownFixture(t)
	f.stacks.RemoveDevice = func(context.Context, string) error { return nil }
	_, err := f.stacks.DownRegistered(t.Context(), "lab", DownOptions{})
	if err == nil {
		t.Fatal("stack finished while a device remained")
	}
	if _, err := f.store.StackRegistration(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.StackTeardown(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	f.stacks.RemoveDevice = f.devices.Remove
	if err := f.stacks.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestStaleTeardownWorkerDoesNotDeleteNewStack(t *testing.T) {
	f := newDeviceTeardownFixture(t)
	if _, err := f.stacks.DownRegistered(t.Context(), "lab", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	replacement, err := f.devices.PrepareBuild(t.Context(), "lab", "device", f.source)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.stacks.ReconcileStack(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.devices.Resolve(t.Context(), replacement.ID); err != nil {
		t.Fatal(err)
	}
}

type interruptedNetworkRuntime struct {
	recordingRuntime
	fail    bool
	cleaned domain.Network
	cleanup func(context.Context) error
}

func (r *interruptedNetworkRuntime) DestroyNetwork(ctx context.Context, n domain.Network, _ DownOptions) error {
	if _, err := r.store.RemoveNetwork(ctx, n.ID); err != nil {
		return err
	}
	if r.fail {
		return errors.New("interrupted before namespace cleanup")
	}
	if r.cleanup != nil {
		if err := r.cleanup(ctx); err != nil {
			return err
		}
	}
	r.cleaned = n
	return nil
}

func TestStackRecoversNetworkAfterCatalogRemoval(t *testing.T) {
	f := newDeviceTeardownFixture(t)
	n := domain.Network{ID: "network", Name: "network", Stack: "lab", Bridge: "bridge", NamespacePID: 123,
		NamespaceProcessStartTime: 456, NamespaceHostBootID: "boot"}
	if err := f.store.AddNetwork(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	runtime := &interruptedNetworkRuntime{recordingRuntime: recordingRuntime{store: f.store}, fail: true}
	f.stacks.Runtime = runtime
	if _, err := f.stacks.DownRegistered(t.Context(), "lab", DownOptions{}); err == nil {
		t.Fatal("expected interrupted namespace cleanup")
	}
	if _, err := f.store.ResolveNetwork(t.Context(), n.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("catalog removal did not happen: %v", err)
	}
	if err := f.store.FinishStackTeardown(t.Context(), "lab"); err == nil {
		t.Fatal("forgot a network whose runtime cleanup was not acknowledged")
	}
	f.reopen(t)
	runtime = &interruptedNetworkRuntime{recordingRuntime: recordingRuntime{store: f.store}}
	f.stacks.Runtime = runtime
	if err := f.stacks.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if runtime.cleaned != n {
		t.Fatalf("recovery lost the network runtime identity: %+v", runtime.cleaned)
	}
	if _, err := f.store.StackRegistration(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("registration remains: %v", err)
	}
}

func TestStackRetainsBoundDeviceWhenMachineCleanupDoesNotComplete(t *testing.T) {
	f := newDeviceTeardownFixture(t)
	m := domain.Machine{ID: "machine", Name: "machine", Stack: "lab", State: domain.MachineRunning,
		Devices: []domain.DeviceAttachment{{Name: "device", DeviceID: f.device.ID, Source: f.device.Name,
			Port: "left", Library: f.device.Library}}}
	if err := f.store.Add(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	// This provider acknowledges stop and destruction without applying either.
	// The state boundary must still refuse to forget the stack or its device.
	if _, err := f.stacks.DownRegistered(t.Context(), "lab", DownOptions{}); err == nil {
		t.Fatal("finished with a live device owner")
	}
	if _, err := f.store.StackRegistration(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.StackTeardown(t.Context(), "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.device.Library); err != nil {
		t.Fatal(err)
	}
}

type failingTeardownClaims struct {
	Store
	calls []string
}

func (*failingTeardownClaims) ListStackTeardowns(context.Context) ([]domain.StackTeardown, error) {
	return []domain.StackTeardown{{Stack: "first"}, {Stack: "second"}}, nil
}

func (s *failingTeardownClaims) ClaimStackOperation(_ context.Context, name string) (func() error, error) {
	s.calls = append(s.calls, name)
	return nil, errors.New("claim unavailable for " + name)
}

func TestReconcileAttemptsEveryStackTeardown(t *testing.T) {
	store := &failingTeardownClaims{}
	service := NewStackService(store, &recordingRuntime{})
	err := service.Reconcile(t.Context())
	if len(store.calls) != 2 || err == nil || !strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "second") {
		t.Fatalf("teardown attempts = %v, failures = %v", store.calls, err)
	}
}
