// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicecore

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type closingModel struct {
	testModel
	close func() error
}

func (m *closingModel) Close() error { return m.close() }

func filesystemConfig(t *testing.T, directory string) string {
	t.Helper()
	if directory != "" {
		if err := os.Chmod(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	config := Configuration{Configuration: transport.Configuration{Port: "test"}, Filesystem: directory}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRuntimeFilesystemGrantAndShutdownOrder(t *testing.T) {
	directory := t.TempDir()
	var files device.FileSystem
	var retained device.VMD
	var handle device.File
	closed := false
	instance, err := Open(filesystemConfig(t, directory), func(_ string, _ device.Peers, vmd device.VMD) (device.Model, error) {
		retained = vmd
		var err error
		files, err = vmd.FS()
		if err != nil {
			return nil, err
		}
		handle, err = files.OpenFile("state", os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		return &closingModel{close: func() error {
			closed = true
			if _, err := handle.Write([]byte("shutdown")); err != nil {
				return err
			}
			return handle.Sync()
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
	if !closed {
		t.Fatal("model workers not stopped")
	}
	if _, err := retained.FS(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("retained vmd grant: %v", err)
	}
	if handle == nil {
		t.Fatal("factory was not called")
	}
	if _, err := handle.Write([]byte("late")); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := files.Open("state"); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(directory, "state")); err != nil || string(data) != "shutdown" {
		t.Fatalf("shutdown=%q %v", data, err)
	}
}

func TestRuntimeFilesystemCleanupOnFactoryAndCloseFailure(t *testing.T) {
	cause := errors.New("device failed")
	for _, stage := range []string{"factory", "nil model", "close"} {
		t.Run(stage, func(t *testing.T) {
			var files device.FileSystem
			var handle device.File
			instance, err := Open(filesystemConfig(t, t.TempDir()), func(_ string, _ device.Peers, vmd device.VMD) (device.Model, error) {
				var err error
				files, err = vmd.FS()
				if err != nil {
					return nil, err
				}
				handle, err = files.OpenFile("state", os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					return nil, err
				}
				if stage == "factory" {
					return nil, cause
				}
				if stage == "nil model" {
					return nil, nil
				}
				return &closingModel{close: func() error { return cause }}, nil
			})
			if stage == "close" {
				if err != nil {
					t.Fatal(err)
				}
				err = instance.Close()
			}
			if err == nil || (stage != "nil model" && !errors.Is(err, cause)) {
				t.Fatalf("lost failure: %v", err)
			}
			if handle == nil {
				t.Fatal("factory was not called")
			}
			if _, err := handle.Write([]byte("late")); !errors.Is(err, fs.ErrClosed) {
				t.Fatal(err)
			}
			if _, err := files.Open("state"); !errors.Is(err, fs.ErrClosed) {
				t.Fatal(err)
			}
		})
	}
}

func TestRuntimeDoesNotGrantUndeclaredFilesystem(t *testing.T) {
	instance, err := Open(filesystemConfig(t, ""), func(_ string, _ device.Peers, vmd device.VMD) (device.Model, error) {
		if _, err := vmd.FS(); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("undeclared storage: %v", err)
		}
		return &testModel{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
}
