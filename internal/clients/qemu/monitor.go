// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"net"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type qmpMonitor struct {
	dial func(context.Context, string, string) (net.Conn, error)
}

type queryStatusResult struct {
	Status string `json:"status"`
}

type queryPCIBus struct {
	Devices []queryPCIDevice `json:"devices"`
}

type queryPCIDevice struct {
	QDevID string          `json:"qdev_id"`
	Bridge *queryPCIBridge `json:"pci_bridge,omitempty"`
}

type queryPCIBridge struct {
	Devices []queryPCIDevice `json:"devices,omitempty"`
}

func newMonitor() qmpMonitor {
	dialer := &net.Dialer{}
	return qmpMonitor{dial: dialer.DialContext}
}

func (m qmpMonitor) Execute(ctx context.Context, socket, command string) error {
	_, err := m.execute(ctx, socket, command, nil)
	return err
}

func (m qmpMonitor) SetBootIndex(ctx context.Context, socket, deviceID string, bootIndex int) error {
	_, err := m.execute(ctx, socket, "qom-set", map[string]any{
		"path": "/machine/peripheral/" + deviceID, "property": "bootindex", "value": bootIndex,
	})
	return err
}

func (m qmpMonitor) NativeReady(ctx context.Context, socket, deviceID string) (bool, error) {
	result, err := m.execute(ctx, socket, "qom-get", map[string]any{
		"path": "/machine/peripheral/" + deviceID, "property": "enumeration-ready",
	})
	if err != nil {
		return false, err
	}
	var ready bool
	if err := json.Unmarshal(result, &ready); err != nil {
		return false, fmt.Errorf("decode QMP native device readiness response: %w", err)
	}
	return ready, nil
}

func (m qmpMonitor) HumanMonitorCommand(ctx context.Context, socket, command string) (string, error) {
	result, err := m.execute(ctx, socket, "human-monitor-command", map[string]any{"command-line": command})
	if err != nil {
		return "", err
	}
	var output string
	if err := json.Unmarshal(result, &output); err != nil {
		return "", fmt.Errorf("decode QMP human-monitor-command response: %w", err)
	}
	return output, nil
}

func (m qmpMonitor) Status(ctx context.Context, socket string) (RuntimeState, error) {
	result, err := m.execute(ctx, socket, "query-status", nil)
	if err != nil {
		return "", err
	}
	var status queryStatusResult
	if err := json.Unmarshal(result, &status); err != nil {
		return "", fmt.Errorf("decode QMP query-status response: %w", err)
	}
	switch status.Status {
	case "paused", "prelaunch", "postmigrate":
		return RuntimePaused, nil
	case "running":
		return RuntimeRunning, nil
	default:
		return "", fmt.Errorf("QEMU execution is obstructed by run state %q", status.Status)
	}
}

func (m qmpMonitor) SetNICLink(ctx context.Context, socket, deviceID string, up bool) error {
	_, err := m.execute(ctx, socket, "set_link", map[string]any{"name": deviceID, "up": up})
	return err
}

func (m qmpMonitor) AttachNIC(ctx context.Context, socket string, nic NIC) (returnErr error) {
	if nic.File == nil {
		return errors.New("attach QMP NIC: TAP descriptor is missing")
	}
	if nic.PCIBus == "" || nic.PCIAddress == "" {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "network attachment has no saved PCI position"}
	}
	conn, err := m.dial(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("connect QMP: %w", err)
	}
	finish := interruptQMP(ctx, conn)
	defer func() { returnErr = finish(returnErr) }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set QMP deadline: %w", err)
		}
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("attach QMP NIC: connection does not support descriptor passing")
	}
	decoder := json.NewDecoder(bufio.NewReader(conn))
	encoder := json.NewEncoder(conn)
	var greeting map[string]json.RawMessage
	if err := decoder.Decode(&greeting); err != nil {
		return fmt.Errorf("read QMP greeting: %w", err)
	}
	if _, ok := greeting["QMP"]; !ok {
		return errors.New("invalid QMP greeting")
	}
	if _, err := qmpExecute(decoder, encoder, "qmp_capabilities", nil); err != nil {
		return err
	}
	fdName := "nic-tap-" + strconv.Itoa(nic.Slot)
	request, err := json.Marshal(map[string]any{
		"execute": "getfd", "arguments": map[string]any{"fdname": fdName},
	})
	if err != nil {
		return fmt.Errorf("encode QMP getfd: %w", err)
	}
	request = append(request, '\n')
	written, rightsWritten, err := unixConn.WriteMsgUnix(request, syscall.UnixRights(int(nic.File.Fd())), nil)
	if err != nil {
		return fmt.Errorf("send QMP getfd: %w", err)
	}
	if written != len(request) || rightsWritten == 0 {
		return fmt.Errorf("send QMP getfd: short write (%d/%d bytes, %d control bytes)", written, len(request), rightsWritten)
	}
	if _, err := qmpReadResponse(decoder, "getfd"); err != nil {
		return err
	}
	if _, err := qmpExecute(decoder, encoder, "netdev_add", map[string]any{
		"type": "tap", "id": nic.NetdevID, "fd": fdName,
	}); err != nil {
		_, cleanupErr := qmpExecute(decoder, encoder, "closefd", map[string]any{"fdname": fdName})
		return errors.Join(err, cleanupErr)
	}
	model := nic.Model
	if model == "" {
		model = "virtio-net-pci"
	}
	arguments := map[string]any{
		"driver": model, "id": nic.DeviceID, "netdev": nic.NetdevID,
		"bus": nic.PCIBus, "addr": nic.PCIAddress,
	}
	if nic.MAC != "" {
		arguments["mac"] = nic.MAC
	}
	if _, err := qmpExecute(decoder, encoder, "device_add", arguments); err != nil {
		_, cleanupErr := qmpExecute(decoder, encoder, "netdev_del", map[string]any{"id": nic.NetdevID})
		return errors.Join(err, cleanupErr)
	}
	return returnErr
}

func (m qmpMonitor) ObserveNIC(ctx context.Context, socket string, nic NIC) (NICObservation, error) {
	result, err := m.execute(ctx, socket, "query-pci", nil)
	if err != nil {
		return NICObservation{}, err
	}
	var buses []queryPCIBus
	if err := json.Unmarshal(result, &buses); err != nil {
		return NICObservation{}, fmt.Errorf("decode QMP query-pci response: %w", err)
	}
	matches := 0
	for _, bus := range buses {
		matches += countPCIDevice(bus.Devices, nic.DeviceID)
	}
	if matches == 0 {
		return NICObservation{}, nil
	}
	if matches != 1 {
		return NICObservation{}, fmt.Errorf("QMP query-pci returned %d devices with ID %q", matches, nic.DeviceID)
	}
	result, err = m.execute(ctx, socket, "qom-get", map[string]any{"path": nic.DeviceID, "property": "netdev"})
	if err != nil {
		return NICObservation{}, err
	}
	var netdev string
	if err := json.Unmarshal(result, &netdev); err != nil {
		return NICObservation{}, fmt.Errorf("decode QMP qom-get netdev response: %w", err)
	}
	return NICObservation{DevicePresent: true, NetdevID: netdev}, nil
}

func countPCIDevice(devices []queryPCIDevice, id string) int {
	count := 0
	for _, device := range devices {
		if device.QDevID == id {
			count++
		}
		if device.Bridge != nil {
			count += countPCIDevice(device.Bridge.Devices, id)
		}
	}
	return count
}

func (m qmpMonitor) RemoveNICBackend(ctx context.Context, socket string, nic NIC) error {
	_, err := m.execute(ctx, socket, "netdev_del", map[string]any{"id": nic.NetdevID})
	var commandErr *QMPCommandError
	if errors.As(err, &commandErr) && commandErr.Class == "DeviceNotFound" {
		return nil
	}
	return err
}

func (m qmpMonitor) execute(ctx context.Context, socket, command string, arguments map[string]any) (_ json.RawMessage, returnErr error) {
	conn, err := m.dial(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("connect QMP: %w", err)
	}
	finish := interruptQMP(ctx, conn)
	defer func() { returnErr = finish(returnErr) }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, fmt.Errorf("set QMP deadline: %w", err)
		}
	}
	decoder := json.NewDecoder(bufio.NewReader(conn))
	encoder := json.NewEncoder(conn)
	var greeting map[string]json.RawMessage
	if err := decoder.Decode(&greeting); err != nil {
		return nil, fmt.Errorf("read QMP greeting: %w", err)
	}
	if _, ok := greeting["QMP"]; !ok {
		return nil, errors.New("invalid QMP greeting")
	}
	if _, err := qmpExecute(decoder, encoder, "qmp_capabilities", nil); err != nil {
		return nil, err
	}
	return qmpExecute(decoder, encoder, command, arguments)
}

// A deadline alone does not interrupt an operation canceled before that time.
// Close exactly once, and join the cancellation callback before reading its
// result so blocked greetings, commands and descriptor transfers all unwind.
func interruptQMP(ctx context.Context, conn net.Conn) func(error) error {
	var once sync.Once
	var closeErr error
	closeConn := func() { once.Do(func() { closeErr = conn.Close() }) }
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		closeConn()
		close(done)
	})
	return func(primary error) error {
		if !stop() {
			<-done
		}
		closeConn()
		if closeErr != nil {
			primary = errors.Join(primary, fmt.Errorf("close QMP connection: %w", closeErr))
		}
		if primary != nil {
			contextErr := ctx.Err()
			// Socket and context timers can fire in either order. A socket
			// timeout at the context deadline still means that deadline expired.
			var timeout net.Error
			if contextErr == nil && errors.As(primary, &timeout) && timeout.Timeout() {
				if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
					contextErr = context.DeadlineExceeded
				}
			}
			primary = errors.Join(primary, contextErr)
		}
		return primary
	}
}

func qmpExecute(decoder *json.Decoder, encoder *json.Encoder, command string, arguments map[string]any) (json.RawMessage, error) {
	request := map[string]any{"execute": command}
	if arguments != nil {
		request["arguments"] = arguments
	}
	if err := encoder.Encode(request); err != nil {
		return nil, fmt.Errorf("send QMP %s: %w", command, err)
	}
	return qmpReadResponse(decoder, command)
}

func qmpReadResponse(decoder *json.Decoder, command string) (json.RawMessage, error) {
	for {
		var response map[string]json.RawMessage
		if err := decoder.Decode(&response); err != nil {
			return nil, fmt.Errorf("read QMP %s response: %w", command, err)
		}
		if _, event := response["event"]; event {
			continue
		}
		if raw, failed := response["error"]; failed {
			var failure struct {
				Class       string `json:"class"`
				Description string `json:"desc"`
			}
			if err := json.Unmarshal(raw, &failure); err != nil {
				return nil, fmt.Errorf("decode QMP %s error response: %w", command, err)
			}
			return nil, &QMPCommandError{Command: command, Class: failure.Class, Description: failure.Description}
		}
		if raw, returned := response["return"]; returned {
			return raw, nil
		}
	}
}
