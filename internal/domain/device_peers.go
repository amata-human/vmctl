// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// HydrateLocalPeers derives all-pairs membership for devices with three or
// more ports from durable identities. Pair (two-port) devices instead retain
// their persisted policies, including cross-catalog peers, since a pairwise
// wire has exactly one peer and needs no membership list. Each launch
// receives only its own private key and the other public identities.
func (d *VirtualDevice) HydrateLocalPeers() error {
	if len(d.Descriptor.Ports) < 3 {
		return nil
	}
	invalid := func(cause error) error {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "local device membership is invalid", Fields: []diagnostic.Field{{Label: "device ID", Value: d.ID}}, Cause: cause}
	}
	if d.ID == "" || len(d.Ports) != len(d.Descriptor.Ports) {
		return invalid(nil)
	}
	names, bindings := make(map[string]bool), make(map[string]bool)
	for _, p := range d.Ports {
		c := p.Policy
		_, declared := d.Descriptor.Ports[p.Name]
		if p.Name == "" || !declared || names[p.Name] || p.BindingID == "" || bindings[p.BindingID] ||
			c.Port != p.Name || c.BindingID != p.BindingID || c.PeerID != "" || len(c.PeerCertificate) != 0 || c.Network != "" || c.Address != "" || c.Server || p.Offer != "" {
			return invalid(nil)
		}
		names[p.Name], bindings[p.BindingID] = true, true
	}
	for i := range d.Ports {
		p := &d.Ports[i]
		p.Peers, p.PeerIDs = nil, nil
		for _, other := range d.Ports {
			if other.Name == p.Name {
				continue
			}
			c := p.Policy
			c.PeerID, c.PeerCertificate = other.BindingID, other.Policy.Certificate
			first, second := c.BindingID, c.PeerID
			c.Server = first < second
			if !c.Server {
				first, second = second, first
			}
			// The unordered pair has one short, stable Linux abstract socket. Its
			// listener role is unrelated to the model's client/server port roles.
			digest := sha256.Sum256([]byte(d.ID + "\x00" + first + "\x00" + second))
			c.Network, c.Address = "unix", fmt.Sprintf("@vmctl-device-%x", digest)
			p.Peers = append(p.Peers, transport.PeerConfig{Port: other.Name, Transport: c})
			p.PeerIDs = append(p.PeerIDs, other.BindingID)
		}
		slices.SortFunc(p.Peers, func(a, b transport.PeerConfig) int { return strings.Compare(a.Port, b.Port) })
		slices.Sort(p.PeerIDs)
		if err := (transport.Configuration{Port: p.Name, Peers: p.Peers}).Validate(); err != nil {
			return invalid(err)
		}
	}
	return nil
}
