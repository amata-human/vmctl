// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/google/go-containerregistry/pkg/name"
)

func TestRegistryRequestErrorDetail(t *testing.T) {
	ref, err := name.ParseReference("registry.example.com/test/stack:latest")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "https://user:password@cdn.example.com/private?signature=test-secret"
	cert := &x509.Certificate{DNSNames: []string{secret}}
	for _, tc := range []struct {
		name, operation, detail string
		cause                   error
	}{
		{"DNS failure", "push", "DNS name not found", &net.DNSError{Name: secret, Err: secret, Server: secret, IsNotFound: true}},
		{"connection refused", "pull", "connection refused", &net.OpError{Op: "dial", Net: secret, Err: syscall.ECONNREFUSED}},
		{"TLS authority", "push", "TLS certificate signed by an unknown authority", &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{Cert: cert}}},
		{"TLS hostname", "pull", "TLS certificate does not match the requested host", x509.HostnameError{Certificate: cert, Host: secret}},
		{"TLS validity", "pull", "TLS certificate has expired or is not yet valid", x509.CertificateInvalidError{Cert: cert, Reason: x509.Expired, Detail: secret}},
		{"timed out", "pull", "network request timed out", context.DeadlineExceeded},
		{"untrusted nested cause", "pull", "", fmt.Errorf("redirect failed: %w", &url.Error{Op: "Get", URL: secret, Err: errors.New(secret)})},
		{"untrusted nested diagnostic", "push", "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "request failed", Cause: errors.New(secret)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requestErr := &url.Error{Op: "Get", URL: secret, Err: tc.cause}
			got := failure(tc.operation, ref, requestErr)
			want := "stack bundle " + tc.operation + " failed\n  reference: " + ref.Name()
			if tc.detail != "" {
				want += "\n  system error: " + tc.detail
			}
			want += "\n  hint: check registry connectivity and retry"
			var request *url.Error
			if got.Error() != want || !errors.As(got, &request) || request != requestErr || !errors.Is(got, tc.cause) {
				t.Errorf("request diagnostic = %q, want %q with original cause", got, want)
			}
		})
	}
}

func TestRangeRequestErrorRetainsContext(t *testing.T) {
	ref, err := name.ParseReference("registry.example.com/test/stack:latest")
	if err != nil {
		t.Fatal(err)
	}
	blob := ref.Context().Digest(digest([]byte("payload")).String())
	requestErr := &url.Error{Op: "Get", URL: "https://cdn.example.com/blob?signature=secret", Err: syscall.ECONNRESET}
	got := failure("pull", ref, errors.Join(rangeRequestFailure(blob, "8-15", requestErr)))
	want := "stack bundle range download failed\n  reference: " + blob.Name() + "\n  system error: connection reset by peer\n  byte range: 8-15\n  hint: check registry connectivity and retry"
	if got.Error() != want || !errors.Is(got, requestErr) {
		t.Fatalf("range diagnostic = %q, want %q with original cause", got, want)
	}
}
