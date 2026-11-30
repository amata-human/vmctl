// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic, stateful WireGuard implementation
// for pair-service and CLI integration tests. It never changes host links.
package dryrun

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/clients/wireguard"
)

type EffectPoint string

const (
	BeforeEffect EffectPoint = "before"
	AfterEffect  EffectPoint = "after"
)

type Fault struct {
	Operation  wireguard.Operation
	Occurrence int
	Point      EffectPoint
	Err        error
}

type Runtime struct {
	Request     wireguard.ConfigureRequest
	Observation wireguard.Observation
}

type Client struct {
	mu       sync.Mutex
	now      time.Time
	actions  []wireguard.Action
	runtimes map[string]Runtime
	faults   []Fault
	calls    map[wireguard.Operation]int
}

var _ wireguard.Client = (*Client)(nil)

func New() *Client {
	return &Client{
		now: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), runtimes: make(map[string]Runtime), calls: make(map[wireguard.Operation]int),
	}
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
		fault.Err = errors.New("injected WireGuard failure")
	}
	c.faults = append(c.faults, fault)
}

func (c *Client) SetObservation(pairID string, observation wireguard.Observation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	runtime := c.runtimes[pairID]
	runtime.Observation = observation
	c.runtimes[pairID] = runtime
}

func (c *Client) Actions() []wireguard.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]wireguard.Action(nil), c.actions...)
}

func (c *Client) Runtimes() map[string]Runtime {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make(map[string]Runtime, len(c.runtimes))
	for id, runtime := range c.runtimes {
		runtime.Request.Segments = append([]wireguard.Segment(nil), runtime.Request.Segments...)
		result[id] = runtime
	}
	return result
}

func (c *Client) Configure(ctx context.Context, request wireguard.ConfigureRequest) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(wireguard.OperationConfigure, request.PairID)
	return action.Do(ctx, "configure WireGuard runtime", func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		request.Segments = append([]wireguard.Segment(nil), request.Segments...)
		c.runtimes[request.PairID] = Runtime{Request: request, Observation: wireguard.Observation{Runtime: wireguard.RuntimeReady}}
		return fault.at(AfterEffect)
	})
}

func (c *Client) Observe(ctx context.Context, request wireguard.ObserveRequest) (wireguard.Observation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return wireguard.Observation{}, err
	}
	fault := c.begin(wireguard.OperationObserve, request.PairID)
	if err := fault.at(BeforeEffect); err != nil {
		return wireguard.Observation{}, err
	}
	runtime, ok := c.runtimes[request.PairID]
	if !ok {
		return wireguard.Observation{Runtime: wireguard.RuntimePartial, Detail: "wireguard-absent"}, fault.at(AfterEffect)
	}
	return runtime.Observation, fault.at(AfterEffect)
}

func (c *Client) Remove(ctx context.Context, request wireguard.RemoveRequest) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	fault := c.begin(wireguard.OperationRemove, request.PairID)
	return action.Do(ctx, "remove WireGuard runtime", func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		delete(c.runtimes, request.PairID)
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

func (c *Client) begin(operation wireguard.Operation, pairID string) selectedFault {
	c.calls[operation]++
	c.actions = append(c.actions, wireguard.Action{Sequence: len(c.actions) + 1, Operation: operation, PairID: pairID, At: c.now})
	for _, fault := range c.faults {
		if fault.Operation == operation && fault.Occurrence == c.calls[operation] {
			return selectedFault{fault: fault, found: true}
		}
	}
	return selectedFault{}
}
