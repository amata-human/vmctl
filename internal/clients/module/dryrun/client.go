// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic kernel-module implementation.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	toolmodule "github.com/NVIDIA/vmctl/internal/clients/module"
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
	mu        sync.Mutex
	available bool
	actions   []toolmodule.Action
	loaded    map[string]bool
	faults    []Fault
	calls     int
}

var _ toolmodule.Client = (*Client)(nil)

func New() *Client                         { return &Client{available: true, loaded: make(map[string]bool)} }
func (c *Client) Available() (bool, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.available, nil }
func (c *Client) SetAvailable(value bool)  { c.mu.Lock(); defer c.mu.Unlock(); c.available = value }
func (c *Client) Actions() []toolmodule.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]toolmodule.Action(nil), c.actions...)
}
func (c *Client) Loaded() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]bool, len(c.loaded))
	for name, value := range c.loaded {
		result[name] = value
	}
	return result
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
		fault.Err = errors.New("injected module failure")
	}
	c.faults = append(c.faults, fault)
}
func (c *Client) Load(ctx context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c.calls++
	sequence := len(c.actions) + 1
	c.actions = append(c.actions, toolmodule.Action{Sequence: sequence, Operation: toolmodule.OperationLoad, Module: name, At: time.Date(2000, 1, 1, 0, 0, sequence, 0, time.UTC)})
	fault := c.fault()
	return action.Do(ctx, "load kernel module", func() error {
		if fault.found && fault.value.Point == BeforeEffect {
			return fault.value.Err
		}
		c.loaded[name] = true
		if fault.found && fault.value.Point == AfterEffect {
			return fault.value.Err
		}
		return nil
	})
}

type selectedFault struct {
	value Fault
	found bool
}

func (c *Client) fault() selectedFault {
	for _, fault := range c.faults {
		if fault.Occurrence == c.calls {
			return selectedFault{fault, true}
		}
	}
	return selectedFault{}
}
