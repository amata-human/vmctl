// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"os"

	"golang.org/x/sys/unix"
)

func openRawDisk(path string) (*os.File, error) {
	// Bypass the guest page cache for both flashing and checksum readback.
	// Sync still makes the completed write durable before verification.
	return os.OpenFile(path, os.O_RDWR|unix.O_DIRECT, 0) // #nosec G304 -- The installer selects and validates the destination block device before opening it for direct I/O.
}
