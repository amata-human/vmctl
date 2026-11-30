// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package contextio

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestCopyStopsAfterCancellationBetweenReads(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	source := &cancelingReader{cancel: cancel}
	var destination bytes.Buffer
	written, err := Copy(ctx, &destination, source)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Copy() error = %v, want context cancellation", err)
	}
	if written != 0 || destination.Len() != 0 {
		t.Fatalf("Copy() wrote %d bytes %q after cancellation, want none", written, destination.String())
	}
	if source.reads != 1 {
		t.Fatalf("source reads = %d, want cancellation before a second read", source.reads)
	}
}

type cancelingReader struct {
	cancel context.CancelFunc
	reads  int
}

func (r *cancelingReader) Read(payload []byte) (int, error) {
	r.reads++
	payload[0] = 'a'
	r.cancel()
	return 1, nil
}
