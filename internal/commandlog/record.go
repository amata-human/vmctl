// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package commandlog records command diagnostics without executing processes.
package commandlog

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Command contains the metadata for a recorded invocation, without execution
// capabilities. Environment values are used only for redaction and never logged.
type Command struct {
	Operation   string
	Executable  string
	Arguments   []string
	Directory   string
	Environment []string
}

// Buffer retains a bounded prefix and suffix of concurrently written output.
type Buffer struct {
	mu    sync.Mutex
	limit int
	total int64
	data  []byte
}

// NewBuffer sets the maximum number of output bytes retained in memory.
func NewBuffer(limit int) *Buffer { return &Buffer{limit: limit} }

func (b *Buffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(data)
	b.total += int64(written)
	if b.limit <= 0 {
		return written, nil
	}
	if len(b.data)+written <= b.limit {
		b.data = append(b.data, data...)
		return written, nil
	}
	prefixLimit := b.limit / 2
	suffixLimit := b.limit - prefixLimit
	combined := make([]byte, 0, len(b.data)+written)
	combined = append(combined, b.data...)
	combined = append(combined, data...)
	prefix := bytes.Clone(combined[:min(prefixLimit, len(combined))])
	suffixStart := max(len(combined)-suffixLimit, len(prefix))
	suffix := bytes.Clone(combined[suffixStart:])
	b.data = append(prefix, suffix...)
	return written, nil
}

// Output is a snapshot with explicit truncation boundaries.
type Output struct {
	Data        []byte
	Total       int64
	PrefixBytes int
	Truncated   bool
}

func (b *Buffer) Snapshot() Output {
	b.mu.Lock()
	defer b.mu.Unlock()
	truncated := b.total > int64(len(b.data))
	prefixBytes := len(b.data)
	if truncated {
		prefixBytes = min(b.limit/2, len(b.data))
	}
	return Output{Data: bytes.Clone(b.data), Total: b.total, PrefixBytes: prefixBytes, Truncated: truncated}
}

// WriteDebugLog durably records a failed command in an owner-only artifact.
func WriteDebugLog(rawDirectory string, spec Command, started, finished time.Time, processState *os.ProcessState, output Output, commandErr error) (path, problem string, returnErr error) {
	directory, displayDirectory, err := secureDirectory(rawDirectory, os.Geteuid())
	if err != nil {
		return "", debugProblem(err), err
	}
	suffix := make([]byte, 6)
	if _, err := io.ReadFull(rand.Reader, suffix); err != nil {
		return "", "debug log name could not be generated", err
	}
	operation := strings.ReplaceAll(spec.Operation, " ", "-")
	filename := started.Format("20060102T150405.000000000Z") + "-" + operation + "-" + hex.EncodeToString(suffix) + ".log"
	displayPath := filepath.Join(displayDirectory, filename)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", "debug directory could not be opened safely", err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			if returnErr == nil {
				path, problem, returnErr = "", "debug directory could not be closed", closeErr
			} else {
				returnErr = errors.Join(returnErr, closeErr)
			}
		}
	}()
	file, err := root.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "debug log could not be created", err
	}
	complete := false
	fileClosed := false
	defer func() {
		var cleanupErr error
		if !fileClosed {
			cleanupErr = file.Close()
		}
		if !complete {
			if removeErr := root.Remove(filename); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, removeErr)
			}
		}
		if cleanupErr != nil {
			returnErr = errors.Join(returnErr, cleanupErr)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		return "", "debug log permissions could not be secured", err
	}

	if err := writeEnvelope(file, spec, started, finished, processState, output, commandErr); err != nil {
		return "", "debug log could not be written", err
	}
	if err := file.Sync(); err != nil {
		return "", "debug log could not be written", err
	}
	if err := file.Close(); err != nil {
		return "", "debug log could not be written", err
	}
	fileClosed = true
	complete = true
	return displayPath, "", nil
}

func writeEnvelope(writer io.Writer, spec Command, started, finished time.Time, processState *os.ProcessState, output Output, commandErr error) error {
	arguments, argumentEncoding, err := encodeArguments(spec.Arguments)
	if err != nil {
		return err
	}
	directory := spec.Directory
	if directory == "" {
		directory, err = os.Getwd()
	} else {
		directory, err = filepath.Abs(directory)
	}
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, "operation: %s\nexecutable: %s\n", spec.Operation, spec.Executable); err != nil {
		return err
	}
	if argumentEncoding != "json" {
		if _, err := fmt.Fprintf(writer, "arguments encoding: %s\n", argumentEncoding); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(writer, "arguments: %s\nworking directory: %s\nstarted: %s\nfinished: %s\n",
		arguments, directory, started.Format(time.RFC3339Nano), finished.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if processState == nil {
		if _, err := fmt.Fprintf(writer, "exit status: unavailable\nstart error: %s\n", commandErr); err != nil {
			return err
		}
	} else if status, ok := processState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		if _, err := fmt.Fprintf(writer, "exit signal: %s\n", status.Signal()); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(writer, "exit status: %d\n", processState.ExitCode()); err != nil {
		return err
	}
	if utf8.Valid(output.Data) {
		if _, err := writeOutputHeader(writer, "utf-8", output); err != nil {
			return err
		}
		_, err = writer.Write(output.Data)
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(output.Data)
	if _, err := writeOutputHeader(writer, "base64", output); err != nil {
		return err
	}
	_, err = io.WriteString(writer, encoded)
	return err
}

func encodeArguments(arguments []string) ([]byte, string, error) {
	if arguments == nil {
		arguments = []string{}
	}
	encoding := "json"
	encodedValues := arguments
	for _, argument := range arguments {
		if !utf8.ValidString(argument) {
			encoding = "base64-json"
			encodedValues = make([]string, len(arguments))
			for index, value := range arguments {
				encodedValues[index] = base64.StdEncoding.EncodeToString([]byte(value))
			}
			break
		}
	}
	var result bytes.Buffer
	encoder := json.NewEncoder(&result)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(encodedValues); err != nil {
		return nil, "", err
	}
	return bytes.TrimSuffix(result.Bytes(), []byte("\n")), encoding, nil
}

func writeOutputHeader(writer io.Writer, encoding string, output Output) (int, error) {
	if !output.Truncated {
		return fmt.Fprintf(writer, "output encoding: %s\noutput bytes: %d\n--- combined output ---\n", encoding, output.Total)
	}
	suffixBytes := len(output.Data) - output.PrefixBytes
	return fmt.Fprintf(writer, "output encoding: %s\noutput bytes: %d\ncaptured prefix bytes: %d\ncaptured suffix bytes: %d\nomitted bytes: %d\n--- combined output (prefix then suffix) ---\n",
		encoding, output.Total, output.PrefixBytes, suffixBytes, output.Total-int64(len(output.Data)))
}

type directoryError struct {
	problem string
	cause   error
}

func (e *directoryError) Error() string { return e.problem }
func (e *directoryError) Unwrap() error { return e.cause }

func secureDirectory(raw string, expectedUID int) (string, string, error) {
	return validateDirectory(raw, expectedUID, true, "debug directory")
}

func validateDirectory(raw string, expectedUID int, create bool, description string) (string, string, error) {
	display := filepath.Clean(raw)
	absolute, err := filepath.Abs(display)
	if err != nil {
		return "", "", &directoryError{problem: description + " path is invalid", cause: err}
	}
	volume := filepath.VolumeName(absolute)
	current := string(filepath.Separator)
	if volume != "" {
		current = volume + string(filepath.Separator)
	}
	remainder := strings.TrimPrefix(absolute, current)
	for _, component := range strings.Split(remainder, string(filepath.Separator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, statErr := os.Lstat(current)
		if create && errors.Is(statErr, os.ErrNotExist) {
			mkdirErr := os.Mkdir(current, 0o700)
			if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
				return "", "", &directoryError{problem: description + " could not be created", cause: mkdirErr}
			}
			if mkdirErr == nil {
				if chmodErr := os.Chmod(current, 0o700); chmodErr != nil { // #nosec G302 -- directories require execute permission and 0700 is owner-only
					return "", "", &directoryError{problem: description + " permissions could not be secured", cause: chmodErr}
				}
			}
			info, statErr = os.Lstat(current)
		}
		if statErr != nil {
			return "", "", &directoryError{problem: description + " cannot be inspected", cause: statErr}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", &directoryError{problem: description + " path contains a symbolic link"}
		}
		if !info.IsDir() {
			return "", "", &directoryError{problem: description + " path contains a non-directory"}
		}
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", "", &directoryError{problem: description + " cannot be inspected", cause: err}
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != expectedUID {
		return "", "", &directoryError{problem: description + " is not owned by the current user"}
	}
	if info.Mode().Perm() != 0o700 {
		return "", "", &directoryError{problem: description + " permissions are not 0700"}
	}
	return absolute, display, nil
}

func debugProblem(err error) string {
	var directoryErr *directoryError
	if errors.As(err, &directoryErr) {
		return directoryErr.problem
	}
	return "debug log could not be written"
}
