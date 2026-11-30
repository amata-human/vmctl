// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type controlExecutor struct {
	devicePowerFunc
	run func(context.Context, string, func(context.Context) error) (device.ChipState, io.ReadWriteCloser, error)
}

func (e controlExecutor) ControlDevice(ctx context.Context, _, target, action string, authorize func(context.Context) error, _ vmdconfig.VMDConfig) (device.ChipState, io.ReadWriteCloser, error) {
	if target != "chip" {
		return device.ChipState{}, nil, errors.New("wrong target")
	}
	return e.run(ctx, action, authorize)
}

func TestDeviceControlIndependentGrantsAndRevocation(t *testing.T) {
	store, _ := nativeStore(t)
	if _, err := store.Update(t.Context(), "chip", func(m *domain.Machine) error {
		m.Devices[0].Lifecycle = []string{"console", "reset", "observe_state"}
		m.State = domain.MachineRunning
		m.Runtime = &domain.Runtime{Generation: "chip-generation", Phase: domain.RuntimeRunning}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	server, config, _ := deviceTestServer(t, store, nil)
	serial, guest := net.Pipe()
	t.Cleanup(func() {
		if err := guest.Close(); err != nil {
			t.Error(err)
		}
	})
	resets := 0
	server.devices.executor = controlExecutor{run: func(ctx context.Context, action string, authorize func(context.Context) error) (device.ChipState, io.ReadWriteCloser, error) {
		if err := authorize(ctx); err != nil {
			return device.ChipState{}, nil, err
		}
		snapshot := device.ChipState{Power: "on", Generation: "chip-generation"}
		switch action {
		case "console":
			return snapshot, serial, nil
		case "reset":
			resets++
		case "observe_state":
		default:
			return snapshot, nil, errors.New("unexpected action")
		}
		return snapshot, nil, nil
	}}
	client := openDeviceClient(t, config)
	power, err := client.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	control := power.(device.ChipControl)
	if err := control.EnsureOn(t.Context()); err == nil || err.Error() != "device chip capability is not granted\n  port: chip\n  capability: ensure_on" {
		t.Fatalf("ungranted power-on: %v", err)
	}
	snapshot, err := control.State(t.Context())
	if err != nil || snapshot.Power != "on" || snapshot.Generation != "chip-generation" {
		t.Fatalf("state=%+v error=%v", snapshot, err)
	}
	stream, err := control.Console(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stream.Close(); err != nil {
			t.Error(err)
		}
	})
	// Exercise more than one IPC packet, including retained short reads.
	payload := strings.Repeat("serial input\x00", 1024)
	writes := make(chan error, 1)
	go func() { _, err := stream.Write([]byte(payload)); writes <- err }()
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(guest, got); err != nil || string(got) != payload {
		t.Fatalf("serial input: %v", err)
	}
	if err := <-writes; err != nil {
		t.Fatal(err)
	}
	go func() { _, err := guest.Write([]byte(payload)); writes <- err }()
	if _, err := io.ReadFull(stream, got); err != nil || string(got) != payload {
		t.Fatalf("serial output: %v", err)
	}
	if err := <-writes; err != nil {
		t.Fatal(err)
	}
	// Input is now blocked on the serial destination, but reset uses another channel.
	if _, err := stream.Write([]byte("blocked")); err != nil {
		t.Fatal(err)
	}
	if err := control.Reset(t.Context()); err != nil || resets != 1 {
		t.Fatalf("reset=%v count=%d", err, resets)
	}
	if err := store.SetStackDeviceLifecycle(t.Context(), "board", false); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { _, err := stream.Read(make([]byte, 1)); ended <- err }()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "authority") {
			t.Fatalf("revocation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked input prevented console revocation")
	}
	if err := control.Reset(t.Context()); err == nil {
		t.Fatal("revoked reset succeeded")
	}
}

func TestDeviceConsoleCancellationUnblocksBackpressure(t *testing.T) {
	for _, parentClose := range []bool{false, true} {
		t.Run(fmt.Sprint("parent_close=", parentClose), func(t *testing.T) {
			store, _ := nativeStore(t)
			if _, err := store.Update(t.Context(), "chip", func(m *domain.Machine) error { m.Devices[0].Lifecycle = []string{"console"}; return nil }); err != nil {
				t.Fatal(err)
			}
			server, config, _ := deviceTestServer(t, store, nil)
			serial, guest := net.Pipe()
			defer func() {
				if err := guest.Close(); err != nil {
					t.Error(err)
				}
			}()
			server.devices.executor = controlExecutor{run: func(ctx context.Context, _ string, authorize func(context.Context) error) (device.ChipState, io.ReadWriteCloser, error) {
				return device.ChipState{Power: "on"}, serial, authorize(ctx)
			}}
			client := openDeviceClient(t, config)
			power, err := client.Chip("chip")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			stream, err := power.(device.ChipControl).Console(ctx)
			if err != nil {
				t.Fatal(err)
			}
			read := make(chan error, 1)
			go func() { _, err := stream.Read(make([]byte, 1)); read <- err }()
			if parentClose {
				if err := client.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			defer cancel()
			select {
			case err := <-read:
				if err == nil {
					t.Fatal("cancelled console read succeeded")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("console read ignored cancellation")
			}
			if err := stream.Close(); err != nil {
				t.Fatal(err)
			}

		})
	}
}

func TestDeviceControlServerRejectsUngrantablePort(t *testing.T) {
	store, _ := nativeStore(t)
	server, config, _ := deviceTestServer(t, store, nil)
	server.devices.executor = controlExecutor{run: func(context.Context, string, func(context.Context) error) (device.ChipState, io.ReadWriteCloser, error) {
		t.Error("ungranted request reached executor")
		return device.ChipState{}, nil, nil
	}}
	conn, err := net.Dial("unixpacket", config.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	wire := deviceipc.New(conn)
	if err := wire.Send(deviceipc.Message{Version: deviceipc.DaemonProtocolVersion, Operation: deviceipc.Operation, Device: &config.Attachment}); err != nil {
		t.Fatal(err)
	}
	if _, err := wire.Receive(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"reset", "power_off", "observe_state", "console"} {
		// Console refusal ends this dedicated connection, so it is sent last.
		if err := wire.Send(deviceipc.Message{Method: method, Port: "chip"}); err != nil {
			t.Fatal(err)
		}
		response, err := wire.Receive()
		for err == nil && response.Method == "host" {
			response, err = wire.Receive()
		}
		if err != nil {
			t.Fatal(err)
		}
		if response.Error == nil || response.Error.Code != "permission_denied" {
			t.Fatalf("%s: %+v", method, response)
		}
	}
}

func TestDeviceDeclaredPowerControlNeedsNoAdditionalYAMLGrants(t *testing.T) {
	store, _ := nativeStore(t, true)
	if _, err := store.Update(t.Context(), "chip", func(m *domain.Machine) error { m.Devices[0].Lifecycle = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	var actions []string
	ensure := devicePowerFunc(func(ctx context.Context, _, target string, authorize func(context.Context) error, _ vmdconfig.VMDConfig) error {
		if target != "chip" {
			return errors.New("wrong target")
		}
		if err := authorize(ctx); err != nil {
			return err
		}
		actions = append(actions, "ensure_on")
		return nil
	})
	server, config, _ := deviceTestServer(t, store, ensure)
	server.devices.executor = controlExecutor{devicePowerFunc: ensure, run: func(ctx context.Context, action string, authorize func(context.Context) error) (device.ChipState, io.ReadWriteCloser, error) {
		if err := authorize(ctx); err != nil {
			return device.ChipState{}, nil, err
		}
		actions = append(actions, action)
		return device.ChipState{Power: "off"}, nil, nil
	}}
	client := openDeviceClient(t, config)
	handle, err := client.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	controller := handle.(device.ChipPowerController)
	if err := controller.PowerOff(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := controller.EnsureOn(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := controller.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.State(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(actions, ","); got != "power_off,ensure_on,reset,observe_state" {
		t.Fatal(got)
	}
	if _, err := controller.Console(t.Context()); err == nil {
		t.Fatal("power ownership granted serial access")
	}
	if err := store.SetStackDeviceLifecycle(t.Context(), "board", false); err != nil {
		t.Fatal(err)
	}
	if err := controller.PowerOff(t.Context()); err == nil {
		t.Fatal("revoked power ownership remained active")
	}
}

func TestDeviceDeclaredConsoleNeedsNoAdditionalYAMLGrants(t *testing.T) {
	store, _ := nativeStore(t, false, true)
	if _, err := store.Update(t.Context(), "chip", func(m *domain.Machine) error {
		m.Devices[0].Lifecycle = nil
		m.State = domain.MachineRunning
		m.Runtime = &domain.Runtime{Generation: "chip-generation", Phase: domain.RuntimeRunning}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	server, config, _ := deviceTestServer(t, store, nil)
	serial, guest := net.Pipe()
	t.Cleanup(func() {
		if err := guest.Close(); err != nil {
			t.Error(err)
		}
	})
	server.devices.executor = controlExecutor{run: func(ctx context.Context, action string, authorize func(context.Context) error) (device.ChipState, io.ReadWriteCloser, error) {
		if err := authorize(ctx); err != nil {
			return device.ChipState{}, nil, err
		}
		if action != "console" {
			return device.ChipState{}, nil, errors.New("console declaration granted another operation")
		}
		return device.ChipState{Power: "on", Generation: "chip-generation"}, serial, nil
	}}
	client := openDeviceClient(t, config)
	handle, err := client.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	control := handle.(device.ChipControl)
	if err := control.Reset(t.Context()); err == nil {
		t.Fatal("console declaration granted reset")
	}
	stream, err := control.Console(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stream.Close(); err != nil {
			t.Error(err)
		}
	})
	done := make(chan error, 1)
	go func() { _, err := guest.Write([]byte("login: ")); done <- err }()
	data := make([]byte, 7)
	if _, err := io.ReadFull(stream, data); err != nil || string(data) != "login: " {
		t.Fatalf("console read=%q error=%v", data, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := store.SetStackDeviceLifecycle(t.Context(), "board", false); err != nil {
		t.Fatal(err)
	}
	go func() { _, err := stream.Read(data); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("revoked declared console remained readable")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("revoked declared console did not close")
	}
}
