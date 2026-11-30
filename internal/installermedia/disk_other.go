// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux

package installermedia

import "os"

// Non-Linux callers can package and test media; deployment uses Linux block I/O.
func openRawDisk(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR, 0)
}
