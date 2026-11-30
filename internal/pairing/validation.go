// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func (s PairingService) validateStore(network domain.Network) error {
	if s.Store == nil {
		return invalidPairOperation("network pair store is unavailable")
	}
	if network.ID == "" || network.Name == "" {
		return invalidPairOperation("local network identity is incomplete")
	}
	return nil
}

func (s PairingService) validatePairSnapshot(ctx context.Context, change pairingChange) error {
	current, err := s.Store.NetworkPairForNetwork(ctx, change.network.ID)
	if change.reuse {
		if err != nil {
			return err
		}
		if !equalPair(current, change.before) {
			return pairChanged(change.pair.ID, "saved network pair changed")
		}
		return nil
	}
	if err == nil {
		return pairChanged(change.pair.ID, "local network became paired")
	}
	if !errors.Is(err, identifier.ErrNotFound) {
		return err
	}
	return nil
}

func (s PairingService) validateExistingSnapshot(ctx context.Context, change pairingChange) error {
	current, err := s.Store.NetworkPair(ctx, change.before.ID)
	if err != nil {
		return err
	}
	if !equalPair(current, change.before) {
		return pairChanged(change.pair.ID, "saved network pair changed")
	}
	return nil
}

func (s PairingService) checkAdvertisedEndpoint(value string) error {
	endpoint, err := parseAdvertisedEndpoint(value)
	if err != nil {
		return err
	}
	if s.EndpointCheck == nil {
		return nil
	}
	if err := s.EndpointCheck.Check(endpoint); err != nil {
		return endpointAvailabilityError(endpoint, err)
	}
	return nil
}

func validatePairMTU(network domain.Network, mtu int) error {
	if mtu <= 65535 && network.MTU+vxlanIPv6Overhead <= mtu {
		return nil
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "network MTU is too large for the pair transport",
		Fields: []diagnostic.Field{
			{Label: "network", Value: network.Name},
			{Label: "network MTU", Value: strconv.Itoa(network.MTU)},
			{Label: "required WireGuard MTU", Value: strconv.Itoa(network.MTU + vxlanIPv6Overhead)},
		},
		Hint: "lower the network MTU before pairing it",
	}
}

func validateExistingOffer(network domain.Network, existing domain.NetworkPair, options OfferOptions) (Offer, error) {
	if existing.Role != domain.PairOfferer || existing.ExchangeState != domain.PairOfferPending {
		return Offer{}, networkAlreadyPaired(network.Name, existing.ID)
	}
	offer, err := offerFromPair(existing)
	if err != nil {
		return Offer{}, err
	}
	if options.Endpoint != offer.Endpoint {
		return Offer{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "pending network pair offer uses a different endpoint", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "saved endpoint", Value: offer.Endpoint}, {Label: "requested endpoint", Value: options.Endpoint}}, Hint: fmt.Sprintf("cancel pair %s before changing endpoints", existing.ID)}
	}
	if options.ListenPort != offer.ListenPort || options.MTU != offer.WireGuardMTU {
		return Offer{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "pending network pair offer uses different transport settings", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}}, Hint: fmt.Sprintf("cancel pair %s before changing its listen port or MTU", existing.ID)}
	}
	return offer, nil
}

func normalizeAcceptOptions(options AcceptOptions) (AcceptOptions, error) {
	if options.ListenPort < 0 || options.ListenPort > 65535 || options.PersistentKeepalive < 0 {
		return AcceptOptions{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "network pair acceptance options are invalid",
			Fields: []diagnostic.Field{{Label: "expected", Value: "a valid listen port and non-negative persistent keepalive"}},
		}
	}
	if options.Endpoint == "" {
		return options, nil
	}
	endpoint, err := parseAdvertisedEndpoint(options.Endpoint)
	if err != nil {
		return AcceptOptions{}, err
	}
	if options.ListenPort == 0 {
		options.ListenPort = int(endpoint.Port())
	}
	return options, nil
}

func validateExistingAccept(existing domain.NetworkPair, options AcceptOptions) error {
	if existing.AdvertisedEndpoint == options.Endpoint && existing.ListenPort == options.ListenPort &&
		existing.PersistentKeepalive == options.PersistentKeepalive {
		return nil
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network pair acceptance uses different transport settings",
		Fields: []diagnostic.Field{
			{Label: "pair", Value: existing.ID},
			{Label: "saved advertised endpoint", Value: existing.AdvertisedEndpoint},
			{Label: "requested advertised endpoint", Value: options.Endpoint},
			{Label: "saved listen port", Value: formatPairListenPort(existing.ListenPort)},
			{Label: "requested listen port", Value: formatPairListenPort(options.ListenPort)},
			{Label: "saved persistent keepalive", Value: strconv.Itoa(existing.PersistentKeepalive)},
			{Label: "requested persistent keepalive", Value: strconv.Itoa(options.PersistentKeepalive)},
		},
		Hint: "remove the existing pair before changing responder transport settings",
	}
}

func parseAdvertisedEndpoint(value string) (netip.AddrPort, error) {
	endpoint, err := netip.ParseAddrPort(value)
	if err != nil || !endpoint.Addr().IsValid() || endpoint.Port() == 0 {
		return netip.AddrPort{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "advertised endpoint is invalid",
			Fields: []diagnostic.Field{{Label: "received endpoint", Value: value}, {Label: "expected format", Value: "<numeric-IP>:<port>"}},
			Cause:  err,
		}
	}
	return endpoint, nil
}

func invalidExchangeMaterial(kind string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "network pair " + kind + " is invalid",
		Fields: []diagnostic.Field{{Label: "reason", Value: cause.Error()}}, Cause: cause,
	}
}

func formatPairListenPort(port int) string {
	if port == 0 {
		return "automatic"
	}
	return strconv.Itoa(port)
}

func validateReconcilePair(pair domain.NetworkPair) error {
	if pair.ExchangeState != domain.PairConfigured {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network pair cannot be reconciled", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "exchange state", Value: string(pair.ExchangeState)}, {Label: "required exchange state", Value: string(domain.PairConfigured)}}, Hint: "complete the pairing exchange before reconciling it"}
	}
	if pair.ProtocolVersion != 2 || len(pair.Segments) != 1 || pair.LocalNetworkID == "" {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "legacy stack pair cannot be reconciled as a network pair", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "configured network count", Value: strconv.Itoa(len(pair.Segments))}}, Hint: "remove the legacy pair on both hosts, then pair one network by name"}
	}
	return nil
}

func equalPair(left, right domain.NetworkPair) bool {
	return reflect.DeepEqual(left, right)
}

func invalidPairOperation(reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "network pairing operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: reason}},
	}
}

func pairChanged(pairID, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network pair changed during the operation",
		Fields: []diagnostic.Field{{Label: "pair", Value: pairID}, {Label: "change", Value: reason}},
		Hint:   "inspect the network pair and retry the operation", Cause: ErrPairChanged,
	}
}

func pairRegistrationCompensationError(pairID string, cause, cleanup error) error {
	return &diagnostic.Error{
		Code:    diagnostic.CodeInternal,
		Summary: "network pair registration failed and its private key could not be removed",
		Fields:  []diagnostic.Field{{Label: "pair", Value: pairID}},
		Hint:    "remove the pair's private-key artifact before retrying",
		Cause:   cause, Related: []error{cleanup},
	}
}
