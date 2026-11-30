// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package contentdigest

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// These fixed vectors were independently calculated with Python hashlib and
// struct.pack using the documented byte representation, not this implementation.
func TestNonzeroDigestVectors(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload []byte
		want    string
	}{
		{"empty", nil, "cf8fe3592f28387811dd57b3fc119c5d0ee9ac460bf8fdb6269626943c6fa42a"},
		{"zero-byte", make([]byte, 1), "6dbab1ffa4763ca4b065e24e3c52065e20f2355a599ca0407188954be8fc1318"},
		{"zero-block", make([]byte, BlockSize), "e564f5318e5e58a313e7f6544001e8b884a5aa46872019fdea03bb0f18121ce1"},
		{"zero-tail", make([]byte, BlockSize+1), "4982f6ae69598f8164e0a9582ef5cb9ed7104871c83b2c8bb91d48723d59d9b3"},
		{"one-byte", []byte("a"), "44de70b0af849063b59378fb5a7ffe902c4e16140281631b289878636fa58e48"},
		{"boundary", append(make([]byte, BlockSize-1), 'a', 'b'), "586984508c3364a30c48cf30cb1fa9791759191c1b6d7f9b436bb16adc1cd102"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, chunk := range []int{1, 4093, BlockSize - 1, BlockSize + 1} {
				w, err := New(Nonzero, int64(len(test.payload)))
				if err != nil {
					t.Fatal(err)
				}
				for offset := 0; offset < len(test.payload); offset += chunk {
					if _, err := w.Write(test.payload[offset:min(offset+chunk, len(test.payload))]); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					got, err := w.Sum()
					if err != nil || got != Nonzero+":"+test.want {
						t.Fatalf("chunk %d: digest = %s, %v; want %s", chunk, got, err, test.want)
					}
				}
			}
		})
	}
}

func TestDigestBindsLengthAndPosition(t *testing.T) {
	seen := make(map[string]bool)
	for _, payload := range [][]byte{{}, {0}, {'a', 0}, {0, 'a'}, {'a', 0, 0}, append(make([]byte, BlockSize), 'a', 0)} {
		got, err := Bytes(Nonzero, payload)
		if err != nil {
			t.Fatal(err)
		}
		if seen[got] {
			t.Fatal("distinct lengths or positions shared a digest")
		}
		seen[got] = true
	}
}

func TestDigestRequiresExactStreamLength(t *testing.T) {
	for _, algorithm := range []string{SHA256, Nonzero} {
		w, err := New(algorithm, 3)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("ab")); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Sum(); err == nil || err.Error() != "image content is 2 bytes; expected 3" {
			t.Fatalf("short stream: %v", err)
		}
		if _, err := w.Write([]byte("cd")); err == nil || err.Error() != "image content exceeds its declared size of 3 bytes" {
			t.Fatalf("long stream: %v", err)
		}
		if _, err := w.Write([]byte("c")); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Sum(); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(nil); err == nil || err.Error() != "image content digest is already finalized" {
			t.Fatalf("finalized stream: %v", err)
		}
	}
}

func TestSkipZerosMatchesAllocatedBytes(t *testing.T) {
	for _, prefix := range []int{0, 1, 4093, BlockSize - 1, BlockSize + 3} {
		for _, hole := range []int{0, 1, 4096, BlockSize - 1, 3*BlockSize + 13} {
			payload := make([]byte, prefix+hole+19)
			for index := 0; index < prefix; index++ {
				payload[index] = byte(index%251 + 1)
			}
			copy(payload[prefix+hole:], "suffix")
			want, err := Bytes(Nonzero, payload)
			if err != nil {
				t.Fatal(err)
			}
			w, err := New(Nonzero, int64(len(payload)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(payload[:prefix]); err != nil {
				t.Fatal(err)
			}
			if err := w.SkipZeros(int64(hole)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(payload[prefix+hole:]); err != nil {
				t.Fatal(err)
			}
			got, err := w.Sum()
			if err != nil || got != want {
				t.Fatalf("prefix %d / hole %d: %s, %v; want %s", prefix, hole, got, err, want)
			}
		}
	}
}

func TestFileDigestMatchesDenseSparseAndFallback(t *testing.T) {
	payload := make([]byte, 3*BlockSize+17)
	copy(payload[4093:], "page-boundary")
	copy(payload[BlockSize-3:], "block-boundary")
	copy(payload[2*BlockSize+11:], "data")
	root := t.TempDir()
	dense, sparse := filepath.Join(root, "dense"), filepath.Join(root, "sparse")
	if err := os.WriteFile(dense, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(sparse)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int64{4093, BlockSize - 3, 2*BlockSize + 11} {
		if _, err := file.WriteAt(payload[offset:offset+17], offset); err != nil {
			t.Fatal(errors.Join(err, file.Close()))
		}
	}
	if err := file.Truncate(int64(len(payload))); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, algorithm := range []string{SHA256, Nonzero} {
		want, err := Bytes(algorithm, payload)
		if err != nil {
			t.Fatal(err)
		}
		if algorithm == SHA256 && want != fmt.Sprintf("sha256:%x", sha256.Sum256(payload)) {
			t.Fatal("legacy SHA-256 changed")
		}
		for _, path := range []string{dense, sparse} {
			size, got, err := File(t.Context(), path, algorithm)
			if err != nil || got != want || size != int64(len(payload)) {
				t.Fatalf("file digest = %d, %s, %v; want %s", size, got, err, want)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, unsupported := range []error{unix.EINVAL, unix.ENOTSUP, unix.ENOSYS} {
				_, got, err := digestFile(t.Context(), file, algorithm, func(int, int64, int) (int64, error) { return 0, unsupported })
				if err != nil || got != want {
					t.Fatal(errors.Join(fmt.Errorf("fallback = %s, %w; want %s", got, err, want), file.Close()))
				}
			}
			calls := 0
			_, got, err = digestFile(t.Context(), file, algorithm, func(_ int, offset int64, whence int) (int64, error) {
				calls++
				if calls > 2 {
					return 0, unix.ENOTSUP
				}
				if whence == unix.SEEK_DATA {
					return offset, nil
				}
				return 4096, nil
			})
			if err != nil || got != want {
				t.Fatal(errors.Join(fmt.Errorf("partial fallback = %s, %w; want %s", got, err, want), file.Close()))
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestFileDigestPreservesExtentErrorsAndCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	_, _, err = digestFile(t.Context(), file, Nonzero, func(int, int64, int) (int64, error) { return 0, unix.EIO })
	if !errors.Is(err, unix.EIO) {
		t.Fatalf("extent error lost its cause: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := File(ctx, path, Nonzero); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestAllHoleFileAndInvalidDigest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hole")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(BlockSize + 1); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	_, got, err := File(t.Context(), path, Nonzero)
	const want = Nonzero + ":4982f6ae69598f8164e0a9582ef5cb9ed7104871c83b2c8bb91d48723d59d9b3"
	if err != nil || got != want {
		t.Fatalf("all-hole digest = %s, %v", got, err)
	}
	for _, digest := range []string{"", "md5:abcd", "sha256:abcd", Nonzero + ":" + string(make([]byte, 64))} {
		if _, err := Algorithm(digest); err == nil {
			t.Fatalf("accepted invalid digest %q", digest)
		}
	}
}

func TestFileDigestRejectsSizeChangesDuringExtentTraversal(t *testing.T) {
	for _, size := range []int64{1, 2 * BlockSize} {
		path := filepath.Join(t.TempDir(), "changing")
		if err := os.WriteFile(path, make([]byte, BlockSize), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _, digestErr := digestFile(t.Context(), file, Nonzero, func(int, int64, int) (int64, error) {
			if err := file.Truncate(size); err != nil {
				return 0, err
			}
			return 0, unix.ENXIO
		})
		closeErr := file.Close()
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if digestErr == nil || digestErr.Error() != "image content size changed during verification" {
			t.Fatalf("size %d: %v", size, digestErr)
		}
	}
}

func TestNonzeroDigestRejectsInvalidZeroRanges(t *testing.T) {
	for _, count := range []int64{-1, 4} {
		w, err := New(Nonzero, 3)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.SkipZeros(count); err == nil || err.Error() != "zero range is outside the declared image content size" {
			t.Fatalf("SkipZeros(%d) = %v", count, err)
		}
	}
	w, err := New(SHA256, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SkipZeros(1); err == nil || err.Error() != "zero skipping requires the nonzero-block content digest" {
		t.Fatalf("legacy skip = %v", err)
	}
	for _, test := range []struct {
		algorithm string
		size      int64
		want      string
	}{
		{Nonzero, -1, "image content size must not be negative"},
		{"unknown", 0, "unsupported image content digest algorithm"},
	} {
		if _, err := New(test.algorithm, test.size); err == nil || err.Error() != test.want {
			t.Fatalf("New = %v; want %s", err, test.want)
		}
	}
}
