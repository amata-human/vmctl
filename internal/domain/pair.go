// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "time"

type PairRole string

const (
	PairOfferer   PairRole = "offerer"
	PairResponder PairRole = "responder"
)

// PairExchangeState describes only the offline identity exchange. It does not
// claim that kernel runtime exists or that the peer is reachable.
type PairExchangeState string

const (
	PairOfferPending PairExchangeState = "offer-pending"
	PairConfigured   PairExchangeState = "configured"
)

// PairApplyState records the last configuration transaction. Runtime status is
// observed separately because network namespaces and links disappear on reboot.
type PairApplyState string

const (
	PairNotApplied PairApplyState = "not-applied"
	PairApplying   PairApplyState = "applying"
	PairApplied    PairApplyState = "applied"
)

type PairRuntimeState string

const (
	PairRuntimeAbsent  PairRuntimeState = "absent"
	PairRuntimePartial PairRuntimeState = "partial"
	PairRuntimeReady   PairRuntimeState = "ready"
	PairRuntimeUnknown PairRuntimeState = "unknown"
)

type PairSegment struct {
	PairID      string `json:"pair_id"`
	NetworkID   string `json:"network_id,omitempty"`
	NetworkName string `json:"network_name"`
	SegmentID   string `json:"segment_id"`
	VNI         int    `json:"vni"`
	Port        int    `json:"port"`
	MTU         int    `json:"mtu"`
}

type NetworkPair struct {
	ID                  string            `json:"id"`
	ProtocolVersion     int               `json:"protocol_version"`
	LocalNetworkID      string            `json:"local_network_id,omitempty"`
	RemoteNetworkID     string            `json:"remote_network_id,omitempty"`
	RemoteNetworkName   string            `json:"remote_network_name,omitempty"`
	Role                PairRole          `json:"role"`
	PrivateKeyPath      string            `json:"-"`
	PublicKey           string            `json:"public_key"`
	RemotePublicKey     string            `json:"remote_public_key,omitempty"`
	LocalAddress        string            `json:"local_address"`
	RemoteAddress       string            `json:"remote_address"`
	ListenPort          int               `json:"listen_port"`
	AdvertisedEndpoint  string            `json:"advertised_endpoint,omitempty"`
	RemoteEndpoint      string            `json:"remote_endpoint,omitempty"`
	PersistentKeepalive int               `json:"persistent_keepalive_seconds,omitempty"`
	WireGuardMTU        int               `json:"wireguard_mtu"`
	InterfaceName       string            `json:"interface_name"`
	NamespacePID        int               `json:"namespace_pid,omitempty"`
	ExchangeState       PairExchangeState `json:"exchange_state"`
	ApplyState          PairApplyState    `json:"apply_state"`
	OfferDigest         string            `json:"offer_digest"`
	Segments            []PairSegment     `json:"segments,omitempty"`
	CreatedAt           time.Time         `json:"created_at"`
	UpdatedAt           time.Time         `json:"updated_at"`
}

func (p NetworkPair) LocalNetworkName() string {
	if len(p.Segments) == 0 {
		return ""
	}
	return p.Segments[0].NetworkName
}

type PairObservation struct {
	Runtime          PairRuntimeState `json:"runtime"`
	LatestHandshake  time.Time        `json:"latest_handshake,omitempty"`
	ReceivedBytes    uint64           `json:"received_bytes,omitempty"`
	TransmittedBytes uint64           `json:"transmitted_bytes,omitempty"`
	ObservedEndpoint string           `json:"observed_endpoint,omitempty"`
	Detail           string           `json:"detail,omitempty"`
	ObservedAt       time.Time        `json:"observed_at"`
}
