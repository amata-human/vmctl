// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package main

import "C"

import (
	"log"
	"os"

	"github.com/NVIDIA/vmctl/pkg/device/native"
)

func init() {
	if err := native.RegisterSetup("usb-fixture", []string{"usb"}, func(s *native.Setup) error {
		if err := s.USBEndpoint(); err != nil {
			return err
		}
		return s.Attach()
	}); err != nil {
		log.Fatal(err)
	}
}

func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
