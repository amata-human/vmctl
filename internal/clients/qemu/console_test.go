// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectSerialOpensValidatedRuntimeSocket(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	machineDir := filepath.Join(runtimeDir, "machine-id")
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(machineDir, serialSocketName)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	serverResult := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			serverResult <- acceptErr
			return
		}
		defer connection.Close()
		buffer := make([]byte, len("guest input"))
		if _, readErr := io.ReadFull(connection, buffer); readErr != nil {
			serverResult <- readErr
			return
		}
		if string(buffer) != "guest input" {
			serverResult <- errors.New("unexpected console input")
			return
		}
		_, writeErr := connection.Write([]byte("guest output"))
		serverResult <- writeErr
	}()

	connection, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: runtimeDir}).ConnectSerial(context.Background(), Target{ID: "machine-id"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Write([]byte("guest input")); err != nil {
		t.Fatal(err)
	}
	output := make([]byte, len("guest output"))
	if _, err := io.ReadFull(connection, output); err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
	if string(output) != "guest output" {
		t.Fatalf("console output = %q", output)
	}
}

func TestConnectSerialRejectsNonSocketArtifact(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	machineDir := filepath.Join(runtimeDir, "machine-id")
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(machineDir, serialSocketName)
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: runtimeDir}).ConnectSerial(context.Background(), Target{ID: "machine-id"})
	var pathErr *PathError
	if !errors.As(err, &pathErr) || !errors.Is(err, ErrUnsafeRuntimeDirectory) || pathErr.Path != path || pathErr.Reason != "expected a socket; found regular file" {
		t.Fatalf("ConnectSerial() error = %#v", err)
	}
}

func TestOpenSerialReadsValidatedRuntimeArtifact(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	machineDir := filepath.Join(runtimeDir, "machine-id")
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(machineDir, serialLogName)
	if err := os.WriteFile(path, []byte("guest console\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: runtimeDir}).OpenSerial(Target{ID: "machine-id"})
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || string(data) != "guest console\n" {
		t.Fatalf("serial log = %q, read=%v close=%v", data, readErr, closeErr)
	}
}

func TestOpenSerialRejectsSymbolicLink(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	machineDir := filepath.Join(runtimeDir, "machine-id")
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.log")
	if err := os.WriteFile(outside, []byte("private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(machineDir, serialLogName)
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}

	_, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: runtimeDir}).OpenSerial(Target{ID: "machine-id"})
	var pathErr *PathError
	if !errors.As(err, &pathErr) || !errors.Is(err, ErrUnsafeRuntimeDirectory) || pathErr.Path != path || pathErr.Reason != "expected a regular file; found symbolic link" {
		t.Fatalf("OpenSerial() error = %#v", err)
	}
}

func TestOpenSerialDoesNotCreateMissingRuntimeDirectory(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(parent, "vm")
	_, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, RuntimeDir: runtimeDir}).OpenSerial(Target{ID: "machine-id"})
	if err == nil {
		t.Fatal("OpenSerial() succeeded without a runtime directory")
	}
	if _, statErr := os.Stat(runtimeDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("missing runtime directory was created: %v", statErr)
	}
}

func TestConsoleLeaseRejectsSecondOwnerAndReleasesOnClose(t *testing.T) {
	directory, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	}()
	first, err := acquireConsoleLease(directory, directory.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireConsoleLease(directory, directory.Name()); err == nil || err.Error() != "serial console is already in use\n  system error: "+unix.EWOULDBLOCK.Error() {
		t.Fatalf("competing owner: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := acquireConsoleLease(directory, directory.Name())
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleLeaseRejectsSymlink(t *testing.T) {
	directory, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	}()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory.Name(), "console.lease")); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireConsoleLease(directory, directory.Name()); err == nil {
		t.Fatal("symlink lease accepted")
	}
}
