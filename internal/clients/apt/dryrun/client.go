// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic apt implementation.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/apt"
)

type EffectPoint string

const (
	BeforeEffect EffectPoint = "before"
	AfterEffect  EffectPoint = "after"
)

type Fault struct {
	Operation  apt.Operation
	Occurrence int
	Point      EffectPoint
	Err        error
}

type Client struct {
	mu        sync.Mutex
	available bool
	updated   bool
	installed map[string]bool
	actions   []apt.Action
	faults    []Fault
	calls     map[apt.Operation]int
}

var _ apt.Client = (*Client)(nil)

func New() *Client {
	return &Client{available: true, installed: make(map[string]bool), calls: make(map[apt.Operation]int)}
}

func (c *Client) Available() (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.available {
		return false, apt.ErrOperationNotSupported
	}
	return true, nil
}
func (c *Client) SetAvailable(value bool) { c.mu.Lock(); defer c.mu.Unlock(); c.available = value }
func (c *Client) Updated() bool           { c.mu.Lock(); defer c.mu.Unlock(); return c.updated }
func (c *Client) Installed() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]bool, len(c.installed))
	for name, present := range c.installed {
		result[name] = present
	}
	return result
}
func (c *Client) Actions() []apt.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := append([]apt.Action(nil), c.actions...)
	for index := range result {
		result[index].Packages = append([]string(nil), result[index].Packages...)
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
	fault.Err = sentinel(fault.Err)
	c.faults = append(c.faults, fault)
}

func sentinel(err error) error {
	var typed *apt.Error
	if errors.As(err, &typed) {
		err = typed.Sentinel
	}
	switch err {
	case apt.ErrContextCanceled,
		apt.ErrPackageStateRecoveryRequired,
		apt.ErrRepositoryConfiguration,
		apt.ErrDependencyResolution,
		apt.ErrOperationNotSupported,
		apt.ErrNetworkUnavailable,
		apt.ErrExternalToolFailure,
		apt.ErrResourceExhausted,
		apt.ErrLocalResource,
		apt.ErrRetry,
		apt.ErrPermissionDenied,
		apt.ErrInformational,
		apt.ErrFailure:
		return err
	default:
		return apt.ErrFailure
	}
}
func (c *Client) Update(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return &apt.Error{Operation: apt.OperationUpdate, Sentinel: apt.ErrContextCanceled, Cause: err}
	}
	fault := c.begin(apt.OperationUpdate, nil)
	return action.Do(ctx, "update host package metadata", func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		c.updated = true
		return fault.at(AfterEffect)
	})
}
func (c *Client) Install(ctx context.Context, packages []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return &apt.Error{Operation: apt.OperationInstall, Sentinel: apt.ErrContextCanceled, Cause: err}
	}
	fault := c.begin(apt.OperationInstall, packages)
	return action.Do(ctx, "install host dependencies", func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		for _, name := range packages {
			c.installed[name] = true
		}
		return fault.at(AfterEffect)
	})
}

type selectedFault struct {
	fault Fault
	found bool
}

func (f selectedFault) at(point EffectPoint) error {
	if f.found && f.fault.Point == point {
		return f.fault.Err
	}
	return nil
}
func (c *Client) begin(operation apt.Operation, packages []string) selectedFault {
	c.calls[operation]++
	sequence := len(c.actions) + 1
	c.actions = append(c.actions, apt.Action{Sequence: sequence, Operation: operation, Packages: append([]string(nil), packages...), At: time.Date(2000, 1, 1, 0, 0, sequence, 0, time.UTC)})
	for _, fault := range c.faults {
		if fault.Operation == operation && fault.Occurrence == c.calls[operation] {
			return selectedFault{fault: fault, found: true}
		}
	}
	return selectedFault{}
}
