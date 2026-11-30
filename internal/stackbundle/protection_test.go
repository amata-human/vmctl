// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/NVIDIA/vmctl/internal/compress"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestProtectionRoundTripAndAuthentication(t *testing.T) {
	s, plain, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", plain); err != nil {
		t.Fatal(err)
	}
	encrypted := filepath.Join(t.TempDir(), "encrypted")
	if err := Protect(t.Context(), plain, encrypted, "test password"); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), encrypted)
	if err != nil {
		t.Fatal(err)
	}
	if b.Protection == nil {
		t.Fatal("missing protection")
	}
	for _, name := range []string{"bundle.json", protectedPayload} {
		data, err := os.ReadFile(filepath.Join(encrypted, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"test password", "ram:one", "disk:one", "cluster"} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatalf("plaintext %q leaked in %s", secret, name)
			}
		}
	}
	output := filepath.Join(t.TempDir(), "restored")
	if err := Unprotect(t.Context(), encrypted, output, "test password"); err != nil {
		t.Fatal(err)
	}
	want, err := Read(t.Context(), plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(t.Context(), output)
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	z, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, z) {
		t.Fatal("metadata changed")
	}
	original, err := os.ReadFile(filepath.Join(encrypted, protectedPayload))
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"wrong password", "tampered", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			password := "test password"
			payload := bytes.Clone(original)
			switch mode {
			case "wrong password":
				password = "incorrect"
			case "tampered":
				payload[len(payload)-20] ^= 1
			case "truncated":
				payload = payload[:len(payload)-1]
			}
			if err := os.WriteFile(filepath.Join(encrypted, protectedPayload), payload, 0600); err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			target := filepath.Join(parent, "out")
			if err := Unprotect(t.Context(), encrypted, target, password); err == nil {
				t.Fatal("accepted invalid encrypted snapshot")
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatal("left plaintext after failed decryption")
			}
		})
	}
}

func TestProtectedRestoreKeepsManifestAfterCleanup(t *testing.T) {
	s, output, _ := fixture(t)
	if err := s.FreezeProtected(t.Context(), "cluster", output, "password"); err != nil {
		t.Fatal(err)
	}
	s.Store = state.MustNew(t.TempDir())
	fixtureBase(t, s.Store)
	if err := os.MkdirAll(filepath.Join(s.Store.Dir(), "machines"), 0700); err != nil {
		t.Fatal(err)
	}
	loads, resumes := 0, 0
	s.RestoreMachine = func(_ context.Context, id, path, accelerator string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if string(data) != "ram:"+id {
			return errors.New("execution state changed")
		}
		loads++
		return nil
	}
	s.UnfreezeMachine = func(context.Context, string) (domain.Machine, error) {
		if loads != 3 {
			return domain.Machine{}, errors.New("resumed too early")
		}
		resumes++
		return domain.Machine{}, nil
	}
	if err := s.RestoreProtected(t.Context(), output, "password"); err != nil {
		t.Fatal(err)
	}
	if resumes != 3 {
		t.Fatal("missing machines")
	}
	reg, err := s.Store.StackRegistration(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(reg.Source); err != nil || !bytes.Contains(data, []byte("cluster")) {
		t.Fatalf("lost stack YAML after cleanup: %v", err)
	}
	entries, err := os.ReadDir(s.Store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".stack-restore-") {
			t.Fatal("plaintext staging retained")
		}
	}
}

// Opt-in read-only measurement against an existing bundle. The generated test
// password remains in memory. By default output is discarded; set
// VM_TEST_SNAPSHOT_OUTPUT to measure a real encrypted file, including flush.
func TestMeasureProtectedSnapshot(t *testing.T) {
	directory := os.Getenv("VM_TEST_SNAPSHOT_DIRECTORY")
	if directory == "" {
		t.Skip("set VM_TEST_SNAPSHOT_DIRECTORY to measure an existing bundle")
	}
	workers := compress.Default().Workers
	if value := os.Getenv("VM_TEST_SNAPSHOT_WORKERS"); value != "" {
		var err error
		workers, err = strconv.Atoi(value)
		if err != nil || workers < 1 {
			t.Fatal("invalid worker count")
		}
	}
	concurrentBlocks := compress.Default().ParallelBlocks
	if value := os.Getenv("VM_TEST_SNAPSHOT_CONCURRENT_BLOCKS"); value != "" {
		var err error
		concurrentBlocks, err = strconv.ParseBool(value)
		if err != nil {
			t.Fatal("invalid concurrent blocks setting")
		}
	}
	destination := io.Discard
	var file *os.File
	if path := os.Getenv("VM_TEST_SNAPSHOT_OUTPUT"); path != "" {
		var err error
		file, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		}()
		// Match Protect's ciphertext checksum work as well as its file output.
		destination = io.MultiWriter(file, sha256.New())
	}
	output := &countWriter{writer: destination}
	start := time.Now()
	if err := writeProtected(t.Context(), directory, output, rand.Text(), compress.Settings{Level: "fastest", Workers: workers, ParallelBlocks: concurrentBlocks}); err != nil {
		t.Fatal(err)
	}
	if file != nil {
		if err := file.Sync(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("workers=%d concurrent_blocks=%t encrypted_bytes=%d encrypted_gib=%.6f duration_seconds=%.3f (includes source verification; disk output enabled=%t; excludes upload)", workers, concurrentBlocks, output.n, float64(output.n)/(1<<30), time.Since(start).Seconds(), file != nil)
}

func TestProtectionRejectsCorruptionCancellationAndOverwrite(t *testing.T) {
	s, plain, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", plain); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "protected")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Protect(ctx, plain, output, "password"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published canceled operation")
	}
	if err := os.Mkdir(output, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(output, "keep")
	if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Protect(t.Context(), plain, output, "password"); err == nil {
		t.Fatal("overwrote destination")
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatal("changed existing destination")
	}
	if err := os.WriteFile(filepath.Join(plain, "cluster", "one", "disk.qcow2"), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Protect(t.Context(), plain, filepath.Join(t.TempDir(), "bad"), "password"); err == nil {
		t.Fatal("encrypted corrupt source")
	}
}

func TestProtectedArchiveRejectsUnsafeEntries(t *testing.T) {
	for _, h := range []*tar.Header{
		{Name: "../escape", Mode: 0600, Typeflag: tar.TypeReg},
		{Name: "/absolute", Mode: 0600, Typeflag: tar.TypeReg},
		{Name: "link", Linkname: "../escape", Typeflag: tar.TypeSymlink},
	} {
		t.Run(h.Name, func(t *testing.T) {
			recipient, err := age.NewScryptRecipient("password")
			if err != nil {
				t.Fatal(err)
			}
			recipient.SetWorkFactor(1) // Fast adversarial fixture, never production output.
			var ciphertext bytes.Buffer
			encrypted, err := age.Encrypt(&ciphertext, recipient)
			if err != nil {
				t.Fatal(err)
			}
			compressed, err := compress.NewWriter(encrypted)
			if err != nil {
				t.Fatal(err)
			}
			archive := tar.NewWriter(compressed)
			if err := archive.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(archive.Close(), compressed.Close(), encrypted.Close()); err != nil {
				t.Fatal(err)
			}
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, protectedPayload), ciphertext.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			payload, err := describeFile(t.Context(), directory, protectedPayload)
			if err != nil {
				t.Fatal(err)
			}
			metadata, err := json.Marshal(Bundle{Version: Version, Protection: &Protection{Format: protectionFormat, Payload: payload}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "bundle.json"), metadata, 0600); err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			if err := Unprotect(t.Context(), directory, filepath.Join(parent, "out"), "password"); err == nil || !strings.Contains(err.Error(), "invalid asset path or type") {
				t.Fatalf("unsafe archive: %v", err)
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatal("unsafe archive left files")
			}
		})
	}
}

func TestProtectionVerifiesAssetsDuringStreaming(t *testing.T) {
	s, plain, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", plain); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(plain, "cluster", "one", "disk.qcow2")
	original, err := os.ReadFile(asset)
	if err != nil {
		t.Fatal(err)
	}
	if len(original) == 0 {
		t.Fatal("expected nonempty fixture disk")
	}
	original[0] ^= 0xff
	if err := os.WriteFile(asset, original, 0600); err != nil {
		t.Fatal(err)
	}
	// Manifest validation must not hash assets. The streaming pass owns that
	// verification and must reject even same-length corruption before publication.
	if _, err := readBundleManifest(t.Context(), plain, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(t.Context(), plain); err == nil {
		t.Fatal("Read accepted corruption")
	}
	parent := t.TempDir()
	output := filepath.Join(parent, "protected")
	if err := Protect(t.Context(), plain, output, "password"); err == nil || !strings.Contains(err.Error(), "snapshot asset changed during protection") {
		t.Fatalf("expected streaming checksum failure, got %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatal("failed protection retained output or staging")
	}
}

func TestValidateFileDescriptor(t *testing.T) {
	valid := File{Path: "cluster/one/disk.qcow2", SHA256: strings.Repeat("a", 64), Size: 1}
	if err := validateFileDescriptor(valid); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*File){
		func(f *File) { f.Size = -1 },
		func(f *File) { f.SHA256 = strings.Repeat("g", 64) },
		func(f *File) { f.SHA256 = "aa" },
		func(f *File) { f.Path = "../disk" },
		func(f *File) { f.Path = "cluster/./disk" },
	} {
		invalid := valid
		change(&invalid)
		if err := validateFileDescriptor(invalid); err == nil {
			t.Fatalf("accepted invalid descriptor: %+v", invalid)
		}
	}
}

func TestProtectionRejectsConflictingAssetDescriptors(t *testing.T) {
	s, plain, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", plain); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), plain)
	if err != nil {
		t.Fatal(err)
	}
	machine := b.Machines["one"]
	conflict := machine.Files["disk.qcow2"]
	conflict.Size++
	machine.Files["./disk.qcow2"] = conflict
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "bundle.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := WriteProtected(t.Context(), plain, &output, "password"); err == nil || !strings.Contains(err.Error(), "bundle file descriptors conflict") {
		t.Fatalf("expected conflicting descriptors to fail, got %v", err)
	}
	if output.Len() != 0 {
		t.Fatal("wrote ciphertext before rejecting conflicting metadata")
	}
}

func TestProtectionParallelBlocksRoundTrip(t *testing.T) {
	s, plain, _ := fixture(t)
	if err := s.Freeze(t.Context(), "cluster", plain); err != nil {
		t.Fatal(err)
	}
	b, err := Read(t.Context(), plain)
	if err != nil {
		t.Fatal(err)
	}
	// Exceed three 16 MiB compression jobs to exercise job boundaries and overlap.
	content := bytes.Repeat([]byte("parallel snapshot disk contents\n"), (50<<20)/31+1)
	for offset := 0; offset < len(content); offset += 1 << 20 {
		content[offset] = byte(offset >> 20)
	}
	asset := b.Machines["one"].Files["disk.qcow2"].Path
	if err := os.WriteFile(filepath.Join(plain, asset), content, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := describeFile(t.Context(), plain, asset)
	if err != nil {
		t.Fatal(err)
	}
	b.Machines["one"].Files["disk.qcow2"] = file
	metadata, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, "bundle.json"), metadata, 0600); err != nil {
		t.Fatal(err)
	}
	encrypted := t.TempDir()
	var ciphertext bytes.Buffer
	if err := writeProtected(t.Context(), plain, &ciphertext, "test password", compress.Default()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(encrypted, protectedPayload), ciphertext.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	payload, err := describeFile(t.Context(), encrypted, protectedPayload)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(Bundle{Version: Version, Protection: &Protection{Format: protectionFormat, Payload: payload}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(encrypted, "bundle.json"), envelope, 0600); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := Unprotect(t.Context(), encrypted, restored, "test password"); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(restored, asset))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, content) {
		t.Fatal("parallel compression changed asset contents")
	}
}

// Read-only compression-only counterpart to TestMeasureProtectedSnapshot.
func TestMeasureCompressedSnapshot(t *testing.T) {
	directory := os.Getenv("VM_TEST_SNAPSHOT_DIRECTORY")
	if directory == "" {
		t.Skip("set VM_TEST_SNAPSHOT_DIRECTORY to measure an existing bundle")
	}
	start := time.Now()
	b, err := readBundleManifest(t.Context(), directory, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.Protection != nil {
		t.Fatal("requires plaintext bundle")
	}
	files := map[string]File{}
	if b.StackYAML != nil {
		files[b.StackYAML.Path] = *b.StackYAML
	}
	for _, m := range b.Machines {
		for _, f := range m.Files {
			files[f.Path] = f
		}
	}
	for _, d := range b.Devices {
		for _, f := range d.Files {
			files[f.Path] = f
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	output := &countWriter{writer: io.Discard}
	z, err := compress.NewWriter(output)
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewWriter(z)
	metadata, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	err = archive.WriteHeader(&tar.Header{Name: "bundle.json", Mode: 0600, Size: int64(len(metadata)), Typeflag: tar.TypeReg})
	if err == nil {
		_, err = archive.Write(metadata)
	}
	for _, name := range names {
		if err != nil {
			break
		}
		err = archiveFile(t.Context(), root, archive, files[name])
	}
	if err := errors.Join(err, archive.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	t.Logf("compressed_bytes=%d compressed_gib=%.6f duration_seconds=%.3f (tar+zstd and source verification; excludes encryption, disk output and upload)", output.n, float64(output.n)/(1<<30), time.Since(start).Seconds())
}

func TestProtectedExtractionCannotEscapeStaging(t *testing.T) {
	staging, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(staging, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"escape/asset", "../asset"} {
		err := extractProtectedFile(t.Context(), staging, &tar.Header{Name: name, Size: 4}, strings.NewReader("data"))
		if err == nil {
			t.Fatalf("extracted unsafe path %q", name)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "asset")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrote outside staging: %v", err)
	}
}
