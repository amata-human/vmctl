// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/registrychunk"
	"github.com/NVIDIA/vmctl/internal/stackbundle"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestSnapshotSlicesRoundTrip(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(fmt.Sprint(protected), func(t *testing.T) {
			source := fixture(t, "snapshot-data-")
			if protected {
				encrypted := filepath.Join(t.TempDir(), "encrypted")
				if err := stackbundle.Protect(t.Context(), source, encrypted, "test password"); err != nil {
					t.Fatal(err)
				}
				source = encrypted
			}
			before, err := stackbundle.Read(t.Context(), source)
			if err != nil {
				t.Fatal(err)
			}
			files, err := chunks(before)
			if err != nil {
				t.Fatal(err)
			}
			ref := localRegistry(t)
			client := Client{}
			const sliceSize = 32
			if _, err := client.push(t.Context(), ref, source, false, sliceSize); err != nil {
				t.Fatal(err)
			}
			image, err := remote.Image(ref)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := image.Manifest()
			if err != nil {
				t.Fatal(err)
			}
			if manifest.ArtifactType != chunkedArtifactType || len(manifest.Layers) <= len(files) {
				t.Fatalf("snapshot was not sliced: %#v", manifest)
			}
			for _, layer := range manifest.Layers {
				if layer.Size > sliceSize {
					t.Fatalf("oversized blob: %d", layer.Size)
				}
			}
			destination := filepath.Join(t.TempDir(), "pulled")
			if _, err := client.Pull(t.Context(), ref, destination); err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				want, err := os.ReadFile(filepath.Join(source, file.Path))
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(destination, file.Path))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("changed snapshot file %s", file.Path)
				}
			}
			if protected {
				plain := filepath.Join(t.TempDir(), "plain")
				if err := stackbundle.Unprotect(t.Context(), destination, plain, "test password"); err != nil {
					t.Fatal(err)
				}
			}
			// Removing a physical slice must fail without publishing a destination.
			layers, err := image.Layers()
			if err != nil {
				t.Fatal(err)
			}
			config, err := image.RawConfigFile()
			if err != nil {
				t.Fatal(err)
			}
			for i, layer := range layers {
				layers[i] = encodedTestLayer{layer}
			}
			reordered := append([]v1.Layer(nil), layers...)
			reordered[0], reordered[1] = reordered[1], reordered[0]
			for label, invalid := range map[string][]v1.Layer{"missing": layers[:len(layers)-1], "reordered": reordered} {
				base, err := mutate.AppendLayers(empty.Image, invalid...)
				if err != nil {
					t.Fatal(err)
				}
				broken := checkpointImage{Image: mutate.MediaType(base, types.OCIManifestSchema1), config: config, artifact: chunkedArtifactType}
				if err := remote.Write(ref, broken); err != nil {
					t.Fatal(err)
				}
				bad := filepath.Join(t.TempDir(), label)
				if _, err := client.Pull(t.Context(), ref, bad); err == nil {
					t.Fatalf("accepted %s slices", label)
				} else if strings.Contains(err.Error(), "unsupported stack artifact") {
					t.Fatalf("did not reach slice validation: %v", err)
				}
				if _, err := os.Stat(bad); !os.IsNotExist(err) {
					t.Fatalf("published invalid snapshot: %v", err)
				}
			}
		})
	}
}

func TestEncodedSliceBoundaries(t *testing.T) {
	for _, size := range []int{0, 31, 32, 33, 64, 65} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			data := bytes.Repeat([]byte{0x91}, size)
			path := filepath.Join(t.TempDir(), "encoded")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			original := fileLayer{raw: true, path: path, size: int64(size), hash: digest(data), diff: digest(data)}
			layers, err := splitLayer(t.Context(), original, 32)
			if err != nil {
				t.Fatal(err)
			}
			expected := (size + 31) / 32
			if expected == 0 {
				expected = 1
			}
			if len(layers) != expected {
				t.Fatalf("got %d slices, want %d", len(layers), expected)
			}
			var reconstructed []byte
			for _, layer := range layers {
				reader, err := layer.Compressed()
				if err != nil {
					t.Fatal(err)
				}
				part, readErr := io.ReadAll(reader)
				closeErr := reader.Close()
				if readErr != nil || closeErr != nil {
					t.Fatalf("read=%v close=%v", readErr, closeErr)
				}
				hash, err := layer.Digest()
				if err != nil {
					t.Fatal(err)
				}
				if hash != digest(part) {
					t.Fatal("incorrect slice digest")
				}
				reconstructed = append(reconstructed, part...)
			}
			if !bytes.Equal(data, reconstructed) {
				t.Fatal("slices changed content")
			}
		})
	}
}

func TestSnapshotTransportValidation(t *testing.T) {
	files := []stackbundle.File{{Path: "payload"}}
	valid := chunkTransport{ChunkSize: 32, EncodedSizes: []int64{33}}
	descriptors := []v1.Descriptor{{Size: 32}, {Size: 1}}
	for _, test := range []struct {
		name        string
		transport   chunkTransport
		descriptors []v1.Descriptor
	}{
		{"missing", valid, descriptors[:1]},
		{"extra", valid, append(append([]v1.Descriptor{}, descriptors...), v1.Descriptor{Size: 1})},
		{"wrong-size", valid, []v1.Descriptor{{Size: 31}, {Size: 2}}},
		{"zero-size", chunkTransport{ChunkSize: 0, EncodedSizes: []int64{33}}, descriptors},
		{"too-large", chunkTransport{ChunkSize: registrychunk.PayloadSize + 1, EncodedSizes: []int64{33}}, descriptors},
		{"negative", chunkTransport{ChunkSize: 32, EncodedSizes: []int64{-1}}, descriptors},
		{"missing-file", chunkTransport{ChunkSize: 32}, descriptors},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := transportCounts(&test.transport, files, test.descriptors); err == nil {
				t.Fatalf("accepted invalid transport: %+v; descriptors: %+v", test.transport, test.descriptors)
			}
		})
	}
}

// Transport blobs have no container rootfs or image-config diff IDs.
type encodedTestLayer struct{ v1.Layer }

func (l encodedTestLayer) DiffID() (v1.Hash, error) { return l.Digest() }

func TestSnapshotSliceDiagnostic(t *testing.T) {
	_, cause := transportCounts(&chunkTransport{ChunkSize: 32, EncodedSizes: []int64{33}}, []stackbundle.File{{Path: "payload.age"}}, []v1.Descriptor{{Size: 31}, {Size: 2}})
	if cause == nil {
		t.Fatal("accepted incorrect slice size")
	}
	ref, err := name.ParseReference("nvcr.io/example/stack:test")
	if err != nil {
		t.Fatal(err)
	}
	got := failure("pull", ref, cause)
	want := "stack bundle pull failed\n  reference: nvcr.io/example/stack:test\n  system error: stack artifact slice size does not match for payload.age: expected 32, received 31"
	if got.Error() != want || !errors.Is(got, cause) {
		t.Fatalf("diagnostic = %q; want %q", got.Error(), want)
	}
}
