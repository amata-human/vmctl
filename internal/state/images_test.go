// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func TestImageRemovalAndPruning(t *testing.T) {
	store := MustNew(t.TempDir())
	now := time.Now()
	images := []domain.Image{
		{ID: "aa000000-0000-4000-8000-000000000000", Tag: "used", DiskPath: "/images/used.qcow2", CreatedAt: now},
		{ID: "bb000000-0000-4000-8000-000000000000", Tag: "unused", DiskPath: "/images/unused.qcow2", CreatedAt: now.Add(time.Second)},
		{ID: "cc000000-0000-4000-8000-000000000000", Tag: "delete-me", DiskPath: "/images/delete.qcow2", CreatedAt: now.Add(2 * time.Second)},
	}
	for _, image := range images {
		if err := store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Image: "used", State: domain.MachineStopped, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	removed, err := store.RemoveImage(t.Context(), "delete-me")
	if err != nil || len(removed) != 1 || removed[0].Tag != "delete-me" {
		t.Fatalf("RemoveImage(cc) = %#v, %v", removed, err)
	}
	pruned, err := store.PruneImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(pruned) != 0 {
		t.Fatalf("PruneImages() = %#v, want no dangling versions", pruned)
	}
	remaining, err := store.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 {
		t.Fatalf("ListImages() = %#v, want used and unused current images", remaining)
	}
}

func TestRemoveImageReportsAmbiguousPrefix(t *testing.T) {
	store := MustNew(t.TempDir())
	for _, image := range []domain.Image{
		{ID: "aa000000-0000-4000-8000-000000000000", Hash: "aa000000", Tag: "one"},
		{ID: "ab000000-0000-4000-8000-000000000000", Hash: "ab000000", Tag: "two"},
	} {
		if err := store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.RemoveImage(t.Context(), "a"); err == nil {
		t.Fatal("RemoveImage(a) succeeded, want ambiguous error")
	} else {
		var ambiguous *identifier.AmbiguousError
		if !errors.As(err, &ambiguous) {
			t.Fatalf("RemoveImage(a) error = %T %v", err, err)
		}
	}
}

func TestImageTagCanBeRebuiltAndResolved(t *testing.T) {
	store := MustNew(t.TempDir())
	if err := store.AddImage(t.Context(), domain.Image{ID: "old", Tag: "demo/base", DiskPath: "/old"}); err != nil {
		t.Fatal(err)
	}
	if err := store.AddImage(t.Context(), domain.Image{ID: "new", Tag: "demo/base", DiskPath: "/new"}); err != nil {
		t.Fatal(err)
	}
	image, err := store.ResolveImage(t.Context(), "demo/base")
	if err != nil {
		t.Fatal(err)
	}
	if image.ID != "new" || image.DiskPath != "/new" {
		t.Fatalf("resolved stale image: %#v", image)
	}
	images, err := store.ListImages(t.Context())
	if err != nil || len(images) != 2 || images[0].Version != 1 || images[1].Version != 2 {
		t.Fatalf("ListImages = %#v, %v", images, err)
	}
}

func TestImageTagCreatesAndMovesNameWithoutCopyingArtifact(t *testing.T) {
	store := MustNew(t.TempDir())
	first := domain.Image{
		ID: "source-first", Tag: "builds/base", Hash: "sha256:" + strings.Repeat("a", 64),
		DiskPath: "/images/first.qcow2", Format: "qcow2", CreatedAt: time.Unix(1, 0).UTC(),
	}
	second := domain.Image{
		ID: "source-second", Tag: "builds/next", Hash: "sha256:" + strings.Repeat("b", 64),
		DiskPath: "/images/second.qcow2", Format: "qcow2", CreatedAt: time.Unix(2, 0).UTC(),
	}
	for _, image := range []domain.Image{first, second} {
		if err := store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}

	taggedAt := time.Unix(3, 0).UTC()
	tagged, err := store.TagImage(t.Context(), "builds/base", "releases/stable", "tag-first", taggedAt)
	if err != nil {
		t.Fatal(err)
	}
	if tagged.ID != "tag-first" || tagged.Tag != "releases/stable" || tagged.Version != 1 ||
		tagged.Hash != first.Hash || tagged.DiskPath != first.DiskPath || tagged.CreatedAt != taggedAt || !tagged.Current {
		t.Fatalf("first tag = %#v", tagged)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Image: tagged.Tag, State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}

	retaggedAt := time.Unix(4, 0).UTC()
	retagged, err := store.TagImage(t.Context(), second.Hash, tagged.Tag, "tag-second", retaggedAt)
	if err != nil {
		t.Fatal(err)
	}
	if retagged.ID != "tag-second" || retagged.Version != 2 || retagged.Hash != second.Hash || retagged.DiskPath != second.DiskPath || !retagged.Current {
		t.Fatalf("moved tag = %#v", retagged)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BackingImageID != tagged.ID || machine.BackingImageHash != first.Hash {
		t.Fatalf("machine backing image moved with tag: %#v", machine)
	}

	idempotent, err := store.TagImage(t.Context(), "builds/next", tagged.Tag, "unused-id", time.Unix(5, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if idempotent.ID != retagged.ID || idempotent.Version != retagged.Version {
		t.Fatalf("idempotent tag = %#v, want existing %#v", idempotent, retagged)
	}
	images, err := store.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var targetVersions []domain.Image
	for _, image := range images {
		if image.Tag == tagged.Tag {
			targetVersions = append(targetVersions, image)
		}
	}
	if len(targetVersions) != 2 || targetVersions[0].Current || !targetVersions[1].Current {
		t.Fatalf("target versions = %#v", targetVersions)
	}
}

func TestPublishedImageVersionsAreImmutableAndMachinesStayPinned(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	source := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(source, []byte("version one"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := store.PublishImage(t.Context(), domain.Image{
		ID: "11111111-1111-4111-8111-111111111111", Tag: "demo/base",
		DiskPath: source, Format: "qcow2", CreatedAt: time.Now().UTC(),
	})

	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Image: "demo/base", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("version two"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := store.PublishImage(t.Context(), domain.Image{
		ID: "22222222-2222-4222-8222-222222222222", Tag: "demo/base",
		DiskPath: source, Format: "qcow2", CreatedAt: time.Now().UTC().Add(time.Second),
	})

	if err != nil {
		t.Fatal(err)
	}
	if first.Version != 1 || second.Version != 2 || first.Hash == second.Hash || first.DiskPath == second.DiskPath {
		t.Fatalf("published versions = %#v, %#v", first, second)
	}
	data, err := os.ReadFile(first.DiskPath)
	if err != nil || string(data) != "version one" {
		t.Fatalf("first immutable artifact = %q, %v", data, err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.BackingImageID != first.ID || machine.BackingImageHash != first.Hash {
		t.Fatalf("machine backing version changed: %#v", machine)
	}
	latest, err := store.ResolveImage(t.Context(), "demo/base")
	if err != nil || latest.ID != second.ID {
		t.Fatalf("latest image = %#v, %v", latest, err)
	}
	removed, err := store.RemoveImage(t.Context(), second.Hash)
	if err != nil || len(removed) != 1 || removed[0].ID != second.ID {
		t.Fatalf("remove latest by hash = %#v, %v", removed, err)
	}
	latest, err = store.ResolveImage(t.Context(), "demo/base")
	if err != nil || latest.ID != first.ID {
		t.Fatalf("retagged latest image = %#v, %v", latest, err)
	}
	if _, err := store.RemoveImage(t.Context(), "demo/base"); !errors.Is(err, ErrImageInUse) {
		t.Fatalf("remove referenced name error = %v, want ErrImageInUse", err)
	}
}

func TestPublishedImagePreservesSparseAllocation(t *testing.T) {
	const logicalSize = int64(16 << 20)
	source := filepath.Join(t.TempDir(), "sparse.qcow2")
	writeSparseImageFixture(t, source, logicalSize)
	sourceAllocated := allocatedFileBytes(t, source)

	store := MustNew(t.TempDir())
	image, err := store.PublishImage(t.Context(), domain.Image{
		ID: "sparse-image", Tag: "demo/sparse", DiskPath: source,
		Format: "qcow2", Arch: "x86_64", CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if image.SizeBytes != logicalSize {
		t.Fatalf("published SizeBytes = %d, want %d", image.SizeBytes, logicalSize)
	}
	info, err := os.Stat(image.DiskPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != logicalSize {
		t.Fatalf("published logical size = %d, want %d", info.Size(), logicalSize)
	}
	if err := store.VerifyImage(image); err != nil {
		t.Fatalf("VerifyImage() error = %v", err)
	}

	publishedAllocated := allocatedFileBytes(t, image.DiskPath)
	if sourceAllocated < logicalSize/8 && publishedAllocated >= logicalSize/8 {
		t.Fatalf("published allocation = %d bytes for %d-byte sparse source", publishedAllocated, logicalSize)
	}
}

func TestIdenticalPublishedVersionsShareContentAddressedArtifact(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	source := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(source, []byte("identical image"), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata := domain.Image{Tag: "demo/base", DiskPath: source, Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048}
	first := metadata
	first.ID, first.CreatedAt = "first-version", time.Now().UTC()
	first, err := store.PublishImage(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	second := metadata
	second.ID, second.CreatedAt = "second-version", time.Now().UTC().Add(time.Second)
	second, err = store.PublishImage(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if first.Hash != second.Hash || first.DiskPath != second.DiskPath {
		t.Fatalf("identical versions did not share artifact: %#v, %#v", first, second)
	}
	if first.Version != 1 || second.Version != 2 {
		t.Fatalf("versions = %d, %d", first.Version, second.Version)
	}
	removed, err := store.RemoveImage(t.Context(), first.Hash)
	if err != nil || len(removed) != 2 {
		t.Fatalf("RemoveImage(hash) = %#v, %v", removed, err)
	}
	if images, err := store.ListImages(t.Context()); err != nil || len(images) != 0 {
		t.Fatalf("remaining images = %#v, %v", images, err)
	}
}

func TestHashDeletionRemovesEveryNameVersionSharingArtifact(t *testing.T) {
	store := MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(source, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := store.PublishImage(t.Context(), domain.Image{ID: "first", Tag: "one", DiskPath: source, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.PublishImage(t.Context(), domain.Image{ID: "second", Tag: "two", DiskPath: source, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if first.Hash != second.Hash {
		t.Fatalf("shared artifact hashes = %q, %q", first.Hash, second.Hash)
	}
	removed, err := store.RemoveImage(t.Context(), first.Hash)
	if err != nil || len(removed) != 2 {
		t.Fatalf("RemoveImage(hash) = %#v, %v", removed, err)
	}
	if images, err := store.ListImages(t.Context()); err != nil || len(images) != 0 {
		t.Fatalf("remaining images = %#v, %v", images, err)
	}
}

func TestImportedImagePolicyIsAtomicAndIdempotent(t *testing.T) {
	store := MustNew(t.TempDir())
	firstPath := filepath.Join(t.TempDir(), "first.raw")
	secondPath := filepath.Join(t.TempDir(), "second.raw")
	if err := os.WriteFile(firstPath, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := store.PublishImage(t.Context(), domain.Image{ID: "first", Tag: "base", DiskPath: firstPath, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	idempotent := first
	idempotent.ID, idempotent.DiskPath, idempotent.CreatedAt = "idempotent", firstPath, time.Now().UTC().Add(time.Second)
	idempotent, err = store.PublishImportedImage(t.Context(), idempotent, false)
	if err != nil || idempotent.ID != first.ID {
		t.Fatalf("idempotent import = %#v, %v", idempotent, err)
	}
	secondSource := MustNew(t.TempDir())
	second, err := secondSource.PublishImage(t.Context(), domain.Image{ID: "second", Tag: "source", DiskPath: secondPath, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	second.ID, second.Tag, second.DiskPath, second.CreatedAt = "imported-second", "base", secondPath, time.Now().UTC().Add(2*time.Second)
	if _, err := store.PublishImportedImage(t.Context(), second, false); err == nil || !strings.Contains(err.Error(), "already points") {
		t.Fatalf("non-replacing import error = %v", err)
	}
	images, err := store.ListImages(t.Context())
	if err != nil || len(images) != 1 || images[0].Hash != first.Hash {
		t.Fatalf("failed import mutated versions: %#v, %v", images, err)
	}
	replaced, err := store.PublishImportedImage(t.Context(), second, true)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Version != 2 || replaced.Hash != second.Hash || !replaced.Current {
		t.Fatalf("replacement = %#v", replaced)
	}
	images, err = store.ListImages(t.Context())
	if err != nil || len(images) != 2 {
		t.Fatalf("replacement history = %#v, %v", images, err)
	}
	for _, image := range images {
		switch image.ID {
		case first.ID:
			if image.Hash != first.Hash || image.Version != first.Version || image.Current {
				t.Fatalf("replacement changed the original version: %#v", image)
			}
		case replaced.ID:
			if image.Hash != replaced.Hash || image.Version != replaced.Version || !image.Current {
				t.Fatalf("replacement was not retained as current: %#v", image)
			}
		default:
			t.Fatalf("replacement created an unexpected version: %#v", image)
		}
	}
}

func TestImportedImageStartsNewLocalVersionSequence(t *testing.T) {
	store := MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(source, []byte("imported image"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImportedImage(t.Context(), domain.Image{
		ID: "imported", Tag: "base", Version: 17, DiskPath: source,
		Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC(),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if image.Version != 1 || !image.Current {
		t.Fatalf("first imported local version = %#v", image)
	}
}

func TestVerifyMachineImageCoversMissingAndCorruptBacking(t *testing.T) {
	store := MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(source, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{ID: "image", Tag: "base", DiskPath: source, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{Name: "node", BackingImageID: image.ID, BackingImageHash: image.Hash}
	if err := store.VerifyMachineImage(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image.DiskPath, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyMachineImage(t.Context(), machine); err == nil || !strings.Contains(err.Error(), "integrity verification") {
		t.Fatalf("corrupt backing error = %v", err)
	}
	machine.BackingImageID = "missing"
	if err := store.VerifyMachineImage(t.Context(), machine); err == nil || !strings.Contains(err.Error(), "record is missing") {
		t.Fatalf("missing backing error = %v", err)
	}
}

func TestManagedImageDriftIsDetected(t *testing.T) {
	store := MustNew(t.TempDir())
	source := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(source, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{
		ID: "33333333-3333-4333-8333-333333333333", Tag: "base",
		DiskPath: source, Format: "raw", CreatedAt: time.Now().UTC(),
	})

	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(image.DiskPath, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.VerifyImage(image); err == nil || !strings.Contains(err.Error(), "failed integrity verification") {
		t.Fatalf("VerifyImage error = %v", err)
	}
}

func TestManagedImageVerificationObservesCancellationWhileReading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large-disk")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(4 << 30); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err = store.VerifyImageContext(ctx, domain.Image{
		Managed: true, Tag: "large-layer", Version: 1, DiskPath: path,
		ContentDigest: "sha256:" + strings.Repeat("0", 64), SizeBytes: 4 << 30,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("VerifyImageContext() error = %v, want context deadline", err)
	}
}

func TestManagedImageVerificationReportsDeadlineAsTimeoutNotCorruption(t *testing.T) {
	store := MustNew(t.TempDir())
	image := domain.Image{
		Managed: true, Tag: "lab", Version: 1, Hash: "sha256:abc", DiskPath: "/images/lab/disk.qcow2",
		ContentDigest: "sha256:" + strings.Repeat("0", 64), SizeBytes: 1,
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	err := store.VerifyImageContext(ctx, image)
	want := "managed image artifact verification timed out\n  image: lab\n  version: 1\n  hash: sha256:abc\n  expected path: /images/lab/disk.qcow2\n  system error: context deadline exceeded"
	if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("VerifyImageContext() error = %v, want timeout diagnostic %q", err, want)
	}

	canceled, stop := context.WithCancel(t.Context())
	stop()
	if err := store.VerifyImageContext(canceled, image); !errors.Is(err, context.Canceled) || diagnostic.Primary(err) != nil {
		t.Fatalf("VerifyImageContext() canceled error = %v, want the bare cancellation", err)
	}
}

func TestConcurrentMachineRegistrationAndImageDeletionPreserveReferences(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		store := MustNew(t.TempDir())
		image := domain.Image{
			ID: fmt.Sprintf("image-%d", iteration), Tag: "base",
			Hash: fmt.Sprintf("hash-%d", iteration), DiskPath: "/base.qcow2",
			CreatedAt: time.Now().UTC(),
		}
		if err := store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
		resolved, err := store.ResolveImage(t.Context(), "base")
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var addErr, removeErr error
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			<-start
			addErr = store.Add(t.Context(), domain.Machine{
				ID: fmt.Sprintf("machine-%d", iteration), Name: "node", Image: "base",
				BackingImageID: resolved.ID, BackingImageHash: resolved.Hash,
				State: domain.MachineStopped, CreatedAt: time.Now().UTC(),
			})

		}()
		go func() {
			defer wait.Done()
			<-start
			_, removeErr = store.RemoveImage(t.Context(), "base")
		}()
		close(start)
		wait.Wait()

		if addErr == nil {
			if !errors.Is(removeErr, ErrImageInUse) {
				t.Fatalf("iteration %d: registered machine with delete error %v", iteration, removeErr)
			}
			if _, err := store.ResolveImage(t.Context(), "base"); err != nil {
				t.Fatalf("iteration %d: registered machine lost image: %v", iteration, err)
			}
		} else {
			if removeErr != nil {
				t.Fatalf("iteration %d: add error %v and delete error %v", iteration, addErr, removeErr)
			}
			if machines, err := store.List(t.Context()); err != nil || len(machines) != 0 {
				t.Fatalf("iteration %d: failed registration persisted machine %#v, %v", iteration, machines, err)
			}
		}
	}
}

func writeSparseImageFixture(t *testing.T, path string, logicalSize int64) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := file.Truncate(logicalSize); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte("begin"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte("end"), logicalSize-3); err != nil {
		t.Fatal(err)
	}
}

func allocatedFileBytes(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("file information for %q does not include allocated blocks", path)
	}
	return stat.Blocks * 512
}
