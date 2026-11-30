// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package wireguard isolates WireGuard peer configuration and paired VXLAN
// runtime behavior behind a semantic interface.
package wireguard

import (
	"context"
	"time"
)

type Client interface {
	Configure(context.Context, ConfigureRequest) error
	Observe(context.Context, ObserveRequest) (Observation, error)
	Remove(context.Context, RemoveRequest) error
}

type ConfigureRequest struct {
	PairID       string
	NamespacePID int
	Interface    Interface
	Peer         Peer
	Segments     []Segment
}

type ObserveRequest struct {
	PairID       string
	NamespacePID int
	Interface    Interface
	Peer         Peer
	Segments     []Segment
}

type RemoveRequest struct {
	PairID       string
	NamespacePID int
	Interface    Interface
	Segments     []Segment
}

type Interface struct {
	Name           string
	Alias          string
	Address        string
	MTU            int
	ListenPort     int
	PrivateKeyPath string
}

type Peer struct {
	PublicKey           string
	AllowedIP           string
	Endpoint            string
	PersistentKeepalive int
}

type Segment struct {
	Name     string
	Alias    string
	Bridge   string
	MTU      int
	VNI      int
	Port     int
	LocalIP  string
	RemoteIP string
}

type RuntimeState string

const (
	RuntimeReady   RuntimeState = "ready"
	RuntimePartial RuntimeState = "partial"
)

type Observation struct {
	Runtime          RuntimeState
	Detail           string
	ObservedEndpoint string
	LatestHandshake  time.Time
	ReceivedBytes    uint64
	TransmittedBytes uint64
}

type Operation string

const (
	OperationConfigure Operation = "wireguard.configure"
	OperationObserve   Operation = "wireguard.observe"
	OperationRemove    Operation = "wireguard.remove"
)

type Action struct {
	Sequence  int
	Operation Operation
	PairID    string
	At        time.Time
}
