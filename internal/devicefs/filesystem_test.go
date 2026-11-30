// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicefs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func openTestFS(t *testing.T, directory string) (*Filesystem, device.FileSystem) {
	t.Helper()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	owner, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	files, err := owner.FS()
	if err != nil {
		t.Fatal(err)
	}
	return owner, files
}

func writeTestFile(t *testing.T, files device.FileSystem, name, value string) {
	t.Helper()
	f, err := files.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(value)); err != nil {
		t.Fatal(errors.Join(err, f.Close()))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestFilesystemOperationsPersistAndMatchStandardFS(t *testing.T) {
	directory := t.TempDir()
	owner, files := openTestFS(t, directory)
	if err := files.MkdirAll("firmware/saved", 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, files, "firmware/saved/pending", "original")
	f, err := files.OpenFile("firmware/saved/pending", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("updated"), 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(7); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(f); err != nil || string(data) != "updated" {
		t.Fatalf("read=%q %v", data, err)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := files.Rename("firmware/saved/pending", "firmware/saved/state"); err != nil {
		t.Fatal(err)
	}
	if err := files.Sync("firmware/saved"); err != nil {
		t.Fatal(err)
	}
	if err := files.Sync("."); err != nil {
		t.Fatal(err)
	}
	if err := fstest.TestFS(files, "firmware", "firmware/saved", "firmware/saved/state"); err != nil {
		t.Fatal(err)
	}
	if _, ok := files.(io.Closer); ok {
		t.Fatal("device can close runtime-owned filesystem")
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	_, reopened := openTestFS(t, directory)
	if data, err := fs.ReadFile(reopened, "firmware/saved/state"); err != nil || string(data) != "updated" {
		t.Fatalf("restart=%q %v", data, err)
	}
	if err := reopened.Remove("firmware/saved"); err == nil {
		t.Fatal("removed nonempty directory")
	}
	if err := reopened.Remove("firmware/saved/state"); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Open("firmware/saved/state"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("removed file: %v", err)
	}
}

func TestFilesystemConfinesEveryPathOperation(t *testing.T) {
	directory := t.TempDir()
	_, files := openTestFS(t, directory)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "state"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, "escape")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, files, "local", "retained")
	for _, name := range []string{"", "../state", "a/../../state", "/etc/passwd", "a//b", "escape/state"} {
		t.Run(name, func(t *testing.T) {
			operations := []func() error{
				func() error {
					f, err := files.Open(name)
					if err == nil {
						return f.Close()
					}
					return err
				},
				func() error {
					f, err := files.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
					if err == nil {
						return f.Close()
					}
					return err
				},
				func() error { return files.MkdirAll(name, 0700) },
				func() error { return files.Remove(name) },
				func() error { return files.Rename("local", name) },
				func() error { return files.Rename(name, "replacement") },
				func() error { return files.Sync(name) },
			}
			for i, op := range operations {
				err := op()
				var classified *diagnostic.Error
				if err == nil || !errors.As(err, &classified) {
					t.Fatalf("operation %d escaped or lost diagnostic: %v", i, err)
				}
			}
		})
	}
	if data, err := os.ReadFile(filepath.Join(outside, "state")); err != nil || string(data) != "untouched" {
		t.Fatalf("outside=%q %v", data, err)
	}
	if err := files.Remove("."); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	if err := files.Rename("local", "."); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	if err := files.Rename(".", "moved"); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	if _, err := files.OpenFile("bad-mode", os.O_CREATE|os.O_WRONLY, 0644); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := files.OpenFile("bad-flags", 1<<30, 0600); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestAttachmentLifetimeRevokesFilesAndCapabilities(t *testing.T) {
	directory := t.TempDir()
	owner, files := openTestFS(t, directory)
	_, other := openTestFS(t, directory)
	f, err := files.OpenFile("state", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.(*os.File); ok {
		t.Fatal("raw os.File exposed")
	}
	if _, ok := f.(interface{ Fd() uintptr }); ok {
		t.Fatal("raw descriptor exposed")
	}
	if _, ok := f.(interface{ Name() string }); ok {
		t.Fatal("host pathname exposed")
	}
	if _, err := f.Write([]byte("shared")); err != nil {
		t.Fatal(err)
	}
	if data, err := fs.ReadFile(other, "state"); err != nil || string(data) != "shared" {
		t.Fatalf("shared=%q %v", data, err)
	}
	entries, err := fs.ReadDir(files, ".")
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries=%v %v", entries, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				_, err := f.ReadAt(make([]byte, 6), 0)
				if err != nil && !errors.Is(err, fs.ErrClosed) {
					t.Error(err)
				}
			}
		})
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	for _, operation := range []func() error{
		func() error { _, err := f.Write([]byte("late")); return err },
		func() error { _, err := f.Stat(); return err },
		f.Sync, f.Close,
		func() error { _, err := entries[0].Info(); return err },
		func() error { _, err := files.Open("state"); return err },
		func() error { return files.Remove("state") },
		func() error { _, err := owner.FS(); return err },
	} {
		if err := operation(); !errors.Is(err, fs.ErrClosed) {
			t.Fatalf("closed capability: %v", err)
		}
	}
	if data, err := fs.ReadFile(other, "state"); err != nil || string(data) != "shared" {
		t.Fatalf("other attachment revoked: %q %v", data, err)
	}
}

func TestInvalidRootsAndDiagnostics(t *testing.T) {
	_, err := (Unavailable{}).FS()
	want := "device filesystem operation failed\n  system error: filesystem .: permission denied"
	if err == nil || err.Error() != want || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("error=%v", err)
	}
	if _, err := Path("/state", "../other"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := Path("relative", "id"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := Open(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("missing storage recreated", err)
	}
	public := t.TempDir()
	if err := os.Chmod(public, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(public); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	symlink := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(symlink); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
}
