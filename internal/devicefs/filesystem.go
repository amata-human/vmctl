// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package devicefs provides vmd's local device filesystem capability.
package devicefs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// Path derives storage from catalog and logical identity, never library paths.
func Path(directory, id string) (string, error) {
	if !filepath.IsAbs(directory) || id == "." || !fs.ValidPath(id) || filepath.Base(id) != id {
		return "", failure("locate", ".", fs.ErrInvalid)
	}
	return filepath.Join(directory, "devices", id, "files"), nil
}

// Filesystem owns the local root and all handles for one attachment. Only its
// restricted view is handed to device code.
type Filesystem struct {
	mu    sync.Mutex
	root  *os.Root
	files map[*file]struct{}
}

type view struct{ owner *Filesystem }
type file struct {
	owner *Filesystem
	name  string
	value *os.File
}

// Open only opens existing storage. Missing established storage is never reset.
func Open(directory string) (*Filesystem, error) {
	if !filepath.IsAbs(directory) {
		return nil, failure("open root", ".", fs.ErrInvalid)
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return nil, failure("open root", ".", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, failure("open root", ".", fs.ErrPermission)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, failure("open root", ".", err)
	}
	return &Filesystem{root: root, files: make(map[*file]struct{})}, nil
}

func (s *Filesystem) FS() (device.FileSystem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.root == nil {
		return nil, failure("filesystem", ".", fs.ErrClosed)
	}
	return view{s}, nil
}

func (s *Filesystem) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.root == nil {
		return nil
	}
	var result error
	for f := range s.files {
		result = errors.Join(result, failure("close", f.name, f.value.Close()))
		f.value = nil
		delete(s.files, f)
	}
	result = errors.Join(result, failure("close root", ".", s.root.Close()))
	s.root = nil
	return result
}

func (v view) run(op, name string, action func(*os.Root) error) error {
	v.owner.mu.Lock()
	defer v.owner.mu.Unlock()
	if v.owner.root == nil {
		return failure(op, name, fs.ErrClosed)
	}
	if !fs.ValidPath(name) {
		return failure(op, name, fs.ErrInvalid)
	}
	return failure(op, name, action(v.owner.root))
}

func (v view) Open(name string) (fs.File, error) {
	return v.OpenFile(name, os.O_RDONLY, 0)
}

func (v view) OpenFile(name string, flag int, perm fs.FileMode) (device.File, error) {
	const flags = os.O_WRONLY | os.O_RDWR | os.O_APPEND | os.O_CREATE | os.O_EXCL | os.O_SYNC | os.O_TRUNC
	var opened *file
	err := v.run("open", name, func(root *os.Root) error {
		if flag & ^flags != 0 || flag&(os.O_WRONLY|os.O_RDWR) == os.O_WRONLY|os.O_RDWR || perm & ^fs.FileMode(0600) != 0 {
			return fs.ErrInvalid
		}
		if name == "." && flag != os.O_RDONLY {
			return fs.ErrPermission
		}
		f, err := root.OpenFile(name, flag, perm)
		if err != nil {
			return err
		}
		opened = &file{owner: v.owner, name: name, value: f}
		v.owner.files[opened] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return opened, nil
}

func (v view) MkdirAll(name string, perm fs.FileMode) error {
	return v.run("mkdir", name, func(root *os.Root) error {
		if perm & ^fs.FileMode(0700) != 0 {
			return fs.ErrInvalid
		}
		return root.MkdirAll(name, perm)
	})
}

func (v view) Rename(oldname, newname string) error {
	return v.run("rename", oldname, func(root *os.Root) error {
		if !fs.ValidPath(newname) {
			return fs.ErrInvalid
		}
		if oldname == "." || newname == "." {
			return fs.ErrPermission
		}
		return root.Rename(oldname, newname)
	})
}

func (v view) Remove(name string) error {
	return v.run("remove", name, func(root *os.Root) error {
		if name == "." {
			return fs.ErrPermission
		}
		return root.Remove(name)
	})
}

func (v view) Sync(name string) error {
	return v.run("sync", name, func(root *os.Root) error {
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		return errors.Join(f.Sync(), f.Close())
	})
}

func fileOperation[T any](f *file, op string, action func(*os.File) (T, error)) (T, error) {
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if f.value == nil {
		var zero T
		return zero, failure(op, f.name, fs.ErrClosed)
	}
	value, err := action(f.value)
	return value, failure(op, f.name, err)
}

func (f *file) Read(p []byte) (int, error) {
	return fileOperation(f, "read", func(v *os.File) (int, error) { return v.Read(p) })
}
func (f *file) Write(p []byte) (int, error) {
	return fileOperation(f, "write", func(v *os.File) (int, error) { return v.Write(p) })
}
func (f *file) ReadAt(p []byte, offset int64) (int, error) {
	return fileOperation(f, "read", func(v *os.File) (int, error) { return v.ReadAt(p, offset) })
}
func (f *file) WriteAt(p []byte, offset int64) (int, error) {
	return fileOperation(f, "write", func(v *os.File) (int, error) { return v.WriteAt(p, offset) })
}
func (f *file) Seek(offset int64, whence int) (int64, error) {
	return fileOperation(f, "seek", func(v *os.File) (int64, error) { return v.Seek(offset, whence) })
}
func (f *file) Stat() (fs.FileInfo, error) {
	return fileOperation(f, "stat", func(v *os.File) (fs.FileInfo, error) { return v.Stat() })
}
func (f *file) ReadDir(n int) ([]fs.DirEntry, error) {
	entries, err := fileOperation(f, "readdir", func(v *os.File) ([]fs.DirEntry, error) { return v.ReadDir(n) })
	for i, entry := range entries {
		entries[i] = directoryEntry{DirEntry: entry, owner: f.owner, name: path.Join(f.name, entry.Name())}
	}
	return entries, err
}
func (f *file) Truncate(size int64) error {
	_, err := fileOperation(f, "truncate", func(v *os.File) (struct{}, error) { return struct{}{}, v.Truncate(size) })
	return err
}
func (f *file) Sync() error {
	_, err := fileOperation(f, "sync", func(v *os.File) (struct{}, error) { return struct{}{}, v.Sync() })
	return err
}
func (f *file) Close() error {
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if f.value == nil {
		return failure("close", f.name, fs.ErrClosed)
	}
	err := failure("close", f.name, f.value.Close())
	f.value = nil
	delete(f.owner.files, f)
	return err
}

func failure(op, name string, err error) error {
	if err == nil || err == io.EOF {
		return err
	}
	code := diagnostic.CodeUnavailable
	switch {
	case errors.Is(err, fs.ErrInvalid):
		code = diagnostic.CodeInvalidInput
	case errors.Is(err, fs.ErrPermission):
		code = diagnostic.CodePermission
	case errors.Is(err, fs.ErrNotExist):
		code = diagnostic.CodeNotFound
	case errors.Is(err, fs.ErrExist):
		code = diagnostic.CodeConflict
	}
	return &diagnostic.Error{Code: code, Summary: "device filesystem operation failed", Cause: &fs.PathError{Op: op, Path: name, Err: err}}
}

// Unavailable is supplied to devices which did not declare a filesystem.
type Unavailable struct{}

func (Unavailable) FS() (device.FileSystem, error) {
	return nil, failure("filesystem", ".", fs.ErrPermission)
}

var _ device.VMD = (*Filesystem)(nil)
var _ device.FileSystem = view{}
var _ device.LockedFileSystem = view{}
var _ device.File = (*file)(nil)
var _ fs.ReadDirFile = (*file)(nil)

// Info can perform I/O after ReadDir, so retain the provider error boundary.
type directoryEntry struct {
	fs.DirEntry
	owner *Filesystem
	name  string
}

func (d directoryEntry) Info() (fs.FileInfo, error) {
	var info fs.FileInfo
	err := (view{d.owner}).run("stat", d.name, func(root *os.Root) error {
		var err error
		info, err = root.Lstat(d.name)
		return err
	})
	return info, err
}

func (Unavailable) Chip(context.Context, string) (device.ChipPower, error) {
	return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device chip power is not granted", Cause: fs.ErrPermission}
}
func (Unavailable) WatchHost(context.Context, func(context.Context, device.HostEvent) error) error {
	return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device host observation is not granted", Cause: fs.ErrPermission}
}
func (s *Filesystem) Chip(ctx context.Context, port string) (device.ChipPower, error) {
	return Unavailable{}.Chip(ctx, port)
}
func (s *Filesystem) WatchHost(ctx context.Context, notify func(context.Context, device.HostEvent) error) error {
	return Unavailable{}.WatchHost(ctx, notify)
}
