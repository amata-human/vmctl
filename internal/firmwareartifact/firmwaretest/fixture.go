// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package firmwaretest

import "github.com/NVIDIA/vmctl/internal/firmwareartifact"

func Bundle(arch string) (firmwareartifact.Bundle, error) {
	data := []byte("boot firmware fixture " + arch)
	machine := "q35"
	if arch == "arm64" {
		machine = "virt"
	}
	m := firmwareartifact.Metadata{Schema: firmwareartifact.Schema, Name: "uefi", Version: "1.0.0", Platform: firmwareartifact.Platform{OS: "unknown", Architecture: arch}, GuestMachines: []string{machine}, Firmware: firmwareartifact.Firmware{Digest: firmwareartifact.Digest(data), Size: int64(len(data))}}
	config, err := firmwareartifact.Encode(m)
	if err != nil {
		return firmwareartifact.Bundle{}, err
	}
	return firmwareartifact.Bundle{Metadata: m, Config: config, Firmware: data}, nil
}
