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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machinespec"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/registry"
)

func TestRuntimeStackReplacementRetainsHistoryAndExistingMachine(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)
	reference := strings.TrimPrefix(server.URL, "http://") + "/team/worker:release"
	workingDir := t.TempDir()
	path := filepath.Join(workingDir, "stack.yaml")
	manifest := fmt.Sprintf(`version: "0.7"
name: published
vms:
  node:
    image:
      tag: %s
      build: {path: ./absent-build-context}
    nics: []
`, reference)
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := vmstack.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	// Model a live guest without creating a host process, while retaining real
	// stack, image, registry, and durable-catalog services.
	factory := NewRuntimeFactory(RuntimeDependencies{
		HostArchitecture: "amd64", ImageDisks: stackPublishingRawDisks{}, Backend: stackReplacementBackend{},
	})
	producer, producerStore := stackPublishingRuntime(t, factory, workingDir)
	consumer, consumerStore := stackPublishingRuntime(t, factory, workingDir)
	first := publishStackReplacementImage(t, producerStore, reference, "producer-v1", "first image")
	pushed, err := producer.Stacks.Push(t.Context(), StackPushRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if len(pushed.Transferred) != 1 || pushed.Transferred[0].Metadata.ManifestDigest == "" {
		t.Fatalf("initial push = %#v", pushed)
	}
	firstDigest := pushed.Transferred[0].Metadata.ManifestDigest
	pulled, err := consumer.Stacks.Pull(t.Context(), StackPullRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	if len(pulled.Transferred) != 1 || pulled.Transferred[0].Image.Hash != first.Hash {
		t.Fatalf("initial pull = %#v", pulled)
	}
	initialPlan, err := consumer.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	machine := registerStackReplacementMachine(t, consumerStore, initialPlan.request.Machines["node"].Spec)
	assertUnchanged := func() {
		t.Helper()
		current, err := consumerStore.Resolve(t.Context(), machine.ID)
		if err != nil {
			t.Fatal(err)
		}
		// A catalog operation can complete a runtime reconciliation.
		expected := machine
		expected.LastReconciledAt = current.LastReconciledAt
		if current.LastReconciledAt != nil {
			expected.LastObservedState = expected.State
		}
		if !reflect.DeepEqual(current, expected) {
			t.Fatalf("image transfer changed the existing machine: got %#v, want %#v", current, machine)
		}
		contents, err := os.ReadFile(machine.DiskPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(contents) != "existing guest writes" {
			t.Fatalf("image transfer changed the existing writable disk: %q", contents)
		}
	}

	second := publishStackReplacementImage(t, producerStore, reference, "producer-v2", "second image")
	if second.Hash == first.Hash {
		t.Fatal("fixture images must have different immutable hashes")
	}
	response, err := producer.Stacks.Push(t.Context(), StackPushRequest{Config: config})
	var conflict *ociregistry.TagConflictError
	if !errors.As(err, &conflict) || !diagnostic.IsCode(err, diagnostic.CodeConflict) || len(response.Transferred) != 0 {
		t.Fatalf("push without replace = %#v, %v; want a remote tag conflict", response, err)
	}
	// A rejected push must leave the registry selecting the original artifact.
	unchanged, err := consumer.Stacks.Pull(t.Context(), StackPullRequest{Config: config})
	if err != nil || len(unchanged.Transferred) != 1 || unchanged.Transferred[0].Image.Hash != first.Hash {
		t.Fatalf("registry changed after rejected push: %#v, %v", unchanged, err)
	}
	if _, err := producer.Stacks.Push(t.Context(), StackPushRequest{Config: config, Replace: true}); err != nil {
		t.Fatal(err)
	}
	response, err = consumer.Stacks.Pull(t.Context(), StackPullRequest{Config: config})
	if !diagnostic.IsCode(err, diagnostic.CodeConflict) || len(response.Transferred) != 0 {
		t.Fatalf("pull without replace = %#v, %v; want a local tag conflict", response, err)
	}
	selected, err := consumerStore.ResolveImage(t.Context(), reference)
	if err != nil || selected.Hash != first.Hash {
		t.Fatalf("local tag changed after rejected pull: %#v, %v", selected, err)
	}
	assertUnchanged()
	response, err = consumer.Stacks.Pull(t.Context(), StackPullRequest{Config: config, Replace: true})
	if err != nil || len(response.Transferred) != 1 || response.Transferred[0].Image.Hash != second.Hash {
		t.Fatalf("replacement pull = %#v, %v", response, err)
	}
	selected, err = consumerStore.ResolveImage(t.Context(), reference)
	if err != nil || selected.Hash != second.Hash {
		t.Fatalf("replacement did not advance the local tag: %#v, %v", selected, err)
	}
	versions, err := consumerStore.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatalf("replacement discarded or duplicated history: %#v", versions)
	}
	for _, version := range versions {
		switch version.Hash {
		case first.Hash:
			if version.Current || version.ID != machine.BackingImageID || version.Version != 1 {
				t.Fatalf("original version was not retained unchanged: %#v", version)
			}
		case second.Hash:
			if !version.Current || version.Version != 2 {
				t.Fatalf("replacement is not the next current version: %#v", version)
			}
		default:
			t.Fatalf("unexpected image in history: %#v", version)
		}
	}
	assertUnchanged()
	plan, err := consumer.Stacks.PrepareUp(t.Context(), StackUpRequest{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	_, err = consumer.Stacks.Up(t.Context(), ApplyStackUpRequest{Plan: plan})
	const wantDrift = "stack machine configuration changed\n  machine: node\n  changed field: image\n  hint: run 'vm stack down' before recreating it"
	if !diagnostic.IsCode(err, diagnostic.CodeConflict) || err.Error() != wantDrift {
		t.Fatalf("up after tag advancement = %v, want %s", err, wantDrift)
	}
	assertUnchanged()

	// A manifest digest still selects its immutable original image after the
	// mutable tag has advanced, and is retained as the complete local name.
	digestReference := strings.TrimSuffix(reference, ":release") + "@" + firstDigest
	digestConsumer, digestStore := stackPublishingRuntime(t, factory, workingDir)
	digestConfig := vmstack.Config{Version: vmstack.FormatVersionV7, Name: "digest-consumer", VMs: map[string]vmstack.VMConfig{
		"node": {Image: digestReference, NICs: []vmstack.NICConfig{}},
	}}
	digestResult, err := digestConsumer.Stacks.Pull(t.Context(), StackPullRequest{Config: digestConfig})
	if err != nil || len(digestResult.Transferred) != 1 {
		t.Fatalf("digest pull = %#v, %v", digestResult, err)
	}
	transfer := digestResult.Transferred[0]
	if transfer.Reference != digestReference || transfer.Metadata.ManifestDigest != firstDigest || transfer.Image.Hash != first.Hash {
		t.Fatalf("digest pull followed the changed tag: %#v", transfer)
	}
	digestImage, err := digestStore.ResolveImage(t.Context(), digestReference)
	if err != nil || digestImage.Hash != first.Hash {
		t.Fatalf("digest catalog identity = %#v, %v", digestImage, err)
	}
	assertStackPublishingResourcesAbsent(t, digestStore)
}

func publishStackReplacementImage(t *testing.T, store *state.Store, reference, id, contents string) domain.Image {
	t.Helper()
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{
		ID: id, Tag: reference, DiskPath: disk, Format: "raw", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
		CreatedAt: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func registerStackReplacementMachine(t *testing.T, store *state.Store, spec machinespec.ResolvedMachineSpec) domain.Machine {
	t.Helper()
	disk := filepath.Join(t.TempDir(), "guest-disk.fixture")
	if err := os.WriteFile(disk, []byte("existing guest writes"), 0o600); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{
		ID: spec.ID, Name: spec.Name, Stack: spec.Stack,
		Image: spec.Image.Tag, BackingImageID: spec.Image.ID, BackingImageHash: spec.Image.Hash,
		Arch: spec.Arch, MachineType: spec.MachineType, CPUModel: spec.CPUModel,
		CPUs: spec.CPUs, MemoryMiB: spec.MemoryMiB, NICModel: spec.NICModel, NICs: spec.NICs, Firmware: spec.Firmware,
		Env: spec.Environment, VsockCID: spec.VsockCID, SSHUser: spec.SSHUser,
		ImageProbes: spec.ImageProbes, ProbeOverride: spec.ProbeOverride, Probes: spec.Probes,
		DiskPath: disk, State: domain.MachineRunning,
		Runtime:   &domain.Runtime{Generation: "synthetic-runtime", Phase: domain.RuntimeRunning},
		CreatedAt: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
	}
	if differences := machinespec.MachineDifferences(spec, machine); len(differences) != 0 {
		t.Fatalf("synthetic machine does not match the initial plan: %v", differences)
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

type stackReplacementBackend struct{ backend.VM }

func (stackReplacementBackend) Alive(context.Context, domain.Machine) (bool, error) { return true, nil }
