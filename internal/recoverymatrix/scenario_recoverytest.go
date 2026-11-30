// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package recoverymatrix

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
)

const DefaultAttemptTimeout = time.Second

const maximumParallelCases = 8

// Scenario describes one recoverable service operation over a fresh fixture.
// Run performs the operation under test. Recover performs the clean recovery
// operation and defaults to Run. Verify compares the fixture's canonical state
// with the intended converged outcome.
type Scenario[Fixture any] struct {
	New                 func(*testing.T) Fixture
	Run                 func(context.Context, Fixture) error
	Recover             func(context.Context, Fixture) error
	Verify              func(*testing.T, Fixture)
	AcceptRecoveryError func(error) bool
	BeforeRecover       func(*testing.T, Fixture)
	AttemptTimeout      time.Duration
	WantPlan            []string
	CancelAtActions     bool
}

type scenarioCase struct {
	path      []Injection
	reference []string
	depth     int
}

// Exercise discovers a successful action plan, injects before and after every
// action, runs the configured recovery operation, and verifies convergence.
// Actions reached only by a failing path are recursively explored to depth
// three.
func Exercise[Fixture any](t *testing.T, scenario Scenario[Fixture]) {
	t.Helper()
	if scenario.New == nil || scenario.Run == nil || scenario.Verify == nil {
		t.Fatal("recovery scenario requires New, Run, and Verify")
	}

	recover := scenario.Recover
	if recover == nil {
		recover = scenario.Run
	}
	timeout := scenario.AttemptTimeout
	if timeout == 0 {
		timeout = DefaultAttemptTimeout
	}
	if timeout < 0 {
		t.Fatal("recovery scenario attempt timeout must not be negative")
	}

	baseline := scenario.New(t)
	discovery := NewRecorder()
	if err := runAttempt(t.Context(), timeout, discovery, baseline, scenario.Run, false); err != nil {
		t.Fatalf("discover successful action plan: %v; trace = %#v", err, discovery.Events())
	}
	scenario.Verify(t, baseline)
	plan := discovery.Plan()
	if scenario.WantPlan != nil && !reflect.DeepEqual(plan, scenario.WantPlan) {
		t.Fatalf("discovered plan = %#v, want %#v", plan, scenario.WantPlan)
	}
	if len(plan) == 0 {
		t.Fatal("mutating recovery scenario discovered no actions")
	}

	batch := initialCases(plan)
	for len(batch) != 0 {
		depth := batch[0].depth
		discovered := make([][]scenarioCase, len(batch))
		slots := make(chan struct{}, maximumParallelCases)
		t.Run(fmt.Sprintf("depth-%d", depth), func(t *testing.T) {
			for index, current := range batch {
				index, current := index, current
				injection := current.path[len(current.path)-1]
				description := current.reference[injection.Occurrence-1]
				name := fmt.Sprintf("%02d-%s-%s", injection.Occurrence, description, injection.Phase)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					slots <- struct{}{}
					defer func() { <-slots }()
					discovered[index] = exerciseCase(t, timeout, current, scenario, recover)
				})
			}
		})
		batch = batch[:0]
		for _, cases := range discovered {
			batch = append(batch, cases...)
		}
	}
}

func exerciseCase[Fixture any](t *testing.T, timeout time.Duration, current scenarioCase, scenario Scenario[Fixture], recover func(context.Context, Fixture) error) []scenarioCase {
	t.Helper()
	fixture := scenario.New(t)
	controller := NewPathInjector(current.path)
	firstErr := runAttempt(t.Context(), timeout, controller, fixture, scenario.Run, scenario.CancelAtActions)
	wantFailure := error(ErrInjected)
	if scenario.CancelAtActions {
		wantFailure = context.Canceled
	}
	if firstErr != nil && !errors.Is(firstErr, wantFailure) {
		t.Fatalf("first attempt error = %v, want %v; trace = %#v", firstErr, wantFailure, controller.Events())
	}
	if firstErr == nil {
		scenario.Verify(t, fixture)
	}

	var discovered []scenarioCase
	if current.depth < MaximumDiscoveryDepth {
		discovered = recoveryCases(current, controller.Plan())
	} else if gaps := recoveryActions(current, controller.Plan()); len(gaps) != 0 {
		t.Fatalf("recovery discovery exceeded maximum depth %d at actions %#v", MaximumDiscoveryDepth, gaps)
	}
	if scenario.BeforeRecover != nil {
		scenario.BeforeRecover(t, fixture)
	}

	recovery := NewRecorder()
	if err := runAttempt(t.Context(), timeout, recovery, fixture, recover, false); err != nil &&
		(scenario.AcceptRecoveryError == nil || !scenario.AcceptRecoveryError(err)) {
		t.Fatalf("recovery operation: %v; first trace = %#v; recovery trace = %#v", err, controller.Events(), recovery.Events())
	}
	scenario.Verify(t, fixture)
	return discovered
}

func runAttempt[Fixture any](parent context.Context, timeout time.Duration, controller action.Controller, fixture Fixture, run func(context.Context, Fixture) error, cancelAtAction bool) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if cancelAtAction {
		if controller, ok := controller.(*Controller); ok {
			controller.bindCancellation(cancel)
		}
	}
	return run(action.WithController(ctx, controller), fixture)
}

func initialCases(plan []string) []scenarioCase {
	cases := make([]scenarioCase, 0, len(plan)*2)
	for occurrence := range plan {
		for _, phase := range []Phase{Before, After} {
			cases = append(cases, scenarioCase{
				path:      []Injection{{Occurrence: occurrence + 1, Phase: phase}},
				reference: append([]string(nil), plan...), depth: 1,
			})
		}
	}
	return cases
}

func recoveryCases(parent scenarioCase, observed []string) []scenarioCase {
	actions := recoveryActions(parent, observed)
	cases := make([]scenarioCase, 0, len(actions)*2)
	for _, occurrence := range actions {
		for _, phase := range []Phase{Before, After} {
			path := append([]Injection(nil), parent.path...)
			path = append(path, Injection{Occurrence: occurrence, Phase: phase})
			cases = append(cases, scenarioCase{
				path: path, reference: append([]string(nil), observed...), depth: parent.depth + 1,
			})
		}
	}
	return cases
}

func recoveryActions(parent scenarioCase, observed []string) []int {
	last := parent.path[len(parent.path)-1].Occurrence
	var occurrences []int
	for index := last; index < len(observed); index++ {
		if index >= len(parent.reference) || observed[index] != parent.reference[index] {
			occurrences = append(occurrences, index+1)
		}
	}
	return occurrences
}
