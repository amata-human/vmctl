// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"golang.org/x/sys/unix"
)

type blockingRegistration struct{ started chan struct{} }

func (r blockingRegistration) Register(ctx context.Context, _ string, _ vmdconfig.VMDConfig) error {
	close(r.started)
	<-ctx.Done()
	return context.Cause(ctx)
}

func (blockingRegistration) Directories() ([]string, error) { return nil, nil }

func TestDisconnectCancelsStateRegistration(t *testing.T) {
	started := make(chan struct{})
	server := &Server{Registry: blockingRegistration{started: started}}
	peer, finished := startDisconnectTestRequest(t, server, nil)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("registration did not start")
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectedRequest(t, finished)
}

func TestDisconnectCancelsStateAccessWait(t *testing.T) {
	server := &Server{}
	if err := server.stateMu.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer server.stateMu.Unlock()
	peer, finished := startDisconnectTestRequest(t, server, nil)
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectedRequest(t, finished)
}

func TestDisconnectCauseReachesCommand(t *testing.T) {
	started := make(chan struct{})
	cause := make(chan error, 1)
	server := &Server{RunCommand: func(ctx context.Context, _ CommandInvocation) (int, error) {
		close(started)
		<-ctx.Done()
		cause <- context.Cause(ctx)
		return 130, ctx.Err()
	}}
	peer, finished := startDisconnectTestRequest(t, server, nil)
	awaitDisconnectTestStart(t, started)
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectedRequest(t, finished)
	if err := <-cause; !errors.Is(err, invocation.ErrClientDisconnected) {
		t.Fatalf("request cause = %v, want client disconnect", err)
	}
}

func TestDisconnectInterruptsBlockedOutputPipe(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(reader.Close(), writer.Close()); err != nil {
			t.Error(err)
		}
	})
	started := make(chan struct{})
	server := &Server{RunCommand: func(_ context.Context, command CommandInvocation) (int, error) {
		close(started)
		// Exceeds pipe capacity; its reader deliberately remains open and idle.
		_, err := command.Stdout.Write(make([]byte, 8<<20))
		return 1, err
	}}
	peer, finished := startDisconnectTestRequest(t, server, writer)
	awaitDisconnectTestStart(t, started)
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectedRequest(t, finished)
}

type backpressureWriter struct {
	output    io.Writer
	remaining int
	blocked   chan struct{}
}

func (w *backpressureWriter) Write(data []byte) (int, error) {
	w.remaining -= len(data)
	if w.remaining < 0 && w.blocked != nil {
		close(w.blocked)
		w.blocked = nil
	}
	return w.output.Write(data)
}

func TestDisconnectInterruptsSubprocessOutputBackpressure(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(reader.Close(), writer.Close()); err != nil {
			t.Error(err)
		}
	})
	writerFD := writer.Fd()
	capacity, err := unix.FcntlInt(writerFD, unix.F_GETPIPE_SZ, 0)
	if err != nil {
		t.Fatal(err)
	}
	flags, err := unix.FcntlInt(writerFD, unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	blocked := make(chan struct{})
	server := &Server{RunCommand: func(ctx context.Context, command CommandInvocation) (int, error) {
		// Production CLI output is also a Write-only wrapper. This ensures the
		// child uses a blocking os/exec pipe while daemon writes are cancellable.
		output := &backpressureWriter{output: command.Stdout, remaining: capacity, blocked: blocked}
		err := subprocess.Run(ctx, subprocess.Spec{
			Operation: "test request output", Executable: "sh", Arguments: []string{"-c", "exec cat /dev/zero"},
			Stdout: output, Stderr: command.Stderr,
		})
		return 1, err
	}}
	peer, finished := startDisconnectTestRequest(t, server, writer)
	awaitDisconnectTestStart(t, blocked)
	after, err := unix.FcntlInt(writerFD, unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if after != flags {
		t.Fatalf("daemon changed client output flags: before=%d after=%d", flags, after)
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	awaitDisconnectedRequest(t, finished)
}

func startDisconnectTestRequest(t *testing.T, server *Server, output *os.File) (*net.UnixConn, <-chan error) {
	t.Helper()
	root := t.TempDir()
	listener, err := net.ListenUnix("unixpacket", &net.UnixAddr{Name: filepath.Join(root, "request.sock"), Net: "unixpacket"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	peer, err := net.DialUnix("unixpacket", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	connection, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	requestCtx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	finished := make(chan error, 1)
	go func() { finished <- server.handleConnection(requestCtx, connection, os.Geteuid()) }()
	config, err := newConfigurationSnapshot(vmdconfig.Default())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(request{Version: protocolVersion, Arguments: []string{"logs", "--follow", "node"}, Directory: root, StateDir: filepath.Join(root, "state"), Configuration: config})
	if err != nil {
		t.Fatal(err)
	}
	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR)
	if output == nil {
		output = openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR)
	}
	stderr := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR)
	written, control, expected, err := writeRequest(peer, payload, []*os.File{input, output, stderr})
	if err != nil {
		t.Fatal(err)
	}
	if written != len(payload) || control != expected {
		t.Fatal(io.ErrShortWrite)
	}
	return peer, finished
}

func awaitDisconnectedRequest(t *testing.T, finished <-chan error) {
	t.Helper()
	select {
	case err := <-finished:
		// A response cannot be delivered once its peer has gone away.
		if err != nil {
			t.Logf("disconnected request completed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request survived client disconnect")
	}
}

func awaitDisconnectTestStart(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not start")
	}
}
