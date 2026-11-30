// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/name"
	registryserver "github.com/google/go-containerregistry/pkg/registry"
	registrytransport "github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func TestTransferServicePushesAndPullsPublishedImage(t *testing.T) {
	host := newTestRegistry(t)
	reference, err := ParseReference(host+"/team/worker:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	sourceDir := t.TempDir()
	sourceStore := state.MustNew(sourceDir)
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("registry image"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceImage, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "source-version", Tag: "demo/worker", DiskPath: disk,
		Format: "raw", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	imageService := vmimage.NewImageService(sourceStore, nil, nil)
	service := NewTransferService(sourceDir, directOnlyImageTransfer{imageService})
	service.newTransport = func() (Transport, error) { return Service{}, nil }
	var pushProgress []TransferProgress
	metadata, err := service.Push(t.Context(), PushRequest{
		Target: sourceImage.Tag, Reference: reference,
		Progress: func(progress TransferProgress) { pushProgress = append(pushProgress, progress) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if metadata.VMHash != sourceImage.Hash || metadata.Arch != sourceImage.Arch || metadata.ManifestDigest == "" {
		t.Fatalf("push metadata = %#v", metadata)
	}
	wantPushProgress := []TransferProgress{
		{Phase: TransferExporting, Target: sourceImage.Tag, Reference: reference.Name()},
		{Phase: TransferPushing, Target: sourceImage.Tag, Reference: reference.Name()},
	}
	if !reflect.DeepEqual(pushProgress, wantPushProgress) {
		t.Fatalf("push progress = %#v, want %#v", pushProgress, wantPushProgress)
	}
	assertEmptyTransferWorkspace(t, sourceDir)

	pullReference, err := ParseReference(host+"/team/worker:v1", false)
	if err != nil {
		t.Fatal(err)
	}
	destinationDir := t.TempDir()
	destinationStore := state.MustNew(destinationDir)
	destinationImages := vmimage.NewImageService(destinationStore, nil, nil)
	destinationImages.Disks = &rawTransferInspector{}
	puller := NewTransferService(destinationDir, directOnlyImageTransfer{destinationImages})
	puller.newTransport = func() (Transport, error) { return Service{}, nil }
	var pullProgress []TransferProgress
	result, err := puller.Pull(t.Context(), PullRequest{
		Reference: pullReference,
		Progress:  func(progress TransferProgress) { pullProgress = append(pullProgress, progress) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Image.Tag != "worker" || result.Image.Hash != sourceImage.Hash || result.Metadata.ManifestDigest != metadata.ManifestDigest {
		t.Fatalf("pull result = %#v", result)
	}
	wantPullProgress := []TransferProgress{{Phase: TransferPulling, Reference: pullReference.Name()}}
	if !reflect.DeepEqual(pullProgress, wantPullProgress) {
		t.Fatalf("pull progress = %#v, want %#v", pullProgress, wantPullProgress)
	}
	assertEmptyTransferWorkspace(t, destinationDir)
}

// Registry transfers must use the verified disk chain directly. Local VMI
// export/import remains available, but is an unnecessary compression cycle here.
type directOnlyImageTransfer struct{ vmimage.ImageService }

func (directOnlyImageTransfer) WriteArtifact(context.Context, domain.Image, io.Writer) error {
	return errors.New("registry push must not write an intermediate VMI archive")
}

func (directOnlyImageTransfer) ImportArtifact(context.Context, vmimage.ArtifactImportRequest) (domain.Image, error) {
	return domain.Image{}, errors.New("registry pull must not import an intermediate VMI archive")
}

func TestTransferServiceInspectsWithoutImageStorage(t *testing.T) {
	reference := name.MustParseReference("registry.example.com/team/worker:v1")
	want := Metadata{VMHash: "sha256:" + strings.Repeat("a", 64), ManifestDigest: "sha256:" + strings.Repeat("b", 64)}
	transport := &fakeTransport{inspectMetadata: want}
	service := TransferService{
		PullTimeout:  time.Minute,
		newTransport: func() (Transport, error) { return transport, nil },
	}
	got, err := service.Inspect(t.Context(), InspectRequest{Reference: reference})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Inspect() = %#v, want %#v", got, want)
	}
}

func TestPushWithInferredDestinationRequiresMatchingLocalTag(t *testing.T) {
	const hashPrefix = "deadbeef"
	reference := name.MustParseReference("registry.example.com/deadbeef:latest")
	images := &fakeImageTransfer{image: domain.Image{Tag: "base", Current: true}}
	service := NewTransferService(t.TempDir(), images)
	service.newTransport = func() (Transport, error) {
		t.Fatal("opened registry transport before validating source tag")
		return nil, nil
	}
	_, err := service.Push(t.Context(), PushRequest{Target: hashPrefix, Reference: reference, RequireTargetTag: true})
	want := "image push requires a destination for this source\n  source image: deadbeef\n  resolved image tag: base\n  hint: provide a destination as the second argument, such as registry.example.com/team/image:tag"
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) || err.Error() != want {
		t.Fatalf("Push() error = %v, want %q", err, want)
	}
}

func TestTransferServiceClassifiesPushConflictAndCleansWorkspace(t *testing.T) {
	reference, err := ParseReference("registry.example.com/team/worker:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	images := &fakeImageTransfer{image: domain.Image{Tag: "base", Hash: "sha256:vm", Arch: "x86_64"}}
	transport := &fakeTransport{pushErr: &TagConflictError{Existing: "sha256:existing", Wanted: "sha256:wanted"}}
	service := NewTransferService(stateDir, images)
	service.newTransport = func() (Transport, error) { return transport, nil }

	_, err = service.Push(t.Context(), PushRequest{Target: "base", Reference: reference})
	const want = "image could not be pushed\n  remote reference: registry.example.com/team/worker:v1\n  existing manifest: sha256:existing\n  requested manifest: sha256:wanted\n  hint: retry with '--replace' to move the existing remote tag"
	if err == nil || err.Error() != want {
		t.Fatalf("Push() error = %q, want %q", err, want)
	}
	assertEmptyTransferWorkspace(t, stateDir)
}

func TestTransferServiceRendersClassifiedRegistryPushFailures(t *testing.T) {
	reference, err := ParseReference("registry.example.com/team/worker:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		cause error
		code  diagnostic.Code
		want  string
	}{
		{
			name: "permission denied",
			cause: &registrytransport.Error{StatusCode: http.StatusForbidden, Errors: []registrytransport.Diagnostic{{
				Code: registrytransport.DeniedErrorCode, Message: "server detail must not be rendered",
			}}},
			code: diagnostic.CodePermission,
			want: "image could not be pushed\n" +
				"  remote reference: registry.example.com/team/worker:v1\n" +
				"  registry response: HTTP 403 Forbidden\n" +
				"  registry error codes: DENIED\n" +
				"  hint: run 'vm image login registry.example.com' with credentials authorized for this repository",
		},
		{
			name: "rate limited",
			cause: &registrytransport.Error{StatusCode: http.StatusTooManyRequests, Errors: []registrytransport.Diagnostic{{
				Code: registrytransport.TooManyRequestsErrorCode,
			}}},
			code: diagnostic.CodeUnavailable,
			want: "image could not be pushed\n" +
				"  remote reference: registry.example.com/team/worker:v1\n" +
				"  registry response: HTTP 429 Too Many Requests\n" +
				"  registry error codes: TOOMANYREQUESTS\n" +
				"  hint: wait for the registry rate limit to reset and retry",
		},
		{
			name: "registry unavailable",
			cause: &registrytransport.Error{StatusCode: http.StatusServiceUnavailable, Errors: []registrytransport.Diagnostic{{
				Code: registrytransport.UnavailableErrorCode,
			}}},
			code: diagnostic.CodeUnavailable,
			want: "image could not be pushed\n" +
				"  remote reference: registry.example.com/team/worker:v1\n" +
				"  registry response: HTTP 503 Service Unavailable\n" +
				"  registry error codes: UNAVAILABLE\n" +
				"  hint: retry after the registry service recovers",
		},
		{
			name: "manifest rejected",
			cause: &registrytransport.Error{StatusCode: http.StatusBadRequest, Errors: []registrytransport.Diagnostic{{
				Code: registrytransport.ManifestInvalidErrorCode,
			}}},
			code: diagnostic.CodeCorrupt,
			want: "image could not be pushed\n" +
				"  remote reference: registry.example.com/team/worker:v1\n" +
				"  registry response: HTTP 400 Bad Request\n" +
				"  registry error codes: MANIFEST_INVALID\n" +
				"  hint: rebuild the local image and verify the registry accepts OCI image manifests",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stateDir := t.TempDir()
			service := NewTransferService(stateDir, &fakeImageTransfer{image: domain.Image{Tag: "base", Hash: "sha256:vm", Arch: "x86_64"}})
			service.newTransport = func() (Transport, error) { return &fakeTransport{pushErr: test.cause}, nil }

			_, pushErr := service.Push(t.Context(), PushRequest{Target: "base", Reference: reference})
			if pushErr == nil || pushErr.Error() != test.want {
				t.Fatalf("Push() error = %q, want %q", pushErr, test.want)
			}
			if !diagnostic.IsCode(pushErr, test.code) {
				t.Fatalf("Push() error code = %v, want %s", pushErr, test.code)
			}
			if !errors.Is(pushErr, test.cause) {
				t.Fatalf("Push() error does not preserve cause: %v", pushErr)
			}
			if strings.Contains(pushErr.Error(), "server detail") {
				t.Fatalf("Push() error exposes unclassified registry response text: %v", pushErr)
			}
			assertEmptyTransferWorkspace(t, stateDir)
		})
	}
}

func TestTransferServiceRendersUnclassifiedRegistryPushCause(t *testing.T) {
	reference, err := ParseReference("registry.example.com/team/worker:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("write remote image: dial tcp: network is unreachable")
	stateDir := t.TempDir()
	service := NewTransferService(stateDir, &fakeImageTransfer{image: domain.Image{Tag: "base", Hash: "sha256:vm", Arch: "x86_64"}})
	service.newTransport = func() (Transport, error) { return &fakeTransport{pushErr: cause}, nil }

	_, pushErr := service.Push(t.Context(), PushRequest{Target: "base", Reference: reference})
	want := "image could not be pushed\n" +
		"  remote reference: registry.example.com/team/worker:v1\n" +
		"  system error: write remote image: dial tcp: network is unreachable"
	if pushErr == nil || pushErr.Error() != want {
		t.Fatalf("Push() error = %q, want %q", pushErr, want)
	}
	if !errors.Is(pushErr, cause) {
		t.Fatalf("Push() error does not preserve cause: %v", pushErr)
	}
	assertEmptyTransferWorkspace(t, stateDir)
}

func TestTransferServicePullUsesRemoteMetadataAndDefaultName(t *testing.T) {
	reference, err := ParseReference("registry.example.com/team/worker:v1", false)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	images := &fakeImageTransfer{imported: domain.Image{ID: "pulled", Tag: "worker", Hash: "sha256:vm"}}
	transport := &fakeTransport{pullMetadata: Metadata{VMHash: "sha256:vm", Arch: "aarch64"}}
	service := NewTransferService(stateDir, images)
	service.newTransport = func() (Transport, error) { return transport, nil }

	result, err := service.Pull(t.Context(), PullRequest{Reference: reference, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Image.ID != "pulled" || images.importRequest.Tag != "worker" || !images.importRequest.Replace ||
		images.importRequest.SourceLabel != reference.Name() || images.importRequest.ExpectedHash != "sha256:vm" ||
		images.importRequest.ExpectedArch != "aarch64" {
		t.Fatalf("pull result/request = %#v / %#v", result, images.importRequest)
	}
	assertEmptyTransferWorkspace(t, stateDir)
}

func TestTransferServiceRejectsUninitializedDependency(t *testing.T) {
	reference, err := ParseReference("registry.example.com/team/worker:v1", true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (TransferService{}).Push(t.Context(), PushRequest{Target: "base", Reference: reference})
	const want = "registry transfer service is unavailable\n  problem: state directory is unavailable"
	if err == nil || err.Error() != want {
		t.Fatalf("Push() error = %q, want %q", err, want)
	}
}

func TestTransferServicePushRetainsWorkspaceCleanupFailure(t *testing.T) {
	reference := name.MustParseReference("registry.example.com/team/worker:v1")
	primary := errors.New("registry push failed")
	cleanup := errors.New("workspace cleanup failed")
	service := NewTransferService(t.TempDir(), &fakeImageTransfer{image: domain.Image{Tag: "base", Hash: "sha256:vm", Arch: "x86_64"}})
	service.newTransport = func() (Transport, error) { return &fakeTransport{pushErr: primary}, nil }
	service.removeAll = func(path string) error { return errors.Join(cleanup, os.RemoveAll(path)) }
	_, err := service.Push(t.Context(), PushRequest{Target: "base", Reference: reference})
	if !errors.Is(err, primary) || !errors.Is(err, cleanup) {
		t.Fatalf("Push() error = %v, want transfer and cleanup failures", err)
	}
}

func TestTransferServicePullRetainsWorkspaceCleanupFailure(t *testing.T) {
	reference := name.MustParseReference("registry.example.com/team/worker:v1")
	primary := errors.New("bundle import failed")
	cleanup := errors.New("workspace cleanup failed")
	service := NewTransferService(t.TempDir(), &fakeImageTransfer{importErr: primary})
	service.newTransport = func() (Transport, error) { return &fakeTransport{}, nil }
	service.removeAll = func(path string) error { return errors.Join(cleanup, os.RemoveAll(path)) }
	_, err := service.Pull(t.Context(), PullRequest{Reference: reference})
	if !errors.Is(err, primary) || !errors.Is(err, cleanup) {
		t.Fatalf("Pull() error = %v, want import and cleanup failures", err)
	}
}

type fakeImageTransfer struct {
	image         domain.Image
	imported      domain.Image
	importRequest vmimage.BundleImportRequest
	importErr     error
}

func (f *fakeImageTransfer) ResolveExportBundle(context.Context, string) (imageartifact.Bundle, error) {
	return imageartifact.Bundle{Image: f.image, Layers: []domain.Image{f.image}}, nil
}

func (f *fakeImageTransfer) ImportBundle(_ context.Context, request vmimage.BundleImportRequest) (domain.Image, error) {
	f.importRequest = request
	if f.importErr != nil {
		return domain.Image{}, f.importErr
	}
	return f.imported, nil
}

type fakeTransport struct {
	pushMetadata    Metadata
	pushErr         error
	pullMetadata    Metadata
	pullErr         error
	inspectMetadata Metadata
	inspectErr      error
}

func (f *fakeTransport) PushBundle(context.Context, name.Reference, imageartifact.Bundle, string, bool) (Metadata, error) {
	return f.pushMetadata, f.pushErr
}

func (f *fakeTransport) PullBundle(context.Context, name.Reference, string) (imageartifact.Bundle, Metadata, error) {
	return imageartifact.Bundle{}, f.pullMetadata, f.pullErr
}

func (f *fakeTransport) Inspect(context.Context, name.Reference) (Metadata, error) {
	return f.inspectMetadata, f.inspectErr
}

func assertEmptyTransferWorkspace(t *testing.T, stateDir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stateDir, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("registry transfer workspace remains: %s", strings.Join(names, ", "))
	}
}

func newTestRegistry(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(registryserver.New())
	t.Cleanup(server.Close)
	return strings.TrimPrefix(server.URL, "http://")
}

// Synthetic transfer payloads are not QEMU images; inspect through a test adapter.
type rawTransferInspector struct{ captureFixture }

func (rawTransferInspector) Inspect(context.Context, string) (qemuimg.Info, error) {
	return qemuimg.Info{Format: "raw"}, nil
}
