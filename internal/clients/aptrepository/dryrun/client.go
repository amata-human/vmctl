// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic APT repository implementation.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/aptrepository"
)

type Fault struct {
	Operation aptrepository.Operation
	Err       error
}

type Client struct {
	mu           sync.Mutex
	actions      []aptrepository.Action
	configured   map[string]aptrepository.Repository
	faults       []Fault
	keyInstalled map[string]bool
}

var _ aptrepository.Client = (*Client)(nil)

func New() *Client {
	return &Client{configured: make(map[string]aptrepository.Repository), keyInstalled: make(map[string]bool)}
}

func (c *Client) Configure(ctx context.Context, repository aptrepository.Repository) error {
	if err := repository.Validate(); err != nil {
		return &aptrepository.Error{Operation: aptrepository.OperationInstallSource, Sentinel: aptrepository.ErrInvalidConfiguration, Cause: err}
	}
	if _, err := action.DoValue(ctx, "download "+repository.Name+" APT repository signing key", func() ([]byte, error) {
		return []byte("dry signing key"), c.record(repository, aptrepository.OperationDownloadKey)
	}); err != nil {
		return err
	}
	if err := action.Do(ctx, "install "+repository.Name+" APT repository signing key", func() error {
		if err := c.record(repository, aptrepository.OperationInstallKey); err != nil {
			return err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.keyInstalled[repository.Name] = true
		return nil
	}); err != nil {
		return err
	}
	for range repository.ObsoleteSourcePaths {
		if err := action.Do(ctx, "remove obsolete "+repository.Name+" APT repository source", func() error {
			return c.record(repository, aptrepository.OperationRemoveSource)
		}); err != nil {
			return err
		}
	}
	return action.Do(ctx, "install "+repository.Name+" APT repository source", func() error {
		if err := c.record(repository, aptrepository.OperationInstallSource); err != nil {
			return err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.configured[repository.Name] = repository
		return nil
	})
}

func (c *Client) AddFault(fault Fault) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fault.Err = sentinel(fault.Err)
	c.faults = append(c.faults, fault)
}

func (c *Client) Actions() []aptrepository.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]aptrepository.Action(nil), c.actions...)
}

func (c *Client) Configured() map[string]aptrepository.Repository {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]aptrepository.Repository, len(c.configured))
	for name, repository := range c.configured {
		result[name] = repository
	}
	return result
}

func (c *Client) record(repository aptrepository.Repository, operation aptrepository.Operation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	sequence := len(c.actions) + 1
	c.actions = append(c.actions, aptrepository.Action{
		Sequence: sequence, Operation: operation, Repository: repository.Name,
		At: time.Date(2000, 1, 1, 0, 0, sequence, 0, time.UTC),
	})
	for _, fault := range c.faults {
		if fault.Operation == operation {
			return fault.Err
		}
	}
	return nil
}

func sentinel(err error) error {
	var typed *aptrepository.Error
	if errors.As(err, &typed) {
		err = typed.Sentinel
	}
	switch err {
	case aptrepository.ErrInvalidConfiguration,
		aptrepository.ErrInvalidSigningKey,
		aptrepository.ErrContextCanceled,
		aptrepository.ErrNetworkUnavailable,
		aptrepository.ErrPermissionDenied,
		aptrepository.ErrResourceExhausted,
		aptrepository.ErrLocalResource,
		aptrepository.ErrFailure:
		return err
	default:
		return aptrepository.ErrFailure
	}
}
