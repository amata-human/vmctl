// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package systemd

import (
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestNotifyReadySendsServiceState(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "notify.sock")
	listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socketPath, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close notification listener: %v", err)
		}
	})
	t.Setenv(notifySocketEnvironment, socketPath)
	if err := NotifyReady(); err != nil {
		t.Fatal(err)
	}
	if err := listener.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 256)
	count, _, err := listener.ReadFromUnix(payload)
	if err != nil {
		t.Fatal(err)
	}
	if received := string(payload[:count]); received != readyNotification {
		t.Fatalf("notification = %q, want %q", received, readyNotification)
	}
}

func TestNotifyReadyOutsideSystemdIsNoop(t *testing.T) {
	t.Setenv(notifySocketEnvironment, "")
	if err := NotifyReady(); err != nil {
		t.Fatal(err)
	}
}

func TestNotifyReadyClassifiesDeliveryFailure(t *testing.T) {
	t.Setenv(notifySocketEnvironment, filepath.Join(t.TempDir(), "missing.sock"))
	err := NotifyReady()
	var systemdErr *Error
	if !errors.As(err, &systemdErr) || systemdErr.Operation != OperationNotifyReady {
		t.Fatalf("error = %v, want systemd readiness error", err)
	}
}

func TestNotifySocketAddressSupportsAbstractNamespace(t *testing.T) {
	address := notifySocketAddress("@systemd-notify")
	if address.Net != "unixgram" || address.Name != "\x00systemd-notify" {
		t.Fatalf("address = %#v", address)
	}
}
