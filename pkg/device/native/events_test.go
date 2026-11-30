// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestNotifierCoalescesAndRevokesConcurrentWorkers(t *testing.T) {
	var signals atomic.Int64
	n := &eventNotifier{signal: func() { signals.Add(1) }}
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 1000 {
				n.Notify()
			}
		})
	}
	workers.Wait()
	if signals.Load() != 1 || !n.take() || n.take() {
		t.Fatal("notifications did not coalesce")
	}
	n.Notify() // A wake while the previous callback is running must survive.
	if signals.Load() != 2 || !n.take() {
		t.Fatal("continuation was lost")
	}
	for range 16 {
		workers.Go(func() {
			for range 1000 {
				n.Notify()
			}
		})
	}
	n.close()
	count := signals.Load()
	workers.Wait()
	n.Notify()
	if n.take() || signals.Load() != count {
		t.Fatal("closed notifier scheduled frontend work")
	}
}

func eventLaunch(t *testing.T) string {
	t.Helper()
	var metadata bytes.Buffer
	if err := WriteDescriptor(&metadata); err != nil {
		t.Fatal(err)
	}
	var descriptor domain.DeviceDescriptor
	if err := json.Unmarshal(metadata.Bytes(), &descriptor); err != nil {
		t.Fatal(err)
	}
	endpoint := descriptor.Ports["left"]
	if !endpoint.Events {
		t.Fatal("event declaration missing from descriptor")
	}
	data, err := json.Marshal(devicecore.Configuration{Configuration: transport.Configuration{Port: "left"}, Interface: &endpoint})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func awaitEvent(t *testing.T, scheduled <-chan struct{}) {
	t.Helper()
	select {
	case <-scheduled:
	case <-time.After(5 * time.Second):
		t.Fatal("frontend wakeup missing")
	}
}

func TestEventsDispatchDMAContinuationResetAndClose(t *testing.T) {
	var retained device.Notifier
	var runs, resets, started int
	var fail error
	registerTestSetup(t, func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.EnableDMA(); err != nil {
			return err
		}
		memory, err := s.Host().Memory()
		if err != nil {
			return err
		}
		retained, err = s.OnEvent(func() error {
			runs++
			if fail != nil {
				return fail
			}
			if err := memory.Write(0x100, []byte{1}); err != nil {
				return err
			}
			if runs == 1 {
				retained.Notify()
			}
			return nil
		})
		if err != nil {
			return err
		}
		// basicSetup already installs the reset callback.
		s.reset = func() { resets++ }
		if err := s.OnAttach(func() error { started++; return nil }); err != nil {
			return err
		}
		return s.Attach()
	})
	path := eventLaunch(t)
	if started != 0 || runs != 0 {
		t.Fatal("metadata ran live callbacks")
	}
	if _, err := openDMA(path, &testDMA{}); !errors.Is(err, ErrEventsUnavailable) {
		t.Fatalf("old frontend accepted events: %v", err)
	}
	scheduled := make(chan struct{}, 10)
	backend := &testDMA{}
	instance, err := openEvents(path, backend, func() { scheduled <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := instance.Close(); err != nil {
			t.Error(err)
		}
	})
	awaitEvent(t, scheduled) // Initial peer subscription requests reconciliation.
	if runs != 0 || backend.calls != 0 {
		t.Fatal("worker entered handler or DMA")
	}
	if err := instance.HandleEvents(); err != nil {
		t.Fatal(err)
	}
	awaitEvent(t, scheduled)
	if err := instance.HandleEvents(); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if err := instance.HandleEvents(); err != nil {
			t.Fatal(err)
		}
	}
	if runs != 2 || backend.calls != 2 {
		t.Fatalf("idle callbacks did work: runs=%d DMA=%d", runs, backend.calls)
	}
	instance.Reset()
	awaitEvent(t, scheduled)
	if err := instance.HandleEvents(); err != nil {
		t.Fatal(err)
	}
	if resets != 1 || runs != 3 {
		t.Fatal("reset did not reconcile")
	}
	fail = errors.New("broken queue")
	retained.Notify()
	awaitEvent(t, scheduled)
	err = instance.HandleEvents()
	if !errors.Is(err, fail) || err.Error() != "native device event handler failed\n  system error: broken queue" {
		t.Fatalf("terminal error lost: %v", err)
	}
	retained.Notify()
	if err := instance.HandleEvents(); err != nil {
		t.Fatal(err)
	}
	if runs != 4 {
		t.Fatal("terminal error did not stop dispatch")
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
	retained.Notify()
	select {
	case <-scheduled:
		t.Fatal("revoked notifier scheduled work")
	default:
	}
}

func TestEventSetupFailureRevokesEscapedNotifier(t *testing.T) {
	var retained device.Notifier
	cause := errors.New("setup failure")
	registerTestSetup(t, func(s *Setup) error {
		var err error
		retained, err = s.OnEvent(func() error { return nil })
		if err != nil {
			return err
		}
		return cause
	})
	var metadata bytes.Buffer
	if err := WriteDescriptor(&metadata); !errors.Is(err, cause) {
		t.Fatal(err)
	}
	n := retained.(*eventNotifier)
	n.Notify()
	if n.take() {
		t.Fatal("failed metadata retained a live notifier")
	}
}

func TestEventDeclarationDiagnostics(t *testing.T) {
	handler := func() error { return nil }
	n := &eventNotifier{signal: func() {}}
	s := &Setup{notifier: n}
	for _, run := range []func() error{
		func() error { _, err := s.OnEvent(nil); return err },
		func() error {
			if _, err := s.OnEvent(handler); err != nil {
				return err
			}
			_, err := s.OnEvent(handler)
			return err
		},
	} {
		err := run()
		if err == nil || err.Error() != "device setup accepts exactly one nonnil event handler" {
			t.Fatalf("declaration error: %v", err)
		}
	}
	s.sealed = true
	if _, err := s.OnEvent(handler); err == nil || err.Error() != "device setup is sealed" {
		t.Fatalf("sealed declaration: %v", err)
	}
	unavailable := &Setup{}
	_, err := unavailable.OnEvent(handler)
	if !errors.Is(err, ErrEventsUnavailable) || err.Error() != "native device cannot request frontend events\n  hint: use a frontend with device event support" {
		t.Fatalf("unavailable frontend: %v", err)
	}
}

func TestEventVFGeometryDiagnostic(t *testing.T) {
	expected := device.PCIInterface{Events: true}
	actual := expected
	actual.Events = false
	err := vfGeometryError("host", 2, expected, actual)
	want := "device virtual function does not match its declared hardware geometry\n  port: host\n  VF index: 2\n  expected event dispatch: enabled\n  actual event dispatch: disabled\n  hint: update the VF setup to use the expected value"
	if err.Error() != want {
		t.Fatalf("event geometry diagnostic: %v", err)
	}
}
