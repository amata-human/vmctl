// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

var ErrPairChanged = errors.New("network pair changed during operation")

type pairingOperation string

const (
	offerOperation     pairingOperation = "offer"
	acceptOperation    pairingOperation = "accept"
	completeOperation  pairingOperation = "complete"
	reconcileOperation pairingOperation = "reconcile"
	cancelOperation    pairingOperation = "cancel"
	removeOperation    pairingOperation = "remove"
)

type pairingChange struct {
	operation     pairingOperation
	network       domain.Network
	pair          domain.NetworkPair
	before        domain.NetworkPair
	offer         Offer
	offerOptions  OfferOptions
	acceptOptions AcceptOptions
	reuse         bool
}

func (s PairingService) prepareOffer(ctx context.Context, network domain.Network, options OfferOptions) (pairingChange, error) {
	if err := s.validateStore(network); err != nil {
		return pairingChange{}, err
	}
	if options.ListenPort == 0 {
		options.ListenPort = 51820
	}
	if options.MTU == 0 {
		options.MTU = network.MTU + vxlanIPv6Overhead
	}
	if err := validatePairMTU(network, options.MTU); err != nil {
		return pairingChange{}, err
	}
	if _, err := parseAdvertisedEndpoint(options.Endpoint); err != nil {
		return pairingChange{}, err
	}
	if existing, err := s.Store.NetworkPairForNetwork(ctx, network.ID); err == nil {
		offer, err := validateExistingOffer(network, existing, options)
		if err != nil {
			return pairingChange{}, err
		}
		return pairingChange{
			operation: offerOperation, network: network, pair: existing, before: existing,
			offer: offer, offerOptions: options, reuse: true,
		}, nil
	} else if !errors.Is(err, identifier.ErrNotFound) {
		return pairingChange{}, err
	}
	if err := s.checkAdvertisedEndpoint(options.Endpoint); err != nil {
		return pairingChange{}, err
	}
	newID := s.NewID
	if newID == nil {
		newID = identifier.New
	}
	pairID, err := newID()
	if err != nil {
		return pairingChange{}, err
	}
	vni := pairVNI(pairID)
	if err := s.ensureVNIAvailable(ctx, pairID, vni); err != nil {
		return pairingChange{}, err
	}
	local, remote := pairAddresses(pairID, domain.PairOfferer)
	if err := s.ensureAddressesAvailable(ctx, pairID, local, remote); err != nil {
		return pairingChange{}, err
	}
	pair := domain.NetworkPair{
		ID: pairID, ProtocolVersion: 2, LocalNetworkID: network.ID, Role: domain.PairOfferer,
		LocalAddress: local, RemoteAddress: remote, ListenPort: options.ListenPort,
		AdvertisedEndpoint: options.Endpoint, WireGuardMTU: options.MTU,
		InterfaceName: interfaceName(pairID), ExchangeState: domain.PairOfferPending,
		ApplyState: domain.PairNotApplied,
		Segments: []domain.PairSegment{{PairID: pairID, NetworkID: network.ID, NetworkName: network.Name,
			SegmentID: pairID, VNI: vni, Port: 4789, MTU: network.MTU}},
	}
	return pairingChange{
		operation: offerOperation, network: network, pair: pair, offerOptions: options,
	}, nil
}

func (s PairingService) executeOffer(ctx context.Context, change pairingChange) (domain.NetworkPair, Offer, error) {
	if err := s.validatePairSnapshot(ctx, change); err != nil {
		return domain.NetworkPair{}, Offer{}, err
	}
	if change.reuse {
		return change.before, change.offer, nil
	}
	if err := s.checkAdvertisedEndpoint(change.offerOptions.Endpoint); err != nil {
		return domain.NetworkPair{}, Offer{}, err
	}
	segment := change.pair.Segments[0]
	if err := s.ensureVNIAvailable(ctx, change.pair.ID, segment.VNI); err != nil {
		return domain.NetworkPair{}, Offer{}, err
	}
	if err := s.ensureAddressesAvailable(ctx, change.pair.ID, change.pair.LocalAddress, change.pair.RemoteAddress); err != nil {
		return domain.NetworkPair{}, Offer{}, err
	}
	pair, err := s.materializePair(ctx, change.pair)
	if err != nil {
		return domain.NetworkPair{}, Offer{}, err
	}
	offer, err := offerFromPair(pair)
	if err == nil {
		pair.OfferDigest, err = OfferHash(offer)
	}
	if err == nil {
		err = s.Store.AddNetworkPair(ctx, pair)
	}
	if err != nil {
		return domain.NetworkPair{}, Offer{}, s.cleanupUnregisteredPair(ctx, pair, err)
	}
	return pair, offer, nil
}

func (s PairingService) prepareAccept(ctx context.Context, network domain.Network, offer Offer, options AcceptOptions) (pairingChange, error) {
	if err := s.validateStore(network); err != nil {
		return pairingChange{}, err
	}
	if err := ValidateOffer(offer); err != nil {
		return pairingChange{}, invalidExchangeMaterial("offer", err)
	}
	var err error
	options, err = normalizeAcceptOptions(options)
	if err != nil {
		return pairingChange{}, err
	}
	if network.ID == offer.Network.ID {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "a network cannot be paired with itself", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "network ID", Value: network.ID}}, Hint: "use independently created networks on the two hosts"}
	}
	if network.MTU != offer.Network.MTU {
		return pairingChange{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "network MTUs do not match",
			Fields: []diagnostic.Field{
				{Label: "local network", Value: network.Name}, {Label: "local MTU", Value: strconv.Itoa(network.MTU)},
				{Label: "offered network", Value: offer.Network.Name}, {Label: "offered MTU", Value: strconv.Itoa(offer.Network.MTU)},
			}, Hint: "configure both networks with the same MTU and create a new offer",
		}
	}
	if err := s.ensureVNIAvailable(ctx, offer.PairID, offer.Segment.VNI); err != nil {
		return pairingChange{}, err
	}
	digest, err := OfferHash(offer)
	if err != nil {
		return pairingChange{}, err
	}
	if existing, err := s.Store.NetworkPairForNetwork(ctx, network.ID); err == nil {
		if existing.Role == domain.PairResponder && existing.ID == offer.PairID &&
			existing.RemoteNetworkID == offer.Network.ID && existing.RemotePublicKey == offer.PublicKey &&
			existing.OfferDigest == digest {
			if err := validateExistingAccept(existing, options); err != nil {
				return pairingChange{}, err
			}
			return pairingChange{
				operation: acceptOperation, network: network, pair: existing, before: existing,
				offer: offer, acceptOptions: options, reuse: true,
			}, nil
		}
		return pairingChange{}, networkAlreadyPaired(network.Name, existing.ID)
	} else if !errors.Is(err, identifier.ErrNotFound) {
		return pairingChange{}, err
	}
	if options.Endpoint != "" {
		if err := s.checkAdvertisedEndpoint(options.Endpoint); err != nil {
			return pairingChange{}, err
		}
	}
	local, remote := pairAddresses(offer.PairID, domain.PairResponder)
	if err := s.ensureAddressesAvailable(ctx, offer.PairID, local, remote); err != nil {
		return pairingChange{}, err
	}
	pair := domain.NetworkPair{
		ID: offer.PairID, ProtocolVersion: 2, LocalNetworkID: network.ID, RemoteNetworkID: offer.Network.ID,
		RemoteNetworkName: offer.Network.Name, Role: domain.PairResponder,
		RemotePublicKey: offer.PublicKey, LocalAddress: local, RemoteAddress: remote,
		ListenPort: options.ListenPort, AdvertisedEndpoint: options.Endpoint, RemoteEndpoint: offer.Endpoint,
		PersistentKeepalive: options.PersistentKeepalive, WireGuardMTU: offer.WireGuardMTU,
		InterfaceName: interfaceName(offer.PairID), ExchangeState: domain.PairConfigured,
		ApplyState: domain.PairNotApplied, OfferDigest: digest,
		Segments: []domain.PairSegment{{PairID: offer.PairID, NetworkID: network.ID,
			NetworkName: network.Name, SegmentID: offer.Segment.ID, VNI: offer.Segment.VNI,
			Port: offer.Segment.Port, MTU: offer.Segment.MTU}},
	}
	return pairingChange{
		operation: acceptOperation, network: network, pair: pair,
		offer: offer, acceptOptions: options,
	}, nil
}

func (s PairingService) executeAccept(ctx context.Context, change pairingChange) (domain.NetworkPair, Response, error) {
	if err := s.validatePairSnapshot(ctx, change); err != nil {
		return domain.NetworkPair{}, Response{}, err
	}
	if change.reuse {
		pair := change.before
		return pair, Response{
			PairID: pair.ID, OfferHash: pair.OfferDigest, Network: networkIdentity(change.network),
			PublicKey: pair.PublicKey, Endpoint: pair.AdvertisedEndpoint,
		}, nil
	}
	if change.acceptOptions.Endpoint != "" {
		if err := s.checkAdvertisedEndpoint(change.acceptOptions.Endpoint); err != nil {
			return domain.NetworkPair{}, Response{}, err
		}
	}
	segment := change.pair.Segments[0]
	if err := s.ensureVNIAvailable(ctx, change.pair.ID, segment.VNI); err != nil {
		return domain.NetworkPair{}, Response{}, err
	}
	if err := s.ensureAddressesAvailable(ctx, change.pair.ID, change.pair.LocalAddress, change.pair.RemoteAddress); err != nil {
		return domain.NetworkPair{}, Response{}, err
	}
	pair, err := s.materializePair(ctx, change.pair)
	if err != nil {
		return domain.NetworkPair{}, Response{}, err
	}
	if err := s.Store.AddNetworkPair(ctx, pair); err != nil {
		return domain.NetworkPair{}, Response{}, s.cleanupUnregisteredPair(ctx, pair, err)
	}
	return pair, Response{
		PairID: pair.ID, OfferHash: pair.OfferDigest, Network: networkIdentity(change.network),
		PublicKey: pair.PublicKey, Endpoint: pair.AdvertisedEndpoint,
	}, nil
}

func (s PairingService) prepareComplete(ctx context.Context, network domain.Network, response Response) (pairingChange, error) {
	if err := s.validateStore(network); err != nil {
		return pairingChange{}, err
	}
	if err := ValidateResponse(response); err != nil {
		return pairingChange{}, invalidExchangeMaterial("response", err)
	}
	pair, err := s.Store.NetworkPair(ctx, response.PairID)
	if err != nil {
		return pairingChange{}, err
	}
	if pair.ProtocolVersion != 2 {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "legacy stack pair cannot accept a network-pair response", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}}, Hint: "remove the legacy pair on both hosts, then create a new network pair"}
	}
	if pair.Role != domain.PairOfferer {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network pair response cannot be completed on this host", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "local role", Value: string(pair.Role)}}, Hint: "complete the response on the host that created the offer"}
	}
	if pair.LocalNetworkID != network.ID {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "pair response belongs to a different local network", Fields: []diagnostic.Field{{Label: "requested network", Value: network.Name}, {Label: "pair network", Value: pair.LocalNetworkName()}}, Hint: fmt.Sprintf("retry with network %q", pair.LocalNetworkName())}
	}
	if pair.OfferDigest != response.OfferHash {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network pair response does not match the pending offer", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}}, Hint: "use the response produced from this pair's latest offer"}
	}
	if response.Network.MTU != network.MTU {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network MTUs do not match", Fields: []diagnostic.Field{{Label: "local network", Value: network.Name}, {Label: "local MTU", Value: strconv.Itoa(network.MTU)}, {Label: "remote network", Value: response.Network.Name}, {Label: "remote MTU", Value: strconv.Itoa(response.Network.MTU)}}, Hint: "configure both networks with the same MTU and create a new offer"}
	}
	change := pairingChange{
		operation: completeOperation, network: network, pair: pair, before: pair,
	}
	if pair.ExchangeState == domain.PairConfigured {
		if pair.RemoteNetworkID == response.Network.ID && pair.RemoteNetworkName == response.Network.Name &&
			pair.RemotePublicKey == response.PublicKey && pair.RemoteEndpoint == response.Endpoint {
			change.reuse = true
			return change, nil
		}
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network pair is already configured with a different peer", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "local network", Value: network.Name}}, Hint: "remove the existing pair on both hosts before creating another one"}
	}
	pair.RemoteNetworkID = response.Network.ID
	pair.RemoteNetworkName = response.Network.Name
	pair.RemotePublicKey = response.PublicKey
	pair.RemoteEndpoint = response.Endpoint
	pair.ExchangeState = domain.PairConfigured
	pair.ApplyState = domain.PairNotApplied
	change.pair = pair
	return change, nil
}

func (s PairingService) executeComplete(ctx context.Context, change pairingChange) (domain.NetworkPair, error) {
	if err := s.validateExistingSnapshot(ctx, change); err != nil {
		return domain.NetworkPair{}, err
	}
	if change.reuse {
		return change.before, nil
	}
	pair := change.pair
	pair.UpdatedAt = s.now()
	if err := s.Store.UpdateNetworkPair(ctx, pair); err != nil {
		return domain.NetworkPair{}, err
	}
	return pair, nil
}

func (s PairingService) prepareReconcile(ctx context.Context, target string) (pairingChange, error) {
	if s.Store == nil {
		return pairingChange{}, invalidPairOperation("network pair store is unavailable")
	}
	pair, err := s.Store.NetworkPair(ctx, target)
	if err != nil {
		return pairingChange{}, err
	}
	if err := validateReconcilePair(pair); err != nil {
		return pairingChange{}, err
	}
	if s.Runtime == nil {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair runtime is unavailable", Fields: []diagnostic.Field{{Label: "required runtime", Value: "WireGuard"}}}
	}
	return pairingChange{
		operation: reconcileOperation, pair: pair, before: pair,
	}, nil
}

func (s PairingService) executeReconcile(ctx context.Context, change pairingChange) (domain.NetworkPair, error) {
	if s.Runtime == nil {
		return domain.NetworkPair{}, invalidPairOperation("network pair runtime is unavailable")
	}
	if err := s.validateExistingSnapshot(ctx, change); err != nil {
		return domain.NetworkPair{}, err
	}
	if err := s.Runtime.Reconcile(ctx, change.pair); err != nil {
		return domain.NetworkPair{}, err
	}
	current, err := s.Store.NetworkPair(ctx, change.pair.ID)
	if err != nil {
		return domain.NetworkPair{}, err
	}
	return current, nil
}

func (s PairingService) prepareCancel(ctx context.Context, target string) (pairingChange, error) {
	if s.Store == nil {
		return pairingChange{}, invalidPairOperation("network pair store is unavailable")
	}
	pair, err := s.Store.NetworkPair(ctx, target)
	if err != nil {
		return pairingChange{}, err
	}
	if pair.ExchangeState != domain.PairOfferPending {
		return pairingChange{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "configured network pair cannot be cancelled", Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "exchange state", Value: string(pair.ExchangeState)}}, Hint: "use 'sudo vm network pair remove <pair>' to remove a configured pair"}
	}
	if _, err := validatePrivateKeyPath(s.Store.Dir(), pair.ID, pair.PrivateKeyPath); err != nil {
		return pairingChange{}, err
	}
	return pairingChange{
		operation: cancelOperation, pair: pair, before: pair,
	}, nil
}

func (s PairingService) executeCancel(ctx context.Context, change pairingChange) error {
	if err := s.validateExistingSnapshot(ctx, change); err != nil {
		return err
	}
	return s.cancel(ctx, change.pair)
}

func (s PairingService) prepareRemove(ctx context.Context, target string) (pairingChange, error) {
	if s.Store == nil {
		return pairingChange{}, invalidPairOperation("network pair store is unavailable")
	}
	pair, err := s.Store.NetworkPair(ctx, target)
	if err != nil {
		return pairingChange{}, err
	}
	if _, err := validatePrivateKeyPath(s.Store.Dir(), pair.ID, pair.PrivateKeyPath); err != nil {
		return pairingChange{}, err
	}
	if pair.ExchangeState != domain.PairOfferPending && s.Runtime == nil {
		return pairingChange{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network pair runtime is unavailable",
			Fields: []diagnostic.Field{{Label: "pair", Value: pair.ID}, {Label: "required runtime", Value: "WireGuard"}},
			Hint:   "retry where the network pair runtime is available",
		}
	}
	return pairingChange{
		operation: removeOperation, pair: pair, before: pair,
	}, nil
}

func (s PairingService) executeRemove(ctx context.Context, change pairingChange) error {
	if err := s.validateExistingSnapshot(ctx, change); err != nil {
		return err
	}
	if change.pair.ExchangeState != domain.PairOfferPending {
		if s.Runtime == nil {
			return invalidPairOperation("network pair runtime is unavailable")
		}
		if err := s.Runtime.Remove(ctx, change.pair); err != nil {
			return err
		}
	}
	return s.remove(ctx, change.pair)
}
