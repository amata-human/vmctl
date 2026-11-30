// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/devicecore/daemonclient"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func nativeStore(t *testing.T, capabilities ...bool) (*state.Store, domain.VirtualDevice) {
	t.Helper()
	directory, err := os.MkdirTemp("", "vmlife-")
	if err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(directory)
	t.Cleanup(func() {
		if err := errors.Join(store.Close(), os.RemoveAll(directory)); err != nil {
			t.Error(err)
		}
	})
	d := domain.VirtualDevice{ID: "power", Name: "board/power", Stack: "board", Descriptor: domain.DeviceDescriptor{ABI: 2, Name: "fixture", Ports: map[string]device.PCIInterface{"host": {}, "chip": {Chip: true, PowerControl: len(capabilities) > 0 && capabilities[0], ConsoleControl: len(capabilities) > 1 && capabilities[1]}}}, Ports: []domain.DevicePort{{Name: "host", BindingID: "host-binding", Policy: transport.Config{BindingID: "host-binding"}}, {Name: "chip", BindingID: "chip-binding", Policy: transport.Config{BindingID: "chip-binding"}}}}
	if err := store.AddDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, p := range d.Ports {
		grant := "observe"
		if p.Name == "chip" {
			grant = "ensure_on"
		}
		m := domain.Machine{ID: p.Name, Name: p.Name, Stack: d.Stack, State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "board_power", DeviceID: d.ID, Source: d.Name, Port: p.Name, Lifecycle: []string{grant}}}}
		if p.Name == "host" {
			m.State = domain.MachineRunning
			m.Runtime = &domain.Runtime{Generation: "generation", Phase: domain.RuntimeRunning}
		}
		if err := store.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetStackDeviceLifecycle(t.Context(), d.Stack, true); err != nil {
		t.Fatal(err)
	}
	devices, err := store.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return store, devices[0]
}

type devicePowerFunc func(context.Context, string, string, func(context.Context) error, vmdconfig.VMDConfig) error

func (f devicePowerFunc) EnsureDeviceOn(ctx context.Context, directory, target string, authorize func(context.Context) error, config vmdconfig.VMDConfig) error {
	return f(ctx, directory, target, authorize, config)
}

func deviceTestServer(t *testing.T, store *state.Store, executor devicePowerFunc) (*Server, deviceipc.Configuration, *deviceWatch) {
	t.Helper()
	server := NewServer(io.Discard)
	server.Registry = fixedStateRegistry{directories: []string{store.Dir()}}
	server.SocketPath = filepath.Join(store.Dir(), "runtime", "vm", "daemon.sock")
	if err := os.Mkdir(filepath.Dir(filepath.Dir(server.SocketPath)), 0700); err != nil {
		t.Fatal(err)
	}
	server.SetStoreOpener(func(string, vmdconfig.VMDConfig) (*state.Store, func() error, error) {
		return store, func() error { return nil }, nil
	})
	server.devices.executor = executor
	ready := make(chan struct{})
	server.Ready = func() error { close(ready); return nil }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.ServeCommands(ctx) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("daemon startup: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("daemon startup timed out")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("device daemon did not exit")
		}
	})
	// Inject an already-connected monitor. QMP itself is tested separately.
	w := &deviceWatch{generation: "generation", ready: make(chan struct{}), done: make(chan struct{}), cancel: func() {}, subscribers: make(map[*deviceSubscription]struct{})}
	close(w.ready)
	server.devices.mu.Lock()
	server.devices.watches[store.Dir()+"\x00host"] = w
	server.devices.mu.Unlock()
	config := deviceipc.Configuration{Socket: server.SocketPath, Attachment: deviceipc.Attachment{Directory: store.Dir(), DeviceID: "power", Port: "host", Generation: "generation"}}
	return server, config, w
}

func openDeviceClient(t *testing.T, config deviceipc.Configuration) *daemonclient.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := daemonclient.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func TestDevicePowerHandleWorksWhileChipIsOff(t *testing.T) {
	store, _ := nativeStore(t)
	var calls atomic.Int32
	server, config, w := deviceTestServer(t, store, func(ctx context.Context, directory, target string, authorize func(context.Context) error, _ vmdconfig.VMDConfig) error {
		if directory != store.Dir() || target != "chip" {
			return errors.New("wrong power scope")
		}
		if err := authorize(ctx); err != nil {
			return err
		}
		calls.Add(1)
		return nil
	})
	c := openDeviceClient(t, config)
	chip, err := c.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chip("host"); err == nil || err.Error() != "device chip power is not granted\n  port: host" {
		t.Fatalf("host power=%v", err)
	}
	if _, err := c.Chip("unrelated"); err == nil {
		t.Fatal("unrelated chip handle granted")
	}
	events := make(chan device.HostEvent, 4)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- c.WatchHost(ctx, func(ctx context.Context, event device.HostEvent) error {
			if err := chip.EnsureOn(ctx); err != nil {
				return err
			}
			events <- event
			return nil
		})
	}()
	defer func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	select {
	case event := <-events:
		if event != device.HostPowerOn {
			t.Fatal(event)
		}
	case <-time.After(time.Second):
		t.Fatal("no activation")
	}
	// No polling turns a deliberately stopped chip back on.
	if calls.Load() != 1 {
		t.Fatal("unexpected reconciliation")
	}
	releaseHost, err := store.ClaimMachineOperation(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	server.devices.publish(w, device.HostReset)
	resetBeforeRelease := false
	select {
	case event := <-events:
		if event != device.HostReset {
			t.Fatal(event)
		}
		resetBeforeRelease = true
	case <-time.After(time.Second):
	}
	if err := releaseHost(); err != nil {
		t.Fatal(err)
	}
	if !resetBeforeRelease {
		select {
		case event := <-events:
			if event != device.HostReset {
				t.Fatal(event)
			}
		case <-time.After(time.Second):
			t.Fatal("reset remained blocked after source claim release")
		}
		t.Fatal("reset power request waited for the host lifecycle claim")
	}
	if calls.Load() != 2 {
		t.Fatal("reset did not reconcile")
	}
	// An idle device session must not prevent state-management operations.
	lockCtx, unlock := context.WithTimeout(t.Context(), time.Second)
	defer unlock()
	if err := server.stateMu.Lock(lockCtx); err != nil {
		t.Fatal(err)
	}
	server.stateMu.Unlock()
}

func TestDevicePowerRejectsRevokedOrReplacedHost(t *testing.T) {
	for _, replacement := range []string{"revoked", "generation"} {
		t.Run(replacement, func(t *testing.T) {
			store, d := nativeStore(t)
			var calls atomic.Int32
			_, config, _ := deviceTestServer(t, store, func(ctx context.Context, _, _ string, authorize func(context.Context) error, _ vmdconfig.VMDConfig) error {
				if err := authorize(ctx); err != nil {
					return err
				}
				calls.Add(1)
				return nil
			})
			c := openDeviceClient(t, config)
			chip, err := c.Chip("chip")
			if err != nil {
				t.Fatal(err)
			}
			if replacement == "revoked" {
				if err := store.SetStackDeviceLifecycle(t.Context(), d.Stack, false); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := store.Update(t.Context(), "host", func(m *domain.Machine) error { m.Runtime.Generation = "replacement"; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			if err := chip.EnsureOn(t.Context()); err == nil {
				t.Fatal("stale handle powered chip")
			}
			if calls.Load() != 0 {
				t.Fatal("stale handle reached mutation")
			}
		})
	}
}

func TestDeviceDisconnectCancelsQueuedPower(t *testing.T) {
	store, _ := nativeStore(t)
	started := make(chan struct{})
	canceled := make(chan error, 1)
	_, config, _ := deviceTestServer(t, store, func(ctx context.Context, _, _ string, authorize func(context.Context) error, _ vmdconfig.VMDConfig) error {
		close(started)
		<-ctx.Done()
		err := ctx.Err()
		canceled <- err
		return err
	})
	c := openDeviceClient(t, config)
	chip, err := c.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- chip.EnsureOn(t.Context()) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("power did not start")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("power outlived attachment")
	}
	if err := <-done; err == nil {
		t.Fatal("disconnected power succeeded")
	}
}

func TestDeviceAttachmentWaitsForStartupClaim(t *testing.T) {
	store, _ := nativeStore(t)
	_, config, _ := deviceTestServer(t, store, nil)
	release, err := store.ClaimMachineOperation(t.Context(), "host")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		client *daemonclient.Client
		err    error
	}
	done := make(chan result, 1)
	go func() { c, err := daemonclient.Open(ctx, config); done <- result{c, err} }()
	select {
	case result := <-done:
		if result.client != nil {
			if err := result.client.Close(); err != nil {
				t.Error(err)
			}
		}
		t.Fatalf("attachment bypassed startup claim: %v", result.err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	outcome := <-done
	if outcome.err != nil {
		t.Fatal(outcome.err)
	}
	if err := outcome.client.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceReportsPowerFailure(t *testing.T) {
	store, _ := nativeStore(t)
	_, config, _ := deviceTestServer(t, store, func(context.Context, string, string, func(context.Context) error, vmdconfig.VMDConfig) error {
		return errors.New("chip launch failed")
	})
	c := openDeviceClient(t, config)
	chip, err := c.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	if err := chip.EnsureOn(t.Context()); err == nil || !strings.Contains(err.Error(), "chip launch failed") {
		t.Fatal(err)
	}
}

func TestDeviceRejectsUnknownCatalogAndRuntime(t *testing.T) {
	store, _ := nativeStore(t)
	_, config, _ := deviceTestServer(t, store, nil)
	for _, change := range []func(*deviceipc.Configuration){func(c *deviceipc.Configuration) { c.Directory = "/unregistered" }, func(c *deviceipc.Configuration) { c.Generation = "stale" }} {
		denied := config
		change(&denied)
		c, err := daemonclient.Open(t.Context(), denied)
		if c != nil {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}
		if err == nil {
			t.Fatal("invalid attachment was accepted")
		}
	}
}

func TestDeviceHandleCannotRetargetReboundChip(t *testing.T) {
	store, d := nativeStore(t)
	var calls atomic.Int32
	_, config, _ := deviceTestServer(t, store, func(ctx context.Context, _, _ string, authorize func(context.Context) error, _ vmdconfig.VMDConfig) error {
		if err := authorize(ctx); err != nil {
			return err
		}
		calls.Add(1)
		return nil
	})
	c := openDeviceClient(t, config)
	chip, err := c.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "chip", func(m *domain.Machine) error { m.Devices = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "replacement-chip", Name: "replacement-chip", Stack: d.Stack, State: domain.MachineStopped, Devices: []domain.DeviceAttachment{{Name: "board_power", DeviceID: d.ID, Source: d.Name, Port: "chip", Lifecycle: []string{"ensure_on"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := chip.EnsureOn(t.Context()); err == nil || err.Error() != "device chip attachment identity changed" {
		t.Fatalf("retargeted handle: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("rebound chip reached mutation")
	}
}

func TestDeviceEnsureOnContextCancelsDaemonWork(t *testing.T) {
	store, _ := nativeStore(t)
	started := make(chan struct{})
	stopped := make(chan error, 1)
	_, config, _ := deviceTestServer(t, store, func(ctx context.Context, _, _ string, _ func(context.Context) error, _ vmdconfig.VMDConfig) error {
		close(started)
		<-ctx.Done()
		err := ctx.Err()
		stopped <- err
		return err
	})
	c := openDeviceClient(t, config)
	chip, err := c.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- chip.EnsureOn(ctx) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("power did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("power call ignored cancellation")
	}
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("daemon ignored cancellation")
	}
}
