// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

// ProcessIdentity distinguishes one allocation of a PID on one host boot.
// It is durable evidence used to reject recycled PIDs during reconciliation.
type ProcessIdentity struct {
	PID        int
	StartTime  uint64
	HostBootID string
}

func (i ProcessIdentity) Complete() bool {
	return i.PID > 0 && i.StartTime > 0 && i.HostBootID != ""
}

// RuntimeSnapshot identifies one observed runtime for conditional recovery writes.
// It carries domain identity rather than a database or provider handle.
type RuntimeSnapshot struct {
	Generation       string
	Phase            RuntimePhase
	PIDFile          string
	PID              int
	ProcessStartTime uint64
	HostBootID       string
}
