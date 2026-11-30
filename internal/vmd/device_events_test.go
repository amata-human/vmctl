// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmd

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestDaemonDeliversOnlySystemResetFromQMP(t *testing.T) {
	qmp := filepath.Join(t.TempDir(), "qmp.sock")
	listener, err := net.Listen("unix", toolqemu.LifecycleSocket(qmp))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	frames := make(chan string)
	served := make(chan error, 1)
	go func() {
		served <- func() (result error) {
			conn, err := listener.Accept()
			if err != nil {
				return err
			}
			defer func() { result = errors.Join(result, conn.Close()) }()
			encoder, decoder := json.NewEncoder(conn), json.NewDecoder(conn)
			if err := encoder.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
				return err
			}
			for range 2 {
				var req map[string]string
				if err := decoder.Decode(&req); err != nil {
					return err
				}
				if err := encoder.Encode(map[string]any{"return": map[string]string{"status": "prelaunch"}}); err != nil {
					return err
				}
			}
			for {
				select {
				case <-ctx.Done():
					return nil
				case name := <-frames:
					if err := encoder.Encode(map[string]any{"event": name}); err != nil {
						return err
					}
				}
			}
		}()
	}()
	server := &Server{}
	server.devices.start(ctx)
	defer func() {
		cancel()
		server.devices.close()
		if err := <-served; err != nil {
			t.Error(err)
		}
	}()
	// CLI working directories are independent of the selected state catalog.
	requestCtx, end := context.WithTimeout(invocation.WithProcessState(ctx, "/checkout", nil), time.Second)
	defer end()
	request := toolqemu.StartRequest{ID: "host", Devices: []toolqemu.NativeDevice{{Daemon: &deviceipc.Configuration{
		Attachment: deviceipc.Attachment{Directory: "/catalog"},
	}}}}
	if err := server.ObserveDeviceHost(requestCtx, request, toolqemu.Runtime{Generation: "generation", QMPPath: qmp}); err != nil {
		t.Fatal(err)
	}
	server.devices.mu.Lock()
	w := server.devices.watches["/catalog\x00host"]
	server.devices.mu.Unlock()
	if w == nil {
		t.Fatal("observer missing from state catalog; working directory must not select watcher identity")
	}
	// Attachment must reuse the pre-start observer. A second connection to the
	// single-client lifecycle monitor would wait forever for its QMP greeting.
	attached, err := server.devices.watch(requestCtx, "/catalog", "host", "generation", qmp)
	if err != nil {
		t.Fatal(err)
	}
	if attached != w {
		t.Fatal("attachment did not reuse the pre-start observer")
	}
	// Background starts do not carry CLI process state.
	if err := server.ObserveDeviceHost(ctx, request, toolqemu.Runtime{Generation: "generation", QMPPath: qmp}); err != nil {
		t.Fatal(err)
	}
	sub, release := server.devices.subscribe(ctx, w)
	defer release()
	if event := <-sub.events; event != device.HostPowerOn {
		t.Fatal(event)
	}
	for _, name := range []string{"STOP", "RESUME", "NIC_RX_FILTER_CHANGED", "RESET"} {
		select {
		case frames <- name:
		case <-time.After(time.Second):
			t.Fatal("QMP blocked")
		}
	}
	select {
	case event := <-sub.events:
		if event != device.HostReset {
			t.Fatalf("not a reset: %s", event)
		}
	case <-time.After(time.Second):
		t.Fatal("RESET was not delivered")
	}
	select {
	case event := <-sub.events:
		t.Fatalf("extra host event: %s", event)
	default:
	}
}

func TestDeviceHostRejectsInvalidStateDirectory(t *testing.T) {
	for _, tt := range []struct {
		name        string
		directories []string
		want        string
	}{
		{name: "missing", want: "device host has no state directory"},
		{name: "empty", directories: []string{""}, want: "device host has no state directory"},
		{name: "relative", directories: []string{".state"}, want: "device host has no state directory"},
		{name: "conflicting", directories: []string{"/catalog", "/other"}, want: "device host attachments have different state directories"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			request := toolqemu.StartRequest{ID: "host", Devices: []toolqemu.NativeDevice{{}}}
			for _, directory := range tt.directories {
				request.Devices = append(request.Devices, toolqemu.NativeDevice{Daemon: &deviceipc.Configuration{
					Attachment: deviceipc.Attachment{Directory: directory},
				}})
			}
			server := &Server{}
			ctx := invocation.WithProcessState(t.Context(), "/checkout", nil)
			if err := server.ObserveDeviceHost(ctx, request, toolqemu.Runtime{}); err == nil || err.Error() != tt.want {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestSlowDeviceCannotBlockQMP(t *testing.T) {
	server := &Server{}
	server.devices.start(t.Context())
	defer server.devices.close()
	w := &deviceWatch{subscribers: make(map[*deviceSubscription]struct{})}
	sub, release := server.devices.subscribe(t.Context(), w)
	defer release()
	for range 33 {
		server.devices.publish(w, device.HostReset)
	}
	select {
	case <-sub.ctx.Done():
		if err := context.Cause(sub.ctx); err == nil || err.Error() != "device host event queue is full" {
			t.Fatal(err)
		}
	default:
		t.Fatal("overflow silently dropped host events")
	}
}
