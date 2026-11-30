// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package imageartifact_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

const (
	ociManifestMediaType = "application/vnd.oci.image.manifest.v1+json"
	ociConfigMediaType   = "application/vnd.oci.image.config.v1+json"
	ociLayerMediaType    = compress.OCILayerMediaType
)

func closeTestResource(t *testing.T, resource interface{ Close() error }) {
	t.Helper()
	if err := resource.Close(); err != nil {
		t.Error(err)
	}
}

// TestOCIRegistryAcceptsVMIAsContainerLayer is an opt-in compatibility probe,
// not the final registry client contract. It deliberately labels the exact
// .vmi compressed tar stream as an ordinary OCI filesystem layer and proves that a
// Distribution server and Docker can store and pull it without transformation.
func TestOCIRegistryAcceptsVMIAsContainerLayer(t *testing.T) {
	registryAddress := strings.TrimSpace(os.Getenv("VM_OCI_REGISTRY_ADDRESS"))
	if registryAddress == "" {
		t.Skip("set VM_OCI_REGISTRY_ADDRESS through the oci-registry L0 acceptance test")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("Docker is required for the OCI registry compatibility test")
	}

	vmiPath := os.Getenv("VM_OCI_REGISTRY_VMI_PATH")
	pushReference := os.Getenv("VM_OCI_REGISTRY_PUSH_REFERENCE")
	timeout := 2 * time.Minute
	if vmiPath != "" || pushReference != "" {
		timeout = 20 * time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	if !strings.HasPrefix(registryAddress, "127.0.0.1:") {
		t.Fatalf("registry address = %q, want a loopback address", registryAddress)
	}
	registryURL := "http://" + registryAddress
	waitForRegistry(t, ctx, registryURL)

	var vmHash string
	if vmiPath == "" {
		vmi, hash := testVMI(t)
		vmHash = hash
		vmiPath = filepath.Join(t.TempDir(), "fixture.vmi")
		if err := os.WriteFile(vmiPath, vmi, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		vmiPath, err = filepath.Abs(vmiPath)
		if err != nil {
			t.Fatal(err)
		}
		vmHash = vmiManifestHash(t, vmiPath)
	}
	layerDigest, layerSize := fileDigest(t, vmiPath)
	diffID := uncompressedFileDigest(t, vmiPath)
	mediaType := ociLayerMediaType
	headerFile, err := os.Open(vmiPath)
	if err != nil {
		t.Fatal(err)
	}
	var header [2]byte
	_, readErr := io.ReadFull(headerFile, header[:])
	if err := errors.Join(readErr, headerFile.Close()); err != nil {
		t.Fatal(err)
	}
	if header == [2]byte{0x1f, 0x8b} {
		mediaType = compress.LegacyOCILayerMediaType
	}
	config := mustJSON(t, map[string]any{
		"architecture": "amd64",
		"os":           "linux",
		"rootfs": map[string]any{
			"type":     "layers",
			"diff_ids": []string{diffID},
		},
		"config": map[string]any{
			"Labels": map[string]string{"dev.awrenn.vm.image.hash": vmHash},
		},
	})
	configDigest := digest(config)
	manifest := mustJSON(t, map[string]any{
		"schemaVersion": 2,
		"mediaType":     ociManifestMediaType,
		"config": map[string]any{
			"mediaType": ociConfigMediaType,
			"digest":    configDigest,
			"size":      len(config),
		},
		"layers": []map[string]any{{
			"mediaType": mediaType,
			"digest":    layerDigest,
			"size":      layerSize,
		}},
	})

	client := &http.Client{Timeout: timeout}
	repository := "vm-test/vmi"
	uploadBlob(t, ctx, client, registryURL, repository, configDigest, config)
	uploadBlobFile(t, ctx, client, registryURL, repository, layerDigest, vmiPath)
	putManifest(t, ctx, client, registryURL, repository, "fixture", manifest)

	reference := registryAddress + "/" + repository + ":fixture"
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
		defer cleanupCancel()
		if err := subprocess.Run(cleanupCtx, subprocess.Spec{
			Operation: "remove pulled test image", Executable: docker,
			Arguments: []string{"image", "rm", "--force", reference},
		}); err != nil {
			t.Errorf("remove pulled test image: %v", err)
		}
	})
	dockerOutput(t, ctx, docker, "pull test image", "pull", reference)
	rootfs := dockerOutput(t, ctx, docker, "inspect pulled test image",
		"image", "inspect", "--format", "{{json .RootFS.Layers}}", reference)
	if !strings.Contains(rootfs, diffID) {
		t.Fatalf("pulled rootfs = %s, want diff ID %s", rootfs, diffID)
	}

	verifyBlob(t, ctx, client, registryURL, repository, layerDigest, layerSize)
	if os.Getenv("VM_OCI_REGISTRY_VMI_PATH") == "" {
		pulled := getBlob(t, ctx, client, registryURL, repository, layerDigest)
		imported, _, err := imageartifact.Read(bytes.NewReader(pulled), filepath.Join(t.TempDir(), "disk.raw"))
		if err != nil {
			t.Fatalf("read pulled .vmi: %v", err)
		}
		if imported.Hash != vmHash {
			t.Fatalf("pulled vm hash = %q, want %q", imported.Hash, vmHash)
		}
	}

	if pushReference != "" {
		if !strings.Contains(pushReference, "/") || !strings.Contains(filepath.Base(pushReference), ":") {
			t.Fatalf("VM_OCI_REGISTRY_PUSH_REFERENCE = %q, want an explicit registry/repository:tag", pushReference)
		}
		dockerOutput(t, ctx, docker, "tag external test image", "image", "tag", reference, pushReference)
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
			defer cleanupCancel()
			if err := subprocess.Run(cleanupCtx, subprocess.Spec{
				Operation: "remove external test image tag", Executable: docker,
				Arguments: []string{"image", "rm", "--force", pushReference},
			}); err != nil {
				t.Errorf("remove external test image tag: %v", err)
			}
		})
		output := dockerCombinedOutput(t, ctx, docker, "push external test image", "image", "push", pushReference)
		if !strings.Contains(output, "digest: sha256:") {
			t.Fatalf("push output did not report an immutable manifest digest: %s", output)
		}
	}
}

func testVMI(t *testing.T) ([]byte, string) {
	t.Helper()
	payload := bytes.Repeat([]byte("vm disk fixture\x00"), 64)
	diskPath := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(diskPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{
		Tag: "registry-fixture", Version: 1, DiskPath: diskPath, Format: "raw",
		Arch: "x86_64", CPUs: 1, MemoryMiB: 128, SizeBytes: int64(len(payload)),
		ContentDigest: digest(payload), Managed: true,
		IdentityVersion: imageartifact.CPUModelIdentityVersion, CreatedAt: time.Unix(0, 0).UTC(),
	}
	var err error
	image.Hash, err = imageartifact.Hash(image)
	if err != nil {
		t.Fatal(err)
	}
	var result bytes.Buffer
	if err := imageartifact.Write(&result, image); err != nil {
		t.Fatal(err)
	}
	return result.Bytes(), image.Hash
}

func fileDigest(t *testing.T, path string) (string, int64) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, file)
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + hex.EncodeToString(hasher.Sum(nil)), info.Size()
}

func uncompressedFileDigest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, file)
	reader, err := compress.NewReader(file, "")
	if err != nil {
		t.Fatal(err)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, reader); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + hex.EncodeToString(hasher.Sum(nil))
}

func vmiManifestHash(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, file)
	compressed, err := compress.NewReader(file, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, compressed)
	archive := tar.NewReader(compressed)
	header, err := archive.Next()
	if err != nil {
		t.Fatal(err)
	}
	if header.Name != "manifest.json" || header.Size < 1 || header.Size > 1<<20 {
		t.Fatalf("invalid .vmi manifest entry %q with size %d", header.Name, header.Size)
	}
	var manifest struct {
		Hash string `json:"hash"`
	}
	if err := json.NewDecoder(io.LimitReader(archive, 1<<20)).Decode(&manifest); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(manifest.Hash, "sha256:") {
		t.Fatalf("invalid .vmi hash %q", manifest.Hash)
	}
	return manifest.Hash
}

func uploadBlob(t *testing.T, ctx context.Context, client *http.Client, registryURL, repository, blobDigest string, content []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, registryURL+"/v2/"+repository+"/blobs/uploads/", nil)
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, client, request, http.StatusAccepted)
	location, err := url.Parse(response.Header.Get("Location"))
	closeTestResource(t, response.Body)
	if err != nil || location.String() == "" {
		t.Fatalf("parse blob upload location: %v", err)
	}
	base, err := url.Parse(registryURL)
	if err != nil {
		t.Fatal(err)
	}
	location = base.ResolveReference(location)
	query := location.Query()
	query.Set("digest", blobDigest)
	location.RawQuery = query.Encode()
	request, err = http.NewRequestWithContext(ctx, http.MethodPut, location.String(), bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/octet-stream")
	response = do(t, client, request, http.StatusCreated)
	closeTestResource(t, response.Body)
}

func uploadBlobFile(t *testing.T, ctx context.Context, client *http.Client, registryURL, repository, blobDigest, path string) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, registryURL+"/v2/"+repository+"/blobs/uploads/", nil)
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, client, request, http.StatusAccepted)
	location, err := url.Parse(response.Header.Get("Location"))
	closeTestResource(t, response.Body)
	if err != nil || location.String() == "" {
		t.Fatalf("parse blob upload location: %v", err)
	}
	base, err := url.Parse(registryURL)
	if err != nil {
		t.Fatal(err)
	}
	location = base.ResolveReference(location)
	query := location.Query()
	query.Set("digest", blobDigest)
	location.RawQuery = query.Encode()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	request, err = http.NewRequestWithContext(ctx, http.MethodPut, location.String(), file)
	if err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	request.ContentLength = info.Size()
	request.Header.Set("Content-Type", "application/octet-stream")
	response = do(t, client, request, http.StatusCreated)
	closeTestResource(t, response.Body)
}

func putManifest(t *testing.T, ctx context.Context, client *http.Client, registryURL, repository, tag string, manifest []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPut,
		registryURL+"/v2/"+repository+"/manifests/"+tag, bytes.NewReader(manifest))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", ociManifestMediaType)
	response := do(t, client, request, http.StatusCreated)
	closeTestResource(t, response.Body)
}

func getBlob(t *testing.T, ctx context.Context, client *http.Client, registryURL, repository, blobDigest string) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		registryURL+"/v2/"+repository+"/blobs/"+blobDigest, nil)
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, client, request, http.StatusOK)
	defer closeTestResource(t, response.Body)
	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func verifyBlob(t *testing.T, ctx context.Context, client *http.Client, registryURL, repository, expectedDigest string, expectedSize int64) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		registryURL+"/v2/"+repository+"/blobs/"+expectedDigest, nil)
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, client, request, http.StatusOK)
	defer closeTestResource(t, response.Body)
	hasher := sha256.New()
	size, err := io.Copy(hasher, response.Body)
	if err != nil {
		t.Fatal(err)
	}
	actualDigest := "sha256:" + hex.EncodeToString(hasher.Sum(nil))
	if size != expectedSize || actualDigest != expectedDigest {
		t.Fatalf("registry blob = %d bytes %s, want %d bytes %s", size, actualDigest, expectedSize, expectedDigest)
	}
}

func waitForRegistry(t *testing.T, ctx context.Context, registryURL string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, registryURL+"/v2/", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			closeTestResource(t, response.Body)
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wait for test registry: %v", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func do(t *testing.T, client *http.Client, request *http.Request, expected int) *http.Response {
	t.Helper()
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != expected {
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		closeErr := response.Body.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			t.Fatalf("read unexpected registry response: %v", err)
		}
		t.Fatalf("%s %s returned %s, want %d: %s", request.Method, request.URL, response.Status, expected, strings.TrimSpace(string(body)))
	}
	return response
}

func dockerOutput(t *testing.T, ctx context.Context, docker, operation string, arguments ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	output, err := subprocess.Output(ctx, subprocess.Spec{
		Operation: operation, Executable: docker, Arguments: arguments, Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("%s: %v\n%s", operation, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(output))
}

func dockerCombinedOutput(t *testing.T, ctx context.Context, docker, operation string, arguments ...string) string {
	t.Helper()
	var stderr bytes.Buffer
	output, err := subprocess.Output(ctx, subprocess.Spec{
		Operation: operation, Executable: docker, Arguments: arguments, Stderr: &stderr,
	})
	combined := strings.TrimSpace(string(output) + "\n" + stderr.String())
	if err != nil {
		t.Fatalf("%s: %v\n%s", operation, err, combined)
	}
	return combined
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func digest(content []byte) string {
	value := sha256.Sum256(content)
	return fmt.Sprintf("sha256:%x", value)
}
