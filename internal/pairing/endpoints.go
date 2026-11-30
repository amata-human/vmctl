// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sort"
	"strings"
	"syscall"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type EndpointCandidate struct {
	Endpoint     string `json:"endpoint"`
	Interface    string `json:"interface"`
	Scope        string `json:"scope"`
	DefaultRoute bool   `json:"default_route"`
}

type EndpointDiscoverer interface {
	Discover(int) ([]EndpointCandidate, error)
}

type EndpointAvailabilityChecker interface {
	Check(netip.AddrPort) error
}

type HostEndpointDiscoverer struct{}

type HostEndpointAvailabilityChecker struct {
	ListenUDP func(string, *net.UDPAddr) (io.Closer, error)
}

type endpointSocketCloseError struct{ cause error }

func (e *endpointSocketCloseError) Error() string {
	return "close endpoint availability socket: " + e.cause.Error()
}
func (e *endpointSocketCloseError) Unwrap() error { return e.cause }

// Check verifies that an exact local UDP endpoint can currently be bound. A
// non-local address is allowed because it may be an external endpoint routed
// or forwarded to this host and cannot be tested with a local bind.
func (c HostEndpointAvailabilityChecker) Check(endpoint netip.AddrPort) error {
	listen := c.ListenUDP
	if listen == nil {
		listen = func(network string, address *net.UDPAddr) (io.Closer, error) {
			return net.ListenUDP(network, address)
		}
	}
	listener, err := listen("udp", net.UDPAddrFromAddrPort(endpoint))
	if errors.Is(err, syscall.EADDRNOTAVAIL) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := listener.Close(); err != nil {
		return &endpointSocketCloseError{cause: err}
	}
	return nil
}

func endpointAvailabilityError(endpoint netip.AddrPort, cause error) error {
	var closeFailure *endpointSocketCloseError
	if errors.As(cause, &closeFailure) {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "advertised endpoint availability cannot be checked",
			Fields: []diagnostic.Field{{Label: "advertised endpoint", Value: endpoint.String()}, {Label: "reason", Value: "local UDP socket could not be closed"}},
			Hint:   "retry after inspecting host UDP socket resources", Cause: cause,
		}
	}
	if errors.Is(cause, syscall.EADDRINUSE) {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "advertised endpoint is already in use",
			Fields: []diagnostic.Field{{Label: "advertised endpoint", Value: endpoint.String()}, {Label: "check", Value: "exact local UDP bind"}},
			Hint:   "choose an unused local address and port for '--advertise'",
			Cause:  cause,
		}
	}
	if errors.Is(cause, os.ErrPermission) {
		return &diagnostic.Error{
			Code: diagnostic.CodePermission, Summary: "advertised endpoint availability cannot be checked",
			Fields: []diagnostic.Field{{Label: "advertised endpoint", Value: endpoint.String()}, {Label: "reason", Value: "permission denied"}},
			Hint:   "choose an unprivileged UDP port (1024 or higher)",
			Cause:  cause,
		}
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "advertised endpoint availability cannot be checked",
		Fields: []diagnostic.Field{{Label: "advertised endpoint", Value: endpoint.String()}, {Label: "reason", Value: "local UDP bind failed"}},
		Hint:   "verify the local address and host networking, then retry",
		Cause:  cause,
	}
}

func (HostEndpointDiscoverer) Discover(port int) ([]EndpointCandidate, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("port must be between 1 and 65535")
	}
	defaults, err := defaultRouteInterfaces()
	if err != nil {
		return nil, fmt.Errorf("inspect host default routes: %w", err)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list host interfaces: %w", err)
	}
	var candidates []EndpointCandidate
	for _, networkInterface := range interfaces {
		if networkInterface.Flags&net.FlagUp == 0 || networkInterface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, addressErr := networkInterface.Addrs()
		if addressErr != nil {
			return nil, fmt.Errorf("list addresses for interface %q: %w", networkInterface.Name, addressErr)
		}
		for _, address := range addresses {
			prefix, parseErr := netip.ParsePrefix(address.String())
			if parseErr != nil || prefix.Addr().IsLoopback() || prefix.Addr().IsUnspecified() {
				continue
			}
			addr := prefix.Addr().Unmap()
			if addr.IsLinkLocalUnicast() && addr.Zone() == "" {
				addr = addr.WithZone(networkInterface.Name)
			}
			candidates = append(candidates, EndpointCandidate{
				Endpoint: netip.AddrPortFrom(addr, uint16(port)).String(), Interface: networkInterface.Name,
				Scope: endpointScope(addr), DefaultRoute: defaults[networkInterface.Name],
			})
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].DefaultRoute != candidates[j].DefaultRoute {
			return candidates[i].DefaultRoute
		}
		if scopeRank(candidates[i].Scope) != scopeRank(candidates[j].Scope) {
			return scopeRank(candidates[i].Scope) < scopeRank(candidates[j].Scope)
		}
		return candidates[i].Endpoint < candidates[j].Endpoint
	})
	return candidates, nil
}

func endpointScope(address netip.Addr) string {
	switch {
	case address.IsLinkLocalUnicast():
		return "link-local"
	case address.IsPrivate():
		return "private"
	case address.IsGlobalUnicast():
		return "global"
	default:
		return "other"
	}
}

func scopeRank(scope string) int {
	switch scope {
	case "global":
		return 0
	case "private":
		return 1
	case "link-local":
		return 2
	default:
		return 3
	}
}

func defaultRouteInterfaces() (map[string]bool, error) {
	result := map[string]bool{}
	for _, route := range []struct {
		path string
		ipv6 bool
	}{{path: "/proc/net/route"}, {path: "/proc/net/ipv6_route", ipv6: true}} {
		if err := readDefaultRouteFile(route.path, route.ipv6, result); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return result, nil
}

func readDefaultRouteFile(path string, ipv6 bool, result map[string]bool) error {
	file, err := os.Open(path) // #nosec G304 -- path is a fixed procfs route file or an injected package-local test fixture
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if !ipv6 && len(fields) > 2 && fields[1] == "00000000" && fields[2] != "00000000" {
			result[fields[0]] = true
		}
		if ipv6 && len(fields) >= 10 && fields[0] == strings.Repeat("0", 32) && fields[1] == "00" {
			result[fields[len(fields)-1]] = true
		}
	}
	return errors.Join(scanner.Err(), file.Close())
}
