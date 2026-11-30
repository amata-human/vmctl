// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !amd64 && !arm64

package host

const (
	hostSetupArchitecture = ""
	hostSetupSupported    = false
)
