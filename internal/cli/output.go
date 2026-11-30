// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type trackedWriter struct {
	mu      sync.Mutex
	writer  io.Writer
	failure error
}

func newTrackedWriter(writer io.Writer) *trackedWriter {
	return &trackedWriter{writer: writer}
}

func (w *trackedWriter) Write(data []byte) (int, error) {
	count, err := w.writer.Write(data)
	if err == nil && count != len(data) {
		err = io.ErrShortWrite
	}
	w.record(err)
	return count, err
}

func (w *trackedWriter) record(err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	if w.failure == nil {
		w.failure = err
	}
	w.mu.Unlock()
}

func (w *trackedWriter) err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failure
}

func (w *trackedWriter) reset() {
	w.mu.Lock()
	w.failure = nil
	w.mu.Unlock()
}

func outputWriteError(stream string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "command output could not be written",
		Fields: []diagnostic.Field{{Label: "stream", Value: stream}}, Cause: cause,
	}
}

func (c *CLI) writeStdout(format string, values ...any) error {
	if _, err := fmt.Fprintf(c.Stdout, format, values...); err != nil {
		return outputWriteError("standard output", err)
	}
	return nil
}

func (c *CLI) writeStderr(format string, values ...any) error {
	if _, err := fmt.Fprintf(c.Stderr, format, values...); err != nil {
		return outputWriteError("standard error", err)
	}
	return nil
}

// The print helpers handle output failures by recording them for CLI.Run,
// which renders the terminal write diagnostic once at the command boundary.
func (c *CLI) printStdout(values ...any) {
	_, err := fmt.Fprintln(c.Stdout, values...)
	c.stdout.record(err)
}

func (c *CLI) printStdoutf(format string, values ...any) {
	_, err := fmt.Fprintf(c.Stdout, format, values...)
	c.stdout.record(err)
}

func (c *CLI) printStdoutRaw(values ...any) {
	_, err := fmt.Fprint(c.Stdout, values...)
	c.stdout.record(err)
}

func (c *CLI) printStderr(values ...any) {
	_, err := fmt.Fprintln(c.Stderr, values...)
	c.stderr.record(err)
}

func (c *CLI) printStderrf(format string, values ...any) {
	_, err := fmt.Fprintf(c.Stderr, format, values...)
	c.stderr.record(err)
}

func (c *CLI) printTable(writer io.Writer, values ...any) {
	_, err := fmt.Fprintln(writer, values...)
	c.stdout.record(err)
}

func (c *CLI) printTablef(writer io.Writer, format string, values ...any) {
	_, err := fmt.Fprintf(writer, format, values...)
	c.stdout.record(err)
}

func nonNilList[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func (c *CLI) writeJSON(value any) int {
	encoder := json.NewEncoder(c.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return c.fail(err)
	}
	return 0
}
