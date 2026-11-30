// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package deviceregistry

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func bundle(t *testing.T, arch string) deviceartifact.Bundle {
	t.Helper()
	b, err := devicetest.Bundle(arch)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func registryFixture(t *testing.T) (Client, name.Tag) {
	t.Helper()
	s := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(s.Close)
	ref, err := name.NewTag(strings.TrimPrefix(s.URL, "http://")+"/devices/simple:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	return Client{}, ref
}

func TestMultiPlatformRoundTripAndRemoteList(t *testing.T) {
	c, ref := registryFixture(t)
	a, b := bundle(t, "amd64"), bundle(t, "arm64")
	digest, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{a, b}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []deviceartifact.Bundle{a, b} {
		got, err := c.Pull(t.Context(), ref.Context().Digest(digest), want.Metadata.Platform)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Library, want.Library) || got.Metadata.Platform != want.Metadata.Platform || got.Metadata.Runtime.Frontend != "vmctl-pci-v2" {
			t.Fatal("package changed during round trip")
		}
		if _, err := deviceartifact.ValidateCached(got.Config, got.Manifest, got.Library, got.Digest); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := c.List(t.Context(), ref.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Reference != ref.Name() || entries[0].Metadata.Version != "1.0.0" {
		t.Fatalf("entries=%+v", entries)
	}
	if _, err := c.Pull(t.Context(), ref, deviceartifact.Platform{OS: "linux", Architecture: "riscv64"}); err == nil {
		t.Fatal("unsupported host selected a package")
	}
}

func TestPushProtectsExistingTagAndDigestStaysUsable(t *testing.T) {
	c, ref := registryFixture(t)
	b := bundle(t, "amd64")
	digest, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false); err != nil || again != digest {
		t.Fatalf("idempotent push=%s,%v", again, err)
	}
	b.Metadata.Version = "2.0.0"
	if _, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false); err == nil {
		t.Fatal("existing tag replaced")
	}
	if _, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{b}, true); err != nil {
		t.Fatal(err)
	}
	old, err := c.Pull(t.Context(), ref.Context().Digest(digest), b.Metadata.Platform)
	if err != nil {
		t.Fatal(err)
	}
	if old.Metadata.Version != "1.0.0" {
		t.Fatal("immutable digest changed")
	}
	if _, err := c.Push(t.Context(), ref.Context().Digest(digest), []deviceartifact.Bundle{b}, false); err == nil {
		t.Fatal("push by digest accepted")
	}
}

func TestPackageRejectsWrongHostAndMismatchedRelease(t *testing.T) {
	c, ref := registryFixture(t)
	a, b := bundle(t, "amd64"), bundle(t, "arm64")
	if _, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{a}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pull(t.Context(), ref, b.Metadata.Platform); err == nil || !strings.Contains(err.Error(), "incompatible with this host") {
		t.Fatalf("wrong-host error=%v", err)
	}
	b.Metadata.Version = "2.0.0"
	if _, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{a, b}, true); err == nil || err.Error() != "device package variants must describe the same release" {
		t.Fatalf("mismatch error=%v", err)
	}
}

func TestPullRejectsCorruptedBlob(t *testing.T) {
	base := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	var corrupt atomic.Bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if corrupt.Load() && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		base.ServeHTTP(w, r)
	}))
	defer s.Close()
	ref, err := name.NewTag(strings.TrimPrefix(s.URL, "http://")+"/simple:1.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	b := bundle(t, "amd64")
	c := Client{}
	if _, err := c.Push(t.Context(), ref, []deviceartifact.Bundle{b}, false); err != nil {
		t.Fatal(err)
	}
	corrupt.Store(true)
	if _, err := c.Pull(t.Context(), ref, b.Metadata.Platform); err == nil {
		t.Fatal("failed blob download accepted")
	}
}

func TestRegistryDiagnosticPreservesCauseWithoutCredentials(t *testing.T) {
	ref, err := name.NewTag("nvcr.io/org/device:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	cause := &transport.Error{StatusCode: http.StatusUnauthorized}
	got := registryError("pull", ref, cause)
	const want = "device package pull failed\n  reference: nvcr.io/org/device:1.0.0\n  registry status: 401\n  hint: run 'vm image login' for this registry and check repository permissions"
	if got.Error() != want || !errors.Is(got, cause) {
		t.Fatalf("diagnostic=%v", got)
	}
	var d *diagnostic.Error
	if !errors.As(got, &d) || d.Code != diagnostic.CodePermission {
		t.Fatal("wrong error classification")
	}
}

func TestManifestMustIdentifyADeviceArtifact(t *testing.T) {
	c, ref := registryFixture(t)
	b := bundle(t, "amd64")
	img, err := encode(b)
	if err != nil {
		t.Fatal(err)
	}
	// A standard image with otherwise valid payload/config must not be accepted.
	if err := remote.Write(ref, img.(image).Image); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Pull(t.Context(), ref, b.Metadata.Platform); err == nil {
		t.Fatal("ordinary image accepted as device")
	}
}

func TestPullLegacyGzipPackage(t *testing.T) {
	c, ref := registryFixture(t)
	b := bundle(t, "amd64")
	var payload bytes.Buffer
	gz := gzip.NewWriter(&payload)
	archive := tar.NewWriter(gz)
	if err := archive.WriteHeader(&tar.Header{Name: "device.so", Mode: 0600, Size: int64(len(b.Library))}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write(b.Library); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(archive.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	base, err := mutate.AppendLayers(empty.Image, static.NewLayer(payload.Bytes(), deviceartifact.LegacyLayerMediaType))
	if err != nil {
		t.Fatal(err)
	}
	config, err := deviceartifact.Encode(b.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	legacy := image{Image: mutate.MediaType(base, types.OCIManifestSchema1), config: config}
	if err := remote.Write(ref, legacy, c.options(t.Context())...); err != nil {
		t.Fatal(err)
	}
	got, err := c.Pull(t.Context(), ref, b.Metadata.Platform)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Library, b.Library) {
		t.Fatal("legacy library changed")
	}
	if _, err := deviceartifact.ValidateCached(got.Config, got.Manifest, got.Library, got.Digest); err != nil {
		t.Fatal(err)
	}
}
