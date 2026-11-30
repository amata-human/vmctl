// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides deterministic host executable observations.
package dryrun

import "github.com/NVIDIA/vmctl/internal/hostcheck"

type Client struct{ ChecksValue []hostcheck.Check }

var _ hostcheck.Client = (*Client)(nil)

func New(checks []hostcheck.Check) *Client {
	return &Client{ChecksValue: append([]hostcheck.Check(nil), checks...)}
}
func (c *Client) Inspect() ([]hostcheck.Check, error) {
	return append([]hostcheck.Check(nil), c.ChecksValue...), nil
}
