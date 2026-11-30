// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveImageBuilderKeepsConcurrentRequestDiagnosticsSeparate(t *testing.T) {
	bin := t.TempDir()
	// This fixture only prints diagnostic records; it never invokes Packer or
	// starts a guest. Inspection fails before any later image-build effects.
	script := "#!/bin/sh\nprintf 'nested stderr for %s\\n' \"$PWD\" >&2\nprintf '1000,,ui,error,recipe rejected for %s' \"$PWD\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "packer"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	factory := NewLiveRuntimeFactory()
	type request struct {
		runtime   Runtime
		directory string
		stdout    bytes.Buffer
		stderr    bytes.Buffer
	}
	requests := make([]request, 2)
	for i := range requests {
		request := &requests[i]
		request.directory = t.TempDir()
		if err := os.WriteFile(filepath.Join(request.directory, "Image.pkr.hcl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		runtime, err := factory(t.Context(), Scope{
			StateDir: t.TempDir(), WorkingDir: request.directory, DaemonRequest: true,
			Stdout: &request.stdout, Stderr: &request.stderr,
		})
		if err != nil {
			t.Fatal(err)
		}
		request.runtime = runtime
		t.Cleanup(func() {
			if err := runtime.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	results := make(chan error, len(requests))
	for i := range requests {
		go func() {
			request := &requests[i]
			_, err := request.runtime.Images.Build(t.Context(), BuildImageRequest{Tag: "test/image", Directory: request.directory})
			results <- err
		}()
	}
	for range requests {
		if err := <-results; err == nil || !strings.Contains(err.Error(), "image recipe inspection failed") {
			t.Errorf("build failure = %v", err)
		}
	}
	for i := range requests {
		request := &requests[i]
		want := "nested stderr for " + request.directory + "\nrecipe rejected for " + request.directory + "\n"
		if request.stdout.Len() != 0 || request.stderr.String() != want {
			t.Fatalf("request %d stdout/stderr = %q / %q, want stderr %q", i, request.stdout.String(), request.stderr.String(), want)
		}
	}
}
