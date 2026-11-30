// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package dryrun provides a deterministic, stateful SSH implementation for
// application and CLI integration tests. It never opens an SSH connection.
package dryrun

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
)

type EffectPoint string

const (
	BeforeEffect EffectPoint = "before"
	AfterEffect  EffectPoint = "after"
)

type Fault struct {
	Operation  toolssh.Operation
	Occurrence int
	Point      EffectPoint
	Err        error
}

type Outcome struct {
	Operation  toolssh.Operation
	Occurrence int
	Result     toolssh.Result
}

type Session struct {
	Operation toolssh.Operation
	Request   toolssh.SessionRequest
	Result    toolssh.Result
}

type Client struct {
	mu       sync.Mutex
	now      time.Time
	actions  []toolssh.Action
	sessions []Session
	faults   []Fault
	outcomes []Outcome
	calls    map[toolssh.Operation]int
}

var _ toolssh.Client = (*Client)(nil)

func New() *Client {
	return &Client{now: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), calls: make(map[toolssh.Operation]int)}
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
		fault.Err = errors.New("injected SSH failure")
	}
	c.faults = append(c.faults, fault)
}

func (c *Client) AddOutcome(outcome Outcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if outcome.Occurrence < 1 {
		outcome.Occurrence = 1
	}
	c.outcomes = append(c.outcomes, outcome)
}

func (c *Client) Actions() []toolssh.Action {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make([]toolssh.Action, len(c.actions))
	for index, action := range c.actions {
		result[index] = cloneAction(action)
	}
	return result
}

func (c *Client) Sessions() []Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make([]Session, len(c.sessions))
	for index, session := range c.sessions {
		result[index] = session
		result[index].Request = cloneRequest(session.Request)
	}
	return result
}

func (c *Client) Open(ctx context.Context, request toolssh.SessionRequest) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	result, fault, err := c.begin(ctx, toolssh.OperationOpen, request)
	if err != nil {
		return err
	}
	return action.Do(ctx, "open guest SSH session", func() error {
		if err := fault.at(BeforeEffect); err != nil {
			return err
		}
		c.sessions = append(c.sessions, Session{Operation: toolssh.OperationOpen, Request: cloneRequest(request), Result: result})
		if err := fault.at(AfterEffect); err != nil {
			return err
		}
		if result.ExitCode != 0 {
			return &toolssh.ExitError{Code: result.ExitCode, Cause: fmt.Errorf("remote command exited with status %d", result.ExitCode)}
		}
		return nil
	})
}

func (c *Client) Run(ctx context.Context, request toolssh.SessionRequest) (toolssh.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	result, fault, err := c.begin(ctx, toolssh.OperationRun, request)
	if err != nil {
		return toolssh.Result{}, err
	}
	return action.DoValue(ctx, "run guest SSH command", func() (toolssh.Result, error) {
		if err := fault.at(BeforeEffect); err != nil {
			return toolssh.Result{}, err
		}
		c.sessions = append(c.sessions, Session{Operation: toolssh.OperationRun, Request: cloneRequest(request), Result: result})
		if err := fault.at(AfterEffect); err != nil {
			return toolssh.Result{}, err
		}
		return result, nil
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

func (c *Client) begin(ctx context.Context, operation toolssh.Operation, request toolssh.SessionRequest) (toolssh.Result, selectedFault, error) {
	if err := ctx.Err(); err != nil {
		return toolssh.Result{}, selectedFault{}, err
	}
	c.calls[operation]++
	occurrence := c.calls[operation]
	sequence := len(c.actions) + 1
	c.actions = append(c.actions, toolssh.Action{
		Sequence: sequence, Operation: operation, Request: cloneRequest(request),
		At: c.now.Add(time.Duration(sequence) * time.Second),
	})
	var result toolssh.Result
	for _, outcome := range c.outcomes {
		if outcome.Operation == operation && outcome.Occurrence == occurrence {
			result = outcome.Result
			break
		}
	}
	for _, fault := range c.faults {
		if fault.Operation == operation && fault.Occurrence == occurrence {
			return result, selectedFault{fault: fault, found: true}, nil
		}
	}
	return result, selectedFault{}, nil
}

func cloneRequest(request toolssh.SessionRequest) toolssh.SessionRequest {
	request.Command = append([]string(nil), request.Command...)
	return request
}

func cloneAction(action toolssh.Action) toolssh.Action {
	action.Request = cloneRequest(action.Request)
	return action
}
