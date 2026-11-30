// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vsock

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// vsockTestSocket skips where the kernel or a container seccomp profile does
// not provide AF_VSOCK.
func vsockTestSocket(t *testing.T) int {
	t.Helper()
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		t.Skipf("AF_VSOCK is unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(fd); err != nil {
			t.Errorf("close test socket: %v", err)
		}
	})
	return fd
}

func connectTimeout(t *testing.T, fd int) time.Duration {
	t.Helper()
	value, err := unix.GetsockoptTimeval(fd, unix.AF_VSOCK, unix.SO_VM_SOCKETS_CONNECT_TIMEOUT)
	if err != nil {
		t.Fatal(err)
	}
	return time.Duration(value.Sec)*time.Second + time.Duration(value.Usec)*time.Microsecond
}

func TestDialContextUsesCallerDeadlineForConnectTimeout(t *testing.T) {
	listener := vsockTestSocket(t)
	err := unix.Bind(listener, &unix.SockaddrVM{CID: unix.VMADDR_CID_LOCAL, Port: unix.VMADDR_PORT_ANY})
	if errors.Is(err, unix.EADDRNOTAVAIL) {
		t.Skipf("AF_VSOCK loopback transport is unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Listen(listener, 1); err != nil {
		t.Fatal(err)
	}
	bound, err := unix.Getsockname(listener)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	connection, err := Dialer{}.DialContext(ctx, unix.VMADDR_CID_LOCAL, bound.(*unix.SockaddrVM).Port)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close connection: %v", err)
		}
	})
	raw, err := connection.(*Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var observed time.Duration
	if err := raw.Control(func(fd uintptr) { observed = connectTimeout(t, int(fd)) }); err != nil {
		t.Fatal(err)
	}
	if observed <= 9*time.Second || observed > 10*time.Second {
		t.Fatalf("kernel connect timeout = %s, want the caller's ten-second budget instead of the kernel default", observed)
	}
}

func TestConnectTimeoutFollowsCallerDeadline(t *testing.T) {
	fd := vsockTestSocket(t)
	kernelDefault := connectTimeout(t, fd)
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for name, ctx := range map[string]context.Context{"no deadline": t.Context(), "expired deadline": expired} {
		if err := configureConnectTimeout(ctx, fd); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if observed := connectTimeout(t, fd); observed != kernelDefault {
			t.Fatalf("%s: kernel connect timeout = %s, want unchanged default %s", name, observed, kernelDefault)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := configureConnectTimeout(ctx, fd); err != nil {
		t.Fatal(err)
	}
	if observed := connectTimeout(t, fd); observed <= 59*time.Second || observed > time.Minute {
		t.Fatalf("kernel connect timeout = %s, want the caller's one-minute budget", observed)
	}
	if err := configureConnectTimeout(ctx, -1); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("invalid descriptor error = %v, want EBADF", err)
	}
}
