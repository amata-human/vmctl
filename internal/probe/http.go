// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type HTTPProvider struct{ Dialer Dialer }

func (p HTTPProvider) Check(ctx context.Context, machine domain.Machine, spec domain.ProbeSpec) (domain.ProbeObservation, error) {
	request, err := http.NewRequestWithContext(ctx, spec.Method, "http://vm"+spec.Path, nil)
	if err != nil {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "HTTP probe request is invalid"}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "HTTP probe request is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrInvalidConfiguration, err)}
	}
	if p.Dialer == nil {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "HTTP transport provider is unavailable"}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "HTTP probe transport provider is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "install or enable the HTTP transport provider before retrying",
			Cause:  classifyProviderFailure(ErrDependencyUnavailable, nil),
		}
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.Dialer.DialContext(ctx, machine.VsockCID, spec.Port)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		detail, cause := connectionReason(ctx, err)
		kind := error(ErrTransportUnavailable)
		if ctx.Err() == nil && isHTTPProtocolFailure(err) {
			kind = ErrProtocolViolation
			detail = "invalid HTTP response"
		}
		return domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: detail}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "HTTP probe request failed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(kind, cause)}
	}
	detail := "HTTP " + strconv.Itoa(response.StatusCode)
	if providerDetail := strings.TrimSpace(response.Header.Get("X-VM-Probe-Detail")); providerDetail != "" {
		detail += ": " + providerDetail
	}
	for _, status := range spec.SuccessStatuses {
		if response.StatusCode == status {
			return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeHealthy, Detail: detail}, nil, response.Body, "HTTP probe response body")
		}
	}
	return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: fmt.Sprintf("unexpected %s", detail)}, nil, response.Body, "HTTP probe response body")
}

func isHTTPProtocolFailure(err error) bool {
	var protocolErr *http.ProtocolError
	if errors.As(err, &protocolErr) {
		return true
	}
	// net/http returns several response-parser failures as unexported error
	// values. Their stable descriptions are the only semantic signal exposed at
	// the Client.Do boundary.
	message := err.Error()
	for _, marker := range []string{
		"malformed HTTP response",
		"malformed HTTP status code",
		"malformed HTTP version",
		"invalid header field",
		"bad Content-Length",
		"invalid empty Content-Length",
		"unsupported transfer encoding",
		"too many transfer encodings",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}
