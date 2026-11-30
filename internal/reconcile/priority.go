// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const defaultForegroundQuietPeriod = 25 * time.Millisecond

var errBackgroundPreempted = errors.New("background work preempted by a foreground request")

// BackgroundPriority gives newly arrived user commands priority over daemon
// maintenance. Foreground notifications cancel active background work for the
// same state directory and leave a short quiet period before it may resume.
// The quiet period gives the command a chance to acquire its machine claim;
// long-lived console and shell commands do not suppress maintenance forever.
type BackgroundPriority struct {
	QuietPeriod time.Duration
	Now         func() time.Time

	mu           sync.Mutex
	nextID       uint64
	blockedUntil map[string]time.Time
	active       map[string]map[uint64]context.CancelCauseFunc
}

func NewBackgroundPriority(quietPeriod time.Duration) *BackgroundPriority {
	return &BackgroundPriority{QuietPeriod: quietPeriod}
}

// NotifyForeground preempts background work for directory without blocking
// the calling command.
func (p *BackgroundPriority) NotifyForeground(directory string) {
	if p == nil {
		return
	}
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	quietPeriod := p.QuietPeriod
	if quietPeriod <= 0 {
		quietPeriod = defaultForegroundQuietPeriod
	}

	p.mu.Lock()
	p.initializeLocked()
	until := now().Add(quietPeriod)
	if p.blockedUntil[directory].Before(until) {
		p.blockedUntil[directory] = until
	}
	cancellations := make([]context.CancelCauseFunc, 0, len(p.active[directory]))
	for _, cancel := range p.active[directory] {
		cancellations = append(cancellations, cancel)
	}
	p.mu.Unlock()
	for _, cancel := range cancellations {
		cancel(errBackgroundPreempted)
	}
}

// BeginBackground starts one preemptible maintenance operation. When ok is
// false, delay reports how long the caller should wait before trying again.
func (p *BackgroundPriority) BeginBackground(parent context.Context, directory string) (ctx context.Context, done func(), delay time.Duration, ok bool) {
	if p == nil {
		return parent, func() {}, 0, true
	}
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return parent, func() {}, 0, true
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}

	p.mu.Lock()
	p.initializeLocked()
	if remaining := p.blockedUntil[directory].Sub(now()); remaining > 0 {
		p.mu.Unlock()
		return nil, nil, remaining, false
	}
	delete(p.blockedUntil, directory)
	p.nextID++
	id := p.nextID
	backgroundCtx, cancel := context.WithCancelCause(parent)
	if p.active[directory] == nil {
		p.active[directory] = make(map[uint64]context.CancelCauseFunc)
	}
	p.active[directory][id] = cancel
	p.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			p.mu.Lock()
			delete(p.active[directory], id)
			if len(p.active[directory]) == 0 {
				delete(p.active, directory)
			}
			p.mu.Unlock()
			cancel(nil)
		})
	}
	return backgroundCtx, release, 0, true
}

func (p *BackgroundPriority) initializeLocked() {
	if p.blockedUntil == nil {
		p.blockedUntil = make(map[string]time.Time)
	}
	if p.active == nil {
		p.active = make(map[string]map[uint64]context.CancelCauseFunc)
	}
}

func backgroundWasPreempted(ctx context.Context) bool {
	return ctx != nil && errors.Is(context.Cause(ctx), errBackgroundPreempted)
}
