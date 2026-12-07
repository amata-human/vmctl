// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
)

// A URL error and its nested cause can both contain a signed redirect or
// server-supplied text. Render only facts established by known error types.
func requestErrorDetail(err error) string {
	var dns *net.DNSError
	var errno syscall.Errno
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "request canceled"
	case errors.As(err, &dns):
		switch {
		case dns.IsNotFound:
			return "DNS name not found"
		case dns.Timeout():
			return "DNS lookup timed out"
		default:
			return "DNS lookup failed"
		}
	case errors.As(err, &errno):
		return errno.Error()
	case errors.As(err, &authority):
		return "TLS certificate signed by an unknown authority"
	case errors.As(err, &hostname):
		return "TLS certificate does not match the requested host"
	case errors.As(err, &invalid):
		if invalid.Reason == x509.Expired {
			return "TLS certificate has expired or is not yet valid"
		}
		return "TLS certificate is invalid"
	case errors.As(err, &certificate):
		return "TLS certificate verification failed"
	case errors.Is(err, http.ErrSchemeMismatch):
		return "server gave an HTTP response to an HTTPS client"
	case errors.As(err, &record):
		return "invalid TLS record header"
	case errors.As(err, &network) && network.Timeout():
		return "network request timed out"
	case errors.Is(err, net.ErrClosed), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "network connection closed unexpectedly"
	}
	return ""
}
