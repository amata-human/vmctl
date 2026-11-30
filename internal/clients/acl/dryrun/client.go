// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic ACL implementation.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/acl"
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
type Grant struct {
	UserID int
	Paths  []string
}
type Client struct {
	mu      sync.Mutex
	actions []acl.Action
	grants  []Grant
	faults  []Fault
	calls   int
}

var _ acl.Client = (*Client)(nil)

func New() *Client { return &Client{} }
func (c *Client) Actions() []acl.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := append([]acl.Action(nil), c.actions...)
	for i := range result {
		result[i].Paths = append([]string(nil), result[i].Paths...)
	}
	return result
}
func (c *Client) Grants() []Grant {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make([]Grant, len(c.grants))
	for i, value := range c.grants {
		result[i] = value
		result[i].Paths = append([]string(nil), value.Paths...)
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
	var typed *acl.Error
	if errors.As(err, &typed) {
		err = typed.Sentinel
	}
	switch err {
	case acl.ErrContextCanceled,
		acl.ErrExecutableNotFound,
		acl.ErrInvalidInstallation,
		acl.ErrResourceExhausted,
		acl.ErrFailure,
		acl.ErrPermissionDenied,
		acl.ErrOperationNotSupported,
		acl.ErrVerificationFailed,
		acl.ErrInformational,
		acl.ErrLocalResource,
		acl.ErrRetry:
		return err
	default:
		return acl.ErrFailure
	}
}
func (c *Client) GrantReadWrite(ctx context.Context, userID int, paths []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return &acl.Error{Operation: acl.OperationGrantReadWrite, Sentinel: acl.ErrContextCanceled, Cause: err}
	}
	c.calls++
	sequence := len(c.actions) + 1
	copied := append([]string(nil), paths...)
	c.actions = append(c.actions, acl.Action{Sequence: sequence, Operation: acl.OperationGrantReadWrite, UserID: userID, Paths: copied, At: time.Date(2000, 1, 1, 0, 0, sequence, 0, time.UTC)})
	fault := c.fault()
	return action.Do(ctx, "grant VM device access", func() error {
		if fault.found && fault.value.Point == BeforeEffect {
			return fault.value.Err
		}
		c.grants = append(c.grants, Grant{UserID: userID, Paths: copied})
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
