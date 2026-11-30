// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type parallelCaptureRuntime struct {
	*testRuntime
	beforeDisk func(context.Context) error
}

func (r *parallelCaptureRuntime) CaptureDisk(ctx context.Context, m domain.Machine, parent, path string) error {
	if err := r.beforeDisk(ctx); err != nil {
		return err
	}
	return r.testRuntime.CaptureDisk(ctx, m, parent, path)
}

func TestCaptureWorkersOverlapAndRespectLimit(t *testing.T) {
	s, path, runtime := fixture(t)
	s.CaptureWorkers = 2
	entered, release := make(chan struct{}, 3), make(chan struct{})
	var active, maximum atomic.Int32
	s.Runtime = &parallelCaptureRuntime{runtime, func(ctx context.Context) error {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); n > old; old = maximum.Load() {
			if maximum.CompareAndSwap(old, n) {
				break
			}
		}
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Freeze(ctx, "cluster", path) }()
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("two captures did not overlap")
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if maximum.Load() != 2 {
		t.Fatalf("maximum active captures = %d", maximum.Load())
	}
	b, err := Read(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Machines) != 3 {
		t.Fatal("missing machine chunks")
	}
}

func TestCaptureFailureCancelsAndJoinsWorkersBeforeReturning(t *testing.T) {
	s, path, runtime := fixture(t)
	s.CaptureWorkers = 2
	want := errors.New("disk failure")
	secondEntered, releaseCleanup := make(chan struct{}), make(chan struct{})
	cancelled := make(chan struct{})
	var calls atomic.Int32
	s.Runtime = &parallelCaptureRuntime{runtime, func(ctx context.Context) error {
		switch calls.Add(1) {
		case 1:
			select {
			case <-secondEntered:
				return want
			case <-ctx.Done():
				return ctx.Err()
			}
		case 2:
			close(secondEntered)
			<-ctx.Done()
			close(cancelled)
			<-releaseCleanup
			return ctx.Err()
		default:
			return errors.New("started another capture after cancellation")
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Freeze(ctx, "cluster", path) }()
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("peer capture not cancelled")
	}
	select {
	case err := <-done:
		t.Fatalf("returned before worker cleanup: %v", err)
	default:
	}
	close(releaseCleanup)
	if err := <-done; !errors.Is(err, want) {
		t.Fatalf("lost capture error: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("started %d captures", calls.Load())
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published failed capture: %v", err)
	}
}

func TestInvalidCaptureWorkersFailBeforePause(t *testing.T) {
	s, path, runtime := fixture(t)
	s.CaptureWorkers = 9
	if err := s.Freeze(t.Context(), "cluster", path); err == nil {
		t.Fatal("accepted invalid workers")
	}
	if runtime.paused {
		t.Fatal("paused before validation")
	}
}

func TestCapturePassesMigrationBandwidth(t *testing.T) {
	for _, bandwidth := range []int64{0, 512, 1024} {
		s, path, r := fixture(t)
		s.MigrationBandwidthMiB = bandwidth
		if bandwidth == 0 {
			bandwidth = 1024
		}
		r.expectedBandwidth = uint64(bandwidth) << 20
		if err := s.Freeze(t.Context(), "cluster", path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInvalidMigrationBandwidthFailsBeforePause(t *testing.T) {
	for _, bandwidth := range []int64{-1, 8796093022208} {
		s, path, r := fixture(t)
		s.MigrationBandwidthMiB = bandwidth
		if err := s.Freeze(t.Context(), "cluster", path); err == nil {
			t.Fatal("accepted invalid bandwidth")
		}
		if r.paused {
			t.Fatal("paused guests before validating bandwidth")
		}
	}
}
