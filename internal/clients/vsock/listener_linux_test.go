// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package vsock

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestListenerCloseInterruptsAccept(t *testing.T) {
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "listener.sock")
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		if closeErr := closeDescriptor(fd); closeErr != nil {
			t.Errorf("close listener after bind failure: %v", closeErr)
		}
		t.Fatal(err)
	}
	if err := unix.Listen(fd, 1); err != nil {
		if closeErr := closeDescriptor(fd); closeErr != nil {
			t.Errorf("close listener after listen failure: %v", closeErr)
		}
		t.Fatal(err)
	}
	listener, err := newListener(fd)
	if err != nil {
		t.Fatal(err)
	}
	acceptResult := make(chan error, 1)
	go func() {
		_, acceptErr := listener.Accept()
		acceptResult <- acceptErr
	}()
	select {
	case err := <-acceptResult:
		t.Fatalf("Accept() returned before listener close: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case err := <-acceptResult:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("Accept() error = %v, want %v", err, io.ErrClosedPipe)
		}
	case <-time.After(time.Second):
		t.Fatal("Close() did not interrupt Accept()")
	}
}

func TestConnectionCloseInterruptsRead(t *testing.T) {
	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := os.NewFile(uintptr(descriptors[1]), "bmc-power-test-peer")
	if peer == nil {
		if closeErr := closeDescriptor(descriptors[1]); closeErr != nil {
			t.Errorf("close peer descriptor: %v", closeErr)
		}
		if closeErr := closeDescriptor(descriptors[0]); closeErr != nil {
			t.Errorf("close connection descriptor: %v", closeErr)
		}
		t.Fatal("wrap peer descriptor")
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close peer: %v", err)
		}
	})
	connection, err := newConnection(descriptors[0], 27)
	if err != nil {
		t.Fatal(err)
	}
	readResult := make(chan error, 1)
	go func() {
		var payload [1]byte
		_, readErr := connection.Read(payload[:])
		readResult <- readErr
	}()
	select {
	case err := <-readResult:
		t.Fatalf("Read() returned before connection close: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := connection.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case err := <-readResult:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("Read() error = %v, want %v", err, io.ErrClosedPipe)
		}
	case <-time.After(time.Second):
		t.Fatal("Close() did not interrupt Read()")
	}
}
