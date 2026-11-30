// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"sync"

	"github.com/NVIDIA/vmctl/pkg/device"
)

// notifications serializes registration, publication and close. Channels are
// hints rather than queues of events, so producers never block on subscribers.
type notifications struct {
	mu     sync.Mutex
	subs   map[*subscription]struct{}
	closed bool
}

type subscription struct {
	owner   *notifications
	changes chan struct{}
}

func (n *notifications) subscribe() device.PeerSubscription {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := &subscription{owner: n, changes: make(chan struct{}, 1)}
	if n.closed {
		close(s.changes)
		return s
	}
	if n.subs == nil {
		n.subs = make(map[*subscription]struct{})
	}
	n.subs[s] = struct{}{}
	s.changes <- struct{}{}
	return s
}

func (n *notifications) notify() {
	// A directly constructed link may have no peer notification owner.
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for s := range n.subs {
		select {
		case s.changes <- struct{}{}:
		default:
		}
	}
}

func (n *notifications) close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	for s := range n.subs {
		close(s.changes)
		delete(n.subs, s)
	}
}

func (s *subscription) Changes() <-chan struct{} { return s.changes }
func (s *subscription) Close() {
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	if _, exists := s.owner.subs[s]; exists {
		delete(s.owner.subs, s)
		close(s.changes)
	}
}
