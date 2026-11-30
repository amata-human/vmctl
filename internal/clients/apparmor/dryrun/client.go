// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic AppArmor implementation.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/apparmor"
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
	actions   []apparmor.Action
	loaded    map[string]bool
	faults    []Fault
	calls     int
}

var _ apparmor.Client = (*Client)(nil)

func New() *Client { return &Client{available: true, loaded: make(map[string]bool)} }
func (c *Client) Available() (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.available {
		return false, apparmor.ErrExecutableNotFound
	}
	return true, nil
}
func (c *Client) SetAvailable(value bool) { c.mu.Lock(); defer c.mu.Unlock(); c.available = value }
func (c *Client) Actions() []apparmor.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]apparmor.Action(nil), c.actions...)
}
func (c *Client) Loaded() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]bool, len(c.loaded))
	for path, value := range c.loaded {
		result[path] = value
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
	var typed *apparmor.Error
	if errors.As(err, &typed) {
		err = typed.Sentinel
	}
	switch err {
	case apparmor.ErrExecutableNotFound,
		apparmor.ErrInvalidInstallation,
		apparmor.ErrContextCanceled,
		apparmor.ErrResourceExhausted,
		apparmor.ErrLocalResource,
		apparmor.ErrRetry,
		apparmor.ErrPermissionDenied,
		apparmor.ErrOperationNotSupported,
		apparmor.ErrInformational,
		apparmor.ErrFailure:
		return err
	default:
		return apparmor.ErrFailure
	}
}

func (c *Client) Reload(ctx context.Context, profile string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return &apparmor.Error{Operation: apparmor.OperationReload, Sentinel: apparmor.ErrContextCanceled, Cause: err}
	}
	c.calls++
	sequence := len(c.actions) + 1
	c.actions = append(c.actions, apparmor.Action{Sequence: sequence, Operation: apparmor.OperationReload, Profile: profile, At: time.Date(2000, 1, 1, 0, 0, sequence, 0, time.UTC)})
	fault := c.fault()
	return action.Do(ctx, "reload AppArmor profile", func() error {
		if fault.found && fault.value.Point == BeforeEffect {
			return fault.value.Err
		}
		c.loaded[profile] = true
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
			return selectedFault{value: fault, found: true}
		}
	}
	return selectedFault{}
}
