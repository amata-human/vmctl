// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic, stateful Packer implementation for
// application and CLI integration tests. It never starts an image build.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/packer"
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
	now       time.Time
	artifact  packer.Artifact
	actions   []packer.Action
	artifacts map[string]packer.Artifact
	faults    []Fault
	calls     int
	recipes   map[string]packer.Recipe
}

var _ packer.Client = (*Client)(nil)

func New(artifact packer.Artifact) *Client {
	return &Client{
		now: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), artifact: artifact,
		artifacts: make(map[string]packer.Artifact),
		recipes:   make(map[string]packer.Recipe),
	}
}

func (c *Client) SetRecipe(directory string, recipe packer.Recipe) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recipes[directory] = recipe
}

func (c *Client) Inspect(ctx context.Context, request packer.InspectRequest) (packer.Recipe, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return packer.Recipe{}, err
	}
	return c.recipes[request.Directory], nil
}

func (c *Client) SetArtifact(artifact packer.Artifact) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.artifact = artifact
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
		fault.Err = errors.New("injected Packer failure")
	}
	c.faults = append(c.faults, fault)
}

func (c *Client) Actions() []packer.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make([]packer.Action, len(c.actions))
	for index, action := range c.actions {
		result[index] = cloneAction(action)
	}
	return result
}

func (c *Client) Artifacts() map[string]packer.Artifact {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]packer.Artifact, len(c.artifacts))
	for directory, artifact := range c.artifacts {
		result[directory] = artifact
	}
	return result
}

func (c *Client) Build(ctx context.Context, request packer.BuildRequest) (packer.Artifact, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return packer.Artifact{}, err
	}
	c.calls++
	sequence := len(c.actions) + 1
	c.actions = append(c.actions, packer.Action{
		Sequence: sequence, Operation: packer.OperationBuild,
		Request: cloneRequest(request), At: c.now.Add(time.Duration(sequence) * time.Second),
	})
	fault := c.selectedFault()
	if err := action.Do(ctx, "initialize Packer build", func() error { return nil }); err != nil {
		return packer.Artifact{}, err
	}
	return action.DoValue(ctx, "build VM image with Packer", func() (packer.Artifact, error) {
		if err := fault.at(BeforeEffect); err != nil {
			return packer.Artifact{}, err
		}
		artifact := c.artifact
		c.artifacts[request.Directory] = artifact
		if err := fault.at(AfterEffect); err != nil {
			return packer.Artifact{}, err
		}
		return artifact, nil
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

func (c *Client) selectedFault() selectedFault {
	for _, fault := range c.faults {
		if fault.Occurrence == c.calls {
			return selectedFault{fault: fault, found: true}
		}
	}
	return selectedFault{}
}

func cloneRequest(request packer.BuildRequest) packer.BuildRequest {
	request.Variables = cloneMap(request.Variables)
	return request
}

func cloneAction(action packer.Action) packer.Action {
	action.Request = cloneRequest(action.Request)
	return action
}

func cloneMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
