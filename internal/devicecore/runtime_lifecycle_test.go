// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package devicecore

import (
	"context"
	"errors"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestDaemonUnavailableWithoutLaunchGrant(t *testing.T) {
	_, err := (&services{}).Chip(t.Context(), "chip")
	if err == nil || err.Error() != "device daemon access is not granted" {
		t.Fatalf("error=%v", err)
	}
}

func TestAttachmentCloseCancelsPendingDaemonHandshake(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")
	listener, err := net.Listen("unixpacket", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	accepted := make(chan net.Conn, 1)
	acceptError := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			acceptError <- err
			return
		}
		accepted <- conn
	}()
	ctx, cancel := context.WithCancel(t.Context())
	s := &services{ctx: ctx, cancel: cancel, daemon: &deviceipc.Configuration{Socket: socket, Attachment: deviceipc.Attachment{Directory: t.TempDir(), DeviceID: "power", Port: "host", Generation: "generation"}}}
	done := make(chan error, 1)
	go func() { _, err := s.Chip(t.Context(), "chip"); done <- err }()
	select {
	case conn := <-accepted:
		defer func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
	case err := <-acceptError:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("no connection")
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("connection=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("connection outlived attachment")
	}
}

func TestCapabilityWaitRespectsItsOwnContext(t *testing.T) {
	owner, stop := context.WithCancel(t.Context())
	s := &services{ctx: owner, cancel: stop, daemon: &deviceipc.Configuration{}}
	gate := s.connectionGate()
	gate <- struct{}{} // Another worker is still establishing the attachment.
	defer func() {
		<-gate
		if err := s.close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { _, err := s.Chip(ctx, "chip"); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("capability wait ignored cancellation")
	}
}
