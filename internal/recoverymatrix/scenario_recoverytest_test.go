// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package recoverymatrix

import (
	"context"
	"errors"
	"flag"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
)

type testFixture struct{ state int }

func TestExerciseDiscoversAndChecksRecoveryActions(t *testing.T) {
	var fixtures atomic.Int32
	Exercise(t, Scenario[*testFixture]{
		New: func(*testing.T) *testFixture {
			fixtures.Add(1)
			return &testFixture{}
		},
		Run: func(ctx context.Context, fixture *testFixture) error {
			if fixture.state == 0 {
				err := action.Do(ctx, "publish test state", func() error {
					fixture.state = 1
					return nil
				})
				if err != nil {
					cleanupErr := action.Do(context.WithoutCancel(ctx), "roll back test state", func() error {
						fixture.state = 0
						return nil
					})
					return errors.Join(err, cleanupErr)
				}
			}
			return action.Do(ctx, "commit test state", func() error {
				fixture.state = 2
				return nil
			})
		},
		Verify: func(t *testing.T, fixture *testFixture) {
			t.Helper()
			if fixture.state != 2 {
				t.Fatalf("state = %d, want 2", fixture.state)
			}
		},
		WantPlan: []string{"publish test state", "commit test state"},
	})
	if got := fixtures.Load(); got != 9 {
		t.Fatalf("recovery fixtures = %d, want 9 across baseline and both discovery depths", got)
	}
}

func TestExerciseRunsCasesAtTheSameDepthInParallel(t *testing.T) {
	configured, err := strconv.Atoi(flag.Lookup("test.parallel").Value.String())
	if err != nil {
		t.Fatalf("parse test.parallel: %v", err)
	}
	if configured < 2 {
		t.Skip("test.parallel disables concurrent subtests")
	}

	type parallelFixture struct {
		baseline bool
		state    int
	}
	var created atomic.Int32
	var active atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	Exercise(t, Scenario[*parallelFixture]{
		New: func(*testing.T) *parallelFixture {
			return &parallelFixture{baseline: created.Add(1) == 1}
		},
		AttemptTimeout: 2 * time.Second,
		Run: func(ctx context.Context, fixture *parallelFixture) error {
			if !fixture.baseline {
				if active.Add(1) == 2 {
					releaseOnce.Do(func() { close(release) })
				}
				defer active.Add(-1)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return action.Do(ctx, "set parallel test state", func() error {
				fixture.state = 1
				return nil
			})
		},
		Recover: func(_ context.Context, fixture *parallelFixture) error {
			fixture.state = 1
			return nil
		},
		Verify: func(t *testing.T, fixture *parallelFixture) {
			if fixture.state != 1 {
				t.Fatalf("state = %d, want 1", fixture.state)
			}
		},
		WantPlan: []string{"set parallel test state"},
	})
}

func TestExerciseAppliesConfiguredDeadlineToEveryAttempt(t *testing.T) {
	const timeout = 250 * time.Millisecond
	Exercise(t, Scenario[*testFixture]{
		New:            func(*testing.T) *testFixture { return &testFixture{} },
		AttemptTimeout: timeout,
		Run: func(ctx context.Context, fixture *testFixture) error {
			assertAttemptDeadline(t, ctx, timeout)
			return action.Do(ctx, "set test state", func() error {
				fixture.state = 1
				return nil
			})
		},
		Recover: func(ctx context.Context, fixture *testFixture) error {
			assertAttemptDeadline(t, ctx, timeout)
			fixture.state = 1
			return nil
		},
		Verify: func(t *testing.T, fixture *testFixture) {
			t.Helper()
			if fixture.state != 1 {
				t.Fatalf("state = %d, want 1", fixture.state)
			}
		},
	})
}

func TestRunAttemptCancelsBlockedOperationAtDeadline(t *testing.T) {
	const timeout = 25 * time.Millisecond
	err := runAttempt(t.Context(), timeout, NewRecorder(), struct{}{}, func(ctx context.Context, _ struct{}) error {
		<-ctx.Done()
		return ctx.Err()
	}, false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked recovery attempt error = %v, want context deadline exceeded", err)
	}
}

func assertAttemptDeadline(t *testing.T, ctx context.Context, timeout time.Duration) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("recovery attempt context has no deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > timeout {
		t.Fatalf("recovery attempt deadline remaining = %s, want within (0, %s]", remaining, timeout)
	}
}
