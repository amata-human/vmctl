// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package subprocess

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/commandlog"
)

type shortForwardingWriter struct{}

func (shortForwardingWriter) Write(data []byte) (int, error) { return len(data) - 1, nil }

func TestForwardingFailureCancelsQuietSubprocess(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr", "short stdout"} {
		t.Run(stream, func(t *testing.T) {
			t.Setenv(DebugDirectoryEnvironment, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, bundle := commandlog.BeginFailureBundle(ctx, filepath.Join(t.TempDir(), "failures"), "image build", nil)
			cause := errors.New("client output failed")
			spec := Spec{
				Operation: "test forwarding failure", Executable: "sh",
				Arguments: []string{"-c", "sleep 60 & printf 'captured before forwarding failure\\n'; wait"},
				Stdout:    io.Discard, Stderr: io.Discard,
			}
			switch stream {
			case "stdout":
				spec.Stdout = rejectingWriter{err: cause}
			case "stderr":
				spec.Arguments[1] = "sleep 60 & printf 'captured before forwarding failure\\n' >&2; wait"
				spec.Stderr = rejectingWriter{err: cause}
			case "short stdout":
				cause = io.ErrShortWrite
				spec.Stdout = shortForwardingWriter{}
			}
			done := make(chan error, 1)
			go func() { done <- Run(ctx, spec) }()
			var err error
			select {
			case err = <-done:
			case <-time.After(2 * time.Second):
				// Cancellation here is test cleanup, not the mechanism under test.
				cancel()
				err = <-done
				t.Fatalf("subprocess required caller cancellation after writer failure: %v", err)
			}
			var failure *Failure
			if !errors.Is(err, cause) || !errors.As(err, &failure) {
				t.Fatalf("failure = %v, want original forwarding cause", err)
			}
			if failure.ProcessSucceeded || failure.ExitSignal != syscall.SIGKILL {
				t.Fatalf("failure = %#v, want running process killed after forwarding failure", failure)
			}
			if ctx.Err() != nil {
				t.Fatalf("forwarding failure canceled caller context: %v", ctx.Err())
			}
			const captured = "captured before forwarding failure\n"
			if failure.Output != captured {
				t.Fatalf("captured output = %q, want the complete record exactly once", failure.Output)
			}
			result := bundle.Finish(err)
			if !errors.Is(result, cause) {
				t.Fatalf("failure bundle lost forwarding cause: %v", result)
			}
			text := failureBundleContents(t, result)
			if !strings.Contains(text, cause.Error()) || !strings.HasSuffix(text, "--- combined output ---\n"+captured) {
				t.Fatalf("bundle lost forwarding cause or final output: %s", text)
			}
		})
	}
}

func TestSubprocessFailurePreservesCallerCancellationCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("request disconnected")
	cancel(cause)
	err := Run(ctx, Spec{Operation: "test canceled caller", Executable: "sh", Arguments: []string{"-c", "exit 0"}})
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatalf("subprocess failure = %v, want caller cancellation and cause", err)
	}
}

type heldForwardingWriter struct {
	started chan string
	release <-chan struct{}
	err     error
}

func (w heldForwardingWriter) Write(data []byte) (int, error) {
	w.started <- string(data)
	<-w.release
	if w.err != nil {
		return 0, w.err
	}
	return len(data), nil
}

func TestCancellationTerminatesDescendantAfterLeaderExits(t *testing.T) {
	for _, mode := range []string{"caller cancellation", "forwarding failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			leaderReader, leaderWriter, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			started, release := make(chan string, 1), make(chan struct{})
			var releaseOnce sync.Once
			releaseOutput := func() { releaseOnce.Do(func() { close(release) }) }
			cause := errors.New(mode)
			output := heldForwardingWriter{started: started, release: release}
			if mode == "forwarding failure" {
				output.err = cause
			}
			done := make(chan error, 1)
			childPID, completed := 0, false
			t.Cleanup(func() {
				cancel(nil)
				releaseOutput()
				if !completed && childPID != 0 {
					// An implementation regression must not leave the test's sleep alive.
					if err := syscall.Kill(childPID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
						t.Error(err)
					}
				}
				if err := closeOutputPipes(leaderReader, leaderWriter); err != nil {
					t.Error(err)
				}
			})
			go func() {
				done <- Run(ctx, Spec{
					Operation: "test exited leader", Executable: "sh",
					// Only the leader inherits descriptor 3. Its EOF marks exit,
					// while the descendant continues to own stdout and stderr.
					Arguments:  []string{"-c", "sleep 60 3>&- & printf '%s\\n' $!"},
					ExtraFiles: []*os.File{leaderWriter}, Stdout: output,
				})
			}()
			select {
			case value := <-started:
				childPID, err = strconv.Atoi(strings.TrimSpace(value))
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("leader did not start")
			}
			if err := leaderWriter.Close(); err != nil {
				t.Fatal(err)
			}
			leaderExited := make(chan error, 1)
			go func() {
				_, err := io.Copy(io.Discard, leaderReader)
				leaderExited <- err
			}()
			select {
			case err := <-leaderExited:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("leader did not exit")
			}
			// Let the ordinary os/exec Wait path observe the exited leader. The
			// output writer remains blocked until the cancellation under test.
			time.Sleep(20 * time.Millisecond)
			if mode == "caller cancellation" {
				cancel(cause)
			}
			releaseOutput()
			select {
			case err := <-done:
				completed = true
				var failure *Failure
				if !errors.Is(err, cause) || !errors.As(err, &failure) || !failure.ProcessSucceeded {
					t.Fatalf("failure = %#v, error = %v; want completed leader and cancellation cause", failure, err)
				}
				if mode == "caller cancellation" && !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("descendant survived cancellation after its leader exited")
			}
		})
	}
}
