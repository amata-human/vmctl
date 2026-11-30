// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package commandlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestPruneFailureBundlesRemovesOnlyBundlesAndIsIdempotent(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "image-build")
	_, first := BeginFailureBundle(t.Context(), directory, "image build", nil)
	firstPath := failureBundlePath(t, first.Finish(errors.New("first failure")))
	_, second := BeginFailureBundle(t.Context(), directory, "image build", nil)
	secondPath := failureBundlePath(t, second.Finish(errors.New("second failure")))
	for _, name := range []string{"notes.txt", "packer-debug.log", "image-build-unfinished.tmp"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	nested := filepath.Join(directory, "image-build-directory.log")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nested, "image-build-nested.log")
	if err := os.WriteFile(nestedFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.log")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "image-build-symlink.log")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneFailureBundles(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{firstPath, secondPath}; !reflect.DeepEqual(removed, want) {
		t.Fatalf("removed = %v, want %v", removed, want)
	}
	for _, path := range removed {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pruned bundle still exists: %s: %v", path, err)
		}
	}
	for _, path := range []string{outside, link, nestedFile, filepath.Join(directory, "notes.txt"), filepath.Join(directory, "packer-debug.log"), filepath.Join(directory, "image-build-unfinished.tmp")} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Fatalf("unrelated artifact changed: %s: data=%q, error=%v", path, data, err)
		}
	}
	if removed, err := PruneFailureBundles(t.Context(), directory); err != nil || len(removed) != 0 {
		t.Fatalf("repeat prune = %v, %v", removed, err)
	}
}

func TestPruneFailureBundlesDoesNotCreateMissingDirectory(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "missing")
	directory := filepath.Join(parent, "image-build")
	if removed, err := PruneFailureBundles(t.Context(), directory); err != nil || len(removed) != 0 {
		t.Fatalf("missing-directory prune = %v, %v", removed, err)
	}
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prune created missing directories: %v", err)
	}
}

func TestPruneFailureBundlesRejectsUnsafeDirectory(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(t *testing.T, directory string) string
		problem string
	}{
		{"permissions", func(t *testing.T, directory string) string {
			if err := os.Chmod(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			return directory
		}, "permissions are not 0700"},
		{"symlink", func(t *testing.T, directory string) string {
			link := filepath.Join(t.TempDir(), "linked-directory")
			if err := os.Symlink(directory, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, "path contains a symbolic link"},
		{"ancestor symlink", func(t *testing.T, directory string) string {
			link := filepath.Join(t.TempDir(), "linked-parent")
			if err := os.Symlink(filepath.Dir(directory), link); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(link, filepath.Base(directory))
		}, "path contains a symbolic link"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "image-build")
			_, bundle := BeginFailureBundle(t.Context(), directory, "image build", nil)
			path := failureBundlePath(t, bundle.Finish(errors.New("build failure")))
			unsafeDirectory := test.prepare(t, directory)
			removed, err := PruneFailureBundles(t.Context(), unsafeDirectory)
			want := "image build failure bundles could not be pruned\n  failure bundle directory: " + unsafeDirectory + "\n  system error: failure bundle directory " + test.problem
			if err == nil || err.Error() != want || diagnostic.Primary(err) == nil || len(removed) != 0 {
				t.Fatalf("unsafe-directory prune = %v, %v; want %q", removed, err, want)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("unsafe-directory prune removed a bundle: %v", err)
			}
		})
	}
}

func TestPruneDirectoryValidationRejectsUnexpectedOwner(t *testing.T) {
	_, _, err := validateDirectory(t.TempDir(), os.Geteuid()+1, false, "failure bundle directory")
	if err == nil || err.Error() != "failure bundle directory is not owned by the current user" {
		t.Fatalf("owner error = %v", err)
	}
}

func TestPruneFailureBundlesPreservesCanceledCause(t *testing.T) {
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	removed, err := PruneFailureBundles(ctx, directory)
	want := "image build failure bundles could not be pruned\n  failure bundle directory: " + directory + "\n  system error: context canceled"
	if !errors.Is(err, context.Canceled) || err.Error() != want || len(removed) != 0 {
		t.Fatalf("canceled prune = %v, %v; want %q", removed, err, want)
	}
}

type cancelAfterRemovalContext struct {
	context.Context
	path   string
	cancel context.CancelFunc
	t      *testing.T
}

func (c cancelAfterRemovalContext) Err() error {
	if _, err := os.Lstat(c.path); errors.Is(err, os.ErrNotExist) {
		c.cancel()
	} else if err != nil {
		c.t.Fatalf("inspect prune progress: %v", err)
	}
	return c.Context.Err()
}

func TestPruneFailureBundlesReturnsPartialResultsAfterCancellation(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "image-build")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(directory, "image-build-first.log")
	second := filepath.Join(directory, "image-build-second.log")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	removed, err := PruneFailureBundles(cancelAfterRemovalContext{Context: ctx, path: first, cancel: cancel, t: t}, directory)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(removed, []string{first}) {
		t.Fatalf("partially canceled prune = %v, %v", removed, err)
	}
	if _, err := os.Lstat(second); err != nil {
		t.Fatalf("prune continued after cancellation: %v", err)
	}
}

type blockedBundleError struct {
	started chan struct{}
	release chan struct{}
}

func (e blockedBundleError) Error() string {
	close(e.started)
	<-e.release
	return "build failed"
}

func TestPruneFailureBundlesWaitsForConcurrentPersistence(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "image-build")
	_, bundle := BeginFailureBundle(t.Context(), directory, "image build", nil)
	cause := blockedBundleError{started: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(cause.release) }) }
	defer release()
	type result struct {
		paths []string
		err   error
	}
	persisted := make(chan result, 1)
	go func() {
		path, err := bundle.persist(cause)
		persisted <- result{paths: []string{path}, err: err}
	}()
	select {
	case <-cause.started:
	case failed := <-persisted:
		t.Fatalf("persistence stopped before writing: %v", failed.err)
	}
	pruned := make(chan result, 1)
	go func() {
		paths, err := PruneFailureBundles(t.Context(), directory)
		pruned <- result{paths: paths, err: err}
	}()
	select {
	case early := <-pruned:
		t.Fatalf("prune completed while a bundle was being written: %v, %v", early.paths, early.err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	written, removed := <-persisted, <-pruned
	if written.err != nil || removed.err != nil || !reflect.DeepEqual(written.paths, removed.paths) {
		t.Fatalf("concurrent persistence = %v; prune = %v", written, removed)
	}
	if len(removed.paths) != 1 || !strings.HasSuffix(removed.paths[0], ".log") {
		t.Fatalf("unexpected pruned bundle paths: %v", removed.paths)
	}
}
