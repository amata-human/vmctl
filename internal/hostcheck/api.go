// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package hostcheck owns discovery of the external executables required by VM.
package hostcheck

type Client interface {
	Inspect() ([]Check, error)
}

type Check struct {
	Name       string
	Executable string
	// Candidates, when set, are absolute paths checked in order instead of
	// looking Executable up on PATH; the first executable one satisfies the check.
	Candidates []string
	Required   bool
	Available  bool
	Path       string
}
