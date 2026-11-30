// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/state"
)

type bundleLayerInspector struct {
	rootHash  string
	childHash string
	rootSize  int64
	childSize int64
	invalid   bool
}

func (i bundleLayerInspector) Inspect(_ context.Context, path string) (qemuimg.Info, error) {
	hash := filepath.Base(filepath.Dir(path))
	switch hash {
	case strings.TrimPrefix(i.rootHash, "sha256:"):
		return qemuimg.Info{Path: path, Format: "qcow2", VirtualSizeBytes: i.rootSize}, nil
	case strings.TrimPrefix(i.childHash, "sha256:"):
		rootDirectory := filepath.Join(filepath.Dir(filepath.Dir(path)), strings.TrimPrefix(i.rootHash, "sha256:"))
		backing := filepath.Join("..", strings.TrimPrefix(i.rootHash, "sha256:"), "disk.qcow2")
		if i.invalid {
			backing = filepath.Join("..", "wrong-parent", "disk.qcow2")
		}
		return qemuimg.Info{
			Path: path, Format: "qcow2", VirtualSizeBytes: i.childSize,
			BackingFilename:     backing,
			FullBackingFilename: filepath.Join(rootDirectory, "disk.qcow2"),
		}, nil
	default:
		return qemuimg.Info{}, errors.New("unexpected image layer path")
	}
}

func (bundleLayerInspector) CreateOverlay(context.Context, qemuimg.OverlayRequest) error {
	return errors.New("unexpected overlay creation")
}
func (bundleLayerInspector) Convert(context.Context, qemuimg.ConvertRequest) error {
	return errors.New("unexpected conversion")
}
func (bundleLayerInspector) Rebase(context.Context, qemuimg.RebaseRequest) error {
	return errors.New("unexpected rebase")
}

type flatteningDiskClient struct {
	infos            map[string]qemuimg.Info
	converts         []qemuimg.ConvertRequest
	convertErr       error
	flattenedBacking string
}

func (c *flatteningDiskClient) CreateOverlay(context.Context, qemuimg.OverlayRequest) error {
	return errors.New("unexpected overlay creation")
}

func (c *flatteningDiskClient) Convert(_ context.Context, request qemuimg.ConvertRequest) error {
	c.converts = append(c.converts, request)
	if c.convertErr != nil {
		return c.convertErr
	}
	file, err := os.OpenFile(request.Destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write([]byte("flattened-begin")); err != nil {
		return errors.Join(err, file.Close())
	}
	if _, err := file.Seek(8<<20, 0); err != nil {
		return errors.Join(err, file.Close())
	}
	if _, err := file.Write([]byte("flattened-end")); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return err
	}
	source := c.infos[request.Source]
	c.infos[request.Destination] = qemuimg.Info{
		Path: request.Destination, Format: request.Format, VirtualSizeBytes: source.VirtualSizeBytes,
		BackingFilename: c.flattenedBacking, FullBackingFilename: c.flattenedBacking,
	}
	return nil
}

func (c *flatteningDiskClient) Inspect(_ context.Context, path string) (qemuimg.Info, error) {
	info, found := c.infos[path]
	if !found {
		return qemuimg.Info{}, fmt.Errorf("unexpected image inspection: %s", path)
	}
	return info, nil
}

func (*flatteningDiskClient) Rebase(context.Context, qemuimg.RebaseRequest) error {
	return errors.New("unexpected rebase")
}

func newLayeredExportFixture(t *testing.T) (*state.Store, domain.Image, domain.Image, *flatteningDiskClient) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	rootPath := filepath.Join(t.TempDir(), "root.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(rootPath, []byte("root sectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("child sectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := store.PublishImage(t.Context(), domain.Image{
		ID: "root-version", Tag: "base", DiskPath: rootPath, Format: "qcow2", Arch: "x86_64",
		CPUModel: "host", CPUs: 2, MemoryMiB: 2048, VirtualSizeBytes: 8 << 30, CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	probes := &domain.ProbeRegistration{Version: 1, Readiness: &domain.ProbeSpec{Provider: "ssh", Command: []string{"true"}}}
	child, err := store.PublishImage(t.Context(), domain.Image{
		ID: "child-version", Tag: "demo/app", ParentHash: root.Hash, DiskPath: childPath,
		Format: "qcow2", Arch: "x86_64", CPUModel: "max", CPUs: 4, MemoryMiB: 4096,
		BootOnceNetwork: true, SSHUser: "ubuntu", Probes: probes,
		VirtualSizeBytes: 12 << 30, CreatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	canonical := filepath.Join("..", strings.TrimPrefix(root.Hash, "sha256:"), filepath.Base(root.DiskPath))
	disks := &flatteningDiskClient{infos: map[string]qemuimg.Info{
		root.DiskPath: {Path: root.DiskPath, Format: "qcow2", VirtualSizeBytes: root.VirtualSizeBytes},
		child.DiskPath: {
			Path: child.DiskPath, Format: "qcow2", VirtualSizeBytes: child.VirtualSizeBytes,
			BackingFilename: canonical, FullBackingFilename: root.DiskPath,
		},
	}}
	return store, root, child, disks
}

func assertNoFlattenedExportStorage(t *testing.T, directory string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".export-flatten-") {
			t.Fatalf("temporary flattened export storage remains: %s", entry.Name())
		}
	}
}

func allocatedExportFileBytes(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("file stat does not expose block allocation: %T", info.Sys())
	}
	return stat.Blocks * 512
}

func TestImageServiceExportsFlattenedSingleLayer(t *testing.T) {
	sourceStore, _, source, disks := newLayeredExportFixture(t)
	artifactPath := filepath.Join(t.TempDir(), "flattened.vmi")
	exporter := NewImageService(sourceStore, nil, nil)
	exporter.Disks = disks
	result, err := exporter.Export(t.Context(), ExportRequest{Target: source.Tag, Destination: artifactPath, Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Streamed || result.Image.Hash == source.Hash || result.Image.ParentHash != "" || result.Image.IdentityVersion != imageartifact.IdentityVersion {
		t.Fatalf("flattened export result = %#v", result)
	}
	if len(disks.converts) != 1 || disks.converts[0].Source != source.DiskPath || disks.converts[0].Format != "qcow2" || !disks.converts[0].Sparse {
		t.Fatalf("flatten conversion = %#v", disks.converts)
	}
	if images, err := sourceStore.ListImages(t.Context()); err != nil || len(images) != 2 {
		t.Fatalf("source catalog after flattened export = %#v, %v", images, err)
	}
	assertNoFlattenedExportStorage(t, sourceStore.Dir())

	destinationStore := state.MustNew(t.TempDir())
	importer := NewImageService(destinationStore, nil, nil)
	importer.Disks = standaloneInspector{info: qemuimg.Info{Format: source.Format, VirtualSizeBytes: source.VirtualSizeBytes}}
	importer.newIdentifier = func() (string, error) { return "flattened-import", nil }
	imported, err := importer.Import(t.Context(), ImportRequest{SourcePath: artifactPath, Tag: "copied/app"})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := destinationStore.ResolveImageChain(t.Context(), imported)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 1 || chain[0].ParentHash != "" || chain[0].Hash != result.Image.Hash || chain[0].VirtualSizeBytes != source.VirtualSizeBytes {
		t.Fatalf("imported flattened chain = %#v", chain)
	}
	if imported.Arch != source.Arch || imported.CPUModel != source.CPUModel || imported.CPUs != source.CPUs || imported.MemoryMiB != source.MemoryMiB || imported.BootOnceNetwork != source.BootOnceNetwork || imported.SSHUser != source.SSHUser || !reflect.DeepEqual(imported.Probes, source.Probes) {
		t.Fatalf("flattened runtime metadata changed: source %#v imported %#v", source, imported)
	}
	info, err := os.Stat(imported.DiskPath)
	if err != nil {
		t.Fatal(err)
	}
	if allocated := allocatedExportFileBytes(t, imported.DiskPath); allocated >= info.Size()/4 {
		t.Fatalf("imported flattened disk allocation = %d bytes for %d-byte sparse file", allocated, info.Size())
	}
}

func TestImageServiceFlattenedExportPreservesLiveQEMUContents(t *testing.T) {
	const virtualSize = int64(16 << 20)
	ctx := t.Context()
	disks := qemuimg.NewLive()
	rawPath := filepath.Join(t.TempDir(), "root.raw")
	raw, err := os.OpenFile(rawPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Write([]byte("root-begin")); err != nil {
		t.Fatal(errors.Join(err, raw.Close()))
	}
	if _, err := raw.Seek(virtualSize-int64(len("root-end")), 0); err != nil {
		t.Fatal(errors.Join(err, raw.Close()))
	}
	if _, err := raw.Write([]byte("root-end")); err != nil {
		t.Fatal(errors.Join(err, raw.Close()))
	}
	if err := raw.Sync(); err != nil {
		t.Fatal(errors.Join(err, raw.Close()))
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	rootSource := filepath.Join(t.TempDir(), "root.qcow2")
	if err := disks.Convert(ctx, qemuimg.ConvertRequest{Source: rawPath, Destination: rootSource, Format: "qcow2"}); err != nil {
		if errors.Is(err, qemuimg.ErrNotInstalled) {
			t.Skip("qemu-img is not installed")
		}
		t.Fatal(err)
	}
	store := state.MustNew(t.TempDir())
	root, err := store.PublishImage(ctx, domain.Image{
		ID: "live-root", Tag: "live/root", DiskPath: rootSource, Format: "qcow2", Arch: "x86_64",
		VirtualSizeBytes: virtualSize, CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	imageStorage := filepath.Dir(filepath.Dir(root.DiskPath))
	childDirectory, err := os.MkdirTemp(imageStorage, ".flatten-live-child-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(childDirectory); err != nil {
			t.Errorf("remove live child fixture: %v", err)
		}
	})
	childSource := filepath.Join(childDirectory, "disk.qcow2")
	canonical := filepath.Join("..", strings.TrimPrefix(root.Hash, "sha256:"), filepath.Base(root.DiskPath))
	if err := disks.CreateOverlay(ctx, qemuimg.OverlayRequest{
		BackingPath: canonical, BackingFormat: "qcow2", Destination: childSource, Format: "qcow2",
	}); err != nil {
		t.Fatal(err)
	}
	child, err := store.PublishImage(ctx, domain.Image{
		ID: "live-child", Tag: "live/child", ParentHash: root.Hash, DiskPath: childSource,
		Format: "qcow2", Arch: "x86_64", CPUModel: "host", CPUs: 2, MemoryMiB: 2048,
		SSHUser: "ubuntu", VirtualSizeBytes: virtualSize, CreatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(t.TempDir(), "flattened.vmi")
	service := NewImageService(store, nil, nil)
	result, err := service.Export(ctx, ExportRequest{Target: child.Tag, Destination: artifactPath, Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	destination := state.MustNew(t.TempDir())
	importer := NewImageService(destination, nil, nil)
	importer.newIdentifier = func() (string, error) { return "live-import", nil }
	imported, err := importer.Import(ctx, ImportRequest{SourcePath: artifactPath})
	if err != nil {
		t.Fatal(err)
	}
	info, err := disks.Inspect(ctx, imported.DiskPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.BackingFilename != "" || info.FullBackingFilename != "" || info.VirtualSizeBytes != virtualSize || info.ActualSizeBytes >= virtualSize/4 {
		t.Fatalf("imported flattened QCOW info = %#v", info)
	}
	flattenedRaw := filepath.Join(t.TempDir(), "flattened.raw")
	if err := disks.Convert(ctx, qemuimg.ConvertRequest{Source: imported.DiskPath, Destination: flattenedRaw, Format: "raw"}); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(flattenedRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("flattened QCOW logical contents differ from the complete source chain")
	}
	if result.Image.Hash != imported.Hash || result.Image.Hash == child.Hash || imported.ParentHash != "" || imported.CPUModel != child.CPUModel || imported.SSHUser != child.SSHUser {
		t.Fatalf("live flattened result/import = %#v/%#v", result.Image, imported)
	}
	assertNoFlattenedExportStorage(t, store.Dir())
}

func TestImageServiceFlattenedStreamExportUsesDerivedIdentity(t *testing.T) {
	sourceStore, _, source, disks := newLayeredExportFixture(t)
	exporter := NewImageService(sourceStore, nil, nil)
	exporter.Disks = disks
	var stream bytes.Buffer
	result, err := exporter.Export(t.Context(), ExportRequest{Target: source.Tag, Destination: "-", Output: &stream, Flatten: true})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Streamed || result.Image.Hash == source.Hash || stream.Len() == 0 {
		t.Fatalf("flattened stream result = %#v, bytes = %d", result, stream.Len())
	}
	assertNoFlattenedExportStorage(t, sourceStore.Dir())
	importer := NewImageService(state.MustNew(t.TempDir()), nil, nil)
	importer.Disks = standaloneInspector{info: qemuimg.Info{Format: source.Format, VirtualSizeBytes: source.VirtualSizeBytes}}
	importer.newIdentifier = func() (string, error) { return "stream-flattened", nil }
	imported, err := importer.Import(t.Context(), ImportRequest{SourcePath: "-", Input: bytes.NewReader(stream.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	if imported.Hash != result.Image.Hash || imported.ParentHash != "" {
		t.Fatalf("streamed flattened import = %#v", imported)
	}
}

func TestImageServiceFlattenFailureIsStructuredAndCleansTemporaryStorage(t *testing.T) {
	store, _, source, disks := newLayeredExportFixture(t)
	disks.convertErr = errors.New("simulated conversion failure")
	service := NewImageService(store, nil, nil)
	service.Disks = disks
	var output bytes.Buffer
	_, err := service.Export(t.Context(), ExportRequest{Target: source.Tag, Destination: "-", Output: &output, Flatten: true})
	want := "image could not be flattened\n" +
		"  image: demo/app\n" +
		"  stage: convert image chain\n" +
		"  hint: verify the source image chain and available temporary storage, then retry"
	if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("flatten failure = %q, want %q", err, want)
	}
	if output.Len() != 0 {
		t.Fatalf("failed flattened export wrote %d stream bytes", output.Len())
	}
	assertNoFlattenedExportStorage(t, store.Dir())
}

func TestImageServiceFlattenedExportPreservesExistingDestination(t *testing.T) {
	store, _, source, disks := newLayeredExportFixture(t)
	destination := filepath.Join(t.TempDir(), "existing.vmi")
	if err := os.WriteFile(destination, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, nil)
	service.Disks = disks
	_, err := service.Export(t.Context(), ExportRequest{Target: source.Tag, Destination: destination, Flatten: true})
	want := "image artifact destination already exists\n  image: demo/app\n  destination: " + destination + "\n  hint: choose a different destination or remove the existing file"
	if err == nil || err.Error() != want {
		t.Fatalf("flattened existing-destination error = %q, want %q", err, want)
	}
	data, readErr := os.ReadFile(destination)
	if readErr != nil || string(data) != "preserve" {
		t.Fatalf("existing destination = %q, %v", data, readErr)
	}
	assertNoFlattenedExportStorage(t, store.Dir())
}

func TestImageServiceFlattenedFileExportDoesNotPublishAfterCleanupFailure(t *testing.T) {
	store, _, source, disks := newLayeredExportFixture(t)
	destination := filepath.Join(t.TempDir(), "flattened.vmi")
	service := NewImageService(store, nil, nil)
	service.Disks = disks
	injected := errors.New("simulated cleanup failure")
	var removedPath string
	removeAttempts := 0
	service.removeAll = func(path string) error {
		removedPath = path
		removeAttempts++
		removeErr := os.RemoveAll(path)
		if removeAttempts == 1 {
			return errors.Join(removeErr, injected)
		}
		return removeErr
	}
	_, err := service.Export(t.Context(), ExportRequest{Target: source.Tag, Destination: destination, Flatten: true})
	want := "temporary flattened image storage could not be durably removed\n" +
		"  expected path: " + removedPath + "\n" +
		"  system error: simulated cleanup failure"
	if err == nil || err.Error() != want || !errors.Is(err, injected) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
		t.Fatalf("flattened cleanup failure = %q, want %q", err, want)
	}
	if removeAttempts != 2 {
		t.Fatalf("flattened cleanup attempts = %d, want 2", removeAttempts)
	}
	if _, statErr := os.Stat(destination); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("flattened destination was published after cleanup failure: %v", statErr)
	}
	assertNoFlattenedExportStorage(t, store.Dir())
}

func TestImageServiceExportsAndImportsFile(t *testing.T) {
	sourceStore := state.MustNew(t.TempDir())
	sourceDisk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(sourceDisk, []byte("portable image"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceImage, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "source-version", Tag: "demo/base", DiskPath: sourceDisk, Format: "qcow2",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, CreatedAt: time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(t.TempDir(), "base.vmi")
	exporter := NewImageService(sourceStore, nil, nil)
	result, err := exporter.Export(t.Context(), ExportRequest{Target: sourceImage.Tag, Destination: artifactPath})
	if err != nil {
		t.Fatal(err)
	}
	if result.Streamed || result.Image.Hash != sourceImage.Hash {
		t.Fatalf("export result = %#v", result)
	}
	info, err := os.Stat(artifactPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("artifact mode = %v, want 0600", info.Mode().Perm())
	}

	destinationStore := state.MustNew(t.TempDir())
	importer := NewImageService(destinationStore, nil, nil)
	importer.Disks = standaloneInspector{info: qemuimg.Info{Format: sourceImage.Format}}
	importer.newIdentifier = func() (string, error) { return "imported-version", nil }
	importedAt := time.Date(2026, 8, 18, 19, 30, 0, 0, time.FixedZone("test", -7*60*60))
	importer.now = func() time.Time { return importedAt }
	imported, err := importer.Import(t.Context(), ImportRequest{SourcePath: artifactPath, Tag: "copied/base"})
	if err != nil {
		t.Fatal(err)
	}
	if imported.ID != "imported-version" || imported.Tag != "copied/base" || imported.Hash != sourceImage.Hash ||
		imported.Version != 1 || !imported.CreatedAt.Equal(importedAt.UTC()) || !imported.Managed {
		t.Fatalf("imported image = %#v", imported)
	}
	entries, err := os.ReadDir(filepath.Join(destinationStore.Dir(), "images"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".import-") {
			t.Fatalf("temporary import storage remains: %s", entry.Name())
		}
	}
}

func TestImageServiceStreamsExportAndImport(t *testing.T) {
	sourceStore := state.MustNew(t.TempDir())
	sourceDisk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(sourceDisk, []byte("streamed image"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceImage, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "source-version", Tag: "stream/base", DiskPath: sourceDisk,
		Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	service := NewImageService(sourceStore, nil, nil)
	result, err := service.Export(t.Context(), ExportRequest{Target: sourceImage.Tag, Destination: "-", Output: &stream})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Streamed || stream.Len() == 0 {
		t.Fatalf("stream export = %#v, %d bytes", result, stream.Len())
	}

	destinationStore := state.MustNew(t.TempDir())
	importer := NewImageService(destinationStore, nil, nil)
	importer.Disks = standaloneInspector{info: qemuimg.Info{Format: sourceImage.Format}}
	importer.newIdentifier = func() (string, error) { return "stream-import", nil }
	imported, err := importer.Import(t.Context(), ImportRequest{SourcePath: "-", Input: bytes.NewReader(stream.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	if imported.Tag != sourceImage.Tag || imported.Hash != sourceImage.Hash {
		t.Fatalf("streamed import = %#v", imported)
	}
}

func TestImageServiceExportsAndImportsCompleteLayerChain(t *testing.T) {
	sourceStore := state.MustNew(t.TempDir())
	rootPath := filepath.Join(t.TempDir(), "root.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(rootPath, []byte("root sectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("child sectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "root-version", Tag: "base", DiskPath: rootPath, Format: "qcow2", Arch: "x86_64",
		VirtualSizeBytes: 8 << 30, CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "child-version", Tag: "app", ParentHash: root.Hash, DiskPath: childPath,
		Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 12 << 30,
		CreatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var artifact bytes.Buffer
	exporter := NewImageService(sourceStore, nil, nil)
	if _, err := exporter.ExportArtifact(t.Context(), child.Tag, &artifact); err != nil {
		t.Fatal(err)
	}
	destinationStore := state.MustNew(t.TempDir())
	importer := NewImageService(destinationStore, nil, nil)
	importer.Disks = bundleLayerInspector{rootHash: root.Hash, childHash: child.Hash, rootSize: root.VirtualSizeBytes, childSize: child.VirtualSizeBytes}
	importer.newIdentifier = func() (string, error) { return "imported-child", nil }
	published, err := importer.ImportArtifact(t.Context(), ArtifactImportRequest{
		Source: bytes.NewReader(artifact.Bytes()), SourceLabel: "layered.vmi", Tag: "copied/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := destinationStore.ResolveImageChain(t.Context(), published)
	if err != nil || len(chain) != 2 || chain[0].Hash != root.Hash || chain[1].Hash != child.Hash {
		t.Fatalf("imported chain = %#v, %v", chain, err)
	}
	for _, layer := range chain {
		if _, err := os.Stat(layer.DiskPath); err != nil {
			t.Fatalf("imported layer %s: %v", layer.Hash, err)
		}
	}
	invalidStore := state.MustNew(t.TempDir())
	invalidImporter := NewImageService(invalidStore, nil, nil)
	invalidImporter.Disks = bundleLayerInspector{rootHash: root.Hash, childHash: child.Hash, rootSize: root.VirtualSizeBytes, childSize: child.VirtualSizeBytes, invalid: true}
	_, err = invalidImporter.ImportArtifact(t.Context(), ArtifactImportRequest{Source: bytes.NewReader(artifact.Bytes()), SourceLabel: "invalid-layered.vmi", Tag: "bad/app"})
	want := "image artifact layer chain is invalid\n" +
		"  source: invalid-layered.vmi\n" +
		"  hint: obtain a complete artifact exported by a compatible vm version"
	if err == nil || err.Error() != want {
		t.Fatalf("invalid layer error = %q, want %q", err, want)
	}
}

func TestImageServiceImportReportsMissingFile(t *testing.T) {
	service := NewImageService(state.MustNew(t.TempDir()), nil, nil)
	missing := filepath.Join(t.TempDir(), "missing.vmi")
	_, err := service.Import(t.Context(), ImportRequest{SourcePath: missing})
	want := "image artifact was not found\n  expected path: " + missing + "\n  hint: correct the artifact path or use '-' to read from standard input"
	if err == nil || err.Error() != want {
		t.Fatalf("Import() error = %q, want %q", err, want)
	}
}

func TestImageServiceExportRefusesExistingDestination(t *testing.T) {
	store := state.MustNew(t.TempDir())
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{
		ID: "source-version", Tag: "base", DiskPath: disk,
		Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC(),
	})

	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "existing.vmi")
	if err := os.WriteFile(destination, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := NewImageService(store, nil, nil)
	_, err = service.Export(t.Context(), ExportRequest{Target: image.Tag, Destination: destination})
	want := "image artifact destination already exists\n  image: base\n  destination: " + destination + "\n  hint: choose a different destination or remove the existing file"
	if err == nil || err.Error() != want {
		t.Fatalf("Export() error = %q, want %q", err, want)
	}
	data, readErr := os.ReadFile(destination)
	if readErr != nil || string(data) != "preserve" {
		t.Fatalf("existing destination = %q, %v", data, readErr)
	}
}

func TestImageServiceImportArtifactRejectsRemoteMetadataMismatch(t *testing.T) {
	store := state.MustNew(t.TempDir())
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	image, err := store.PublishImage(t.Context(), domain.Image{
		ID: "source-version", Tag: "base", DiskPath: disk,
		Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC(),
	})

	if err != nil {
		t.Fatal(err)
	}
	var artifact bytes.Buffer
	service := NewImageService(store, nil, nil)
	if _, err := service.ExportArtifact(t.Context(), image.Tag, &artifact); err != nil {
		t.Fatal(err)
	}

	destination := state.MustNew(t.TempDir())
	importer := NewImageService(destination, nil, nil)
	importer.Disks = standaloneInspector{info: qemuimg.Info{Format: image.Format}}
	wantHash := "sha256:" + strings.Repeat("0", 64)
	_, err = importer.ImportArtifact(t.Context(), ArtifactImportRequest{
		Source: bytes.NewReader(artifact.Bytes()), SourceLabel: "registry.example/team/base:v1",
		ExpectedHash: wantHash,
	})
	want := "remote image metadata does not match its artifact\n  source: registry.example/team/base:v1\n  config hash: " + wantHash + "\n  artifact hash: " + image.Hash
	if err == nil || err.Error() != want {
		t.Fatalf("ImportArtifact() error = %q, want %q", err, want)
	}
	images, listErr := destination.ListImages(t.Context())
	if listErr != nil || len(images) != 0 {
		t.Fatalf("metadata mismatch published images = %#v, %v", images, listErr)
	}
	entries, readErr := os.ReadDir(filepath.Join(destination.Dir(), "images"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("metadata mismatch left artifacts: %#v", entries)
	}
}

func TestImageServiceTransferHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	service := NewImageService(state.MustNew(t.TempDir()), nil, nil)
	_, err := service.Import(ctx, ImportRequest{SourcePath: "-", Input: bytes.NewReader(nil)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Import() error = %v", err)
	}
}
