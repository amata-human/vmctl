// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	toolwireguard "github.com/NVIDIA/vmctl/internal/clients/wireguard"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type PairRuntime struct {
	*namespaceRuntime
	WireGuard    toolwireguard.Client
	EffectiveUID func() int
}

func (m *PairRuntime) wireGuardClient() toolwireguard.Client {
	if m.WireGuard == nil {
		m.WireGuard = toolwireguard.NewLive(m.ipClient())
	}
	return m.WireGuard
}

func (m *PairRuntime) Reconcile(ctx context.Context, pair domain.NetworkPair) error {
	if pair.ExchangeState != domain.PairConfigured || pair.RemotePublicKey == "" {
		return errors.New("pair has no completed peer identity")
	}
	if m.effectiveUID() != 0 {
		return m.pairPrivilegeError(pair, "reconcile")
	}
	if pair.ProtocolVersion != 2 || len(pair.Segments) != 1 || pair.LocalNetworkID == "" {
		return errors.New("network pair must contain exactly one local network")
	}
	keyInfo, err := os.Lstat(pair.PrivateKeyPath)
	if err != nil {
		return fmt.Errorf("inspect pair private key: %w", err)
	}
	if !keyInfo.Mode().IsRegular() || keyInfo.Mode().Perm() != 0o600 {
		return errors.New("pair private key must be a regular file with mode 0600")
	}
	pair.ApplyState = domain.PairApplying
	if pair.Role == domain.PairResponder && pair.AdvertisedEndpoint == "" {
		pair.ListenPort = 0
	}
	pair.UpdatedAt = time.Now().UTC()
	if err := m.Store.UpdateNetworkPair(ctx, pair); err != nil {
		return err
	}

	network, err := m.Store.ResolveNetwork(ctx, pair.LocalNetworkID)
	if err != nil {
		return fmt.Errorf("resolve local pair network: %w", err)
	}
	anchor, err := m.pairNamespace(ctx, pair, network)
	if err != nil {
		return err
	}
	pair.NamespacePID = anchor
	pair.UpdatedAt = time.Now().UTC()
	if err := m.Store.UpdateNetworkPair(ctx, pair); err != nil {
		return err
	}
	request, err := m.configureRequest(ctx, pair, network)
	if err != nil {
		return err
	}
	if err := m.wireGuardClient().Configure(ctx, request); err != nil {
		return m.pairReconcileError(pair, err)
	}
	pair.ApplyState = domain.PairApplied
	pair.UpdatedAt = time.Now().UTC()
	return m.Store.UpdateNetworkPair(ctx, pair)
}

func (m *PairRuntime) configureRequest(ctx context.Context, pair domain.NetworkPair, localNetwork domain.Network) (toolwireguard.ConfigureRequest, error) {
	request, err := pairConfigureRequest(pair, localNetwork)
	if err != nil {
		return toolwireguard.ConfigureRequest{}, err
	}
	const vxlanIPv6Overhead = 70
	for index, segment := range pair.Segments {
		if segment.MTU+vxlanIPv6Overhead > pair.WireGuardMTU {
			return toolwireguard.ConfigureRequest{}, fmt.Errorf("network %q MTU %d exceeds WireGuard VXLAN payload limit %d", segment.NetworkName, segment.MTU, pair.WireGuardMTU-vxlanIPv6Overhead)
		}
		network, err := m.Store.ResolveNetwork(ctx, segment.NetworkID)
		if err != nil {
			return toolwireguard.ConfigureRequest{}, fmt.Errorf("resolve cross-node network %q: %w", segment.NetworkName, err)
		}
		if network.MTU != segment.MTU {
			return toolwireguard.ConfigureRequest{}, fmt.Errorf("cross-node network %q has MTU %d, pair manifest requires %d", network.Name, network.MTU, segment.MTU)
		}
		request.Segments[index].Bridge = network.Bridge
	}
	return request, nil
}

func pairConfigureRequest(pair domain.NetworkPair, network domain.Network) (toolwireguard.ConfigureRequest, error) {
	localPrefix, err := netip.ParsePrefix(pair.LocalAddress)
	if err != nil {
		return toolwireguard.ConfigureRequest{}, fmt.Errorf("parse local pair address: %w", err)
	}
	remotePrefix, err := netip.ParsePrefix(pair.RemoteAddress)
	if err != nil {
		return toolwireguard.ConfigureRequest{}, fmt.Errorf("parse remote pair address: %w", err)
	}
	request := toolwireguard.ConfigureRequest{
		PairID: pair.ID, NamespacePID: pair.NamespacePID,
		Interface: toolwireguard.Interface{
			Name: pair.InterfaceName, Alias: "vm:pair:" + pair.ID, Address: pair.LocalAddress,
			MTU: pair.WireGuardMTU, ListenPort: pair.ListenPort, PrivateKeyPath: pair.PrivateKeyPath,
		},
		Peer: toolwireguard.Peer{
			PublicKey: pair.RemotePublicKey,
			AllowedIP: netip.PrefixFrom(remotePrefix.Addr(), remotePrefix.Addr().BitLen()).String(),
			Endpoint:  pair.RemoteEndpoint, PersistentKeepalive: pair.PersistentKeepalive,
		},
	}
	for _, segment := range pair.Segments {
		request.Segments = append(request.Segments, toolwireguard.Segment{
			Name: pairSegmentInterface(segment.SegmentID), Alias: pairSegmentAlias(pair.ID, segment.SegmentID),
			Bridge: network.Bridge, MTU: segment.MTU, VNI: segment.VNI, Port: segment.Port,
			LocalIP: localPrefix.Addr().String(), RemoteIP: remotePrefix.Addr().String(),
		})
	}
	return request, nil
}

// ObservePair reports kernel state independently from the saved exchange and
// apply state. A configured pair can therefore be absent after reboot without
// being presented as connected.
func (m *PairRuntime) ObservePair(ctx context.Context, pair domain.NetworkPair) (domain.PairObservation, error) {
	observation := domain.PairObservation{Runtime: domain.PairRuntimeAbsent, ObservedAt: time.Now().UTC()}
	if pair.ExchangeState != domain.PairConfigured {
		observation.Detail = "identity exchange is incomplete"
		return observation, nil
	}
	if pair.ProtocolVersion != 2 || len(pair.Segments) != 1 || pair.LocalNetworkID == "" {
		observation.Runtime = domain.PairRuntimePartial
		observation.Detail = "legacy pair does not identify exactly one local network"
		return observation, nil
	}
	network, err := m.Store.ResolveNetwork(ctx, pair.LocalNetworkID)
	if err != nil {
		observation.Runtime = domain.PairRuntimePartial
		observation.Detail = "local network record is unavailable"
		return observation, m.pairObservationError(pair, "resolve local network", err)
	}
	anchor, err := m.ipClient().ObserveNamespace(pair.NamespacePID, network.ID)
	if err != nil {
		observation.Runtime = domain.PairRuntimeUnknown
		observation.Detail = "pair namespace could not be inspected"
		return observation, m.pairObservationError(pair, "inspect pair namespace", err)
	}
	if pair.NamespacePID < 1 || pair.NamespacePID != network.NamespacePID || !anchor.Alive || !anchor.Owned {
		observation.Detail = "pair namespace is absent"
		return observation, nil
	}
	if err := validateNetworkProcessIdentity(network, anchor); err != nil {
		observation.Runtime = domain.PairRuntimeUnknown
		observation.Detail = "pair namespace identity does not match saved state"
		return observation, m.pairObservationError(pair, "validate pair namespace identity", err)
	}
	configured, err := pairConfigureRequest(pair, network)
	if err != nil {
		observation.Runtime = domain.PairRuntimePartial
		observation.Detail = "pair-private address configuration is invalid"
		return observation, m.pairObservationError(pair, "validate pair runtime configuration", err)
	}
	observed, err := m.wireGuardClient().Observe(ctx, toolwireguard.ObserveRequest(configured))
	if err != nil {
		observation.Runtime = domain.PairRuntimeUnknown
		observation.Detail = "pair runtime could not be inspected"
		return observation, m.pairObservationError(pair, "inspect WireGuard runtime", err)
	}
	switch observed.Runtime {
	case toolwireguard.RuntimeReady:
		observation.Runtime = domain.PairRuntimeReady
	case toolwireguard.RuntimePartial:
		observation.Runtime = domain.PairRuntimePartial
	default:
		observation.Runtime = domain.PairRuntimeUnknown
		observation.Detail = "pair runtime returned an invalid observation"
		return observation, m.pairObservationError(pair, "interpret WireGuard observation", fmt.Errorf("invalid WireGuard runtime %q", observed.Runtime))
	}
	observation.Detail = strings.ReplaceAll(observed.Detail, "-", " ")
	observation.ObservedEndpoint = observed.ObservedEndpoint
	observation.LatestHandshake = observed.LatestHandshake
	observation.ReceivedBytes = observed.ReceivedBytes
	observation.TransmittedBytes = observed.TransmittedBytes
	return observation, nil
}

func (m *PairRuntime) pairObservationError(pair domain.NetworkPair, stage string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "could not inspect network pair runtime",
		Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "stage", Value: stage}},
		Hint:   fmt.Sprintf("run `vm --state-dir %q network pair inspect %s` with debug output enabled", m.Store.Dir(), pair.ID), Cause: cause,
	}
}

func (m *PairRuntime) pairReconcileError(pair domain.NetworkPair, cause error) error {
	hint := fmt.Sprintf("retry with `sudo vm --state-dir %q network pair reconcile %s`", m.Store.Dir(), pair.ID)
	output := cause.Error()
	var captured interface{ DebugOutput() string }
	if errors.As(cause, &captured) {
		output += "\n" + captured.DebugOutput()
	}
	listenPort := strconv.Itoa(pair.ListenPort)
	if pair.ListenPort == 0 {
		listenPort = "automatic"
	}
	fields := []diagnostic.Field{
		{Label: "pair", Value: pair.ID},
		{Label: "interface", Value: pair.InterfaceName},
		{Label: "listen port", Value: listenPort},
	}
	if errors.Is(cause, syscall.EADDRINUSE) || strings.Contains(strings.ToLower(output), "address already in use") {
		fields = append(fields, diagnostic.Field{Label: "reason", Value: "UDP listen port is already in use"})
		hint = "remove the pair on both hosts, then create a new offer with an unused '--listen-port' and an '--advertise' endpoint routed to it"
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "could not reconcile WireGuard pair", Fields: fields, Hint: hint, Cause: cause}
}

func (m *PairRuntime) Remove(ctx context.Context, pair domain.NetworkPair) error {
	if m.effectiveUID() != 0 {
		return m.pairPrivilegeError(pair, "remove")
	}
	anchor := 0
	pairObservation, err := m.ipClient().ObserveNamespace(pair.NamespacePID, "")
	if err != nil {
		return m.pairRemovalError(pair, fmt.Errorf("inspect pair namespace: %w", err))
	}
	pairOwned := false
	if pairObservation.Alive {
		pairOwned, err = ownedPairAnchor(pair.NamespacePID, pair.ID)
		if err != nil {
			return m.pairRemovalError(pair, fmt.Errorf("inspect pair namespace ownership: %w", err))
		}
	}
	canonicalAnchor := 0
	network, err := m.Store.ResolveNetwork(ctx, pair.LocalNetworkID)
	if err != nil {
		return m.pairRemovalError(pair, fmt.Errorf("resolve local network: %w", err))
	}
	observed, err := m.ipClient().ObserveNamespace(network.NamespacePID, network.ID)
	if err != nil {
		return m.pairRemovalError(pair, fmt.Errorf("inspect local network namespace: %w", err))
	}
	if network.NamespacePID > 0 && observed.Alive && observed.Owned {
		if err := validateNetworkProcessIdentity(network, observed); err != nil {
			return m.pairRemovalError(pair, fmt.Errorf("validate local network namespace identity: %w", err))
		}
		canonicalAnchor = network.NamespacePID
	}
	if pairOwned {
		anchor = pair.NamespacePID
	} else if canonicalAnchor > 0 {
		anchor = canonicalAnchor
	}
	if err := m.wireGuardClient().Remove(ctx, pairRemoveRequest(pair, anchor)); err != nil {
		return m.pairRemovalError(pair, err)
	}
	if pairOwned {
		if err := m.ipClient().StopNamespace(ctx, anchor); err != nil && !errors.Is(err, syscall.ESRCH) {
			return m.pairRemovalError(pair, fmt.Errorf("stop legacy pair namespace: %w", err))
		}
	}
	retain, err := m.networkRuntimeInUse(ctx, pair.LocalNetworkID, "", pair.ID, "")
	if err != nil {
		return m.pairRemovalError(pair, fmt.Errorf("inspect network namespace consumers: %w", err))
	}
	if !retain && canonicalAnchor > 0 {
		if err := m.ipClient().StopNamespace(ctx, canonicalAnchor); err != nil {
			return m.pairRemovalError(pair, fmt.Errorf("stop network namespace: %w", err))
		}
		if err := m.Store.ClearNetworkNamespacePID(ctx, pair.LocalNetworkID, canonicalAnchor); err != nil {
			return m.pairRemovalError(pair, fmt.Errorf("clear network namespace anchor: %w", err))
		}
	}
	return nil
}

func pairRemoveRequest(pair domain.NetworkPair, anchor int) toolwireguard.RemoveRequest {
	request := toolwireguard.RemoveRequest{
		PairID: pair.ID, NamespacePID: anchor,
		Interface: toolwireguard.Interface{Name: pair.InterfaceName, Alias: "vm:pair:" + pair.ID},
	}
	for _, segment := range pair.Segments {
		request.Segments = append(request.Segments, toolwireguard.Segment{
			Name: pairSegmentInterface(segment.SegmentID), Alias: pairSegmentAlias(pair.ID, segment.SegmentID),
		})
	}
	return request
}

func pairSegmentInterface(segmentID string) string {
	compact := strings.ReplaceAll(segmentID, "-", "")
	if len(compact) > 11 {
		compact = compact[:11]
	}
	return "vmx" + compact
}

func pairSegmentAlias(pairID, segmentID string) string {
	return "vm:segment:" + pairID + ":" + segmentID
}

func (m *PairRuntime) pairRemovalError(pair domain.NetworkPair, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "could not remove network pair runtime",
		Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "interface", Value: pair.InterfaceName}},
		Hint:   fmt.Sprintf("run `vm --state-dir %q network pair inspect %s` and retry removal", m.Store.Dir(), pair.ID), Cause: cause,
	}
}

func (m *PairRuntime) pairPrivilegeError(pair domain.NetworkPair, operation string) error {
	command := fmt.Sprintf("sudo vm network pair %s %s", operation, pair.ID)
	if m.Store != nil && m.Store.Dir() != "" {
		command = fmt.Sprintf("sudo vm --state-dir %q network pair %s %s", m.Store.Dir(), operation, pair.ID)
	}
	return &diagnostic.Error{
		Code: diagnostic.CodePermission, Summary: "host privileges are required to " + operation + " the network pair",
		Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "required capability", Value: "CAP_NET_ADMIN"}}, Hint: "retry with `" + command + "`",
	}
}

func (m *PairRuntime) effectiveUID() int {
	if m.EffectiveUID != nil {
		return m.EffectiveUID()
	}
	return os.Geteuid()
}

func (m *PairRuntime) pairNamespace(ctx context.Context, pair domain.NetworkPair, network domain.Network) (int, error) {
	current, err := m.Store.ResolveNetwork(ctx, network.ID)
	if err != nil {
		return 0, err
	}
	currentObservation, err := m.ipClient().ObserveNamespace(current.NamespacePID, current.ID)
	if err != nil {
		return 0, err
	}
	if current.NamespacePID > 0 && pair.NamespacePID == current.NamespacePID && currentObservation.Alive && currentObservation.Owned {
		if err := validateNetworkProcessIdentity(current, currentObservation); err != nil {
			return 0, err
		}
		return current.NamespacePID, nil
	}
	legacy, err := m.legacyNetworkConsumers(ctx, current.ID)
	if err != nil {
		return 0, err
	}
	if len(legacy) != 0 {
		return 0, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "network pair requires namespace migration",
			Fields: []diagnostic.Field{{Label: "network", Value: current.Name}, {Label: "running machines", Lines: legacy}},
			Hint:   "stop the listed machines, then retry so the pair can use the network's isolated namespace",
		}
	}
	pairObservation, err := m.ipClient().ObserveNamespace(pair.NamespacePID, "")
	if err != nil {
		return 0, err
	}
	pairAlive := pairObservation.Alive
	pairOwned := false
	if pair.NamespacePID > 0 && pairAlive {
		pairOwned, err = ownedPairAnchor(pair.NamespacePID, pair.ID)
		if err != nil {
			return 0, err
		}
	}
	networkOwned := false
	if pair.NamespacePID > 0 && pairAlive {
		networkOwned, err = m.networkAnchorOwned(ctx, pair.NamespacePID, current.ID)
		if err != nil {
			return 0, err
		}
	}
	if pairOwned || networkOwned {
		if err := m.wireGuardClient().Remove(ctx, pairRemoveRequest(pair, pair.NamespacePID)); err != nil {
			return 0, fmt.Errorf("remove legacy pair runtime: %w", err)
		}
		if pairOwned {
			if err := m.ipClient().StopNamespace(ctx, pair.NamespacePID); err != nil && !errors.Is(err, syscall.ESRCH) {
				return 0, fmt.Errorf("stop legacy pair namespace: %w", err)
			}
		} else {
			if err := m.ipClient().StopNamespace(ctx, pair.NamespacePID); err != nil {
				return 0, fmt.Errorf("stop legacy network namespace: %w", err)
			}
			if err := m.Store.ClearNetworkNamespacePID(context.WithoutCancel(ctx), current.ID, pair.NamespacePID); err != nil {
				return 0, fmt.Errorf("clear legacy network namespace: %w", err)
			}
		}
	}
	anchor, _, err := m.networkNamespace(ctx, current)
	if err != nil {
		return 0, err
	}
	return anchor, nil
}

func ownedPairAnchor(pid int, pairID string) (bool, error) {
	if pid < 1 {
		return false, nil
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read pair namespace process command line: %w", err)
	}
	command := strings.ReplaceAll(string(data), "\x00", " ")
	return strings.Contains(command, "vm-pair-"+pairID) && strings.Contains(command, "sleep"), nil
}
