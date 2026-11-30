// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type consoleOpenerFunc func(domain.Machine) (io.ReadCloser, error)

func (fn consoleOpenerFunc) OpenConsole(machine domain.Machine) (io.ReadCloser, error) {
	return fn(machine)
}

type closeFailureReader struct {
	io.Reader
	err error
}

type continuousConsole struct{ closed bool }

func (r *continuousConsole) Read(data []byte) (int, error) {
	return copy(data, "guest output\n"), nil
}

func (r *continuousConsole) Close() error { r.closed = true; return nil }

type cancelingLogWriter struct {
	cancel context.CancelFunc
	writes int
}

func (w *cancelingLogWriter) Write(data []byte) (int, error) {
	w.writes++
	if w.writes == 1 {
		w.cancel()
		return len(data), nil
	}
	return 0, errors.New("log following continued after cancellation")
}

func TestLogsFollowCancelsWithoutWaitingForEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	console := &continuousConsole{}
	writer := &cancelingLogWriter{cancel: cancel}
	if err := streamConsole(ctx, console, writer, true); err != nil {
		t.Fatal(err)
	}
	if writer.writes != 1 || !console.closed {
		t.Fatalf("writes = %d, closed = %t", writer.writes, console.closed)
	}
}

func (r closeFailureReader) Close() error { return r.err }

type synchronizedBuffer struct {
	mu      sync.Mutex
	buffer  bytes.Buffer
	written chan struct{}
}

func (b *synchronizedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	count, err := b.buffer.Write(data)
	select {
	case b.written <- struct{}{}:
	default:
	}
	return count, err
}

func (b *synchronizedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func TestLogsPrintsManagedSerialConsole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.log")
	if err := os.WriteFile(path, []byte("booting\nready\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	c.Console = consoleOpenerFunc(func(machine domain.Machine) (io.ReadCloser, error) {
		if machine.Name != "node" {
			t.Fatalf("console machine = %q", machine.Name)
		}
		return os.Open(path)
	})

	if code := c.Run(t.Context(), []string{"logs", "node"}); code != 0 {
		t.Fatalf("logs code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := stdout.String(), "booting\nready\n"; got != want {
		t.Fatalf("logs output = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("logs stderr = %q", stderr.String())
	}
}

func TestLogsRequiresExactlyOneMachine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())

	if code := c.Run(t.Context(), []string{"logs"}); code != 2 {
		t.Fatalf("logs code = %d, want 2", code)
	}
	want := "vm: machine is required\n" +
		"  command: vm logs\n" +
		"  usage: vm logs [--follow] <machine>\n"
	if stderr.String() != want || stdout.Len() != 0 {
		t.Fatalf("logs stdout = %q, stderr = %q, want stderr %q", stdout.String(), stderr.String(), want)
	}
}

func TestLogsFollowStreamsAppendedSerialOutputUntilCanceled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout := &synchronizedBuffer{written: make(chan struct{}, 1)}
	var stderr bytes.Buffer
	c := newTestCLI(stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	c.Console = consoleOpenerFunc(func(domain.Machine) (io.ReadCloser, error) { return os.Open(path) })

	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan int, 1)
	go func() { result <- c.Run(ctx, []string{"logs", "--follow", "node"}) }()
	t.Cleanup(cancel)
	time.Sleep(20 * time.Millisecond)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("guest output\n"); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stdout.written:
	case <-time.After(time.Second):
		t.Fatal("logs --follow did not emit appended output")
	}
	cancel()
	select {
	case code := <-result:
		if code != 0 {
			t.Fatalf("logs --follow code = %d, stderr = %q", code, stderr.String())
		}
	case <-time.After(time.Second):
		t.Fatal("logs --follow did not stop after cancellation")
	}
	if got, want := stdout.String(), "guest output\n"; got != want {
		t.Fatalf("logs --follow output = %q, want %q", got, want)
	}
}

func TestLogsRetainsConsoleCloseFailure(t *testing.T) {
	closeErr := errors.New("console close failed")
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "node-id", Name: "node"}); err != nil {
		t.Fatal(err)
	}
	c.Console = consoleOpenerFunc(func(domain.Machine) (io.ReadCloser, error) {
		return closeFailureReader{Reader: bytes.NewBufferString("output\n"), err: closeErr}, nil
	})

	if code := c.Run(t.Context(), []string{"logs", "node"}); code != 1 {
		t.Fatalf("logs code = %d, want 1", code)
	}
	if got, want := stderr.String(), "vm: machine serial console could not be read\n  machine: node\n  system error: console close failed\n"; got != want {
		t.Fatalf("logs stderr = %q, want %q", got, want)
	}
}
