// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

// StackTeardown is the durable scope of one teardown. IDs, rather than names,
// prevent recovery from deleting replacements. Machines and networks retain
// their selected destruction order. Retained volumes are deliberately omitted.
type StackTeardown struct {
	Stack           string   `json:"stack"`
	Source          string   `json:"source,omitempty"`
	RegisteredStack string   `json:"registered_stack,omitempty"`
	Force           bool     `json:"force"`
	Machines        []string `json:"machines"`
	Networks        []string `json:"networks"`
	Volumes         []string `json:"volumes"`
	Devices         []string `json:"devices"`
	// NetworkCleanups retain runtime locators across catalog-first network removal.
	NetworkCleanups []Network `json:"network_cleanups,omitempty"`
}
