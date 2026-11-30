// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
)

type promptCancellationCase struct {
	name  string
	stage string
	run   func(context.Context, *CLI) error
}

func cancellablePromptCases() []promptCancellationCase {
	return []promptCancellationCase{
		{name: "stack restart", stage: "read stack guest restart confirmation", run: func(ctx context.Context, c *CLI) error {
			_, err := c.confirmStackGuestRestarts(ctx, []string{"node"})
			return err
		}},
		{name: "peer fingerprint", stage: "read fingerprint confirmation", run: func(ctx context.Context, c *CLI) error {
			_, err := c.confirmFingerprint(ctx, "fingerprint")
			return err
		}},
		{name: "endpoint selection", stage: "read endpoint selection", run: func(ctx context.Context, c *CLI) error {
			c.application.Pairing.Endpoints = func(context.Context, app.ListPairEndpointsRequest) (app.ListPairEndpointsResponse, error) {
				return app.ListPairEndpointsResponse{}, nil
			}
			_, err := c.selectEndpoint(ctx, 1234)
			return err
		}},
	}
}

type promptStartedWriter struct {
	started chan struct{}
	once    sync.Once
}

func (w *promptStartedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	return len(p), nil
}

func TestPromptsCancelWithoutConsumingLaterInput(t *testing.T) {
	for _, test := range cancellablePromptCases() {
		t.Run(test.name, func(t *testing.T) {
			input, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := errors.Join(input.Close(), writer.Close()); err != nil {
					t.Error(err)
				}
			})
			output := &promptStartedWriter{started: make(chan struct{})}
			c := New(io.Discard, output)
			c.Stdin = input
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			done := make(chan error, 1)
			go func() { done <- test.run(ctx, c) }()
			select {
			case <-output.started:
			case <-time.After(time.Second):
				t.Fatal("confirmation prompt did not start")
			}
			// No input is written until the canceled prompt has returned. Its
			// caller's writer stays open throughout the cancellation wait.
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("prompt error = %v, want cancellation", err)
				}
				want := "interactive input could not be read\n  stream: standard input\n  stage: " + test.stage + "\n  system error: context canceled"
				if err.Error() != want {
					t.Fatalf("prompt diagnostic = %q, want %q", err.Error(), want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("confirmation survived cancellation with its input pipe still open")
			}
			const laterInput = "later shell input\n"
			if _, err := io.WriteString(writer, laterInput); err != nil {
				t.Fatal(err)
			}
			readCtx, stopRead := context.WithTimeout(t.Context(), time.Second)
			defer stopRead()
			remaining := make([]byte, len(laterInput))
			if _, err := io.ReadFull(contextConsoleInput(readCtx, input), remaining); err != nil {
				t.Fatalf("read input after canceled prompt: %v", err)
			}
			if string(remaining) != laterInput {
				t.Fatalf("later input = %q, want %q", remaining, laterInput)
			}
		})
	}
}

func TestPromptEOFDiagnosticsRemainUnchanged(t *testing.T) {
	for _, test := range cancellablePromptCases() {
		t.Run(test.name, func(t *testing.T) {
			c := New(io.Discard, io.Discard)
			c.Stdin = strings.NewReader("")
			err := test.run(t.Context(), c)
			want := "interactive input could not be read\n  stream: standard input\n  stage: " + test.stage + "\n  system error: EOF"
			if err == nil || err.Error() != want || !errors.Is(err, io.EOF) {
				t.Fatalf("prompt error = %v, want %q wrapping EOF", err, want)
			}
		})
	}
}
