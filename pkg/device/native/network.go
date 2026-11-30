// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

// UseNetwork declares one optional managed Ethernet uplink. It creates no PCI
// function and changes no BAR geometry. Acquire it through VMD's
// device.NetworkProvider capability during OnAttach.
func (s *Setup) UseNetwork() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.Network {
		return setupError("device setup accepts exactly one network declaration")
	}
	s.layout.Network = true
	return nil
}
