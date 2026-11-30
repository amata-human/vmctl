// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestQMPMonitorCancellationInterruptsBlockedProtocol(t *testing.T) {
	for _, stage := range []string{"greeting", "response"} {
		t.Run(stage, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			ready := make(chan struct{})
			peer := make(chan error, 1)
			go func() {
				var runErr error
				defer func() { peer <- errors.Join(runErr, serverConn.Close()) }()
				if stage == "response" {
					writer, reader := json.NewEncoder(serverConn), json.NewDecoder(serverConn)
					if runErr = writer.Encode(map[string]any{"QMP": map[string]any{}}); runErr != nil {
						return
					}
					var request map[string]any
					if runErr = reader.Decode(&request); runErr != nil {
						return
					}
				}
				close(ready)
				var data [1]byte
				_, err := serverConn.Read(data[:])
				if !errors.Is(err, io.EOF) {
					runErr = fmt.Errorf("canceled QMP connection was not closed: %w", err)
				}
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
			done := make(chan error, 1)
			go func() { done <- monitor.Execute(ctx, "/qmp", "query-status") }()
			select {
			case <-ready:
			case <-time.After(time.Second):
				t.Fatal("QMP peer did not reach blocked protocol stage")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled QMP operation = %v", err)
				}
			case <-time.After(time.Second):
				if err := clientConn.Close(); err != nil {
					t.Error(err)
				}
				t.Fatal("cancellation left QMP protocol blocked")
			}
			if err := <-peer; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestQMPMonitorNegotiatesAndSendsCommand(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
	done := make(chan error, 1)
	go func() {
		var runErr error
		defer func() { done <- errors.Join(runErr, serverConn.Close()) }()
		writer := json.NewEncoder(serverConn)
		reader := json.NewDecoder(bufio.NewReader(serverConn))
		if err := writer.Encode(map[string]any{"QMP": map[string]any{"version": map[string]any{}}}); err != nil {
			runErr = err
			return
		}
		for _, want := range []string{"qmp_capabilities", "stop"} {
			var request map[string]string
			if err := reader.Decode(&request); err != nil {
				runErr = err
				return
			}
			if request["execute"] != want {
				runErr = fmt.Errorf("command = %q, want %q", request["execute"], want)
				return
			}
			if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
				runErr = err
				return
			}
		}
	}()
	if err := monitor.Execute(t.Context(), "ignored", "stop"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestQMPMonitorSetsDeviceBootIndex(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
	done := make(chan error, 1)
	go func() {
		var runErr error
		defer func() { done <- errors.Join(runErr, serverConn.Close()) }()
		writer := json.NewEncoder(serverConn)
		reader := json.NewDecoder(bufio.NewReader(serverConn))
		if err := writer.Encode(map[string]any{"QMP": map[string]any{"version": map[string]any{}}}); err != nil {
			runErr = err
			return
		}
		var capabilities struct {
			Execute   string         `json:"execute"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := reader.Decode(&capabilities); err != nil {
			runErr = err
			return
		}
		if capabilities.Execute != "qmp_capabilities" {
			runErr = fmt.Errorf("command = %q, want qmp_capabilities", capabilities.Execute)
			return
		}
		if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
			runErr = err
			return
		}
		var request struct {
			Execute   string `json:"execute"`
			Arguments struct {
				Path     string `json:"path"`
				Property string `json:"property"`
				Value    int    `json:"value"`
			} `json:"arguments"`
		}
		if err := reader.Decode(&request); err != nil {
			runErr = err
			return
		}
		if request.Execute != "qom-set" || request.Arguments.Path != "/machine/peripheral/"+oneShotNetworkBootDeviceID || request.Arguments.Property != "bootindex" || request.Arguments.Value != -1 {
			runErr = fmt.Errorf("boot-index request = %#v", request)
			return
		}
		if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
			runErr = err
		}
	}()
	if err := monitor.SetBootIndex(t.Context(), "ignored", oneShotNetworkBootDeviceID, -1); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestQMPMonitorReportsExecutionStatus(t *testing.T) {
	for _, tc := range []struct {
		status  string
		want    RuntimeState
		wantErr string
	}{
		{status: "running", want: RuntimeRunning},
		{status: "paused", want: RuntimePaused},
		{status: "prelaunch", want: RuntimePaused},
		{status: "postmigrate", want: RuntimePaused},
		{status: "inmigrate", wantErr: `QEMU execution is obstructed by run state "inmigrate"`},
		{status: "shutdown", wantErr: `QEMU execution is obstructed by run state "shutdown"`},
		{status: "internal-error", wantErr: `QEMU execution is obstructed by run state "internal-error"`},
		{status: "io-error", wantErr: `QEMU execution is obstructed by run state "io-error"`},
		{status: "", wantErr: `QEMU execution is obstructed by run state ""`},
	} {
		t.Run(tc.status, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
			done := make(chan error, 1)
			go func() {
				var runErr error
				defer func() { done <- errors.Join(runErr, serverConn.Close()) }()
				writer := json.NewEncoder(serverConn)
				reader := json.NewDecoder(bufio.NewReader(serverConn))
				if err := writer.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
					runErr = err
					return
				}
				for _, want := range []string{"qmp_capabilities", "query-status"} {
					var request map[string]any
					if err := reader.Decode(&request); err != nil {
						runErr = err
						return
					}
					if request["execute"] != want {
						runErr = fmt.Errorf("command = %q, want %q", request["execute"], want)
						return
					}
					response := map[string]any{}
					if want == "query-status" {
						response["status"] = tc.status
					}
					if err := writer.Encode(map[string]any{"return": response}); err != nil {
						runErr = err
						return
					}
				}
			}()
			state, err := monitor.Status(t.Context(), "ignored")
			if (err == nil) != (tc.wantErr == "") || err != nil && err.Error() != tc.wantErr || state != tc.want {
				t.Fatalf("Status() = %q, %v", state, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}

		})
	}
}

func TestQMPMonitorPassesTapDescriptorAndAddsNIC(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "qmp.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	}()
	done := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			done <- acceptErr
			return
		}
		var runErr error
		defer func() { done <- errors.Join(runErr, conn.Close()) }()
		writer := json.NewEncoder(conn)
		if err := writer.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
			runErr = err
			return
		}
		reader := json.NewDecoder(bufio.NewReader(conn))
		var capabilities map[string]any
		if err := reader.Decode(&capabilities); err != nil {
			runErr = err
			return
		}
		if capabilities["execute"] != "qmp_capabilities" {
			runErr = fmt.Errorf("capabilities request = %#v", capabilities)
			return
		}
		if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
			runErr = err
			return
		}
		payload := make([]byte, 4096)
		control := make([]byte, syscall.CmsgSpace(4))
		count, controlCount, _, _, err := conn.ReadMsgUnix(payload, control)
		if err != nil {
			runErr = err
			return
		}
		var getfd struct {
			Execute   string            `json:"execute"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := json.Unmarshal(payload[:count], &getfd); err != nil {
			runErr = err
			return
		}
		messages, err := syscall.ParseSocketControlMessage(control[:controlCount])
		if err != nil || len(messages) != 1 {
			runErr = fmt.Errorf("descriptor control messages = %d, %v", len(messages), err)
			return
		}
		rights, err := syscall.ParseUnixRights(&messages[0])
		if err != nil || len(rights) != 1 {
			runErr = fmt.Errorf("received descriptors = %v, %v", rights, err)
			return
		}
		if err := syscall.Close(rights[0]); err != nil {
			runErr = err
			return
		}
		if getfd.Execute != "getfd" || getfd.Arguments["fdname"] != "nic-tap-3" {
			runErr = fmt.Errorf("getfd request = %#v", getfd)
			return
		}
		if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
			runErr = err
			return
		}
		reader = json.NewDecoder(bufio.NewReader(conn))
		for _, want := range []string{"netdev_add", "device_add"} {
			var request struct {
				Execute   string         `json:"execute"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := reader.Decode(&request); err != nil {
				runErr = err
				return
			}
			if request.Execute != want {
				runErr = fmt.Errorf("command = %q, want %q", request.Execute, want)
				return
			}
			if want == "netdev_add" && (request.Arguments["id"] != "nic-netdev-3" || request.Arguments["fd"] != "nic-tap-3") {
				runErr = fmt.Errorf("netdev arguments = %#v", request.Arguments)
				return
			}
			if want == "device_add" && (request.Arguments["id"] != "nic-device-3" || request.Arguments["bus"] != "vm-pci-bus-42" || request.Arguments["mac"] != "02:00:00:00:00:03") {
				runErr = fmt.Errorf("device arguments = %#v", request.Arguments)
				return
			}
			if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
				runErr = err
				return
			}
		}
	}()
	tap, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tap.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	monitor := newMonitor()
	if err := monitor.AttachNIC(ctx, socket, NIC{
		PCIBus: "vm-pci-bus-42", PCIAddress: "0x0.0", Slot: 3, DeviceID: "nic-device-3", NetdevID: "nic-netdev-3", File: tap, MAC: "02:00:00:00:00:03",
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestQMPMonitorCleansPartialNICAndRetriesAfterDeviceAddFailure(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "qmp.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	}()

	type serverResult struct {
		commands []string
		netdev   bool
		device   bool
		err      error
	}
	done := make(chan serverResult, 1)
	go func() {
		result := serverResult{}
		defer func() { done <- result }()
		for attempt := 1; attempt <= 2; attempt++ {
			conn, acceptErr := listener.AcceptUnix()
			if acceptErr != nil {
				result.err = acceptErr
				return
			}
			attemptErr := func() error {
				defer func() {
					if closeErr := conn.Close(); closeErr != nil {
						result.err = errors.Join(result.err, closeErr)
					}
				}()
				writer := json.NewEncoder(conn)
				reader := json.NewDecoder(bufio.NewReader(conn))
				if err := writer.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
					return err
				}
				var request struct {
					Execute   string         `json:"execute"`
					Arguments map[string]any `json:"arguments"`
				}
				if err := reader.Decode(&request); err != nil {
					return err
				}
				result.commands = append(result.commands, request.Execute)
				if request.Execute != "qmp_capabilities" {
					return fmt.Errorf("command = %q, want qmp_capabilities", request.Execute)
				}
				if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
					return err
				}

				payload := make([]byte, 4096)
				control := make([]byte, syscall.CmsgSpace(4))
				count, controlCount, _, _, err := conn.ReadMsgUnix(payload, control)
				if err != nil {
					return err
				}
				if err := json.Unmarshal(payload[:count], &request); err != nil {
					return err
				}
				result.commands = append(result.commands, request.Execute)
				messages, err := syscall.ParseSocketControlMessage(control[:controlCount])
				if err != nil || len(messages) != 1 {
					return fmt.Errorf("descriptor control messages = %d, %v", len(messages), err)
				}
				rights, err := syscall.ParseUnixRights(&messages[0])
				if err != nil || len(rights) != 1 {
					return fmt.Errorf("received descriptors = %v, %v", rights, err)
				}
				if err := syscall.Close(rights[0]); err != nil {
					return err
				}
				if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
					return err
				}

				reader = json.NewDecoder(bufio.NewReader(conn))
				if err := reader.Decode(&request); err != nil {
					return err
				}
				result.commands = append(result.commands, request.Execute)
				if request.Execute != "netdev_add" {
					return fmt.Errorf("command = %q, want netdev_add", request.Execute)
				}
				result.netdev = true
				if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
					return err
				}

				if err := reader.Decode(&request); err != nil {
					return err
				}
				result.commands = append(result.commands, request.Execute)
				if request.Execute != "device_add" {
					return fmt.Errorf("command = %q, want device_add", request.Execute)
				}
				if attempt == 1 {
					if err := writer.Encode(map[string]any{"error": map[string]any{"class": "GenericError", "desc": "injected device failure"}}); err != nil {
						return err
					}
					if err := reader.Decode(&request); err != nil {
						return err
					}
					result.commands = append(result.commands, request.Execute)
					if request.Execute != "netdev_del" {
						return fmt.Errorf("command = %q, want netdev_del", request.Execute)
					}
					result.netdev = false
					return writer.Encode(map[string]any{"return": map[string]any{}})
				}
				result.device = true
				return writer.Encode(map[string]any{"return": map[string]any{}})
			}()
			if attemptErr != nil {
				result.err = errors.Join(result.err, attemptErr)
				return
			}
		}
	}()

	tap, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tap.Close(); err != nil {
			t.Error(err)
		}
	}()
	nic := NIC{PCIBus: "vm-pci-bus-42", PCIAddress: "0x0.0", Slot: 3, DeviceID: "nic-device-3", NetdevID: "nic-netdev-3", File: tap}
	monitor := newMonitor()
	if err := monitor.AttachNIC(t.Context(), socket, nic); err == nil || !strings.Contains(err.Error(), "QMP device_add failed") {
		t.Fatalf("first AttachNIC() error = %v", err)
	}
	if err := monitor.AttachNIC(t.Context(), socket, nic); err != nil {
		t.Fatalf("retry AttachNIC() error = %v", err)
	}
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	want := []string{"qmp_capabilities", "getfd", "netdev_add", "device_add", "netdev_del", "qmp_capabilities", "getfd", "netdev_add", "device_add"}
	if !reflect.DeepEqual(result.commands, want) || !result.netdev || !result.device {
		t.Fatalf("commands = %#v, netdev = %t, device = %t; want %#v and a complete NIC", result.commands, result.netdev, result.device, want)
	}
}

func TestQMPMonitorSendsHumanCommandAndReturnsText(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
	done := make(chan error, 1)
	go func() {
		var runErr error
		defer func() { done <- errors.Join(runErr, serverConn.Close()) }()
		writer := json.NewEncoder(serverConn)
		reader := json.NewDecoder(bufio.NewReader(serverConn))
		if err := writer.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
			runErr = err
			return
		}
		var capabilities map[string]any
		if err := reader.Decode(&capabilities); err != nil {
			runErr = err
			return
		}
		if err := writer.Encode(map[string]any{"return": map[string]any{}}); err != nil {
			runErr = err
			return
		}
		var request struct {
			Execute   string            `json:"execute"`
			Arguments map[string]string `json:"arguments"`
		}
		if err := reader.Decode(&request); err != nil {
			runErr = err
			return
		}
		if request.Execute != "human-monitor-command" || request.Arguments["command-line"] != "info usernet" {
			runErr = fmt.Errorf("request = %#v", request)
			return
		}
		if err := writer.Encode(map[string]any{"return": "usernet output\r\n"}); err != nil {
			runErr = err
		}
	}()
	output, err := monitor.HumanMonitorCommand(t.Context(), "ignored", "info usernet")
	if err != nil || output != "usernet output\r\n" {
		t.Fatalf("output/error = %q, %v", output, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestQMPNetworkLinkBeforeGuestExecution(t *testing.T) {
	request := StartRequest{Name: "node", Architecture: "x86_64", CPUs: 1, MemoryMiB: 512,
		NICs: []NIC{{AttachmentID: "lab", Slot: 2, DeviceID: "nic-device-2", NetdevID: "nic-netdev-2", Tap: "tap", LinkDown: true}},
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "-S") {
		t.Fatalf("launch must wait for the disconnected link: %q", args)
	}
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "set_link", arguments: map[string]any{"name": "nic-device-2", "up": false}, result: map[string]any{}},
		qmpTestReply{command: "cont", result: map[string]any{}},
		qmpTestReply{command: "set_link", arguments: map[string]any{"name": "nic-device-2", "up": true}, result: map[string]any{}},
	)
	client := &Live{Monitor: qmpMonitor{dial: dial}}
	if err := client.configureOneShotBoot(t.Context(), request, Runtime{QMPPath: "ignored"}, "amd64"); err != nil {
		t.Fatal(err)
	}
	if err := client.setLink(t.Context(), "ignored", "nic-device-2", true); err != nil {
		t.Fatal(err)
	}
	wait()
}

func TestQMPMonitorObservesNestedManagedNICAndNetdevIdentity(t *testing.T) {
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-pci", result: []any{
			map[string]any{"bus": 0, "devices": []any{
				map[string]any{"qdev_id": "nic-slot-2", "pci_bridge": map[string]any{"devices": []any{
					map[string]any{"qdev_id": "nic-device-2"},
				}}},
			}},
		}},
		qmpTestReply{command: "qom-get", result: "nic-netdev-2"},
	)
	monitor := qmpMonitor{dial: dial}
	observation, err := monitor.ObserveNIC(t.Context(), "ignored", NIC{DeviceID: "nic-device-2", NetdevID: "nic-netdev-2"})
	if err != nil || !observation.DevicePresent || observation.NetdevID != "nic-netdev-2" {
		t.Fatalf("ObserveNIC() = %#v, %v", observation, err)
	}
	wait()
}

func TestQMPMonitorReportsMissingAndDuplicateManagedNICs(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		dial, wait := scriptedQMP(t, qmpTestReply{command: "query-pci", result: []any{map[string]any{"bus": 0, "devices": []any{}}}})
		observation, err := (qmpMonitor{dial: dial}).ObserveNIC(t.Context(), "ignored", NIC{DeviceID: "nic-device-2"})
		if err != nil || observation.DevicePresent {
			t.Fatalf("ObserveNIC() = %#v, %v", observation, err)
		}
		wait()
	})
	t.Run("duplicate", func(t *testing.T) {
		dial, wait := scriptedQMP(t, qmpTestReply{command: "query-pci", result: []any{map[string]any{"bus": 0, "devices": []any{
			map[string]any{"qdev_id": "nic-device-2"}, map[string]any{"qdev_id": "nic-device-2"},
		}}}})
		_, err := (qmpMonitor{dial: dial}).ObserveNIC(t.Context(), "ignored", NIC{DeviceID: "nic-device-2"})
		if err == nil || !strings.Contains(err.Error(), "returned 2 devices") {
			t.Fatalf("ObserveNIC() error = %v", err)
		}
		wait()
	})
}

func TestQMPMonitorNetdevCleanupTreatsStructuredMissingErrorAsConverged(t *testing.T) {
	dial, wait := scriptedQMP(t, qmpTestReply{command: "netdev_del", failureClass: "DeviceNotFound", failureDescription: "network backend was not found"})
	if err := (qmpMonitor{dial: dial}).RemoveNICBackend(t.Context(), "ignored", NIC{NetdevID: "nic-netdev-2"}); err != nil {
		t.Fatal(err)
	}
	wait()
}

type qmpTestReply struct {
	greetingDelay      time.Duration
	arguments          map[string]any
	command            string
	result             any
	failureClass       string
	failureDescription string
}

func scriptedQMP(t *testing.T, replies ...qmpTestReply) (func(context.Context, string, string) (net.Conn, error), func()) {
	t.Helper()
	clients := make([]net.Conn, 0, len(replies))
	done := make([]chan error, 0, len(replies))
	for _, reply := range replies {
		client, server := net.Pipe()
		clients = append(clients, client)
		finished := make(chan error, 1)
		done = append(done, finished)
		go func() {
			var runErr error
			defer func() { finished <- errors.Join(runErr, server.Close()) }()
			time.Sleep(reply.greetingDelay)
			writer := json.NewEncoder(server)
			reader := json.NewDecoder(bufio.NewReader(server))
			if err := writer.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
				runErr = err
				return
			}
			for _, want := range []string{"qmp_capabilities", reply.command} {
				var request struct {
					Execute   string         `json:"execute"`
					Arguments map[string]any `json:"arguments"`
				}
				if err := reader.Decode(&request); err != nil {
					runErr = err
					return
				}
				if request.Execute != want {
					runErr = fmt.Errorf("command = %q, want %q", request.Execute, want)
					return
				}
				if want == reply.command && reply.arguments != nil {
					expected, err := json.Marshal(reply.arguments)
					if err != nil {
						runErr = err
						return
					}
					actual, err := json.Marshal(request.Arguments)
					if err != nil {
						runErr = err
						return
					}
					if string(expected) != string(actual) {
						runErr = fmt.Errorf("arguments = %s, want %s", actual, expected)
						return
					}
				}
				response := map[string]any{"return": map[string]any{}}
				if want == reply.command {
					if reply.failureClass != "" {
						response = map[string]any{"error": map[string]any{"class": reply.failureClass, "desc": reply.failureDescription}}
					} else {
						response = map[string]any{"return": reply.result}
					}
				}
				if err := writer.Encode(response); err != nil {
					runErr = err
					return
				}
			}
		}()
	}
	index := 0
	dial := func(context.Context, string, string) (net.Conn, error) {
		if index >= len(clients) {
			return nil, errors.New("unexpected QMP connection")
		}
		connection := clients[index]
		index++
		return connection, nil
	}
	wait := func() {
		t.Helper()
		for _, finished := range done {
			if err := <-finished; err != nil {
				t.Error(err)
			}
		}
	}
	return dial, wait
}

// Model the interval after the connection deadline fires but before the
// context's timer publishes Err.
type pendingDeadlineContext struct {
	context.Context
	deadline time.Time
}

func (c pendingDeadlineContext) Deadline() (time.Time, bool) { return c.deadline, true }

func TestQMPDeadlineBeforeContextTimer(t *testing.T) {
	for _, elapsed := range []bool{true, false} {
		t.Run(fmt.Sprint(elapsed), func(t *testing.T) {
			deadline := time.Now().Add(time.Hour)
			if elapsed {
				deadline = time.Now().Add(-time.Second)
			}
			ctx := pendingDeadlineContext{context.Background(), deadline}
			client, server := net.Pipe()
			defer func() {
				if err := server.Close(); err != nil {
					t.Error(err)
				}
			}()
			err := interruptQMP(ctx, client)(fmt.Errorf("read QMP greeting: %w", os.ErrDeadlineExceeded))
			if errors.Is(err, context.DeadlineExceeded) != elapsed {
				t.Fatalf("elapsed=%v: deadline classification: %v", elapsed, err)
			}
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("lost socket timeout: %v", err)
			}
		})
	}
}
