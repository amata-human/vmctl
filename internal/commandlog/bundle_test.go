// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package commandlog

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func failureBundlePath(t *testing.T, err error) string {
	t.Helper()
	primary := diagnostic.Primary(err)
	if primary != nil {
		for _, field := range primary.Fields {
			if field.Label == "failure bundle" {
				return field.Value
			}
		}
	}
	t.Fatalf("missing failure bundle path: %v", err)
	return ""
}

func readFailureBundle(t *testing.T, err error) string {
	t.Helper()
	data, readErr := os.ReadFile(failureBundlePath(t, err))
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(data)
}

func TestFailureBundlePreservesPreflightCauseAndPrivateArtifact(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "failures", "image-build")
	ctx, bundle := BeginFailureBundle(t.Context(), directory, "image build", nil)
	SetFailurePhase(ctx, "resolve parent")
	cause := &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "parent image is unavailable"}
	err := bundle.Finish(cause)
	if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeNotFound) {
		t.Fatalf("primary cause changed: %v", err)
	}
	path := failureBundlePath(t, err)
	for name, want := range map[string]os.FileMode{directory: 0o700, path: 0o600} {
		info, statErr := os.Stat(name)
		if statErr != nil {
			t.Fatal(statErr)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s permissions = %o, want %o", name, info.Mode().Perm(), want)
		}
	}
	text := readFailureBundle(t, err)
	if !strings.Contains(text, "phase: resolve parent") || !strings.Contains(text, cause.Summary) {
		t.Fatalf("missing preflight diagnostic: %s", text)
	}
	if strings.Count(err.Error(), cause.Summary) != 1 || strings.Count(err.Error(), "failure bundle:") != 1 {
		t.Fatalf("terminal diagnostic was duplicated: %v", err)
	}
}

func TestSuccessfulBuildDoesNotPersistFailureBundle(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "failures")
	_, bundle := BeginFailureBundle(t.Context(), directory, "image build", nil)
	if err := bundle.Finish(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful build created failure directory: %v", err)
	}
}

func TestFailureBundlePersistsAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ctx, bundle := BeginFailureBundle(ctx, filepath.Join(t.TempDir(), "failures"), "image build", nil)
	SetFailurePhase(ctx, "packer initialize")
	cancel()
	err := bundle.Finish(ctx.Err())
	if !errors.Is(err, context.Canceled) || !strings.Contains(readFailureBundle(t, err), "context canceled") {
		t.Fatalf("canceled build diagnostics lost: %v", err)
	}
}

func TestFailureBundleKeepsBoundedPrefixAndTail(t *testing.T) {
	_, bundle := BeginFailureBundle(t.Context(), filepath.Join(t.TempDir(), "failures"), "image build", nil)
	output := NewBuffer(maximumBundleOutput * 4)
	if _, err := io.WriteString(output, "TRANSCRIPT-BEGIN\n"+strings.Repeat("x", maximumBundleOutput*2)+"\nTRANSCRIPT-END\n"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	bundle.Record(Command{Operation: "packer build", Executable: "packer"}, now, now, nil, output.Snapshot(), errors.New("builder failed"))
	err := bundle.Finish(errors.New("build failed"))
	path := failureBundlePath(t, err)
	info, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if limit := int64(maximumBundleOutput + maximumBundleDiagnostic + 1024); info.Size() > limit {
		t.Fatalf("bundle size = %d, limit = %d", info.Size(), limit)
	}
	text := readFailureBundle(t, err)
	for _, marker := range []string{"TRANSCRIPT-BEGIN", "TRANSCRIPT-END", "omitted"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("truncated bundle missing %q", marker)
		}
	}
}

func TestFailureBundleBoundsDiagnosticWithExplicitOmission(t *testing.T) {
	_, bundle := BeginFailureBundle(t.Context(), filepath.Join(t.TempDir(), "failures"), "image build", nil)
	err := bundle.Finish(errors.New("DIAGNOSTIC-BEGIN\n" + strings.Repeat("x", maximumBundleDiagnostic*2) + "\nDIAGNOSTIC-END"))
	text := readFailureBundle(t, err)
	if len(text) > maximumBundleDiagnostic+1024 {
		t.Fatalf("oversized diagnostic bundle: %d bytes", len(text))
	}
	for _, marker := range []string{"DIAGNOSTIC-BEGIN", "DIAGNOSTIC-END", "diagnostic bytes]"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("truncated diagnostic missing %q", marker)
		}
	}
}

func TestFailureBundleRetainsMostRecentFailuresByCompletion(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "failures")
	_, slow := BeginFailureBundle(t.Context(), directory, "image build", nil)
	slow.started = time.Now().Add(-24 * time.Hour)
	for index := 0; index < maximumRetainedBundles; index++ {
		_, bundle := BeginFailureBundle(t.Context(), directory, "image build", nil)
		failureBundlePath(t, bundle.Finish(errors.New("short build failed")))
	}
	slowPath := failureBundlePath(t, slow.Finish(errors.New("long build failed")))
	_, next := BeginFailureBundle(t.Context(), directory, "image build", nil)
	failureBundlePath(t, next.Finish(errors.New("later failure")))
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maximumRetainedBundles {
		t.Fatalf("retained bundles = %d, want %d", len(entries), maximumRetainedBundles)
	}
	if _, err := os.Stat(slowPath); err != nil {
		t.Fatalf("newly completed long build lost its bundle: %v", err)
	}
}

func TestFailureBundleWriteFailurePreservesPrimaryDiagnostic(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, bundle := BeginFailureBundle(t.Context(), filepath.Join(blocker, "failures"), "image build", nil)
	cause := &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "recipe is invalid"}
	err := bundle.Finish(cause)
	if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("bundle failure replaced original error: %v", err)
	}
	if strings.Contains(err.Error(), "failure bundle:") || !strings.Contains(err.Error(), "non-directory") {
		t.Fatalf("bundle write failure has an invalid path or missing reason: %v", err)
	}
}
