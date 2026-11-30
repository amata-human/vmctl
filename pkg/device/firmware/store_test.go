// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package firmware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/pkg/device"
	"io"
	"io/fs"
	"os"
	"testing"
)

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func image(b []byte) Manifest {
	return Manifest{SHA256: digest(b), Size: int64(len(b)), PSID: "MT_0000001774", Version: "test", Components: []Component{{Name: "nic", Version: "82.48.1886", Size: int64(len(b)), SHA256: digest(b)}}}
}
func openStore(t *testing.T, path string) (Store, func()) {
	t.Helper()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	owner, err := devicefs.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := owner.FS()
	if err != nil {
		t.Fatal(err)
	}
	return Store{FS: grant.(device.LockedFileSystem), PSID: "MT_0000001774"}, func() {
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
func TestPersistentStagingAndActivation(t *testing.T) {
	path := t.TempDir()
	s, close := openStore(t, path)
	ctx := t.Context()
	initial, err := s.Read(ctx, true)
	if err != nil || initial.Active != nil || initial.Phase != "idle" {
		t.Fatalf("initial=%+v err=%v", initial, err)
	}
	data := []byte("modeled firmware payload")
	m := image(data)
	pending, err := s.Stage(ctx, m, bytes.NewReader(data))
	if err != nil || pending.Active != nil || pending.Pending.SHA256 != m.SHA256 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	close()
	s, close = openStore(t, path)
	defer close()
	if _, err := s.Activate(ctx, digest([]byte("wrong"))); err == nil {
		t.Fatal("activated wrong package")
	}
	active, err := s.Activate(ctx, m.SHA256)
	if err != nil || active.Pending != nil || active.Active.SHA256 != m.SHA256 {
		t.Fatalf("active=%+v err=%v", active, err)
	}
	if _, err := s.Activate(ctx, m.SHA256); err != nil {
		t.Fatal(err)
	}
	next := []byte("a different modeled payload")
	n := image(next)
	if _, err := s.Stage(ctx, n, bytes.NewReader(next[:5])); err == nil {
		t.Fatal("accepted partial transfer")
	}
	state, err := s.Read(ctx, true)
	if err != nil || state.Active.SHA256 != m.SHA256 || state.Pending != nil || state.Phase != "failed" {
		t.Fatalf("failed=%+v err=%v", state, err)
	}
	if _, err := s.Stage(ctx, n, bytes.NewReader(next)); err != nil {
		t.Fatal(err)
	}
	state, err = s.Read(ctx, true)
	if err != nil || state.Active.SHA256 != m.SHA256 || state.Pending.SHA256 != n.SHA256 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if _, err := s.Activate(ctx, n.SHA256); err != nil {
		t.Fatal(err)
	}
}
func TestCorruptionAndIdentityFailClosed(t *testing.T) {
	s, close := openStore(t, t.TempDir())
	defer close()
	data := []byte("blob")
	m := image(data)
	if _, err := s.Stage(t.Context(), m, bytes.NewReader([]byte("evil"))); err == nil {
		t.Fatal("accepted digest mismatch")
	}
	wrong := m
	wrong.PSID = "MT_0000001775"
	if _, err := s.Stage(t.Context(), wrong, bytes.NewReader(data)); err == nil {
		t.Fatal("accepted other board")
	}
	if _, err := s.Stage(t.Context(), m, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	f, err := s.FS.OpenFile(blob(&m), os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Activate(t.Context(), m.SHA256); err == nil {
		t.Fatal("activated corrupted retained image")
	}
}
func TestInterruptedTransferPreservesSelectionsAndMissingStateIsNotFactoryReset(t *testing.T) {
	path := t.TempDir()
	s, close := openStore(t, path)
	defer close()
	data := []byte("blob")
	m := image(data)
	state, err := s.Stage(t.Context(), m, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	state.Phase = "staging"
	if err := s.save(state); err != nil {
		t.Fatal(err)
	}
	state, err = s.Read(t.Context(), true)
	if err != nil || state.Phase != "failed" || state.Pending.SHA256 != m.SHA256 {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if err := s.FS.Remove("firmware/state.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(t.Context(), false); err == nil {
		t.Fatal("reinitialized missing state")
	}
}
func TestManifestRangesAndCancellation(t *testing.T) {
	data := []byte("blob")
	m := image(data)
	for _, change := range []func(*Manifest){func(m *Manifest) { m.Components[0].Size++ }, func(m *Manifest) { m.Components = append(m.Components, m.Components[0]) }, func(m *Manifest) { m.SHA256 = "../escape" }} {
		b, _ := json.Marshal(m)
		var candidate Manifest
		if err := json.Unmarshal(b, &candidate); err != nil {
			t.Fatal(err)
		}
		change(&candidate)
		if err := candidate.Validate(); err == nil {
			t.Fatal("accepted malformed manifest")
		}
	}
	s, close := openStore(t, t.TempDir())
	defer close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Stage(ctx, m, bytes.NewReader(data)); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestNICVersionFields(t *testing.T) {
	for _, value := range []string{"0.0.0", "82.48.1886", "65535.65535.65535"} {
		fields, err := ParseVersion(value)
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		if value == "82.48.1886" && fields != [3]uint16{82, 48, 1886} {
			t.Fatal(fields)
		}
	}
	for _, value := range []string{"", "1.2", "1.2.3.4", "1.-1.3", "1.65536.3", "1.x.3"} {
		if _, err := ParseVersion(value); err == nil {
			t.Fatalf("accepted %q", value)
		}
	}
}

// initializationFaultFS injects one I/O failure while preserving the bytes on
// disk, so a newly opened store must recover without an in-memory cleanup.
type initializationFaultFS struct {
	device.LockedFileSystem
	operation string
	fired     bool
}

var errInitializationIO = errors.New("injected initialization I/O failure")

func (f *initializationFaultFS) fail(operation string) bool {
	if !f.fired && f.operation == operation {
		f.fired = true
		return true
	}
	return false
}
func (f *initializationFaultFS) MkdirAll(name string, mode fs.FileMode) error {
	if f.fail("mkdir") {
		return errInitializationIO
	}
	return f.LockedFileSystem.MkdirAll(name, mode)
}
func (f *initializationFaultFS) OpenFile(name string, flag int, mode fs.FileMode) (device.File, error) {
	if f.fail("open") {
		return nil, errInitializationIO
	}
	file, err := f.LockedFileSystem.OpenFile(name, flag, mode)
	if err != nil {
		return nil, err
	}
	return &initializationFaultFile{File: file, owner: f}, nil
}
func (f *initializationFaultFS) Rename(old, next string) error {
	operation := "state-rename"
	if next == "firmware" {
		operation = "publish"
	}
	if f.fail(operation) {
		return errInitializationIO
	}
	return f.LockedFileSystem.Rename(old, next)
}
func (f *initializationFaultFS) Sync(name string) error {
	operation := "directory-sync"
	if name == "." {
		operation = "root-sync"
	}
	if f.fail(operation) {
		return errInitializationIO
	}
	return f.LockedFileSystem.Sync(name)
}

type initializationFaultFile struct {
	device.File
	owner *initializationFaultFS
}

func (f *initializationFaultFile) Write(p []byte) (int, error) {
	if f.owner.fail("write") {
		return 0, errInitializationIO
	}
	if f.owner.fail("short-write") {
		return f.File.Write(p[:len(p)/2])
	}
	return f.File.Write(p)
}
func (f *initializationFaultFile) Sync() error {
	if f.owner.fail("file-sync") {
		return errInitializationIO
	}
	return f.File.Sync()
}
func TestInitializationFailureCanBeRetriedAfterReopen(t *testing.T) {
	for _, operation := range []string{"mkdir", "open", "write", "short-write", "file-sync", "state-rename", "directory-sync", "publish", "root-sync"} {
		t.Run(operation, func(t *testing.T) {
			path := t.TempDir()
			s, close := openStore(t, path)
			fault := &initializationFaultFS{LockedFileSystem: s.FS, operation: operation}
			s.FS = fault
			_, err := s.Read(t.Context(), true)
			expected := errInitializationIO
			if operation == "short-write" {
				expected = io.ErrShortWrite
			}
			if !fault.fired || !errors.Is(err, expected) {
				t.Fatalf("fault fired=%v err=%v", fault.fired, err)
			}
			close()
			s, close = openStore(t, path)
			defer close()
			state, err := s.Read(t.Context(), true)
			if err != nil || state.Phase != "idle" {
				t.Fatalf("retry state=%+v err=%v", state, err)
			}
			data := []byte("firmware after recovered initialization")
			m := image(data)
			if _, err := s.Stage(t.Context(), m, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Activate(t.Context(), m.SHA256); err != nil {
				t.Fatal(err)
			}
			if err := s.FS.Remove("firmware/state.json"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Read(t.Context(), false); err == nil {
				t.Fatal("reinitialized established storage with missing state")
			}
		})
	}
}
