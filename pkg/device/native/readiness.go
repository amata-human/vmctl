// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

// OnReady defers PCI enumeration using Configuration Request Retry Status
// while asynchronous initialization finishes. The poll must be nonblocking.
func (s *Setup) OnReady(poll func() bool) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if poll == nil || s.ready != nil {
		return setupError("device readiness requires one nonnil handler")
	}
	s.ready = poll
	s.layout.DeferredReady = true
	return nil
}
func (m *attachedModel) Ready() bool {
	if m.closed {
		return false
	}
	if m.gated {
		return m.readyLatched
	}
	if m.readyLatched {
		return true
	}
	if m.ready != nil && !m.ready() {
		return false
	}
	if m.layout.SRIOV != nil {
		m.vfLimit = m.layout.SRIOV.TotalVFs
		if m.vfCapacity != nil {
			m.vfLimit = min(m.vfLimit, m.vfCapacity())
		}
	}
	m.readyLatched = true
	return true
}

// VFCapacity narrows the declared maximum at reset, before enumeration. It
// cannot increase the immutable BAR/resource reservation or modify live VFs.
func (s *Setup) VFCapacity(count func() uint16) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.SRIOV == nil || count == nil || s.vfCapacity != nil {
		return setupError("device VF capacity requires SR-IOV and one nonnil handler")
	}
	s.vfCapacity = count
	s.layout.SRIOV.Dynamic = true
	return nil
}
func (m *attachedModel) VFCapacity() uint16 {
	if !m.Ready() {
		return 0
	}
	return m.vfLimit
}
