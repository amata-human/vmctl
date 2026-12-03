// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package domain

import (
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// I2CBindings tracks target addresses claimed on one machine.
type I2CBindings map[device.I2CTarget]string

// Claim validates a target against board capabilities and reserves its address.
// Rejected claims leave the existing ownership map unchanged.
func (b I2CBindings) Claim(board, binding, pciAddress string, target device.I2CTarget) error {
	selectedBoard := board
	if selectedBoard == "" {
		selectedBoard = "default (no board profile)"
	}
	fields := []diagnostic.Field{
		{Label: "binding", Value: binding},
		{Label: "board", Value: selectedBoard},
		{Label: "bus", Value: fmt.Sprint(target.Bus)},
		{Label: "address", Value: fmt.Sprintf("%#x", target.Address)},
	}
	if board != BlueFieldBMCBoard {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "board cannot attach the requested I2C target", Fields: append(fields, diagnostic.Field{Label: "required board", Value: BlueFieldBMCBoard})}
	}
	if target.Bus > 15 {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "I2C target bus is unavailable", Fields: append(fields, diagnostic.Field{Label: "supported buses", Value: "0–15"})}
	}
	if pciAddress != "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "I2C attachment cannot have a PCI address", Fields: append(fields, diagnostic.Field{Label: "PCI address", Value: pciAddress}), Hint: "omit pci_address from the I2C attachment"}
	}
	if target.Address < 8 || target.Address > 0x77 {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "I2C target address is invalid", Fields: append(fields, diagnostic.Field{Label: "supported addresses", Value: "0x08–0x77"})}
	}
	owner := b[target]
	switch target {
	case device.I2CTarget{Bus: 7, Address: 0x50}, device.I2CTarget{Bus: 8, Address: 0x4d}:
		owner = "onboard device"
	}
	if owner != "" {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "I2C target address is already in use", Fields: append(fields, diagnostic.Field{Label: "conflicting owner", Value: owner})}
	}
	b[target] = binding
	return nil
}
