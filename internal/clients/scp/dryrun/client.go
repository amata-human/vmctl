// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic SCP implementation for application
// and CLI integration tests. It never starts a file-transfer process.
package dryrun

import (
	"context"
	"sync"

	"github.com/NVIDIA/vmctl/internal/action"
	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
)

type Client struct {
	mu       sync.Mutex
	requests []toolscp.Request
	err      error
}

var _ toolscp.Client = (*Client)(nil)

func New() *Client { return &Client{} }

func (c *Client) SetError(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *Client) Requests() []toolscp.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]toolscp.Request(nil), c.requests...)
}

func (c *Client) Copy(ctx context.Context, request toolscp.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return action.Do(ctx, toolscp.CopyAction, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.requests = append(c.requests, request)
		return c.err
	})
}
