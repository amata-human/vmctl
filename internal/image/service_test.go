// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/state"
)

const (
	testImageID   = "aa000000-0000-4000-8000-000000000000"
	testMachineID = "bb000000-0000-4000-8000-000000000000"
)

func TestImageServiceBuildsAndPublishes(t *testing.T) {
	store := state.MustNew(t.TempDir())
	buildDirectory := testBuildDirectory(t, "recipe")
	source := filepath.Join(t.TempDir(), "built.qcow2")
	if err := os.WriteFile(source, []byte("built image"), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotDirectory string
	var gotVariables map[string]string
	builder := imageBuilderFunc(func(_ context.Context, directory string, variables map[string]string, _ *domain.Image, _ domain.ImageRecipe) (domain.Image, error) {
		gotDirectory = directory
		gotVariables = variables
		return domain.Image{DiskPath: source, Format: "qcow2", Arch: "x86_64"}, nil
	})
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) {
		return identity.Identity{PublicKey: "ssh-ed25519 public vm-managed\n", PrivateKeyPath: "/keys/private"}, nil
	}
	service.newIdentifier = func() (string, error) { return testImageID, nil }
	createdAt := time.Date(2026, 8, 18, 10, 30, 0, 0, time.FixedZone("test", -7*60*60))
	service.now = func() time.Time { return createdAt }
	published, err := service.Build(t.Context(), BuildRequest{
		Tag: "demo/test-node", Directory: buildDirectory, Arguments: map[string]string{"RELEASE": "stable", "EMPTY": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotDirectory != buildDirectory {
		t.Fatalf("builder directory = %q", gotDirectory)
	}
	if gotVariables["vm_ssh_authorized_key"] != "ssh-ed25519 public vm-managed" ||
		gotVariables["vm_ssh_private_key_file"] != "/keys/private" || gotVariables["RELEASE"] != "stable" || gotVariables["EMPTY"] != "" {
		t.Fatalf("builder variables = %#v", gotVariables)
	}
	if published.ID != testImageID || published.Tag != "demo/test-node" || !published.CreatedAt.Equal(createdAt.UTC()) ||
		!published.Managed || published.Hash == "" {
		t.Fatalf("published image = %#v", published)
	}
	if published.BuildInput == nil || len(published.BuildInput.Manifest.Inputs) != 1 || published.BuildInput.Manifest.Inputs[0].Path != "source.txt" || len(published.BuildInput.Manifest.Arguments) != 3 {
		t.Fatalf("published build inputs = %#v", published.BuildInput)
	}
	encodedBuildInput, err := json.Marshal(published.BuildInput)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encodedBuildInput), "stable") || strings.Contains(string(encodedBuildInput), "/keys/private") {
		t.Fatalf("build inputs retain private values: %s", encodedBuildInput)
	}
}

func TestImageBuildCacheIgnoresGeneratedManifestAndFollowsInputsAndParentHashes(t *testing.T) {
	store := state.MustNew(t.TempDir())
	aDirectory := testBuildDirectory(t, "a-v1")
	bDirectory := testBuildDirectory(t, "b-v1")
	outputDirectory := t.TempDir()
	builder := &inputAwareImageBuilder{outputDirectory: outputDirectory}
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) {
		return identity.Identity{PublicKey: "ssh-ed25519 cache-test", PrivateKeyPath: "/keys/cache-test"}, nil
	}
	identifierSequence := 0
	service.newIdentifier = func() (string, error) {
		identifierSequence++
		return fmt.Sprintf("00000000-0000-4000-8000-%012d", identifierSequence), nil
	}
	service.now = func() time.Time { return time.Unix(int64(identifierSequence+1), 0).UTC() }

	firstA, err := service.Build(t.Context(), BuildRequest{Tag: "cache/a", Directory: aDirectory})
	if err != nil {
		t.Fatal(err)
	}
	firstB, err := service.Build(t.Context(), BuildRequest{Tag: "cache/b", Directory: bDirectory, Parent: firstA.Tag})
	if err != nil {
		t.Fatal(err)
	}
	cachedA, err := service.Build(t.Context(), BuildRequest{Tag: "cache/a", Directory: aDirectory})
	if err != nil {
		t.Fatal(err)
	}
	cachedB, err := service.Build(t.Context(), BuildRequest{Tag: "cache/b", Directory: bDirectory, Parent: firstA.Tag})
	if err != nil {
		t.Fatal(err)
	}
	if cachedA.ID != firstA.ID || cachedB.ID != firstB.ID || len(builder.calls) != 2 {
		t.Fatalf("unchanged builds = A %s/%s, B %s/%s, calls %v", firstA.ID, cachedA.ID, firstB.ID, cachedB.ID, builder.calls)
	}

	if err := os.WriteFile(filepath.Join(aDirectory, "source.txt"), []byte("a-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	secondA, err := service.Build(t.Context(), BuildRequest{Tag: "cache/a", Directory: aDirectory})
	if err != nil {
		t.Fatal(err)
	}
	secondB, err := service.Build(t.Context(), BuildRequest{Tag: "cache/b", Directory: bDirectory, Parent: secondA.Tag})
	if err != nil {
		t.Fatal(err)
	}
	if secondA.Hash == firstA.Hash || secondB.Hash == firstB.Hash || len(builder.calls) != 4 {
		t.Fatalf("changed builds = A %s/%s, B %s/%s, calls %v", firstA.Hash, secondA.Hash, firstB.Hash, secondB.Hash, builder.calls)
	}
	if secondB.BuildInput == nil || secondB.BuildInput.Manifest.ParentOutputHash != secondA.Hash {
		t.Fatalf("child build inputs = %#v, want parent output %s", secondB.BuildInput, secondA.Hash)
	}
}

func TestImageBuildNoCacheBypassesMatchingInputs(t *testing.T) {
	store := state.MustNew(t.TempDir())
	directory := testBuildDirectory(t, "same")
	builder := &inputAwareImageBuilder{outputDirectory: t.TempDir()}
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) { return identity.Identity{}, nil }
	sequence := 0
	service.newIdentifier = func() (string, error) {
		sequence++
		return fmt.Sprintf("10000000-0000-4000-8000-%012d", sequence), nil
	}
	service.now = func() time.Time { return time.Unix(int64(sequence), 0).UTC() }
	first, err := service.Build(t.Context(), BuildRequest{Tag: "cache/base", Directory: directory})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.Build(t.Context(), BuildRequest{Tag: "cache/base", Directory: directory, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(builder.calls) != 2 || first.ID == second.ID || first.Hash != second.Hash {
		t.Fatalf("no-cache builds = %#v / %#v, calls %v", first, second, builder.calls)
	}
}

func TestImageServiceUsesRecipeDeclaredParent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	buildDirectory := testBuildDirectory(t, "recipe")
	parentPath := filepath.Join(t.TempDir(), "parent.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(parentPath, []byte("parent"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("child"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent, err := store.PublishImage(t.Context(), domain.Image{ID: "parent-version", Tag: "library/base", DiskPath: parentPath, Format: "qcow2", Arch: "x86_64", CPUModel: "qemu64", VirtualSizeBytes: 8 << 30, CreatedAt: time.Unix(1, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	var received *domain.Image
	builder := &recipeImageBuilder{
		recipe: domain.ImageRecipe{Parent: parent.Tag},
		imageBuilderFunc: func(_ context.Context, _ string, _ map[string]string, selected *domain.Image, _ domain.ImageRecipe) (domain.Image, error) {
			copy := *selected
			received = &copy
			return domain.Image{DiskPath: childPath, Format: "qcow2", Arch: "x86_64", CPUModel: "max", ParentHash: selected.Hash, VirtualSizeBytes: 12 << 30}, nil
		},
	}
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) { return identity.Identity{}, nil }
	service.newIdentifier = func() (string, error) { return "child-version", nil }
	service.now = func() time.Time { return time.Unix(2, 0).UTC() }
	child, err := service.Build(t.Context(), BuildRequest{Tag: "app", Directory: buildDirectory})
	if err != nil {
		t.Fatal(err)
	}
	if builder.inspected != buildDirectory || received == nil || received.Hash != parent.Hash || received.CPUModel != "qemu64" || child.ParentHash != parent.Hash || child.CPUModel != "max" {
		t.Fatalf("inspection / parent / child = %q / %#v / %#v", builder.inspected, received, child)
	}
}

func TestImageServiceRejectsCompetingRecipeAndCommandParents(t *testing.T) {
	store := state.MustNew(t.TempDir())
	builder := &recipeImageBuilder{recipe: domain.ImageRecipe{Parent: "library/base"}, imageBuilderFunc: func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
		t.Fatal("builder called after parent conflict")
		return domain.Image{}, nil
	}}
	service := NewImageService(store, nil, builder)
	_, err := service.Build(t.Context(), BuildRequest{Tag: "app", Directory: "/build/context", Parent: "other/base"})
	want := "image parent is declared twice\n  recipe parent: library/base\n  command-line parent: other/base\n  phase: inspect recipe\n  failure bundle: <failure-bundle>\n  hint: remove '--from' or remove local.vm_from from Image.pkr.hcl"
	if got := normalizedImageBuildFailure(t, err, "inspect recipe"); got != want {
		t.Fatalf("Build error = %q, want %q", got, want)
	}
}

func TestImageServiceExplainsMissingRecipeParentWithoutBuildingIt(t *testing.T) {
	store := state.MustNew(t.TempDir())
	builder := &recipeImageBuilder{recipe: domain.ImageRecipe{Parent: "library/base"}, imageBuilderFunc: func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
		t.Fatal("builder called with unavailable recipe parent")
		return domain.Image{}, nil
	}}
	service := NewImageService(store, nil, builder)
	_, err := service.Build(t.Context(), BuildRequest{Tag: "app", Directory: "/build/context"})
	want := "image recipe parent is unavailable\n  child image: app\n  parent image: library/base\n  phase: resolve parent\n  failure bundle: <failure-bundle>\n  hint: build or pull the parent into this local image catalog, then retry"
	if got := normalizedImageBuildFailure(t, err, "resolve parent"); got != want || !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("Build error = %q, want %q wrapping not found", got, want)
	}
}

func TestImageServiceRejectsInvalidOrReservedBuildArgumentNamesWithoutValues(t *testing.T) {
	for name, value := range map[string]string{"bad-name": "do-not-print-one", "vm_parent_url": "do-not-print-two", "føø": "do-not-print-three"} {
		t.Run(name, func(t *testing.T) {
			store := state.MustNew(t.TempDir())
			service := NewImageService(store, nil, imageBuilderFunc(func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
				t.Fatal("builder called with invalid arguments")
				return domain.Image{}, nil
			}))
			_, err := service.Build(t.Context(), BuildRequest{Tag: "app", Directory: "/build/context", Arguments: map[string]string{name: value}})
			if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), value) {
				t.Fatalf("Build error = %q", err)
			}
		})
	}
}

func TestImageServiceResolvesAndPassesManagedParent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	buildDirectory := testBuildDirectory(t, "recipe")
	parentPath := filepath.Join(t.TempDir(), "parent.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(parentPath, []byte("parent"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("child"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent, err := store.PublishImage(t.Context(), domain.Image{
		ID: "parent-version", Tag: "base", DiskPath: parentPath, Format: "qcow2",
		Arch: "x86_64", CPUModel: "max", VirtualSizeBytes: 8 << 30, CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var received *domain.Image
	builder := imageBuilderFunc(func(_ context.Context, _ string, _ map[string]string, selected *domain.Image, _ domain.ImageRecipe) (domain.Image, error) {
		copy := *selected
		received = &copy
		return domain.Image{
			DiskPath: childPath, Format: "qcow2", Arch: "x86_64",
			ParentHash: selected.Hash, VirtualSizeBytes: 12 << 30,
		}, nil
	})
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) { return identity.Identity{}, nil }
	service.newIdentifier = func() (string, error) { return "child-version", nil }
	service.now = func() time.Time { return time.Unix(2, 0).UTC() }
	child, err := service.Build(t.Context(), BuildRequest{Tag: "app", Directory: buildDirectory, Parent: parent.Tag})
	if err != nil {
		t.Fatal(err)
	}
	if received == nil || received.Hash != parent.Hash || child.ParentHash != parent.Hash || child.CPUModel != parent.CPUModel {
		t.Fatalf("received parent / child = %#v / %#v", received, child)
	}
	chain, err := store.ResolveImageChain(t.Context(), child)
	if err != nil || len(chain) != 2 {
		t.Fatalf("child chain = %#v, %v", chain, err)
	}
}

func TestImageServiceRejectsUnmanagedLayerParent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	path := filepath.Join(t.TempDir(), "legacy.qcow2")
	if err := os.WriteFile(path, []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddImage(t.Context(), domain.Image{ID: "legacy-version", Tag: "legacy", DiskPath: path, Format: "qcow2", Arch: "x86_64", CreatedAt: time.Unix(1, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, imageBuilderFunc(func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
		t.Fatal("builder called for unmanaged parent")
		return domain.Image{}, nil
	}))
	_, err := service.Build(t.Context(), BuildRequest{Tag: "child", Directory: "/build/context", Parent: "legacy"})
	want := "layered image parent must be managed by vm\n" +
		"  parent image: legacy\n" +
		"  artifact: " + path + "\n" +
		"  phase: resolve parent\n" +
		"  failure bundle: <failure-bundle>\n" +
		"  hint: import or rebuild the parent image before using '--from'"
	if got := normalizedImageBuildFailure(t, err, "resolve parent"); got != want {
		t.Fatalf("Build error = %q, want %q", got, want)
	}
}

func TestImageServiceRejectsIdentityOneLayerParent(t *testing.T) {
	store := state.MustNew(t.TempDir())
	payload := []byte("legacy managed")
	path := filepath.Join(t.TempDir(), "legacy.qcow2")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	contentDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	if err := store.AddImage(t.Context(), domain.Image{
		ID: "legacy-version", Tag: "legacy", Hash: "sha256:" + strings.Repeat("a", 64),
		DiskPath: path, Format: "qcow2", Arch: "x86_64", SizeBytes: int64(len(payload)),
		ContentDigest: contentDigest, Managed: true, IdentityVersion: 1, CreatedAt: time.Unix(1, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, imageBuilderFunc(func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
		t.Fatal("builder called for identity-version-1 parent")
		return domain.Image{}, nil
	}))
	_, err := service.Build(t.Context(), BuildRequest{Tag: "child", Directory: "/build/context", Parent: "legacy"})
	want := "layered image parent uses a legacy local identity\n" +
		"  parent image: legacy\n" +
		"  identity version: 1\n" +
		"  phase: resolve parent\n" +
		"  failure bundle: <failure-bundle>\n" +
		"  hint: rebuild the parent image before using '--from'"
	if got := normalizedImageBuildFailure(t, err, "resolve parent"); got != want {
		t.Fatalf("Build error = %q, want %q", got, want)
	}
}

func TestImageServiceRejectsLegacyDependencyIntroducedDuringBuild(t *testing.T) {
	store := state.MustNew(t.TempDir())
	buildDirectory := testBuildDirectory(t, "recipe")
	legacy := addLegacyImage(t, store, "cc000000-0000-4000-8000-000000000000", "legacy/base", filepath.Join(t.TempDir(), "legacy.qcow2"))
	source := filepath.Join(t.TempDir(), "built.qcow2")
	if err := os.WriteFile(source, []byte("built image"), 0o600); err != nil {
		t.Fatal(err)
	}
	builder := imageBuilderFunc(func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
		if err := store.Add(t.Context(), domain.Machine{
			ID: testMachineID, Name: "late-node", Image: legacy.Tag,
			BackingImageID: legacy.ID, BackingImageHash: legacy.Hash,
			State: domain.MachineStopped, CreatedAt: time.Now().UTC(),
		}); err != nil {
			return domain.Image{}, err
		}
		return domain.Image{DiskPath: source, Format: "qcow2", Arch: "x86_64"}, nil
	})
	service := NewImageService(store, nil, builder)
	service.ensureIdentity = func(context.Context, string) (identity.Identity, error) { return identity.Identity{}, nil }
	service.newIdentifier = func() (string, error) { return testImageID, nil }
	service.now = func() time.Time { return time.Date(2026, 8, 18, 0, 0, 0, 0, time.UTC) }

	_, err := service.Build(t.Context(), BuildRequest{Tag: "new/base", Directory: buildDirectory})
	want := fmt.Sprintf("image cannot be built while a machine uses a legacy image\n  requested image: new/base\n  dependent machine: late-node\n  legacy image: legacy/base\n  legacy version: %d\n  legacy artifact: %s\n  phase: publish image\n  failure bundle: <failure-bundle>\n  hint: destroy the machine before building the image", legacy.Version, legacy.DiskPath)
	if got := normalizedImageBuildFailure(t, err, "publish image"); got != want {
		t.Fatalf("Build() error = %q, want %q", got, want)
	}
	images, listErr := store.ListImages(t.Context())
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(images) != 1 || images[0].ID != legacy.ID {
		t.Fatalf("images after publication race = %#v", images)
	}
	entries, readErr := os.ReadDir(filepath.Join(store.Dir(), "images"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("publication race left managed artifacts: %#v", entries)
	}
}

func TestImageServiceTagsWithoutCopyingArtifact(t *testing.T) {
	store := state.MustNew(t.TempDir())
	source := domain.Image{
		ID: "source-version", Tag: "demo/base", Hash: "sha256:" + strings.Repeat("a", 64),
		DiskPath: "/images/base.qcow2", Format: "qcow2", CreatedAt: time.Unix(1, 0).UTC(),
	}
	if err := store.AddImage(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, nil)
	service.newIdentifier = func() (string, error) { return "tag-version", nil }
	service.now = func() time.Time { return time.Unix(2, 0) }

	tagged, err := service.Tag(t.Context(), TagRequest{Source: source.Tag, Target: "demo/stable"})
	if err != nil {
		t.Fatal(err)
	}
	if tagged.ID != "tag-version" || tagged.Tag != "demo/stable" || tagged.Hash != source.Hash ||
		tagged.DiskPath != source.DiskPath || tagged.CreatedAt != time.Unix(2, 0).UTC() {
		t.Fatalf("tagged image = %#v", tagged)
	}
}

func TestImageServiceDeletesImageAndArtifact(t *testing.T) {
	store := state.MustNew(t.TempDir())
	image := addLegacyImage(t, store, testImageID, "base", filepath.Join(t.TempDir(), "base.qcow2"))
	service := NewImageService(store, nil, nil)

	removed, err := service.Delete(t.Context(), DeletionRequest{Target: image.Tag})
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0].ID != image.ID {
		t.Fatalf("removed images = %#v", removed)
	}
	if _, err := store.ResolveImage(t.Context(), image.Tag); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("ResolveImage() error = %v", err)
	}
	if _, err := os.Stat(image.DiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("artifact remains: %v", err)
	}
}

func TestImageServiceRejectsDeletionWithDependents(t *testing.T) {
	store := state.MustNew(t.TempDir())
	image := addLegacyImage(t, store, testImageID, "base", filepath.Join(t.TempDir(), "base.qcow2"))
	if err := store.Add(t.Context(), domain.Machine{
		ID: testMachineID, Name: "node", Image: image.Tag,
		BackingImageID: image.ID, BackingImageHash: image.Hash,
		State: domain.MachineStopped, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, nil)

	_, err := service.Delete(t.Context(), DeletionRequest{Target: image.Tag})
	if !errors.Is(err, ErrImageInUse) {
		t.Fatalf("Delete() error = %v", err)
	}
	const want = "image cannot be deleted while machines use it\n  requested image: base\n  dependent machines:\n    bb000000  node\n  hint: remove the machines first, or use 'vm rmi --force base'"
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

// The stopped-machine fixture has no external runtime to discover.
type absentRuntimeBackend struct{ backend.VM }

func (absentRuntimeBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	return nil, nil
}

func TestImageServiceForceDeletionUsesMachineService(t *testing.T) {
	store := state.MustNew(t.TempDir())
	image := addLegacyImage(t, store, testImageID, "base", filepath.Join(t.TempDir(), "base.qcow2"))
	machineDirectory := filepath.Join(store.Dir(), "machines", testMachineID)
	if err := os.MkdirAll(machineDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machineDirectory, "disk.qcow2"), []byte("overlay"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: testMachineID, Name: "node", Image: image.Tag,
		BackingImageID: image.ID, BackingImageHash: image.Hash,
		DiskPath: filepath.Join(machineDirectory, "disk.qcow2"),
		State:    domain.MachineStopped, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	destroyer := &recordingMachineDestroyer{MachineDestroyer: lifecycle.NewMachineService(store, nil, absentRuntimeBackend{}, nil)}
	service := NewImageService(store, destroyer, nil)

	if _, err := service.Delete(t.Context(), DeletionRequest{Target: image.Tag, Force: true}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(destroyer.targets, []string{testMachineID}) {
		t.Fatalf("destroyed machines = %#v", destroyer.targets)
	}
	if _, err := store.Resolve(t.Context(), testMachineID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("machine remains: %v", err)
	}
	if _, err := os.Stat(machineDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("machine storage remains: %v", err)
	}
}

func TestImageServiceRejectsDependencyRaceInsideDeletionTransaction(t *testing.T) {
	base := state.MustNew(t.TempDir())
	image := addLegacyImage(t, base, testImageID, "base", filepath.Join(t.TempDir(), "base.qcow2"))
	store := &racingImageStore{Store: base, image: image}
	service := NewImageService(store, nil, nil)
	_, err := service.Delete(t.Context(), DeletionRequest{Target: image.Tag})
	if !errors.Is(err, ErrImageChanged) || !strings.Contains(err.Error(), "dependent machines changed during deletion") {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, resolveErr := base.ResolveImage(t.Context(), image.Tag); resolveErr != nil {
		t.Fatalf("raced image was removed: %v", resolveErr)
	}
	if _, statErr := os.Stat(image.DiskPath); statErr != nil {
		t.Fatalf("raced image artifact was removed: %v", statErr)
	}
}

func TestImageServiceReportsDeletedArtifactCleanupFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	image := addLegacyImage(t, store, testImageID, "base", filepath.Join(t.TempDir(), "base.qcow2"))
	removeErr := errors.New("remove artifact")
	service := NewImageService(store, nil, nil)
	service.remove = func(string) error { return removeErr }
	_, err := service.Delete(t.Context(), DeletionRequest{Target: image.Tag})
	if !errors.Is(err, removeErr) {
		t.Fatalf("Delete() error = %v", err)
	}
	want := fmt.Sprintf("image was deleted but its artifact could not be removed\n  image: base\n  version: %d\n  hash: %s\n  orphaned path: %s\n  hint: inspect and remove the orphaned directory manually", image.Version, image.Hash, image.DiskPath)
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if _, resolveErr := store.ResolveImage(t.Context(), image.Tag); !errors.Is(resolveErr, identifier.ErrNotFound) {
		t.Fatalf("deleted image record remains: %v", resolveErr)
	}
}

func TestImageServiceRejectsUnsafeManagedArtifactPath(t *testing.T) {
	store := state.MustNew(t.TempDir())
	image := domain.Image{
		ID: testImageID, Tag: "base", Hash: "sha256:" + strings.Repeat("a", 64),
		DiskPath: filepath.Join(t.TempDir(), "disk.qcow2"), Managed: true, CreatedAt: time.Now().UTC(),
	}
	if err := os.WriteFile(image.DiskPath, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddImage(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	image, err := store.ResolveImage(t.Context(), image.Tag)
	if err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, nil)

	_, err = service.Delete(t.Context(), DeletionRequest{Target: image.Tag})
	if err == nil {
		t.Fatal("Delete() unexpectedly succeeded")
	}
	expectedDirectory := filepath.Join(store.Dir(), "images", strings.TrimPrefix(image.Hash, "sha256:"))
	want := fmt.Sprintf("managed image artifact failed deletion safety validation\n  image: base\n  hash: %s\n  recorded path: %s\n  expected directory: %s\n  hint: inspect the state database and image storage; no artifact was removed", image.Hash, image.DiskPath, expectedDirectory)
	if got := err.Error(); got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
	if _, statErr := os.Stat(image.DiskPath); statErr != nil {
		t.Fatalf("unsafe artifact was removed: %v", statErr)
	}
}

func TestImageServicePrunesUnusedVersions(t *testing.T) {
	store := state.MustNew(t.TempDir())
	first := addLegacyImage(t, store, testImageID, "base", filepath.Join(t.TempDir(), "first.qcow2"))
	second := addLegacyImage(t, store, "cc000000-0000-4000-8000-000000000000", "base", filepath.Join(t.TempDir(), "second.qcow2"))
	service := NewImageService(store, nil, nil)

	removed, err := service.Prune(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0].ID != first.ID {
		t.Fatalf("pruned images = %#v", removed)
	}
	if _, err := os.Stat(first.DiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pruned artifact remains: %v", err)
	}
	if current, err := store.ResolveImage(t.Context(), second.Tag); err != nil || current.ID != second.ID {
		t.Fatalf("current image = %#v, %v", current, err)
	}
}

type imageBuilderFunc func(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error)

func (fn imageBuilderFunc) Build(ctx context.Context, directory string, variables map[string]string, parent *domain.Image, recipe domain.ImageRecipe) (domain.Image, error) {
	return fn(ctx, directory, variables, parent, recipe)
}

type inputAwareImageBuilder struct {
	outputDirectory string
	calls           []string
}

func (b *inputAwareImageBuilder) Build(_ context.Context, directory string, _ map[string]string, parent *domain.Image, _ domain.ImageRecipe) (domain.Image, error) {
	b.calls = append(b.calls, directory)
	source, err := os.ReadFile(filepath.Join(directory, "source.txt"))
	if err != nil {
		return domain.Image{}, err
	}
	if err := os.WriteFile(filepath.Join(directory, "packer-manifest.json"), []byte(fmt.Sprintf("generated build %d", len(b.calls))), 0o600); err != nil {
		return domain.Image{}, err
	}
	parentHash := ""
	if parent != nil {
		parentHash = parent.Hash
	}
	path := filepath.Join(b.outputDirectory, fmt.Sprintf("output-%d.qcow2", len(b.calls)))
	if err := os.WriteFile(path, []byte(string(source)+"\n"+parentHash), 0o600); err != nil {
		return domain.Image{}, err
	}
	return domain.Image{
		DiskPath: path, Format: "qcow2", Arch: "x86_64", ParentHash: parentHash,
		VirtualSizeBytes: 8 << 30,
	}, nil
}

type recipeImageBuilder struct {
	imageBuilderFunc
	recipe     domain.ImageRecipe
	inspectErr error
	inspected  string
}

func (b *recipeImageBuilder) Inspect(_ context.Context, directory string, _ map[string]string) (domain.ImageRecipe, error) {
	b.inspected = directory
	return b.recipe, b.inspectErr
}

type recordingMachineDestroyer struct {
	MachineDestroyer
	targets []string
}

func (d *recordingMachineDestroyer) Destroy(ctx context.Context, request lifecycle.DestructionRequest) (domain.Machine, error) {
	d.targets = append(d.targets, request.Target)
	return d.MachineDestroyer.Destroy(ctx, request)
}

type racingImageStore struct {
	*state.Store
	image domain.Image
}

func (s *racingImageStore) RemoveImageIf(ctx context.Context, target string, check func([]domain.Image, []identifier.Candidate) error) ([]domain.Image, error) {
	if err := s.Add(ctx, domain.Machine{
		ID: testMachineID, Name: "late-node", Image: s.image.Tag,
		BackingImageID: s.image.ID, BackingImageHash: s.image.Hash,
		State: domain.MachineStopped, CreatedAt: time.Now().UTC(),
	}); err != nil {
		return nil, err
	}
	return s.Store.RemoveImageIf(ctx, target, check)
}

func addLegacyImage(t *testing.T, store *state.Store, id, tag, path string) domain.Image {
	t.Helper()
	if err := os.WriteFile(path, []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddImage(t.Context(), domain.Image{
		ID: id, Tag: tag, DiskPath: path, Format: "qcow2", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	image, err := store.ResolveImage(t.Context(), tag)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func testBuildDirectory(t *testing.T, content string) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "source.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}
