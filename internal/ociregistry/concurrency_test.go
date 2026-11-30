// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestDownloadPhysicalLayersUsesOneFourJobPool(t *testing.T) {
	base, descriptor, diffID := writeConcurrencyTestLayer(t)
	gate := make(chan struct{})
	started := make(chan struct{}, 100)
	var active, maximum, total atomic.Int32
	layers := make([]v1.Layer, 100)
	descriptors := make([]v1.Descriptor, 100)
	diffIDs := make([]v1.Hash, 100)
	for index := range layers {
		layers[index] = observedLayer{
			Layer: base, gate: gate, started: started,
			active: &active, maximum: &maximum, total: &total,
		}
		descriptors[index], diffIDs[index] = descriptor, diffID
	}
	result := make(chan error, 1)
	downloadRoot := t.TempDir()
	go func() {
		_, err := downloadPhysicalLayers(t.Context(), layers, descriptors, diffIDs, downloadRoot)
		result <- err
	}()
	for range parallelLayerJobs {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("four blob downloads did not overlap")
		}
	}
	select {
	case <-started:
		t.Fatal("more than four blob downloads became active")
	case <-time.After(50 * time.Millisecond):
	}
	if got := active.Load(); got != parallelLayerJobs {
		t.Fatalf("active downloads = %d, want %d", got, parallelLayerJobs)
	}
	close(gate)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if got := maximum.Load(); got != parallelLayerJobs {
		t.Fatalf("maximum downloads = %d, want %d", got, parallelLayerJobs)
	}
	if got := total.Load(); got != int32(len(layers)) {
		t.Fatalf("scheduled downloads = %d, want %d", got, len(layers))
	}
	if got := active.Load(); got != 0 {
		t.Fatalf("open response bodies after completion = %d", got)
	}
}

func TestDownloadPhysicalLayersCancelsQueuedSiblingsAndRetainsCause(t *testing.T) {
	base, descriptor, diffID := writeConcurrencyTestLayer(t)
	sentinel := errors.New("originating blob failure")
	var started, active atomic.Int32
	layers := make([]v1.Layer, 100)
	descriptors := make([]v1.Descriptor, len(layers))
	diffIDs := make([]v1.Hash, len(layers))
	layers[0] = failingCompressedLayer{Layer: base, err: sentinel, started: &started}
	for index := 1; index < len(layers); index++ {
		layers[index] = delayedFailureLayer{Layer: base, started: &started, active: &active}
	}
	for index := range layers {
		descriptors[index], diffIDs[index] = descriptor, diffID
	}
	startedAt := time.Now()
	_, err := downloadPhysicalLayers(t.Context(), layers, descriptors, diffIDs, t.TempDir())
	if !errors.Is(err, sentinel) {
		t.Fatalf("download error = %v, want originating failure", err)
	}
	if elapsed := time.Since(startedAt); elapsed > time.Second {
		t.Fatalf("sibling cancellation took %s", elapsed)
	}
	if got := started.Load(); got > parallelLayerJobs {
		t.Fatalf("started downloads after failure = %d, want at most %d", got, parallelLayerJobs)
	}
	if got := active.Load(); got != 0 {
		t.Fatalf("open response bodies after cancellation = %d", got)
	}
}

func TestPreparePhysicalLayersUsesOneFourJobPoolAndPreservesOrder(t *testing.T) {
	base, _, _ := writeConcurrencyTestLayer(t)
	gate := make(chan struct{})
	started := make(chan struct{}, 100)
	var active, maximum, total atomic.Int32
	plans := make([]physicalLayerPlan, 100)
	for index := range plans {
		plans[index].part = index
	}
	result := make(chan struct {
		layers []v1.Layer
		err    error
	}, 1)
	go func() {
		layers, err := preparePhysicalLayers(t.Context(), plans, func(ctx context.Context, plan physicalLayerPlan) (v1.Layer, error) {
			current := active.Add(1)
			total.Add(1)
			defer active.Add(-1)
			for {
				observed := maximum.Load()
				if current <= observed || maximum.CompareAndSwap(observed, current) {
					break
				}
			}
			started <- struct{}{}
			select {
			case <-gate:
				return indexedPreparedLayer{Layer: base, index: plan.part}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		result <- struct {
			layers []v1.Layer
			err    error
		}{layers: layers, err: err}
	}()
	for range parallelLayerJobs {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("four registry blob preparations did not overlap")
		}
	}
	select {
	case <-started:
		t.Fatal("more than four registry blob preparations became active")
	case <-time.After(50 * time.Millisecond):
	}
	if got := active.Load(); got != parallelLayerJobs {
		t.Fatalf("active blob preparations = %d, want %d", got, parallelLayerJobs)
	}
	close(gate)
	prepared := <-result
	if prepared.err != nil {
		t.Fatal(prepared.err)
	}
	for index, layer := range prepared.layers {
		if got := layer.(indexedPreparedLayer).index; got != index {
			t.Fatalf("prepared layer %d contains result %d", index, got)
		}
	}
	if got := maximum.Load(); got != parallelLayerJobs {
		t.Fatalf("maximum blob preparations = %d, want %d", got, parallelLayerJobs)
	}
	if got := total.Load(); got != int32(len(plans)) {
		t.Fatalf("completed blob preparations = %d, want %d", got, len(plans))
	}
	if got := active.Load(); got != 0 {
		t.Fatalf("active blob preparations after completion = %d", got)
	}
}

func TestPreparePhysicalLayersCancelsQueuedSiblingsAndRetainsCause(t *testing.T) {
	base, _, _ := writeConcurrencyTestLayer(t)
	sentinel := errors.New("originating blob preparation failure")
	var started, active atomic.Int32
	plans := make([]physicalLayerPlan, 100)
	for index := range plans {
		plans[index].part = index
	}
	_, err := preparePhysicalLayers(t.Context(), plans, func(ctx context.Context, plan physicalLayerPlan) (v1.Layer, error) {
		started.Add(1)
		if plan.part == 0 {
			return nil, sentinel
		}
		active.Add(1)
		defer active.Add(-1)
		<-ctx.Done()
		return base, ctx.Err()
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("blob preparation error = %v, want originating failure", err)
	}
	if got := started.Load(); got > parallelLayerJobs {
		t.Fatalf("started blob preparations after failure = %d, want at most %d", got, parallelLayerJobs)
	}
	if got := active.Load(); got != 0 {
		t.Fatalf("active blob preparations after cancellation = %d", got)
	}
}

func BenchmarkDownloadPhysicalLayers(b *testing.B) {
	const layerCount = 8
	payload := make([]byte, 4<<20)
	fillBenchmarkPayload(payload)
	directory := b.TempDir()
	diskPath := filepath.Join(directory, "source.raw")
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		b.Fatal(err)
	}
	image := imageartifactTestImage(diskPath, int64(len(payload)))
	archive := filepath.Join(directory, "source.tar.gz")
	output, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		b.Fatal(err)
	}
	writeErr := imageartifact.WriteLayer(output, image)
	writeErr = errors.Join(writeErr, output.Close())
	if writeErr != nil {
		b.Fatal(writeErr)
	}
	layer, err := tarball.LayerFromFile(archive, tarball.WithMediaType(types.MediaType(compress.OCILayerMediaType)))
	if err != nil {
		b.Fatal(err)
	}
	digest, err := layer.Digest()
	if err != nil {
		b.Fatal(err)
	}
	size, err := layer.Size()
	if err != nil {
		b.Fatal(err)
	}
	diffID, err := layer.DiffID()
	if err != nil {
		b.Fatal(err)
	}
	layers := make([]v1.Layer, layerCount)
	descriptors := make([]v1.Descriptor, layerCount)
	diffIDs := make([]v1.Hash, layerCount)
	for index := range layers {
		layers[index] = layer
		descriptors[index] = v1.Descriptor{MediaType: types.MediaType(compress.OCILayerMediaType), Digest: digest, Size: size}
		diffIDs[index] = diffID
	}
	downloadRoot := filepath.Join(directory, "downloads")
	if err := os.Mkdir(downloadRoot, 0o700); err != nil {
		b.Fatal(err)
	}
	cleanup := func(b *testing.B) {
		b.Helper()
		for index := range layers {
			path := filepath.Join(downloadRoot, fmt.Sprintf("blob-%06d.tar.gz", index))
			if err := os.Remove(path); err != nil {
				b.Fatal(err)
			}
		}
	}
	for _, jobs := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("jobs-%d", jobs), func(b *testing.B) {
			b.SetBytes(size * layerCount)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := downloadPhysicalLayersWithJobs(b.Context(), layers, descriptors, diffIDs, downloadRoot, jobs); err != nil {
					b.Fatal(err)
				}
				cleanup(b)
			}
		})
	}
}

func BenchmarkPreparePhysicalLayers(b *testing.B) {
	const (
		partCount = 8
		partSize  = int64(4 << 20)
	)
	directory := b.TempDir()
	diskPath := filepath.Join(directory, "disk.raw")
	payload := make([]byte, partCount*partSize)
	fillBenchmarkPayload(payload)
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		b.Fatal(err)
	}
	image := imageartifactTestImage(diskPath, int64(len(payload)))
	plans := make([]physicalLayerPlan, partCount)
	for index := range plans {
		plans[index] = physicalLayerPlan{
			artifact: image, archive: filepath.Join(directory, fmt.Sprintf("blob-%06d.tar.gz", index)),
			part: index, offset: int64(index) * partSize, size: partSize,
		}
	}
	cleanup := func(b *testing.B) {
		b.Helper()
		for _, plan := range plans {
			if err := os.Remove(plan.archive); err != nil {
				b.Fatal(err)
			}
		}
	}
	for _, jobs := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("jobs-%d", jobs), func(b *testing.B) {
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := preparePhysicalLayersWithJobs(b.Context(), plans, preparePhysicalLayer, jobs); err != nil {
					b.Fatal(err)
				}
				cleanup(b)
			}
		})
	}
}

func fillBenchmarkPayload(payload []byte) {
	value := uint64(0x9e3779b97f4a7c15)
	for index := range payload {
		value ^= value << 7
		value ^= value >> 9
		value ^= value << 8
		payload[index] = byte(value)
	}
}

func TestRemoteWriteLimitsParallelBlobUploadsAndSkipsExistingBlobs(t *testing.T) {
	const chunkSize = int64(64)
	payload := make([]byte, 8*chunkSize)
	for index := range payload {
		payload[index] = byte(index % 251)
	}
	path, source := writePayloadVMI(t, payload)
	prepared, cleanup, err := imageFromVMIWithPolicy(path, source.Hash, source.Arch, chunkPolicy{
		payloadSize: chunkSize, maximumBlobs: maximumPhysicalBlobCount,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	first, err := ParseReference(host+"/team/uploads:first", true)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	started := make(chan struct{}, 16)
	observer := &uploadObservingTransport{base: http.DefaultTransport, gate: gate, started: started}
	result := make(chan error, 1)
	go func() {
		result <- remote.Write(first, prepared, remote.WithTransport(observer), remote.WithJobs(parallelLayerJobs))
	}()
	for range parallelLayerJobs {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("four blob uploads did not overlap")
		}
	}
	select {
	case <-started:
		t.Fatal("more than four blob uploads became active")
	case <-time.After(50 * time.Millisecond):
	}
	close(gate)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if maximum := observer.maximum.Load(); maximum < 2 || maximum > parallelLayerJobs {
		t.Fatalf("maximum blob uploads = %d, want 2..%d", maximum, parallelLayerJobs)
	}
	if active := observer.active.Load(); active != 0 {
		t.Fatalf("active blob uploads after push = %d", active)
	}

	second, err := ParseReference(host+"/team/uploads:second", true)
	if err != nil {
		t.Fatal(err)
	}
	openGate := make(chan struct{})
	close(openGate)
	reuseObserver := &uploadObservingTransport{base: http.DefaultTransport, gate: openGate, started: make(chan struct{}, 16)}
	if err := remote.Write(second, prepared, remote.WithTransport(reuseObserver), remote.WithJobs(parallelLayerJobs)); err != nil {
		t.Fatal(err)
	}
	if uploads := reuseObserver.total.Load(); uploads != 0 {
		t.Fatalf("existing blob data uploads = %d, want 0", uploads)
	}
}

type observedLayer struct {
	v1.Layer
	gate                   <-chan struct{}
	started                chan<- struct{}
	active, maximum, total *atomic.Int32
}

type indexedPreparedLayer struct {
	v1.Layer
	index int
}

func (l observedLayer) Compressed() (io.ReadCloser, error) {
	reader, err := l.Layer.Compressed()
	if err != nil {
		return nil, err
	}
	current := l.active.Add(1)
	l.total.Add(1)
	for current > l.maximum.Load() && !l.maximum.CompareAndSwap(l.maximum.Load(), current) {
	}
	l.started <- struct{}{}
	return &gatedReadCloser{ReadCloser: reader, gate: l.gate, active: l.active}, nil
}

type gatedReadCloser struct {
	io.ReadCloser
	gate   <-chan struct{}
	active *atomic.Int32
	once   sync.Once
}

func (r *gatedReadCloser) Read(data []byte) (int, error) {
	r.once.Do(func() { <-r.gate })
	return r.ReadCloser.Read(data)
}

func (r *gatedReadCloser) Close() error {
	r.active.Add(-1)
	return r.ReadCloser.Close()
}

type failingCompressedLayer struct {
	v1.Layer
	err     error
	started *atomic.Int32
}

func (l failingCompressedLayer) Compressed() (io.ReadCloser, error) {
	l.started.Add(1)
	return nil, l.err
}

type delayedFailureLayer struct {
	v1.Layer
	started, active *atomic.Int32
}

func (l delayedFailureLayer) Compressed() (io.ReadCloser, error) {
	reader, err := l.Layer.Compressed()
	if err != nil {
		return nil, err
	}
	l.started.Add(1)
	l.active.Add(1)
	return &delayedErrorReadCloser{ReadCloser: reader, active: l.active}, nil
}

type delayedErrorReadCloser struct {
	io.ReadCloser
	active *atomic.Int32
}

type uploadObservingTransport struct {
	base            http.RoundTripper
	gate            <-chan struct{}
	started         chan<- struct{}
	active, maximum atomic.Int32
	total           atomic.Int32
}

func (t *uploadObservingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	isBlobData := strings.Contains(request.URL.Path, "/blobs/uploads/") && request.Body != nil &&
		(request.Method == http.MethodPatch || request.Method == http.MethodPut || request.ContentLength != 0)
	if !isBlobData {
		return t.base.RoundTrip(request)
	}
	current := t.active.Add(1)
	t.total.Add(1)
	for {
		maximum := t.maximum.Load()
		if current <= maximum || t.maximum.CompareAndSwap(maximum, current) {
			break
		}
	}
	t.started <- struct{}{}
	<-t.gate
	response, err := t.base.RoundTrip(request)
	t.active.Add(-1)
	return response, err
}

func (r *delayedErrorReadCloser) Read([]byte) (int, error) {
	time.Sleep(20 * time.Millisecond)
	return 0, context.Canceled
}

func (r *delayedErrorReadCloser) Close() error {
	r.active.Add(-1)
	return r.ReadCloser.Close()
}

func writeConcurrencyTestLayer(t *testing.T) (v1.Layer, v1.Descriptor, v1.Hash) {
	t.Helper()
	_, image := writePayloadVMI(t, []byte("parallel blob payload"))
	archive := filepath.Join(t.TempDir(), "layer.tar.gz")
	file, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := imageartifact.WriteLayer(file, image)
	writeErr = errors.Join(writeErr, file.Close())
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	layer, err := tarball.LayerFromFile(archive, tarball.WithMediaType(types.MediaType(compress.OCILayerMediaType)))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := layer.Digest()
	if err != nil {
		t.Fatal(err)
	}
	size, err := layer.Size()
	if err != nil {
		t.Fatal(err)
	}
	diffID, err := layer.DiffID()
	if err != nil {
		t.Fatal(err)
	}
	return layer, v1.Descriptor{MediaType: types.MediaType(compress.OCILayerMediaType), Digest: digest, Size: size}, diffID
}

func imageartifactTestImage(path string, size int64) domain.Image {
	return domain.Image{
		Hash: "sha256:" + strings.Repeat("a", 64), DiskPath: path, Format: "raw", SizeBytes: size,
	}
}
