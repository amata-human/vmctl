// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package scp

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
)

type convergingCopyRunner struct {
	mu          sync.Mutex
	payload     []byte
	destination []byte
}

func (r *convergingCopyRunner) Run(context.Context, processSpec) (processResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.destination = append(r.destination[:0], r.payload...)
	return processResult{exited: true}, nil
}

func (r *convergingCopyRunner) contents() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.destination...)
}

type copyRecoveryFixture struct {
	client  *Live
	runner  *convergingCopyRunner
	request Request
}

func TestLiveCopyRecoversAfterEveryTransferBoundary(t *testing.T) {
	recoverymatrix.Exercise(t, recoverymatrix.Scenario[*copyRecoveryFixture]{
		New: func(*testing.T) *copyRecoveryFixture {
			runner := &convergingCopyRunner{payload: []byte("complete payload")}
			return &copyRecoveryFixture{
				client: &Live{runner: runner}, runner: runner,
				request: Request{LocalPath: "/source", GuestPath: "/destination", Direction: ToMachine},
			}
		},
		Run: func(ctx context.Context, fixture *copyRecoveryFixture) error {
			return fixture.client.Copy(ctx, fixture.request)
		},
		Verify: func(t *testing.T, fixture *copyRecoveryFixture) {
			if got, want := fixture.runner.contents(), fixture.runner.payload; !bytes.Equal(got, want) {
				t.Fatalf("destination = %q, want %q", got, want)
			}
		},
		CancelAtActions: true,
		WantPlan:        []string{CopyAction},
	})
}

type interruptibleCopyRunner struct {
	mu          sync.Mutex
	payload     []byte
	destination []byte
	started     chan struct{}
	calls       int
}

func (r *interruptibleCopyRunner) Run(ctx context.Context, _ processSpec) (processResult, error) {
	r.mu.Lock()
	r.calls++
	first := r.calls == 1
	if first {
		r.destination = append(r.destination[:0], r.payload[:len(r.payload)/2]...)
		close(r.started)
		r.mu.Unlock()
		<-ctx.Done()
		return processResult{exited: true, exitCode: 1}, ctx.Err()
	}
	r.destination = append(r.destination[:0], r.payload...)
	r.mu.Unlock()
	return processResult{exited: true}, nil
}

func (r *interruptibleCopyRunner) contents() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.destination...)
}

func TestLiveCopyRetryReplacesPartialDestinationAfterCancellation(t *testing.T) {
	runner := &interruptibleCopyRunner{payload: []byte("complete payload"), started: make(chan struct{})}
	client := &Live{runner: runner}
	request := Request{LocalPath: "/source", GuestPath: "/destination", Direction: ToMachine}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- client.Copy(ctx, request) }()

	select {
	case <-runner.started:
		cancel()
	case <-time.After(time.Second):
		cancel()
		t.Fatal("copy process did not start")
	}
	err := <-result
	var exit *ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted copy error = %v, want SCP exit 1 wrapping context cancellation", err)
	}
	if got := runner.contents(); len(got) == 0 || bytes.Equal(got, runner.payload) {
		t.Fatalf("interrupted destination = %q, want a non-empty partial payload", got)
	}

	if err := client.Copy(t.Context(), request); err != nil {
		t.Fatalf("retry copy: %v", err)
	}
	if got := runner.contents(); !bytes.Equal(got, runner.payload) {
		t.Fatalf("destination after retry = %q, want %q", got, runner.payload)
	}
}
