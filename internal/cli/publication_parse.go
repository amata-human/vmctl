// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"net"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

const (
	publishMapping = "[<host-ip>:]<host-port>:<machine>:<guest-port>[/tcp|/udp]"
	runMapping     = "[<host-ip>:]<host-port>:<guest-port>[/tcp|/udp]"
	publishUsage   = "<network> | " + publishMapping
	unpublishUsage = "<network> | [<host-ip>:]<host-port>[/tcp|/udp]"
)

func splitPublicationProtocol(raw string) (string, string, error) {
	value, protocol, specified := strings.Cut(raw, "/")
	if !specified {
		protocol = "tcp"
	}
	if protocol != "tcp" && protocol != "udp" {
		return "", "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "publication protocol is not supported",
			Fields: []diagnostic.Field{{Label: "received protocol", Value: protocol}, {Label: "supported protocols", Value: "tcp, udp"}}}
	}
	return value, protocol, nil
}

func parsePublicationEndpoint(raw, protocol string) (domain.PublicationEndpoint, error) {
	address := "127.0.0.1"
	port := raw
	if strings.Contains(raw, ":") {
		bind, explicitPort, err := net.SplitHostPort(raw)
		if err != nil {
			return domain.PublicationEndpoint{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "publication host endpoint is invalid",
				Fields: []diagnostic.Field{{Label: "received endpoint", Value: raw}}, Hint: "use <ip>:<port> and enclose IPv6 addresses in brackets", Cause: err}
		}
		ip, err := domain.ParsePublicationAddress(bind)
		if err != nil {
			return domain.PublicationEndpoint{}, err
		}
		address, port = ip.String(), explicitPort
	}
	host, err := portNumber(port, "host port")
	if err != nil {
		return domain.PublicationEndpoint{}, err
	}
	return domain.PublicationEndpoint{Address: address, Port: host, Protocol: protocol}, nil
}

func parsePublication(raw string, withMachine bool) (domain.PortPublication, string, error) {
	value, protocol, err := splitPublicationProtocol(raw)
	if err != nil {
		return domain.PortPublication{}, "", err
	}
	hostSpec, guestPort, hasGuest := cutLastColon(value)
	var target string
	format := runMapping
	if withMachine {
		format = publishMapping
		hostSpec, target, _ = cutLastColon(hostSpec)
	}
	if !hasGuest || hostSpec == "" || (withMachine && target == "") {
		return domain.PortPublication{}, "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "port publication is invalid",
			Fields: []diagnostic.Field{{Label: "received value", Value: raw}, {Label: "expected format", Value: format}}}
	}
	endpoint, err := parsePublicationEndpoint(hostSpec, protocol)
	if err != nil {
		return domain.PortPublication{}, "", err
	}
	guest, err := portNumber(guestPort, "guest port")
	if err != nil {
		return domain.PortPublication{}, "", err
	}
	return domain.PortPublication{ListenAddress: endpoint.Address, HostPort: endpoint.Port, GuestPort: guest, Protocol: protocol}, target, nil
}

func cutLastColon(value string) (string, string, bool) {
	index := strings.LastIndexByte(value, ':')
	if index < 0 {
		return "", value, false
	}
	return value[:index], value[index+1:], true
}

func parseRunPublications(values []string) ([]domain.PortPublication, error) {
	result := make([]domain.PortPublication, 0, len(values))
	for _, raw := range values {
		publication, _, err := parsePublication(raw, false)
		if err != nil {
			return nil, err
		}
		result = append(result, publication)
	}
	return result, nil
}

func portNumber(raw, field string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "publication port is invalid", Fields: []diagnostic.Field{{Label: "field", Value: field}, {Label: "received value", Value: raw}, {Label: "expected range", Value: "1-65535"}}, Cause: err}
	}
	return port, nil
}
