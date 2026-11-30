// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const (
	maximumBMCConnections         = 64
	maximumBMCConnectionsPerGuest = 4
	bmcHeaderTimeout              = 5 * time.Second
)

// Both guest-facing services share this admission budget. Reserve before
// starting a goroutine, and never queue waiting guests inside the daemon.
// The kernel-provided CID prevents a guest from selecting another identity.
type bmcConnectionLimits struct {
	mu          sync.Mutex
	total       int
	guests      map[uint32]int
	lastWarning time.Time
	suppressed  uint64
}

func (l *bmcConnectionLimits) acquire(cid uint32) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= maximumBMCConnections || l.guests[cid] >= maximumBMCConnectionsPerGuest {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC connection limit reached", Fields: []diagnostic.Field{{Label: "guest CID", Value: fmt.Sprint(cid)}, {Label: "active connections", Value: fmt.Sprint(l.total)}, {Label: "guest connections", Value: fmt.Sprint(l.guests[cid])}, {Label: "maximum connections", Value: fmt.Sprint(maximumBMCConnections)}, {Label: "maximum guest connections", Value: fmt.Sprint(maximumBMCConnectionsPerGuest)}}}
	}
	if l.guests == nil {
		l.guests = make(map[uint32]int)
	}
	l.total++
	l.guests[cid]++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.total--
		l.guests[cid]--
		if l.guests[cid] == 0 {
			delete(l.guests, cid)
		}
	}, nil
}

func bmcHeaderDeadline(requestTimeout time.Duration) time.Time {
	return time.Now().Add(min(requestTimeout, bmcHeaderTimeout))
}

// Overload is handled at the wire boundary by closing the connection and
// warning. Aggregate repeated rejections so a guest cannot fill host logs.
func (l *bmcConnectionLimits) warnRejection(err error) {
	l.mu.Lock()
	now := time.Now()
	if !l.lastWarning.IsZero() && now.Sub(l.lastWarning) < 5*time.Second {
		l.suppressed++
		l.mu.Unlock()
		return
	}
	suppressed := l.suppressed
	l.suppressed = 0
	l.lastWarning = now
	l.mu.Unlock()
	log.Printf("vm daemon: warning: rejecting BMC connection (%d additional rejections suppressed): %v", suppressed, err)
}
