// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type failingCloser struct{ err error }

func (c failingCloser) Close() error { return c.err }

func TestHostEndpointAvailabilityCheckerUsesExactAddress(t *testing.T) {
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	occupied := listener.LocalAddr().(*net.UDPAddr).AddrPort()
	checker := HostEndpointAvailabilityChecker{}
	if err := checker.Check(occupied); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("occupied endpoint check = %v, want address-in-use", err)
	}
	available := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), occupied.Port())
	if err := checker.Check(available); err != nil {
		t.Fatalf("same port on another address check = %v", err)
	}
}

func TestHostEndpointAvailabilityCheckerReportsSocketCloseFailure(t *testing.T) {
	closeErr := errors.New("close UDP socket")
	checker := HostEndpointAvailabilityChecker{ListenUDP: func(string, *net.UDPAddr) (io.Closer, error) {
		return failingCloser{err: closeErr}, nil
	}}
	err := checker.Check(netip.MustParseAddrPort("127.0.0.1:51820"))
	if !errors.Is(err, closeErr) {
		t.Fatalf("Check error = %v, want socket close failure", err)
	}
	diagnostic := endpointAvailabilityError(netip.MustParseAddrPort("127.0.0.1:51820"), err)
	want := "advertised endpoint availability cannot be checked\n" +
		"  advertised endpoint: 127.0.0.1:51820\n" +
		"  reason: local UDP socket could not be closed\n" +
		"  hint: retry after inspecting host UDP socket resources"
	if diagnostic.Error() != want {
		t.Fatalf("diagnostic = %q, want %q", diagnostic, want)
	}
}

func TestEndpointAvailabilityDiagnostics(t *testing.T) {
	endpoint := netip.MustParseAddrPort("192.0.2.10:51820")
	tests := []struct {
		name  string
		cause error
		want  string
	}{
		{
			name: "occupied", cause: syscall.EADDRINUSE,
			want: "advertised endpoint is already in use\n" +
				"  advertised endpoint: 192.0.2.10:51820\n" +
				"  check: exact local UDP bind\n" +
				"  hint: choose an unused local address and port for '--advertise'",
		},
		{
			name: "permission", cause: syscall.EACCES,
			want: "advertised endpoint availability cannot be checked\n" +
				"  advertised endpoint: 192.0.2.10:51820\n" +
				"  reason: permission denied\n" +
				"  hint: choose an unprivileged UDP port (1024 or higher)",
		},
		{
			name: "unavailable", cause: errors.New("raw socket failure"),
			want: "advertised endpoint availability cannot be checked\n" +
				"  advertised endpoint: 192.0.2.10:51820\n" +
				"  reason: local UDP bind failed\n" +
				"  hint: verify the local address and host networking, then retry",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := endpointAvailabilityError(endpoint, test.cause)
			if err.Error() != test.want {
				t.Fatalf("error = %q, want %q", err, test.want)
			}
			if !errors.Is(err, test.cause) {
				t.Fatalf("error does not preserve cause: %v", err)
			}
		})
	}
}

func TestDefaultRouteReaderReportsScannerFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "route")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 128*1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := readDefaultRouteFile(path, false, map[string]bool{}); err == nil {
		t.Fatal("readDefaultRouteFile() error = nil")
	}
}
