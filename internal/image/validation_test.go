// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestResolveExportValidatesImageLayersWithOneFourJobPool(t *testing.T) {
	gate := make(chan struct{})
	started := make(chan struct{}, 100)
	store := newObservedValidationStore(100, gate, started)
	result := make(chan error, 1)
	go func() {
		_, err := (ImageService{Store: store}).ResolveExport(t.Context(), "top")
		result <- err
	}()
	for range parallelImageValidationJobs {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("four image validations did not overlap")
		}
	}
	select {
	case <-started:
		t.Fatal("more than four image validations became active")
	case <-time.After(50 * time.Millisecond):
	}
	if got := store.active.Load(); got != parallelImageValidationJobs {
		t.Fatalf("active validations = %d, want %d", got, parallelImageValidationJobs)
	}
	close(gate)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if got := store.maximum.Load(); got != parallelImageValidationJobs {
		t.Fatalf("maximum validations = %d, want %d", got, parallelImageValidationJobs)
	}
	if got := store.total.Load(); got != int32(len(store.chain)) {
		t.Fatalf("completed validations = %d, want %d", got, len(store.chain))
	}
	if got := store.active.Load(); got != 0 {
		t.Fatalf("active validations after completion = %d", got)
	}
}

func TestResolveExportCancelsQueuedImageValidationsAndRetainsCause(t *testing.T) {
	sentinel := errors.New("originating validation failure")
	store := newObservedValidationStore(100, nil, make(chan struct{}, 100))
	store.failure = sentinel
	_, err := (ImageService{Store: store}).ResolveExport(t.Context(), "top")
	if !errors.Is(err, sentinel) {
		t.Fatalf("validation error = %v, want originating failure", err)
	}
	if got := store.total.Load(); got > parallelImageValidationJobs {
		t.Fatalf("started validations after failure = %d, want at most %d", got, parallelImageValidationJobs)
	}
	if got := store.active.Load(); got != 0 {
		t.Fatalf("active validations after cancellation = %d", got)
	}
}

func BenchmarkVerifyImageChain(b *testing.B) {
	const (
		layerCount = 8
		layerSize  = 4 << 20
	)
	store, chain := newDigestingValidationStore(b, layerCount, layerSize)
	for _, jobs := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("jobs-%d", jobs), func(b *testing.B) {
			b.SetBytes(layerCount * layerSize)
			b.ReportAllocs()
			for b.Loop() {
				if err := verifyImageChainWithJobs(b.Context(), store, chain, jobs); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

type observedValidationStore struct {
	Store
	chain                  []domain.Image
	gate                   <-chan struct{}
	started                chan<- struct{}
	failure                error
	active, maximum, total atomic.Int32
}

func newDigestingValidationStore(b *testing.B, layerCount, layerSize int) (*state.Store, []domain.Image) {
	b.Helper()
	store := state.MustNew(b.TempDir())
	directory := b.TempDir()
	chain := make([]domain.Image, layerCount)
	for index := range chain {
		payload := make([]byte, layerSize)
		for offset := range payload {
			payload[offset] = byte((offset*31 + index*17) % 251)
		}
		path := filepath.Join(directory, fmt.Sprintf("layer-%03d.raw", index))
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			b.Fatal(err)
		}
		digest := sha256.Sum256(payload)
		chain[index] = domain.Image{
			Managed: true, Tag: fmt.Sprintf("layer-%03d", index), Version: int64(index + 1),
			DiskPath: path, SizeBytes: int64(len(payload)), ContentDigest: fmt.Sprintf("sha256:%x", digest),
		}
	}
	return store, chain
}

func newObservedValidationStore(count int, gate <-chan struct{}, started chan<- struct{}) *observedValidationStore {
	chain := make([]domain.Image, count)
	for index := range chain {
		chain[index] = domain.Image{Tag: fmt.Sprintf("layer-%03d", index)}
	}
	return &observedValidationStore{chain: chain, gate: gate, started: started}
}

func (s *observedValidationStore) ResolveImage(context.Context, string) (domain.Image, error) {
	return s.chain[len(s.chain)-1], nil
}

func (s *observedValidationStore) ResolveImageChain(context.Context, domain.Image) ([]domain.Image, error) {
	return s.chain, nil
}

func (s *observedValidationStore) VerifyImageContext(ctx context.Context, image domain.Image) error {
	s.total.Add(1)
	if image.Tag == s.chain[0].Tag && s.failure != nil {
		return s.failure
	}
	current := s.active.Add(1)
	defer s.active.Add(-1)
	for {
		maximum := s.maximum.Load()
		if current <= maximum || s.maximum.CompareAndSwap(maximum, current) {
			break
		}
	}
	s.started <- struct{}{}
	select {
	case <-s.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
