// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vsock

import (
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCIDForIDIsStableAndNotReserved(t *testing.T) {
	a := CIDForID("aaaaaaaa-0000-4000-8000-000000000000")
	b := CIDForID("aaaaaaaa-0000-4000-8000-000000000000")
	c := CIDForID("bbbbbbbb-0000-4000-8000-000000000000")
	if a != b || a == c || a < 3 || c < 3 {
		t.Fatalf("unexpected CIDs: %d %d %d", a, b, c)
	}
}

func TestNewConnectionSupportsReadDeadline(t *testing.T) {
	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := os.NewFile(uintptr(descriptors[1]), "vsock-deadline-peer")
	if peer == nil {
		if closeErr := unix.Close(descriptors[1]); closeErr != nil {
			t.Errorf("close peer descriptor: %v", closeErr)
		}
		if closeErr := unix.Close(descriptors[0]); closeErr != nil {
			t.Errorf("close client descriptor: %v", closeErr)
		}
		t.Fatal("wrap peer descriptor")
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close peer: %v", err)
		}
	})
	if err := unix.SetNonblock(descriptors[0], false); err != nil {
		if closeErr := unix.Close(descriptors[0]); closeErr != nil {
			t.Errorf("close client descriptor after configuration failure: %v", closeErr)
		}
		t.Fatal(err)
	}
	connection, err := newConn(descriptors[0], 7, 22)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close connection: %v", err)
		}
	})
	if err := connection.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline() error = %v", err)
	}
	var payload [1]byte
	_, err = connection.Read(payload[:])
	var networkErr net.Error
	if !errors.As(err, &networkErr) || !networkErr.Timeout() {
		t.Fatalf("Read() error = %v, want timeout", err)
	}
}

func TestNewConnectionCloseInterruptsRead(t *testing.T) {
	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := os.NewFile(uintptr(descriptors[1]), "vsock-close-peer")
	if peer == nil {
		if closeErr := unix.Close(descriptors[1]); closeErr != nil {
			t.Errorf("close peer descriptor: %v", closeErr)
		}
		if closeErr := unix.Close(descriptors[0]); closeErr != nil {
			t.Errorf("close client descriptor: %v", closeErr)
		}
		t.Fatal("wrap peer descriptor")
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close peer: %v", err)
		}
	})
	connection, err := newConn(descriptors[0], 7, 22)
	if err != nil {
		t.Fatal(err)
	}
	readResult := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		var payload [1]byte
		_, readErr := connection.Read(payload[:])
		readResult <- readErr
	}()
	<-started
	if err := connection.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case err := <-readResult:
		if err == nil {
			t.Fatal("Read() succeeded after connection close")
		}
	case <-time.After(time.Second):
		t.Fatal("Close() did not interrupt Read()")
	}
}
