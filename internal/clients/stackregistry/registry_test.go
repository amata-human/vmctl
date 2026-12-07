// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identity"
	"github.com/NVIDIA/vmctl/internal/stackbundle"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func fixture(t *testing.T, payload string) string {
	t.Helper()
	dir := t.TempDir()
	b := stackbundle.Bundle{Version: stackbundle.Version, Stack: domain.StackRegistration{Name: "kube"}, Machines: map[string]stackbundle.Machine{}}
	yaml := []byte("version: '0.6'\nname: kube\nvms: {}\n")
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), yaml, 0600); err != nil {
		t.Fatal(err)
	}
	b.StackYAML = &stackbundle.File{Path: "stack.yaml", Size: int64(len(yaml)), SHA256: digest(yaml).Hex}
	b.Stack.SourceDigest = "sha256:" + b.StackYAML.SHA256
	for _, node := range []string{"control", "worker-a", "worker-b"} {
		m := stackbundle.Machine{Spec: domain.Machine{ID: node, Name: node, Stack: "kube", DiskPath: "/original/disk", TPM: true}, QEMUVersion: "test", Files: map[string]stackbundle.File{}}
		for _, key := range []string{"disk.qcow2", "execution.bin", "tpm/tpm2-00.permall", "tpm/vmctl-manufactured.json"} {
			path := filepath.Join("kube", node, key)
			data := []byte(payload + key)
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(path)), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, path), data, 0600); err != nil {
				t.Fatal(err)
			}
			m.Files[key] = stackbundle.File{Path: path, Size: int64(len(data)), SHA256: digest(data).Hex}
		}
		b.Machines[node] = m
	}
	devicePath := "kube/.devices/mlx5/files/identity"
	library := []byte("saved-device-state")
	if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(devicePath)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, devicePath), library, 0600); err != nil {
		t.Fatal(err)
	}
	b.Devices = map[string]stackbundle.Device{"mlx5": {
		Spec:        domain.VirtualDevice{ID: "nic", Name: "kube/mlx5", Stack: "kube", ImageDigest: "sha256:" + strings.Repeat("a", 64)},
		Directories: []string{"files/empty"},
		Files:       map[string]stackbundle.File{"files/identity": {Path: devicePath, Size: int64(len(library)), SHA256: digest(library).Hex}},
	}}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func localRegistry(t *testing.T) name.Reference {
	t.Helper()
	s := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(s.Close)
	ref, err := name.ParseReference(strings.TrimPrefix(s.URL, "http://")+"/stacks/kube:test", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestRoundTripAndTagProtection(t *testing.T) {
	ref := localRegistry(t)
	c := Client{}
	source := fixture(t, "original-")
	h, err := c.Push(t.Context(), ref, source, false)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.Push(t.Context(), ref, source, false); err != nil || again != h {
		t.Fatalf("idempotent push: %s %v", again, err)
	}
	output := filepath.Join(t.TempDir(), "restored")
	got, err := c.Pull(t.Context(), ref.Context().Digest(h), output)
	if err != nil || got != h {
		t.Fatalf("pull %s: %v", got, err)
	}
	b, err := stackbundle.Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Machines) != 3 {
		t.Fatalf("lost machines: %d", len(b.Machines))
	}
	if len(b.Devices) != 1 || b.Devices["mlx5"].Directories[0] != "files/empty" {
		t.Fatal("lost device metadata")
	}
	for _, path := range []string{"bundle.json", "stack.yaml", "kube/.devices/mlx5/files/identity"} {
		want, err := os.ReadFile(filepath.Join(source, path))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(output, path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want, got) {
			t.Fatalf("changed %s", path)
		}
	}
	if info, err := os.Stat(output); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("directory permissions: %v %v", info, err)
	}
	for _, m := range b.Machines {
		for _, f := range m.Files {
			want, err := os.ReadFile(filepath.Join(source, f.Path))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(output, f.Path))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(want, got) {
				t.Fatalf("changed chunk %s", f.Path)
			}
			info, err := os.Stat(filepath.Join(output, f.Path))
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("file permissions: %v %v", info, err)
			}
		}
	}
	if _, err := c.Pull(t.Context(), ref, output); err == nil {
		t.Fatal("overwrote existing bundle")
	}
	changed := fixture(t, "changed-")
	_, err = c.Push(t.Context(), ref, changed, false)
	var d *diagnostic.Error
	if !errors.As(err, &d) || d.Code != diagnostic.CodeConflict {
		t.Fatalf("tag conflict: %v", err)
	}
	wantConflict := "stack bundle tag already refers to different content\n  reference: " + ref.Name() + "\n  hint: choose another tag or use --replace"
	if err.Error() != wantConflict {
		t.Fatalf("conflict diagnostic: %q", err.Error())
	}
	if next, err := c.Push(t.Context(), ref, changed, true); err != nil || next == h {
		t.Fatalf("replace: %s %v", next, err)
	}
}

func TestRegistryFailurePreservesCauseAndContext(t *testing.T) {
	ref, err := name.ParseReference("nvcr.io/example/stack:test")
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("chunk changed during upload preparation: kube/control/execution.bin")
	got := failure("push", ref, cause)
	want := "stack bundle push failed\n  reference: nvcr.io/example/stack:test\n  system error: chunk changed during upload preparation: kube/control/execution.bin"
	if got.Error() != want || !errors.Is(got, cause) {
		t.Fatalf("diagnostic: %v", got)
	}
}

func TestCopyChunkSizeDiagnostic(t *testing.T) {
	ref, err := name.ParseReference("registry.example.com/test/stack:latest")
	if err != nil {
		t.Fatal(err)
	}
	chunk := stackbundle.File{Path: "snapshot.age", Size: 3}
	for _, tc := range []struct{ body, detail string }{
		{"ab", "bundle chunk snapshot.age truncated: expected 3 bytes, received 2: unexpected EOF"},
		{"abcd", "bundle chunk snapshot.age exceeds 3 bytes"},
	} {
		err := copyChunk(t.Context(), fileLayer{raw: true}, io.NopCloser(strings.NewReader(tc.body)), chunk, io.Discard)
		if err == nil {
			t.Fatalf("accepted %d bytes", len(tc.body))
		}
		want := "stack bundle pull failed\n  reference: " + ref.Name() + "\n  system error: " + tc.detail
		if got := failure("pull", ref, err).Error(); got != want {
			t.Fatalf("size diagnostic = %q, want %q", got, want)
		}
	}
}

func TestRejectsCorruptSourceAndCancelledPush(t *testing.T) {
	ref := localRegistry(t)
	source := fixture(t, "payload")
	if err := os.WriteFile(filepath.Join(source, "kube/control/execution.bin"), []byte("corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Client{}).Push(t.Context(), ref, source, false); err == nil {
		t.Fatal("published corrupt source")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (Client{}).Push(ctx, ref, fixture(t, "valid"), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestPullRejectsUntrustedMetadataAndCleansStaging(t *testing.T) {
	for _, kind := range []string{"traversal", "checksum", "size", "version", "config bound"} {
		t.Run(kind, func(t *testing.T) {
			ref := localRegistry(t)
			c := Client{}
			if _, err := c.Push(t.Context(), ref, fixture(t, "payload"), false); err != nil {
				t.Fatal(err)
			}
			img, err := remote.Image(ref)
			if err != nil {
				t.Fatal(err)
			}
			config, err := img.RawConfigFile()
			if err != nil {
				t.Fatal(err)
			}
			var b stackbundle.Bundle
			if err := json.Unmarshal(config, &b); err != nil {
				t.Fatal(err)
			}
			m := b.Machines["control"]
			f := m.Files["disk.qcow2"]
			switch kind {
			case "traversal":
				f.Path = "../escape"
			case "checksum":
				f.SHA256 = strings.Repeat("0", 64)
			case "size":
				f.Size--
			case "config bound":
				m.Spec.Env = map[string]string{"OVERSIZED": strings.Repeat("x", 16<<20)}
				b.Machines["control"] = m
			case "version":
				b.Version = -1
			}
			m.Files["disk.qcow2"] = f
			config, err = json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			if err := remote.Write(ref, checkpointImage{Image: img, config: config}); err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			if _, err := c.Pull(t.Context(), ref, filepath.Join(parent, "bundle")); err == nil {
				t.Fatal("accepted invalid artifact")
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("left partial output: %v", entries)
			}
		})
	}
}

func TestProtectedRegistryRoundTrip(t *testing.T) {
	source := fixture(t, "secret-memory-")
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := stackbundle.Read(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	bundle.Stack.SSHKeyID = key.ID
	bundle.SSHKey = &stackbundle.SnapshotKey{ID: key.ID, Seed: key.Seed}
	for name, machine := range bundle.Machines {
		machine.Spec.Env = map[string]string{guestenv.SSHAuthorizedKeyEnvironment: strings.TrimSpace(public)}
		bundle.Machines[name] = machine
	}
	metadata, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "bundle.json"), metadata, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Client{}).Push(t.Context(), localRegistry(t), source, false); err == nil {
		t.Fatal("published plaintext SSH private key")
	}

	protected := filepath.Join(t.TempDir(), "protected")
	if err := stackbundle.Protect(t.Context(), source, protected, "test password"); err != nil {
		t.Fatal(err)
	}
	ref := localRegistry(t)
	c := Client{}
	hash, err := c.Push(t.Context(), ref, protected, false)
	if err != nil {
		t.Fatal(err)
	}
	img, err := remote.Image(ref)
	if err != nil {
		t.Fatal(err)
	}
	m, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Layers) != 1 || m.Layers[0].MediaType != protectedLayerType {
		t.Fatal("ciphertext was recompressed or split")
	}
	pulled := filepath.Join(t.TempDir(), "pulled")
	if _, err := c.Pull(t.Context(), ref.Context().Digest(hash), pulled); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "plain")
	if err := stackbundle.Unprotect(t.Context(), pulled, restored, "test password"); err != nil {
		t.Fatal(err)
	}
	b, err := stackbundle.Read(t.Context(), restored)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Machines) != 3 || len(b.Devices) != 1 {
		t.Fatal("lost snapshot assets")
	}
	if b.SSHKey == nil || b.SSHKey.ID != key.ID || !bytes.Equal(b.SSHKey.Seed, key.Seed) {
		t.Fatal("lost encrypted stack SSH identity")
	}
}

func TestPullLegacyGzipStack(t *testing.T) {
	source := fixture(t, "legacy-")
	b, err := stackbundle.Read(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	files, err := chunks(b)
	if err != nil {
		t.Fatal(err)
	}
	var layers []v1.Layer
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(source, file.Path))
		if err != nil {
			t.Fatal(err)
		}
		var payload bytes.Buffer
		writer := gzip.NewWriter(&payload)
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		layers = append(layers, static.NewLayer(payload.Bytes(), legacyLayerType))
	}
	base, err := mutate.AppendLayers(empty.Image, layers...)
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	legacy := checkpointImage{Image: mutate.MediaType(base, types.OCIManifestSchema1), config: config}
	c := Client{}
	ref := localRegistry(t)
	if err := remote.Write(ref, legacy, c.options(t.Context())...); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "legacy")
	if _, err := c.Pull(t.Context(), ref, output); err != nil {
		t.Fatal(err)
	}
	if _, err := stackbundle.Read(t.Context(), output); err != nil {
		t.Fatal(err)
	}
}

func TestLargeMetadataRegistryRoundTrip(t *testing.T) {
	source := fixture(t, "payload")
	b, err := stackbundle.Read(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	m := b.Machines["control"]
	m.Spec.Env = map[string]string{"LARGE": strings.Repeat("x", (1<<20)+1)}
	b.Machines["control"] = m
	writeTestBundle(t, source, b)
	ref := localRegistry(t)
	h, err := (Client{}).Push(t.Context(), ref, source, false)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "pulled")
	if _, err := (Client{}).Pull(t.Context(), ref.Context().Digest(h), output); err != nil {
		t.Fatal(err)
	}
	got, err := stackbundle.Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Machines["control"].Spec.Env, m.Spec.Env) {
		t.Fatal("metadata changed")
	}

	m.Spec.Env["LARGE"] = strings.Repeat("x", 16<<20)
	b.Machines["control"] = m
	data := writeTestBundle(t, source, b)
	_, err = (Client{}).Push(t.Context(), ref, source, true)
	want := fmt.Sprintf("stack bundle push failed\n  reference: %s\n  system error: bundle metadata exceeds %d bytes: got %d", ref.Name(), 16<<20, len(data))
	if err == nil || err.Error() != want {
		t.Fatalf("oversized push: %v; want %s", err, want)
	}
}

func writeTestBundle(t *testing.T, dir string, b stackbundle.Bundle) []byte {
	t.Helper()
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBMCMediaRegistryRoundTrip(t *testing.T) {
	source := fixture(t, "payload")
	b, err := stackbundle.Read(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	b.Version = 5
	b.Media = map[string]stackbundle.Media{}
	for _, id := range []string{"inserted", "ejected"} {
		data := []byte("immutable-" + id)
		path := filepath.Join("kube", ".media", id, "disk.raw")
		if err := os.MkdirAll(filepath.Join(source, filepath.Dir(path)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, path), data, 0600); err != nil {
			t.Fatal(err)
		}
		v := domain.Volume{ID: id, Name: id, Type: domain.VolumeTypeMedia, Phase: domain.VolumeReady, Path: "/original/" + id,
			OwnerBMCMachineID: "control", OwnerTargetID: "worker-a", SizeBytes: int64(len(data)), ContentSHA256: digest(data).Hex}
		if id == "inserted" {
			v.AttachedMachineID = "worker-a"
			m := b.Machines["worker-a"]
			m.Spec.Volumes = []domain.VolumeAttachment{v.BootAttachment()}
			b.Machines["worker-a"] = m
		}
		b.Media[id] = stackbundle.Media{Spec: v, File: stackbundle.File{Path: path, Size: int64(len(data)), SHA256: digest(data).Hex}}
	}
	writeTestBundle(t, source, b)
	ref := localRegistry(t)
	h, err := (Client{}).Push(t.Context(), ref, source, false)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "pulled")
	if _, err := (Client{}).Pull(t.Context(), ref.Context().Digest(h), output); err != nil {
		t.Fatal(err)
	}
	got, err := stackbundle.Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b.Media, got.Media) || !reflect.DeepEqual(b.Machines, got.Machines) {
		t.Fatal("media metadata changed")
	}
	for id, media := range got.Media {
		data, err := os.ReadFile(filepath.Join(output, media.File.Path))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "immutable-"+id {
			t.Fatal("media content changed")
		}
	}
}
