// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic udev implementation.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/udev"
)

type EffectPoint string

const (
	BeforeEffect EffectPoint = "before"
	AfterEffect  EffectPoint = "after"
)

type Fault struct {
	Occurrence int
	Point      EffectPoint
	Err        error
}
type Client struct {
	mu      sync.Mutex
	reloads int
	settles int
	actions []udev.Action
	faults  []Fault
}

var _ udev.Client = (*Client)(nil)

func New() *Client             { return &Client{} }
func (c *Client) Reloads() int { c.mu.Lock(); defer c.mu.Unlock(); return c.reloads }
func (c *Client) Settles() int { c.mu.Lock(); defer c.mu.Unlock(); return c.settles }
func (c *Client) Actions() []udev.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]udev.Action(nil), c.actions...)
}
func (c *Client) AddFault(fault Fault) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if fault.Occurrence < 1 {
		fault.Occurrence = 1
	}
	if fault.Point == "" {
		fault.Point = BeforeEffect
	}
	if fault.Err == nil {
		fault.Err = errors.New("injected udev failure")
	}
	c.faults = append(c.faults, fault)
}
func (c *Client) ReloadRules(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	occurrence := len(c.actions) + 1
	c.actions = append(c.actions, udev.Action{Sequence: occurrence, Operation: udev.OperationReloadRules, At: time.Date(2000, 1, 1, 0, 0, occurrence, 0, time.UTC)})
	fault := c.fault(occurrence)
	return action.Do(ctx, "reload udev rules", func() error {
		if fault.found && fault.value.Point == BeforeEffect {
			return fault.value.Err
		}
		c.reloads++
		if fault.found && fault.value.Point == AfterEffect {
			return fault.value.Err
		}
		return nil
	})
}

func (c *Client) Settle(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	occurrence := len(c.actions) + 1
	c.actions = append(c.actions, udev.Action{Sequence: occurrence, Operation: udev.OperationSettle, At: time.Date(2000, 1, 1, 0, 0, occurrence, 0, time.UTC)})
	fault := c.fault(occurrence)
	if fault.found && fault.value.Point == BeforeEffect {
		return fault.value.Err
	}
	c.settles++
	if fault.found && fault.value.Point == AfterEffect {
		return fault.value.Err
	}
	return nil
}

type selectedFault struct {
	value Fault
	found bool
}

func (c *Client) fault(occurrence int) selectedFault {
	for _, fault := range c.faults {
		if fault.Occurrence == occurrence {
			return selectedFault{fault, true}
		}
	}
	return selectedFault{}
}
