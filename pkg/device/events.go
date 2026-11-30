// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

// Notifier requests execution of the owning device's event handler. Notify is
// nonblocking, safe from workers, and coalesces repeated requests. It does not
// run the handler, access guest memory or inject an interrupt on the caller's
// thread. Calls after device close are inert.
type Notifier interface{ Notify() }

// EventModel receives notifications on its owning frontend dispatch thread,
// with the same DMA capability as a BAR callback. Handlers must do bounded work
// and notify themselves when known work remains. A notification arriving while
// a handler runs schedules another invocation. Errors terminate event dispatch.
type EventModel interface{ HandleEvents() error }

// EventVFModel creates a VF with its own frontend notification capability.
// The notifier and memory both belong to that VF, never to the parent PF.
type EventVFModel interface {
	OpenVFEvents(index uint16, memory Memory, notifier Notifier) (Model, error)
}

// PeerSubscription receives coalesced hints to recheck peer state and queues.
// Each subscription is independent and starts with one notification, so state
// established before subscribing is not missed. Close unregisters it and closes
// Changes; it is safe to call more than once or concurrently with delivery.
type PeerSubscription interface {
	Changes() <-chan struct{}
	Close()
}

// ObservablePeers is supplied by the framework alongside Peers. Notifications
// cover arrivals, connection transitions, and restored capacity after SendFull.
// Notifications carry no messages; consumers still coordinate ownership of
// TryReceive. Native event-driven attachments subscribe automatically. Workers
// may use independent subscriptions when they own message consumption.
type ObservablePeers interface {
	Peers
	Subscribe() PeerSubscription
}
