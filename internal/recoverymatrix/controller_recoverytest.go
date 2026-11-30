// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

// Package recoverymatrix provides recovery-test-only action discovery and
// injection primitives shared by deterministic and promoted test tiers.
package recoverymatrix

import (
	"context"
	"errors"
	"sync"

	"github.com/NVIDIA/vmctl/internal/action"
)

const MaximumDiscoveryDepth = 3

type Phase string

const (
	Before Phase = "before"
	After  Phase = "after"
)

var ErrInjected = errors.New("injected action failure")

type Injection struct {
	Occurrence int
	Phase      Phase
	Err        error
}

type Event struct {
	Occurrence  int
	Description string
	Phase       Phase
	Failed      bool
}

type Controller struct {
	mu         sync.Mutex
	injections []Injection
	next       int
	active     []Event
	events     []Event
	cancel     context.CancelFunc
}

func NewRecorder() *Controller { return &Controller{} }

func NewInjector(injection Injection) *Controller {
	return NewPathInjector([]Injection{injection})
}

// NewPathInjector reproduces a chain of parent failures before injecting a
// newly discovered recovery action. Each injection targets the occurrence in
// the trace produced by all preceding injections.
func NewPathInjector(injections []Injection) *Controller {
	normalized := append([]Injection(nil), injections...)
	for index := range normalized {
		if normalized[index].Err == nil {
			normalized[index].Err = ErrInjected
		}
	}
	return &Controller{injections: normalized}
}

func (c *Controller) bindCancellation(cancel context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancel = cancel
}

func (c *Controller) Before(_ context.Context, description string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	event := Event{Occurrence: c.next, Description: description, Phase: Before}
	c.events = append(c.events, event)
	if err := c.injectedError(event.Occurrence, Before); err != nil {
		return err
	}
	c.active = append(c.active, event)
	return nil
}

func (c *Controller) After(_ context.Context, description string, outcome action.Outcome) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	occurrence := c.popActive(description)
	c.events = append(c.events, Event{
		Occurrence: occurrence, Description: description, Phase: After, Failed: outcome.Failed,
	})
	return c.injectedError(occurrence, After)
}

func (c *Controller) Plan() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	plan := make([]string, 0, c.next)
	for _, event := range c.events {
		if event.Phase == Before {
			plan = append(plan, event.Description)
		}
	}
	return plan
}

func (c *Controller) Events() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Event(nil), c.events...)
}

func (c *Controller) popActive(description string) int {
	for index := len(c.active) - 1; index >= 0; index-- {
		if c.active[index].Description != description {
			continue
		}
		occurrence := c.active[index].Occurrence
		c.active = append(c.active[:index], c.active[index+1:]...)
		return occurrence
	}
	return 0
}

func (c *Controller) injectedError(occurrence int, phase Phase) error {
	for _, injection := range c.injections {
		if injection.Occurrence == occurrence && injection.Phase == phase {
			if c.cancel != nil {
				c.cancel()
				return context.Canceled
			}
			return injection.Err
		}
	}
	return nil
}
