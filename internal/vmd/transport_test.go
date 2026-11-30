// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestDaemonExecutesCommandWithCallerContextAndStreams(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		RunCommand: func(_ context.Context, invocation CommandInvocation) (int, error) {
			payload, err := io.ReadAll(invocation.Stdin)
			if err != nil {
				return 0, err
			}
			marker := ""
			for _, entry := range invocation.Environment {
				if strings.HasPrefix(entry, "CALLER_MARKER=") {
					marker = strings.TrimPrefix(entry, "CALLER_MARKER=")
				}
			}
			if _, err := fmt.Fprintf(invocation.Stdout, "cwd=%s\nmarker=%s\ninput=%sargument=%s\n", invocation.Directory, marker, payload, invocation.Arguments[0]); err != nil {
				return 0, err
			}
			if _, err := fmt.Fprintln(invocation.Stderr, "runner stderr"); err != nil {
				return 0, err
			}
			return 7, nil
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(serverContext) }()
	waitForSocket(t, socketPath)
	socketInfo, err := os.Lstat(socketPath)
	if err != nil {
		t.Fatal(err)
	}
	if socketInfo.Mode().Perm() != 0o600 {
		t.Fatalf("socket permissions = %o, want 600", socketInfo.Mode().Perm())
	}
	runtimeInfo, err := os.Stat(filepath.Dir(socketPath))
	if err != nil {
		t.Fatal(err)
	}
	if runtimeInfo.Mode().Perm() != 0o700 {
		t.Fatalf("runtime permissions = %o, want 700", runtimeInfo.Mode().Perm())
	}
	duplicate := &Server{SocketPath: socketPath, EffectiveUID: os.Geteuid}
	if err := duplicate.Serve(t.Context()); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("duplicate daemon error = %v", err)
	}

	stdin := openTestStream(t, filepath.Join(root, "stdin"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	if _, err := stdin.WriteString("request body\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	stdout := openTestStream(t, filepath.Join(root, "stdout"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	stderr := openTestStream(t, filepath.Join(root, "stderr"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	workingDirectory := filepath.Join(root, "project")
	if err := os.Mkdir(workingDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	client := &Client{
		SocketPath:     socketPath,
		StateDirectory: filepath.Join(root, "state"),
		Getwd:          func() (string, error) { return workingDirectory, nil },
		Environ:        func() []string { return []string{"PATH=" + os.Getenv("PATH"), "CALLER_MARKER=from-request"} },
	}
	code, err := client.Execute(t.Context(), []string{"ps"}, stdin, stdout, stderr)
	if err != nil {
		t.Fatal(err)
	}
	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
	if err := stdout.Sync(); err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"cwd=" + workingDirectory, "marker=from-request", "input=request body", "argument=ps"} {
		if !strings.Contains(string(output), expected) {
			t.Fatalf("stdout %q missing %q", output, expected)
		}
	}
	errorOutput, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if string(errorOutput) != "runner stderr\n" {
		t.Fatalf("stderr = %q", errorOutput)
	}

	cancelServer()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatalf("server shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestDaemonKeepsOneStoreAcrossSequentialCommandGoroutines(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	pool := state.NewSharedStores()
	used := make(chan *state.Store, 2)
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		RunCommand: func(ctx context.Context, invocation CommandInvocation) (int, error) {
			store, release, err := pool.Open(invocation.StateDir, invocation.Configuration)
			if err != nil {
				return 1, err
			}
			if _, err := store.List(ctx); err != nil {
				return 1, errors.Join(err, release())
			}
			used <- store
			return 0, release()
		},
	}
	server.SetStorePool(pool)
	serverContext, cancelServer := context.WithCancel(t.Context())
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ServeCommands(serverContext) }()
	waitForSocket(t, socketPath)
	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	output := openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	errorOutput := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	client := &Client{
		SocketPath: socketPath, StateDirectory: filepath.Join(root, "state"),
		Getwd: func() (string, error) { return root, nil }, Environ: os.Environ,
	}
	for range 2 {
		if code, err := client.Execute(t.Context(), []string{"ps"}, input, output, errorOutput); err != nil || code != 0 {
			t.Fatalf("command = exit %d, %v", code, err)
		}
	}
	first, second := <-used, <-used
	if first != second {
		t.Fatal("sequential daemon commands used different Store instances")
	}
	cancelServer()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestDaemonManagesStateRegistryWithoutStartingWorker(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	registry := &FileStateRegistry{Path: filepath.Join(root, "config", "vm", "daemon-state-dirs.json")}
	alpha := filepath.Join(root, "alpha")
	beta := filepath.Join(root, "beta")
	for _, directory := range []string{beta, alpha} {
		if err := registry.Register(t.Context(), directory, vmdconfig.Default()); err != nil {
			t.Fatal(err)
		}
	}
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid, Registry: registry,
		StateRemoval: func(_ context.Context, directory string, _ vmdconfig.VMDConfig, registryPath string) error {
			if directory != beta || registryPath != registry.Path {
				t.Fatalf("state removal input = %q, %q", directory, registryPath)
			}
			return nil
		},
		RunCommand: func(context.Context, CommandInvocation) (int, error) {
			return 0, errors.New("state management must not start a command runner")
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ServeCommands(serverContext) }()
	waitForSocket(t, socketPath)

	client := NewClient()
	client.SocketPath = socketPath
	states, err := client.States(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states[0].Directory != alpha || states[1].Directory != beta {
		t.Fatalf("daemon states = %#v", states)
	}
	selected, err := client.SetDefaultState(t.Context(), states[1].ID[:12])
	if err != nil {
		t.Fatal(err)
	}
	if selected.Directory != beta || !selected.Default {
		t.Fatalf("daemon selected state = %#v", selected)
	}
	defaultDirectory, ok, err := registry.DefaultDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || defaultDirectory != beta {
		t.Fatalf("persisted default = %q, %t; want %q, true", defaultDirectory, ok, beta)
	}
	removed, err := client.RemoveState(t.Context(), states[1].ID[:12])
	if err != nil {
		t.Fatal(err)
	}
	if removed.Directory != beta {
		t.Fatalf("daemon removed state = %#v", removed)
	}
	states, err = client.States(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].Directory != alpha {
		t.Fatalf("daemon states after removal = %#v", states)
	}
	if directory, ok, err := registry.DefaultDirectory(); err != nil || ok || directory != "" {
		t.Fatalf("persisted default after removal = %q, %t, %v", directory, ok, err)
	}

	cancelServer()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestDaemonWaitsForInFlightCommandBeforeRemovingState(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	commandStarted := make(chan struct{})
	releaseCommand := make(chan struct{})

	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	registry := &FileStateRegistry{Path: filepath.Join(root, "config", "vm", "daemon-state-dirs.json")}
	removalStarted := make(chan struct{})
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid, Registry: registry,
		RunCommand: func(ctx context.Context, _ CommandInvocation) (int, error) {
			close(commandStarted)
			select {
			case <-releaseCommand:
				return 0, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		},
		StateRemoval: func(context.Context, string, vmdconfig.VMDConfig, string) error {
			close(removalStarted)
			return nil
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ServeCommands(serverContext) }()
	defer func() {
		cancelServer()
		select {
		case err := <-serverDone:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	}()
	waitForSocket(t, socketPath)

	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	output := openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	errorOutput := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	stateDirectory := filepath.Join(root, "state")
	client := &Client{
		SocketPath: socketPath, StateDirectory: stateDirectory,
		Getwd:   func() (string, error) { return root, nil },
		Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH")} },
	}
	commandDone := make(chan error, 1)
	go func() {
		code, err := client.Execute(t.Context(), []string{"ps"}, input, output, errorOutput)
		if err == nil && code != 0 {
			err = fmt.Errorf("command exit code = %d", code)
		}
		commandDone <- err
	}()
	select {
	case <-commandStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("command runner did not start")
	}
	states, err := client.States(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].Directory != stateDirectory {
		t.Fatalf("registered states = %#v", states)
	}
	removeDone := make(chan error, 1)
	go func() {
		_, err := client.RemoveState(t.Context(), states[0].ID[:12])
		removeDone <- err
	}()
	select {
	case <-removalStarted:
		t.Fatal("state removal started while a command goroutine was in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseCommand)
	select {
	case err := <-commandDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command did not finish")
	}
	select {
	case err := <-removeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("state removal did not finish after the command")
	}
}

func TestDaemonCompletesStartupReconciliationBeforeServing(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	started := make(chan struct{})
	release := make(chan struct{})
	ready := make(chan error, 1)
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		Startup: func(ctx context.Context) ([]error, error) {
			close(started)
			select {
			case <-release:
				return nil, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		Ready: func() error {
			info, err := os.Lstat(socketPath)
			if err == nil && info.Mode().Perm() != 0o600 {
				err = fmt.Errorf("socket permissions = %o, want 600", info.Mode().Perm())
			}
			ready <- err
			return err
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ServeCommands(serverContext) }()
	<-started
	if connection, err := net.DialTimeout("unixpacket", socketPath, 50*time.Millisecond); err == nil {
		if closeErr := connection.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		t.Fatal("daemon accepted a connection before startup reconciliation completed")
	}
	select {
	case err := <-ready:
		t.Fatalf("daemon reported readiness before startup reconciliation completed: %v", err)
	default:
	}
	close(release)
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not report readiness")
	}
	cancelServer()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestDaemonStopsBackgroundServiceBeforeClosingStores(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	backgroundStarted := make(chan struct{})
	backgroundStopped := make(chan struct{})
	ready := make(chan struct{})
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		Background: func(ctx context.Context) error {
			close(backgroundStarted)
			<-ctx.Done()
			close(backgroundStopped)
			return nil
		},
		Ready: func() error {
			close(ready)
			return nil
		},
		CloseStores: func() error {
			select {
			case <-backgroundStopped:
				return nil
			default:
				return errors.New("stores closed before background service stopped")
			}
		},
	}
	serverContext, cancelServer := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.ServeCommands(serverContext) }()
	select {
	case <-backgroundStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("background service did not start")
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not report readiness")
	}
	cancelServer()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
}

func TestDaemonReturnsBackgroundServiceFailure(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("background supervisor failed")
	server := &Server{
		SocketPath: filepath.Join(runtimeDirectory, "vm", SocketName), EffectiveUID: os.Geteuid,
		Background: func(context.Context) error { return cause },
	}
	err := server.ServeCommands(t.Context())
	want := "vm daemon background service failed\n  system error: background supervisor failed"
	if !errors.Is(err, cause) || err.Error() != want {
		t.Fatalf("ServeCommands() error = %q, want %q wrapping background failure", err, want)
	}
}

func TestDaemonRejectsUnexpectedBackgroundServiceExit(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	server := &Server{
		SocketPath: filepath.Join(runtimeDirectory, "vm", SocketName), EffectiveUID: os.Geteuid,
		Background: func(context.Context) error { return nil },
	}
	err := server.ServeCommands(t.Context())
	want := "vm daemon background service stopped unexpectedly"
	if err == nil || err.Error() != want {
		t.Fatalf("ServeCommands() error = %q, want %q", err, want)
	}
}

func TestDaemonFailsWhenReadinessCannotBeReported(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	cause := errors.New("notification socket rejected readiness")
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		Ready: func() error { return cause },
	}
	err := server.ServeCommands(t.Context())
	want := "vm daemon readiness could not be reported\n" +
		"  expected socket: " + socketPath + "\n" +
		"  hint: inspect vm-daemon.service with 'systemctl --user status vm-daemon.service', then restart it"
	if err == nil || err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("ServeCommands() error = %q, want %q wrapping notification failure", err, want)
	}
	if _, statErr := os.Lstat(socketPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("socket after readiness failure = %v, want absent", statErr)
	}
}

func TestDaemonServesWhenStartupInventoryCannotBeRead(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("registry is corrupt")
	var warnings bytes.Buffer
	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid, Stderr: &warnings,
		Startup: func(context.Context) ([]error, error) { return nil, cause },
		Ready:   func() error { close(ready); return nil },
	}
	done := make(chan error, 1)
	go func() { done <- server.ServeCommands(ctx) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("daemon exited before readiness: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not become ready")
	}
	if info, err := os.Lstat(socketPath); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("daemon socket unavailable: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
	const want = "vm daemon: warning: startup reconciliation: registry is corrupt\n"
	if warnings.String() != want {
		t.Fatalf("warnings = %q, want %q", warnings.String(), want)
	}
}

func TestDaemonDispatchesAcceptedCommandsConcurrently(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	entered := make(chan string, 2)
	release := make(chan struct{})

	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		RunCommand: func(ctx context.Context, invocation CommandInvocation) (int, error) {
			entered <- invocation.Arguments[1]
			select {
			case <-release:
				return 0, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(serverContext) }()
	defer func() {
		cancelServer()
		select {
		case err := <-serverDone:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	}()
	waitForSocket(t, socketPath)

	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	output := openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	errorOutput := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	type commandResult struct {
		name string
		code int
		err  error
	}
	results := make(chan commandResult, 2)
	ctx, cancelRequests := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelRequests()
	for _, name := range []string{"one", "two"} {
		go func(name string) {
			client := &Client{
				SocketPath:     socketPath,
				StateDirectory: filepath.Join(root, "state"),
				Getwd:          func() (string, error) { return root, nil },
				Environ:        func() []string { return []string{"PATH=" + os.Getenv("PATH")} },
			}
			code, err := client.Execute(ctx, []string{"ps", name}, input, output, errorOutput)
			results <- commandResult{name: name, code: code, err: err}
		}(name)
	}
	seen := map[string]bool{}
	for range 2 {
		select {
		case name := <-entered:
			seen[name] = true
		case <-ctx.Done():
			t.Fatalf("commands did not overlap: %v", ctx.Err())
		}
	}
	if !seen["one"] || !seen["two"] {
		t.Fatalf("entered commands = %#v, want both commands", seen)
	}
	close(release)
	for range 2 {
		result := <-results
		if result.err != nil || result.code != 0 {
			t.Errorf("%s command = exit %d, %v; want success", result.name, result.code, result.err)
		}
	}
}

func TestDaemonInterruptsCommandGoroutine(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	stopped := make(chan struct{})

	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid,
		RunCommand: func(ctx context.Context, _ CommandInvocation) (int, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return 0, ctx.Err()
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(serverContext) }()
	defer func() {
		cancelServer()
		select {
		case err := <-serverDone:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	}()
	waitForSocket(t, socketPath)

	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	output := openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	errorOutput := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	client := &Client{
		SocketPath: socketPath, StateDirectory: filepath.Join(root, "state"),
		Getwd:   func() (string, error) { return root, nil },
		Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH")} },
	}
	requestContext, cancelRequest := context.WithCancel(t.Context())
	clientDone := make(chan error, 1)
	go func() {
		_, err := client.Execute(requestContext, []string{"shell", "node"}, input, output, errorOutput)
		clientDone <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("command goroutine did not start")
	}
	cancelRequest()
	select {
	case err := <-clientDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("shell interruption error = %v, want context cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("vm shell request hung after interruption")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("command goroutine survived request cancellation")
	}
}

func TestDaemonShutdownInterruptsLifecycleCommandGoroutine(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	stopped := make(chan struct{})

	socketPath := filepath.Join(runtimeDirectory, "vm", SocketName)
	serverContext, cancelServer := context.WithCancel(t.Context())
	server := &Server{
		SocketPath: socketPath, EffectiveUID: os.Geteuid, Stderr: io.Discard,
		RunCommand: func(ctx context.Context, _ CommandInvocation) (int, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return 0, ctx.Err()
		},
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.ServeCommands(serverContext) }()
	waitForSocket(t, socketPath)

	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	output := openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	errorOutput := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR|os.O_TRUNC)
	client := &Client{
		SocketPath: socketPath, StateDirectory: filepath.Join(root, "state"),
		Getwd:   func() (string, error) { return root, nil },
		Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH")} },
	}
	type lifecycleResult struct {
		code int
		err  error
	}
	clientDone := make(chan lifecycleResult, 1)
	go func() {
		code, err := client.Execute(t.Context(), []string{"restart", "node"}, input, output, errorOutput)
		clientDone <- lifecycleResult{code: code, err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("lifecycle command goroutine did not start")
	}

	cancelServer()
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatalf("server shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("daemon did not stop promptly with a post-timeout lifecycle worker in flight")
	}
	select {
	case result := <-clientDone:
		if result.err != nil {
			t.Logf("lifecycle client ended with daemon-shutdown transport error: %v", result.err)
		} else if result.code == 0 {
			t.Fatal("lifecycle client reported success after its goroutine was interrupted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("lifecycle client did not return after daemon shutdown")
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("lifecycle command goroutine survived daemon shutdown")
	}
}

func TestClientReportsMissingDaemonWithSetupHint(t *testing.T) {
	root := t.TempDir()
	client := &Client{SocketPath: filepath.Join(root, "missing.sock")}
	input := openTestStream(t, filepath.Join(root, "input"), os.O_CREATE|os.O_RDWR)
	output := openTestStream(t, filepath.Join(root, "output"), os.O_CREATE|os.O_RDWR)
	errorOutput := openTestStream(t, filepath.Join(root, "error"), os.O_CREATE|os.O_RDWR)
	_, err := client.Execute(t.Context(), []string{"ps"}, input, output, errorOutput)
	if err == nil || !strings.Contains(err.Error(), "run 'vm setup'") {
		t.Fatalf("error = %v", err)
	}
}

func TestDaemonRejectsPermissiveRuntimeParent(t *testing.T) {
	root := t.TempDir()
	runtimeDirectory := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	server := &Server{SocketPath: filepath.Join(runtimeDirectory, "vm", SocketName), EffectiveUID: os.Geteuid}
	err := server.Serve(t.Context())
	if err == nil || !strings.Contains(err.Error(), "runtime parent is unsafe") {
		t.Fatalf("error = %v", err)
	}
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
			return
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("socket %s was not created", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func openTestStream(t *testing.T, path string, flags int) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Errorf("close %s: %v", path, err)
		}
	})
	return file
}
