// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// PeerConfig is private launch material, supplied by vmctl rather than models.
// Port names the remote attachment's function, not its unique identity.
type PeerConfig struct {
	Port      string `json:"port"`
	Transport Config `json:"transport"`
}

// Configuration describes one attachment's authorized membership. The stack
// pairing service supplies one member for pairs and N-1 members for local
// devices with three or more ports (one per other port).
type Configuration struct {
	Port  string       `json:"port"`
	Peers []PeerConfig `json:"peers"`
}

func (c Configuration) Validate() error {
	if strings.TrimSpace(c.Port) == "" {
		return invalidMembership("device attachment port is missing")
	}
	seen := make(map[string]bool)
	var binding string
	for _, peer := range c.Peers {
		p := peer.Transport
		if strings.TrimSpace(peer.Port) == "" || p.Port != c.Port || p.PeerID == p.BindingID {
			return invalidMembership("device peer membership is invalid")
		}
		if seen[p.PeerID] {
			return invalidMembership("device peer identity is repeated")
		}
		seen[p.PeerID] = true
		if binding != "" && binding != p.BindingID {
			return invalidMembership("device peer membership mixes local identities")
		}
		binding = p.BindingID
		if _, err := p.TLS(); err != nil {
			return err
		}
	}
	return nil
}

func invalidMembership(summary string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary}
}

type member struct {
	info device.PeerInfo
	link *Link
}

// Peers owns an independent authenticated connection and queues for each member.
type Peers struct {
	members []member
	byID    map[device.PeerID]*Link
	mu      sync.Mutex
	next    int
	changes notifications
}

var _ device.Peers = (*Peers)(nil)

func OpenPeers(config Configuration) (*Peers, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	p := &Peers{byID: make(map[device.PeerID]*Link)}
	configs := slices.Clone(config.Peers)
	slices.SortFunc(configs, func(a, b PeerConfig) int { return strings.Compare(a.Transport.PeerID, b.Transport.PeerID) })
	for _, config := range configs {
		link, err := open(config.Transport, &p.changes)
		if err != nil {
			return nil, errors.Join(err, p.Close())
		}
		id := device.PeerID(config.Transport.PeerID)
		p.members = append(p.members, member{info: device.PeerInfo{ID: id, Port: config.Port}, link: link})
		p.byID[id] = link
	}
	return p, nil
}

func (p *Peers) List() []device.PeerInfo { return p.AppendPeers(nil) }

// AppendPeers reads connection state on every call into caller-owned storage.
func (p *Peers) AppendPeers(dst []device.PeerInfo) []device.PeerInfo {
	dst = slices.Grow(dst, len(p.members))
	for _, member := range p.members {
		info := member.info
		info.Connected = member.link.Connected()
		dst = append(dst, info)
	}
	return dst
}

func (p *Peers) Subscribe() device.PeerSubscription { return p.changes.subscribe() }

func (p *Peers) TrySend(to device.PeerID, data []byte) device.SendResult {
	link, ok := p.byID[to]
	if !ok {
		return device.SendUnauthorized
	}
	return link.TrySend(data)
}

func (p *Peers) TryReceive() (device.Message, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for range p.members {
		member := p.members[p.next]
		p.next = (p.next + 1) % len(p.members)
		if data, ok := member.link.TryReceive(); ok {
			return device.Message{From: member.info.ID, Data: data}, true
		}
	}
	return device.Message{}, false
}

func (p *Peers) Close() error {
	var err error
	for _, member := range p.members {
		err = errors.Join(err, member.link.Close())
	}
	p.changes.close()
	return err
}

// SendConsume consumes data even for an unauthorized destination.
func (p *Peers) SendConsume(to device.PeerID, data []byte) device.SendResult {
	link := p.byID[to]
	if link == nil {
		device.ReleasePacketConsume(data)
		return device.SendUnauthorized
	}
	return link.SendConsume(data)
}
