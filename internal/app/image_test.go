// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/google/go-containerregistry/pkg/name"
)

func TestImageExportForwardsFlattenIntent(t *testing.T) {
	var received vmimage.ExportRequest
	service := NewImageService(ImageServiceConfig{
		ExportResolved: func(_ context.Context, request vmimage.ExportRequest) (vmimage.ExportResult, error) {
			received = request
			return vmimage.ExportResult{Image: domain.Image{Hash: "sha256:flattened"}}, nil
		},
	})
	output := &bytes.Buffer{}
	response, err := service.Export(t.Context(), ExportImageRequest{
		Target: "demo/layered", Destination: "flattened.vmi", Output: output, Flatten: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Image.Hash != "sha256:flattened" || received.Target != "demo/layered" || received.Destination != "flattened.vmi" || received.Output != output || !received.Flatten {
		t.Fatalf("response/request = %#v/%#v", response, received)
	}
}

func TestImageBuildForwardsTypedIntent(t *testing.T) {
	var received vmimage.BuildRequest
	service := NewImageService(ImageServiceConfig{
		BuildResolved: func(_ context.Context, request vmimage.BuildRequest) (domain.Image, error) {
			received = request
			return domain.Image{Hash: "sha256:built", Tag: request.Tag}, nil
		},
	})
	response, err := service.Build(t.Context(), BuildImageRequest{
		Tag: "demo/base", Directory: "images/base", Parent: "demo/parent", Arguments: map[string]string{"suite": "smoke"}, NoCache: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Image.Hash != "sha256:built" || received.Tag != "demo/base" || received.Directory != "images/base" || received.Parent != "demo/parent" || received.Arguments["suite"] != "smoke" || !received.NoCache {
		t.Fatalf("response/request = %#v/%#v", response, received)
	}
}

func TestImageInspectRemoteBypassesLocalCatalog(t *testing.T) {
	reference := name.MustParseReference("registry.example.test/team/base:v1")
	want := ociregistry.Metadata{VMHash: "sha256:image", ManifestDigest: "sha256:manifest"}
	service := NewImageService(ImageServiceConfig{
		InspectResolved: func(_ context.Context, request ociregistry.InspectRequest) (ociregistry.Metadata, error) {
			if request.Reference.Name() != reference.Name() {
				t.Fatalf("reference = %q, want %q", request.Reference.Name(), reference.Name())
			}
			return want, nil
		},
	})
	response, err := service.Inspect(t.Context(), InspectImageRequest{Target: reference.Name(), Remote: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(response.Remote, &want) || response.Local != nil {
		t.Fatalf("Inspect() = %#v, want remote metadata %#v", response, want)
	}
}

func TestImageInspectFallsBackOnlyForUnregisteredImages(t *testing.T) {
	config := vmdconfig.Default()
	config.DefaultImageRegistry = "registry.example.test"
	ambiguous := &identifier.AmbiguousError{Target: "ab"}
	for _, tc := range []struct {
		target       string
		localErr     error
		wantRegistry bool
	}{
		{"team/base", identifier.ErrNotFound, true},
		{"ab", ambiguous, false},
		{"sha256:" + strings.Repeat("a", 64), identifier.ErrNotFound, false},
		{"sha256:abcd", identifier.ErrNotFound, false},
		{"SHA256:abC1", identifier.ErrNotFound, false},
		{strings.Repeat("c", 64), identifier.ErrNotFound, false},
		{"unreadable", errors.New("catalog is unavailable"), false},
	} {
		t.Run(tc.target, func(t *testing.T) {
			service := NewImageService(ImageServiceConfig{
				VMDConfig: config,
				Resolve: func(context.Context, string) (domain.Image, error) {
					return domain.Image{}, tc.localErr
				},
				InspectResolved: func(_ context.Context, request ociregistry.InspectRequest) (ociregistry.Metadata, error) {
					const want = "registry.example.test/team/base:latest"
					if !tc.wantRegistry || request.Reference.Name() != want {
						t.Fatalf("unexpected registry lookup %q", request.Reference.Name())
					}
					return ociregistry.Metadata{VMHash: "sha256:remote"}, nil
				},
			})
			response, err := service.Inspect(t.Context(), InspectImageRequest{Target: tc.target})
			if tc.wantRegistry {
				if err != nil || response.Remote == nil || response.Local != nil {
					t.Fatalf("missing local image = %#v, %v", response, err)
				}
			} else if !errors.Is(err, tc.localErr) {
				t.Fatalf("Inspect() error = %v, want %v", err, tc.localErr)
			}
		})
	}
}

func TestImageTagForwardsTypedIntent(t *testing.T) {
	var received vmimage.TagRequest
	service := NewImageService(ImageServiceConfig{
		TagResolved: func(_ context.Context, request vmimage.TagRequest) (domain.Image, error) {
			received = request
			return domain.Image{Hash: "sha256:tagged", Tag: request.Target}, nil
		},
	})
	response, err := service.Tag(t.Context(), TagImageRequest{Source: "demo/base", Target: "demo/stable"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Image.Hash != "sha256:tagged" || received.Source != "demo/base" || received.Target != "demo/stable" {
		t.Fatalf("response/request = %#v/%#v", response, received)
	}
}

func TestImageListOwnsReconciliation(t *testing.T) {
	var actions []string
	service := NewImageService(ImageServiceConfig{

		ListResolved: func(context.Context) ([]domain.Image, error) {
			actions = append(actions, "list")
			return []domain.Image{{Hash: "sha256:first"}}, nil
		},
	})
	response, err := service.List(t.Context(), ListImagesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Images) != 1 || !reflect.DeepEqual(actions, []string{"list"}) {
		t.Fatalf("response/actions = %#v/%#v", response, actions)
	}
}

func TestImageDeleteReturnsCompletedPrefix(t *testing.T) {
	deleteErr := errors.New("simulated second deletion failure")
	service := NewImageService(ImageServiceConfig{
		DeleteResolved: func(_ context.Context, request vmimage.DeletionRequest) ([]domain.Image, error) {
			if request.Target == "second" {
				return nil, deleteErr
			}
			if !request.Force {
				t.Fatal("delete request did not preserve force")
			}
			return []domain.Image{{Hash: "sha256:" + request.Target}}, nil
		},
	})
	response, err := service.Delete(t.Context(), DeleteImagesRequest{Targets: []string{"first", "second"}, Force: true})
	if !errors.Is(err, deleteErr) {
		t.Fatalf("Delete() error = %v, want %v", err, deleteErr)
	}
	if len(response.Images) != 1 || response.Images[0].Hash != "sha256:first" {
		t.Fatalf("completed prefix = %#v", response)
	}
}

func TestImagePushTranslatesProgressIntoApplicationEvents(t *testing.T) {
	reference := name.MustParseReference("registry.example.test/team/base:v1")
	var events []Event
	service := NewImageService(ImageServiceConfig{
		PushResolved: func(_ context.Context, request ociregistry.PushRequest) (ociregistry.Metadata, error) {
			request.Progress(ociregistry.TransferProgress{Phase: ociregistry.TransferExporting, Target: request.Target, Reference: request.Reference.Name()})
			request.Progress(ociregistry.TransferProgress{Phase: ociregistry.TransferPushing, Target: request.Target, Reference: request.Reference.Name()})
			return ociregistry.Metadata{ManifestDigest: "sha256:manifest"}, nil
		},
		Emit: func(_ context.Context, event Event) error {
			events = append(events, event)
			return nil
		},
	})
	response, err := service.Push(t.Context(), PushImageRequest{Target: "demo/base", Reference: reference})
	if err != nil {
		t.Fatal(err)
	}
	if response.Metadata.ManifestDigest != "sha256:manifest" || len(events) != 2 {
		t.Fatalf("response/events = %#v/%#v", response, events)
	}
	if events[0].Kind != EventImageExporting || events[0].Target != "demo/base" || events[1].Kind != EventImagePushing {
		t.Fatalf("events = %#v", events)
	}
}

func TestCaptureImageForwardsImmutableCaptureRequest(t *testing.T) {
	var got vmimage.CaptureRequest
	service := NewImageService(ImageServiceConfig{CaptureResolved: func(ctx context.Context, request vmimage.CaptureRequest) (domain.Image, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("capture lacks timeout")
		}
		got = request
		return domain.Image{Hash: "sha256:captured", ParentHash: "sha256:parent"}, nil
	}})
	response, err := service.Capture(t.Context(), CaptureImageRequest{Target: "node", Tag: "saved"})
	if err != nil || got.Target != "node" || got.Tag != "saved" || response.Image.ParentHash != "sha256:parent" {
		t.Fatalf("capture: %#v %#v %v", got, response, err)
	}
}
