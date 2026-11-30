// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package librarybuilder

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type failingRunner struct {
	err    error
	output string
	specs  []subprocess.Spec
}

func (r *failingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	return r.err
}

func (r *failingRunner) Output(_ context.Context, spec subprocess.Spec) ([]byte, error) {
	r.specs = append(r.specs, spec)
	if r.err == nil {
		return []byte(r.output), nil
	}
	return nil, &subprocess.Failure{Err: r.err, Output: r.output}
}

func TestLiveClassifiesCommandFailure(t *testing.T) {
	cause := errors.New("fixture failure")
	client := &Live{runner: &failingRunner{err: cause}}
	err := client.Run(t.Context(), "library image build failed", "/repo/build/bin/vm", "image", "build")
	want := "library image build failed\n" +
		"  command: /repo/build/bin/vm\n" +
		"  system error: fixture failure"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || !errors.Is(err, cause) {
		t.Fatalf("classification/cause = %v", err)
	}
}

func TestLiveResolvesRegistryArtifactDigest(t *testing.T) {
	runner := &failingRunner{output: "Name: fixture\nDigest: sha256:" + strings.Repeat("a", 64) + "\n"}
	artifact, err := (&Live{runner: runner}).ResolveArtifact(t.Context(), "nvcr.io/team/library-dhcp:inputs-hash")
	if err != nil {
		t.Fatal(err)
	}
	if !artifact.Found || artifact.Digest != "sha256:"+strings.Repeat("a", 64) {
		t.Fatalf("artifact = %#v", artifact)
	}
	want := subprocess.Spec{Operation: "inspect library artifact", Executable: "docker", Arguments: []string{"buildx", "imagetools", "inspect", "nvcr.io/team/library-dhcp:inputs-hash"}}
	if !reflect.DeepEqual(runner.specs, []subprocess.Spec{want}) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, []subprocess.Spec{want})
	}
}

func TestLiveClassifiesMissingRegistryArtifact(t *testing.T) {
	runner := &failingRunner{err: errors.New("exit status 1"), output: "manifest unknown: not found"}
	artifact, err := (&Live{runner: runner}).ResolveArtifact(t.Context(), "nvcr.io/team/library-dhcp:inputs-hash")
	if err != nil || artifact.Found {
		t.Fatalf("artifact/error = %#v/%v", artifact, err)
	}
}

func TestLiveClassifiesRegistryInspectionFailure(t *testing.T) {
	cause := errors.New("exit status 17")
	runner := &failingRunner{err: cause, output: "registry authorization failed"}
	_, err := (&Live{runner: runner}).ResolveArtifact(t.Context(), "nvcr.io/team/library-dhcp:inputs-hash")
	want := "reusable-library registry artifact could not be inspected\n" +
		"  remote reference: nvcr.io/team/library-dhcp:inputs-hash\n" +
		"  system error: registry authorization failed: exit status 17"
	if err == nil || err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestLiveRejectsInvalidRegistryDigest(t *testing.T) {
	runner := &failingRunner{output: "Name: fixture\nDigest: latest\n"}
	_, err := (&Live{runner: runner}).ResolveArtifact(t.Context(), "nvcr.io/team/library-dhcp:inputs-hash")
	want := "reusable-library registry returned an invalid manifest digest\n" +
		"  remote reference: nvcr.io/team/library-dhcp:inputs-hash\n" +
		"  observed digest: missing"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}
