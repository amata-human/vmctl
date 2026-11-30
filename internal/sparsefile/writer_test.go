// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package sparsefile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriterPreservesZeroRunsWithinAndAcrossWrites(t *testing.T) {
	payload := make([]byte, 5*scanBlockSize+17)
	copy(payload, []byte("begin"))
	copy(payload[2*scanBlockSize+11:], []byte("middle"))
	copy(payload[len(payload)-3:], []byte("end"))

	path := filepath.Join(t.TempDir(), "disk.qcow2")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writer := NewWriter(file)
	boundaries := []int{scanBlockSize + 7, 3*scanBlockSize + 9, len(payload)}
	start := 0
	for _, end := range boundaries {
		written, writeErr := writer.Write(payload[start:end])
		if writeErr != nil || written != end-start {
			t.Fatalf("Write(%d bytes) = %d, %v", end-start, written, writeErr)
		}
		start = end
	}
	if err := writer.Finish(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Finish(); err != nil {
		t.Fatalf("second Finish() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("sparse-aware output differs from its logical byte stream")
	}
}

func TestWriterFinishesTrailingHoleAtLogicalSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.raw")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	writer := NewWriter(file)
	if _, err := writer.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(make([]byte, 2*scanBlockSize)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Finish(); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("late")); !errors.Is(err, errWriterFinished) {
		t.Fatalf("Write() after Finish() error = %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(4 + 2*scanBlockSize); info.Size() != want {
		t.Fatalf("logical size = %d, want %d", info.Size(), want)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:4], []byte("data")) || !bytes.Equal(got[4:], make([]byte, 2*scanBlockSize)) {
		t.Fatal("trailing hole does not read back as zero bytes")
	}
}

func TestWriterReturnsDestinationFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "closed.raw")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := NewWriter(file).Write([]byte("data")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("data Write() error = %v, want closed-file cause", err)
	}
	zeroWriter := NewWriter(file)
	if _, err := zeroWriter.Write(make([]byte, scanBlockSize)); err != nil {
		t.Fatalf("buffer zero Write() error = %v", err)
	}
	if _, err := zeroWriter.Write([]byte("data")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("flush zero Write() error = %v, want closed-file cause", err)
	}
	if err := NewWriter(file).Finish(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Finish() error = %v, want closed-file cause", err)
	}
}
