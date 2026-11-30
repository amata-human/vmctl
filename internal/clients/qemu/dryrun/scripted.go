// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"context"
	"fmt"
	"sync"

	"github.com/NVIDIA/vmctl/internal/clients/qemu"
)

// StopResponse controls one ordered Stop call. The next function invokes the
// ordinary stateful dry-run behavior when the scripted response needs to apply
// the normal effect before returning a different result.
type StopResponse func(context.Context, qemu.Target, func(context.Context, qemu.Target) error) error

// StopReturns creates a canned Stop response without applying the ordinary
// dry-run effect.
func StopReturns(err error) StopResponse {
	return func(context.Context, qemu.Target, func(context.Context, qemu.Target) error) error {
		return err
	}
}

// RuntimeStateResponse controls one ordered RuntimeState call. The next
// function invokes the ordinary stateful dry-run observation.
type RuntimeStateResponse func(context.Context, qemu.Target, func(context.Context, qemu.Target) (qemu.RuntimeState, error)) (qemu.RuntimeState, error)

// RuntimeStateReturns creates a canned RuntimeState response.
func RuntimeStateReturns(state qemu.RuntimeState, err error) RuntimeStateResponse {
	return func(context.Context, qemu.Target, func(context.Context, qemu.Target) (qemu.RuntimeState, error)) (qemu.RuntimeState, error) {
		return state, err
	}
}

// ResponseScript contains per-method response queues. Calls consume responses
// in declaration order. A method delegates to the ordinary dry client after
// its queue is exhausted.
type ResponseScript struct {
	Stop         []StopResponse
	RuntimeState []RuntimeStateResponse
}

// ScriptedClient decorates the stateful dry client with ordered method
// responses. It is intended for recovery tests that need to reproduce exact
// timing and observation sequences without changing the production QEMU API.
type ScriptedClient struct {
	*Client

	responsesMu           sync.Mutex
	stopResponses         []StopResponse
	runtimeStateResponses []RuntimeStateResponse
}

var _ qemu.Client = (*ScriptedClient)(nil)
var _ qemu.RuntimeStateObserver = (*ScriptedClient)(nil)

func NewScripted(client *Client, script ResponseScript) *ScriptedClient {
	if client == nil {
		client = New("")
	}
	result := &ScriptedClient{Client: client}
	result.AddResponses(script)
	return result
}

// AddResponses appends responses after any responses that have not yet been
// consumed.
func (c *ScriptedClient) AddResponses(script ResponseScript) {
	c.responsesMu.Lock()
	defer c.responsesMu.Unlock()
	c.stopResponses = append(c.stopResponses, script.Stop...)
	c.runtimeStateResponses = append(c.runtimeStateResponses, script.RuntimeState...)
}

func (c *ScriptedClient) Stop(ctx context.Context, target qemu.Target) error {
	response, ok := popResponse(&c.responsesMu, &c.stopResponses)
	if !ok {
		return c.Client.Stop(ctx, target)
	}
	if response == nil {
		return fmt.Errorf("scripted QEMU Stop response is nil")
	}
	return response(ctx, target, c.Client.Stop)
}

func (c *ScriptedClient) RuntimeState(ctx context.Context, target qemu.Target) (qemu.RuntimeState, error) {
	response, ok := popResponse(&c.responsesMu, &c.runtimeStateResponses)
	if !ok {
		return c.Client.RuntimeState(ctx, target)
	}
	if response == nil {
		return "", fmt.Errorf("scripted QEMU RuntimeState response is nil")
	}
	return response(ctx, target, c.Client.RuntimeState)
}

// VerifyResponsesConsumed reports unconsumed scripted responses.
func (c *ScriptedClient) VerifyResponsesConsumed() error {
	c.responsesMu.Lock()
	defer c.responsesMu.Unlock()
	if len(c.stopResponses) == 0 && len(c.runtimeStateResponses) == 0 {
		return nil
	}
	return fmt.Errorf(
		"scripted QEMU responses remain: Stop=%d RuntimeState=%d",
		len(c.stopResponses), len(c.runtimeStateResponses),
	)
}

func popResponse[Response any](mu *sync.Mutex, responses *[]Response) (Response, bool) {
	mu.Lock()
	defer mu.Unlock()
	if len(*responses) == 0 {
		var zero Response
		return zero, false
	}
	response := (*responses)[0]
	*responses = (*responses)[1:]
	return response, true
}
