// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type assetWriter func([]byte) (int, error)

func (w assetWriter) Write(p []byte) (int, error) { return w(p) }

type assetReader func([]byte) (int, error)

func (r assetReader) Read(p []byte) (int, error) { return r(p) }

func TestSnapshotAssetCopy(t *testing.T) {
	for _, ahead := range []bool{false, true} {
		for _, size := range []int{1, 17, 1 << 20, snapshotReadBufferSize} {
			input := bytes.Repeat([]byte("snapshot bytes"), 100)
			var output bytes.Buffer
			n, err := copySnapshotAsset(t.Context(), &output, bytes.NewReader(input), size, ahead)
			if err != nil || n != int64(len(input)) || !bytes.Equal(input, output.Bytes()) {
				t.Fatalf("ahead=%t size=%d n=%d err=%v", ahead, size, n, err)
			}
		}
	}
}
func TestSnapshotReadAheadFailures(t *testing.T) {
	want := errors.New("read failed")
	var out bytes.Buffer
	n, err := copySnapshotAsset(t.Context(), &out, assetReader(func(p []byte) (int, error) { copy(p, "abc"); return 3, want }), 8, true)
	if n != 3 || !errors.Is(err, want) || out.String() != "abc" {
		t.Fatalf("n=%d err=%v output=%q", n, err, out.String())
	}
	for _, writer := range []assetWriter{
		func(p []byte) (int, error) { return 0, want },
		func(p []byte) (int, error) { return len(p) - 1, nil },
	} {
		if _, err := copySnapshotAsset(t.Context(), writer, bytes.NewReader(make([]byte, 100)), 8, true); err == nil {
			t.Fatal("accepted failed writer")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	writer := assetWriter(func(p []byte) (int, error) { cancel(); return len(p), nil })
	if _, err := copySnapshotAsset(ctx, writer, bytes.NewReader(make([]byte, 100)), 8, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if _, err := copySnapshotAsset(t.Context(), io.Discard, assetReader(func([]byte) (int, error) { return 0, nil }), 8, true); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("got %v", err)
	}
}
func TestSnapshotReadAheadBoundedAndJoined(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := make(chan struct{}, 8)
	reader := assetReader(func(p []byte) (int, error) {
		reads <- struct{}{}
		for i := range p {
			p[i] = 1
		}
		return len(p), nil
	})
	writer := assetWriter(func(p []byte) (int, error) {
		<-reads // current consumer buffer
		<-reads // only one further buffer can be read
		select {
		case <-reads:
			t.Error("read beyond two-buffer bound")
		default:
		}
		cancel()
		return 0, context.Canceled
	})
	if _, err := copySnapshotAsset(ctx, writer, reader, 8, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// The copy has joined its reader, so the channel is stable now.
	if len(reads) != 0 {
		t.Fatal("reader continued after cancellation")
	}
}

func TestLocalAssetOpenRejectsEscapingSymlink(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "asset")
	if err := os.WriteFile(target, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "link")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	file, err := openLocalFile(path, os.O_RDONLY, 0)
	if err == nil {
		if closeErr := file.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal("opened asset outside its parent")
	}
}
