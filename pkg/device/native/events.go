// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"errors"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

var ErrEventsUnavailable = errors.New("frontend event notifications are unavailable")

// signal only schedules frontend work. Holding mu across it lets close revoke
// the C callback before QEMU frees its deferred callback and opaque pointer.
type eventNotifier struct {
	mu      sync.Mutex
	signal  func()
	pending bool
	closed  bool
}

func (n *eventNotifier) Notify() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.closed && !n.pending {
		n.pending = true
		n.signal()
	}
}

func (n *eventNotifier) take() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed || !n.pending {
		return false
	}
	n.pending = false
	return true
}

func (n *eventNotifier) clear() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pending = false
}

func (n *eventNotifier) close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed, n.pending = true, false
}

func (h *attachmentHost) Notifier() (device.Notifier, error) {
	if h.notifier == nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable,
			Summary: "native device cannot request frontend events", Cause: ErrEventsUnavailable,
			Hint: "use a frontend with device event support"}
	}
	return h.notifier, nil
}

// OnEvent declares event-driven execution and returns a notifier for workers
// and bounded continuations. The frontend runs handler on its dispatch thread,
// then delivers pending interrupts; it does not run a periodic interrupt timer.
// Peer changes request this handler automatically. A handler must not block or
// consume data owned by another worker. A returned error stops event dispatch.
func (s *Setup) OnEvent(handler func() error) (device.Notifier, error) {
	if err := s.mutable(); err != nil {
		return nil, err
	}
	if handler == nil || s.onEvent != nil {
		return nil, setupError("device setup accepts exactly one nonnil event handler")
	}
	notifier, err := s.Host().Notifier()
	if err != nil {
		return nil, err
	}
	s.layout.Events, s.onEvent = true, handler
	return notifier, nil
}

// ManualPeerEvents disables the automatic peer-change subscription for this
// attachment. Its owner must explicitly notify it after routing received work,
// restoring send capacity, or observing a connection change. Model callbacks
// remain on the frontend thread; this does not disable reset or continuations.
func (s *Setup) ManualPeerEvents() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.onEvent == nil {
		return setupError("manual peer events require an event handler")
	}
	s.manualPeerEvents = true
	return nil
}

// Opt-in only: other native models retain their automatic subscriptions.
func (i *deviceInstance) startPeerEvents(subscribe func() device.PeerSubscription) {
	if m, ok := i.Model.(*attachedModel); ok && m.manualPeerEvents {
		return
	}
	i.startEvents(subscribe())
}

func (m *attachedModel) HandleEvents() error {
	if m.closed || m.gated || m.onEvent == nil {
		return nil
	}
	return m.onEvent()
}

func (i *deviceInstance) startEvents(subscription device.PeerSubscription) {
	i.eventStop, i.eventDone = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(i.eventDone)
		defer subscription.Close()
		for {
			select {
			case <-i.eventStop:
				return
			case _, ok := <-subscription.Changes():
				if !ok {
					return
				}
				i.notifier.Notify()
			}
		}
	}()
}

func (i *deviceInstance) HandleEvents() error {
	if i.notifier == nil || !i.notifier.take() {
		return nil
	}
	model, ok := i.Model.(device.EventModel)
	if !ok {
		return setupError("event-driven device requires an event handler")
	}
	if err := model.HandleEvents(); err != nil {
		i.notifier.close()
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable,
			Summary: "native device event handler failed", Cause: err}
	}
	return nil
}

func (i *deviceInstance) Reset() {
	if i.notifier != nil {
		i.notifier.clear()
	}
	i.Model.Reset()
	// Reset discards the old hint, then requests reconciliation of current
	// state. Arrivals during reset coalesce with this fresh notification.
	if i.notifier != nil {
		i.notifier.Notify()
	}
}
