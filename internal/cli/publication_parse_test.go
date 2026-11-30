// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestPublicationMapping(t *testing.T) {
	for _, tc := range []struct {
		spec     string
		address  string
		protocol string
		machine  string
	}{
		{"8080:web:80", "127.0.0.1", "tcp", "web"},
		{"192.0.2.42:8080:web:80/udp", "192.0.2.42", "udp", "web"},
		{"[::1]:8080:web:80/udp", "::1", "udp", "web"},
		{"[2001:db8::1]:8080:80/tcp", "2001:db8::1", "tcp", ""},
		{"8080:80/udp", "127.0.0.1", "udp", ""},
		{"0.0.0.0:8080:80/tcp", "0.0.0.0", "tcp", ""},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			p, target, err := parsePublication(tc.spec, tc.machine != "")
			want := domain.PortPublication{ListenAddress: tc.address, HostPort: 8080, GuestPort: 80, Protocol: tc.protocol}
			if err != nil || target != tc.machine || p != want {
				t.Fatalf("parse = %+v, %q, %v; want %+v, %q", p, target, err, want, tc.machine)
			}
		})
	}
}

func TestPublicationMappingDiagnostics(t *testing.T) {
	for _, tc := range []struct{ spec, want string }{
		{"[::1%eth0]:8000:web:80", "publication bind address is invalid\n  received address: ::1%eth0\n  expected: numeric IPv4 or IPv6 address without a zone"},
		{"abc:12:8000:web:80", "publication host endpoint is invalid\n  received endpoint: abc:12:8000\n  hint: use <ip>:<port> and enclose IPv6 addresses in brackets"},
		{"8000:web:80/sctp", "publication protocol is not supported\n  received protocol: sctp\n  supported protocols: tcp, udp"},
		{"8000::80", "port publication is invalid\n  received value: 8000::80\n  expected format: [<host-ip>:]<host-port>:<machine>:<guest-port>[/tcp|/udp]"},
	} {
		_, _, err := parsePublication(tc.spec, true)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("parse(%q) error = %v, want %q", tc.spec, err, tc.want)
		}
	}
}
