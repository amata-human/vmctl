// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestRuntimeStackPublishingPreparesSourceFreeConsumers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	reference := strings.TrimPrefix(server.URL, "http://") + "/team/worker:v1"
	workingDir := t.TempDir()
	stackPath := filepath.Join(workingDir, "stack.yaml")
	manifest := fmt.Sprintf(`version: "0.7"
name: published
networks:
  lab: {}
volumes:
  data: {size: 1GiB}
vms:
  node:
    image:
      tag: %s
      build: {path: ./absent-build-context}
    nics: [{network: lab}]
    volumes: [{source: data}]
  peer:
    image: %s
    nics: [{network: lab}]
`, reference, reference)
	if err := os.WriteFile(stackPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := vmstack.Load(stackPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config.VMs["node"].ImageBuild.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture build directory must be absent: %v", err)
	}

	// The real factory composes stack, image, registry and durable-store services.
	// Only disk inspection is synthetic; this test never creates a VM or disk overlay.
	factory := NewRuntimeFactory(RuntimeDependencies{
		HostArchitecture: "amd64", ImageDisks: stackPublishingRawDisks{},
	})
	producer, producerStore := stackPublishingRuntime(t, factory, workingDir)
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("published raw disk fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := producerStore.PublishImage(t.Context(), domain.Image{
		ID: "producer-version", Tag: reference, DiskPath: disk,
		Format: "raw", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
		CreatedAt: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := producer.Stacks.Push(t.Context(), StackPushRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if len(pushed.Transferred) != 1 || pushed.Transferred[0].Reference != reference || pushed.Transferred[0].Metadata.VMHash != source.Hash || pushed.Transferred[0].Metadata.ManifestDigest == "" {
		t.Fatalf("pushed images = %#v, source = %#v", pushed, source)
	}
	if len(pushed.Skipped) != 1 || pushed.Skipped[0].Machine != "peer" {
		t.Fatalf("image-only peer should not be published: %#v", pushed.Skipped)
	}

	for _, mode := range []string{"explicit pull", "automatic pull"} {
		t.Run(mode, func(t *testing.T) {
			consumer, consumerStore := stackPublishingRuntime(t, factory, workingDir)
			if mode == "explicit pull" {
				pulled, err := consumer.Stacks.Pull(t.Context(), StackPullRequest{Config: config})
				if err != nil {
					t.Fatal(err)
				}
				if len(pulled.Transferred) != 1 || len(pulled.Skipped) != 0 || pulled.Transferred[0].Reference != reference || pulled.Transferred[0].Image.Hash != source.Hash || pulled.Transferred[0].Metadata.ManifestDigest != pushed.Transferred[0].Metadata.ManifestDigest {
					t.Fatalf("pulled images = %#v", pulled)
				}
			}
			plan, err := consumer.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.BuiltImages) != 0 || len(plan.request.Machines) != 2 {
				t.Fatalf("source-free preparation = %#v", plan)
			}
			for _, name := range []string{"node", "peer"} {
				machine := plan.request.Machines[name]
				if machine.Image.Hash != source.Hash || machine.Image.Tag != reference || machine.Spec.Image.Hash != source.Hash {
					t.Fatalf("prepared %s does not pin the published image: %#v", name, machine)
				}
			}
			images, err := consumerStore.ListImages(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(images) != 1 || images[0].Tag != reference || images[0].Hash != source.Hash {
				t.Fatalf("consumer image catalog = %#v", images)
			}
			if _, err := consumerStore.ResolveImage(t.Context(), "worker"); !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("stack pull must retain the full reference instead of a short alias: %v", err)
			}
			assertStackPublishingResourcesAbsent(t, consumerStore)
			if mode == "automatic pull" {
				server.Close()
				cached, err := consumer.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
				if err != nil {
					t.Fatalf("cached preparation with an unavailable registry: %v", err)
				}
				if len(cached.BuiltImages) != 0 || cached.request.Machines["node"].Image.Hash != source.Hash || cached.request.Machines["peer"].Image.Hash != source.Hash {
					t.Fatalf("cached preparation changed immutable image bindings: %#v", cached)
				}
				assertStackPublishingResourcesAbsent(t, consumerStore)
			}
		})
	}
}

func stackPublishingRuntime(t *testing.T, factory RuntimeFactory, workingDir string) (Runtime, *state.Store) {
	t.Helper()
	directory := t.TempDir()
	store := state.MustNew(directory)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	runtime, err := factory(t.Context(), Scope{StateDir: directory, WorkingDir: workingDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	return runtime, store
}

func assertStackPublishingResourcesAbsent(t *testing.T, store *state.Store) {
	t.Helper()
	machines, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	networks, err := store.ListNetworks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	volumes, err := store.ListVolumes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(machines) != 0 || len(networks) != 0 || len(volumes) != 0 {
		t.Fatalf("preparation created runtime resources before apply: machines=%#v networks=%#v volumes=%#v", machines, networks, volumes)
	}
}

// Synthetic raw bytes exercise transfer integrity without invoking qemu-img.
type stackPublishingRawDisks struct{}

func (stackPublishingRawDisks) Inspect(context.Context, string) (qemuimg.Info, error) {
	return qemuimg.Info{Format: "raw"}, nil
}

func (stackPublishingRawDisks) CreateOverlay(context.Context, qemuimg.OverlayRequest) error {
	return errors.New("unexpected disk overlay creation during stack image transfer")
}

func (stackPublishingRawDisks) Convert(context.Context, qemuimg.ConvertRequest) error {
	return errors.New("unexpected disk conversion during stack image transfer")
}

func (stackPublishingRawDisks) Rebase(context.Context, qemuimg.RebaseRequest) error {
	return errors.New("unexpected disk rebase during stack image transfer")
}
