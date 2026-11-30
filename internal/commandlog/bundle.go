// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package commandlog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const (
	maximumBundleOutput     = 4 << 20
	maximumBundleDiagnostic = 64 << 10
	maximumRetainedBundles  = 10
)

type failureBundleKey struct{}

// FailureBundle records a bounded transcript of a foreground image build.
// Nothing is persisted for successful builds. Environment and stdin are never
// recorded; known build-variable values are redacted from tool output and argv.
type FailureBundle struct {
	mu        sync.Mutex
	directory string
	operation string
	phase     string
	started   time.Time
	output    *Buffer
	secrets   []string
	recordErr error
}

// BeginFailureBundle starts recording before preflight, without doing disk I/O.
// Finish must be called after the operation and all its subprocesses complete.
func BeginFailureBundle(ctx context.Context, directory, operation string, secrets []string) (context.Context, *FailureBundle) {
	bundle := &FailureBundle{directory: directory, operation: operation, phase: "preflight", started: time.Now().UTC(), output: NewBuffer(maximumBundleOutput)}
	bundle.addSecrets(secrets)
	return context.WithValue(ctx, failureBundleKey{}, bundle), bundle
}

// FailureBundleFromContext returns the operation recorder, if one is active.
func FailureBundleFromContext(ctx context.Context) *FailureBundle {
	bundle, _ := ctx.Value(failureBundleKey{}).(*FailureBundle)
	return bundle
}

// SetFailurePhase identifies the work currently in progress for failures that
// occur outside a subprocess, including preflight and publication.
func SetFailurePhase(ctx context.Context, phase string) {
	if bundle := FailureBundleFromContext(ctx); bundle != nil {
		bundle.mu.Lock()
		bundle.phase = phase
		bundle.mu.Unlock()
	}
}

func (b *FailureBundle) addSecrets(values []string) {
	known := make(map[string]bool, len(b.secrets)+len(values))
	for _, value := range b.secrets {
		known[value] = true
	}
	for _, value := range values {
		if value == "" {
			continue
		}
		// Packer machine-readable output escapes values before they reach our
		// raw subprocess capture. Also cover quoted values from recipe inspection.
		packerEscapes := strings.NewReplacer(",", "%!(PACKER_COMMA)", "\n", `\n`, "\r", `\r`)
		encoded := packerEscapes.Replace(value)
		quoted := strconv.Quote(value)
		quoted = quoted[1 : len(quoted)-1]
		for _, variant := range []string{value, encoded, quoted, packerEscapes.Replace(quoted)} {
			if !known[variant] {
				known[variant] = true
				b.secrets = append(b.secrets, variant)
			}
		}
	}
	// Match the complete value first if one build argument contains another.
	sort.Slice(b.secrets, func(i, j int) bool { return len(b.secrets[i]) > len(b.secrets[j]) })
}

// AddEnvironment receives the effective environment, including values inherited
// from the client. Only Packer variable values become redaction patterns; the
// environment itself is never recorded.
func (b *FailureBundle) AddEnvironment(environment []string) {
	var values []string
	for _, entry := range environment {
		if name, value, ok := strings.Cut(entry, "="); ok && strings.HasPrefix(name, "PKR_VAR_") {
			values = append(values, value)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.addSecrets(values)
}

func (b *FailureBundle) redact(value string) string {
	pairs := make([]string, 0, len(b.secrets)*2)
	for _, secret := range b.secrets {
		pairs = append(pairs, secret, "[redacted]")
	}
	return strings.NewReplacer(pairs...).Replace(value)
}

// Record adds one completed invocation to the bounded failure transcript.
func (b *FailureBundle) Record(spec Command, started, finished time.Time, state *os.ProcessState, output Output, commandErr error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	values := make([]string, 0, len(spec.Environment))
	for _, entry := range spec.Environment {
		if name, value, ok := strings.Cut(entry, "="); ok && strings.HasPrefix(name, "PKR_VAR_") {
			values = append(values, value)
		}
	}
	b.addSecrets(values)
	spec.Arguments = append([]string(nil), spec.Arguments...)
	for index, argument := range spec.Arguments {
		spec.Arguments[index] = b.redact(argument)
	}
	spec.Executable, spec.Directory = b.redact(spec.Executable), b.redact(spec.Directory)
	output = b.redactOutput(output)
	if commandErr != nil {
		commandErr = errors.New(b.redact(commandErr.Error()))
	}
	// A bounded intermediary also bounds metadata and redaction expansion.
	record := NewBuffer(maximumBundleOutput)
	if _, err := fmt.Fprintf(record, "\nphase: %s\n", b.phase); err != nil {
		b.recordErr = errors.Join(b.recordErr, err)
		return
	}
	if err := writeEnvelope(record, spec, started, finished, state, output, commandErr); err != nil {
		b.recordErr = errors.Join(b.recordErr, err)
		return
	}
	snapshot := record.Snapshot()
	// Keep the omission marker between the retained prefix and suffix, so a
	// missing middle cannot accidentally turn into plausible command output.
	text := string(snapshot.Data[:snapshot.PrefixBytes])
	if snapshot.Truncated {
		text += fmt.Sprintf("\n[omitted %d transcript bytes]\n", snapshot.Total-int64(len(snapshot.Data)))
		text += string(snapshot.Data[snapshot.PrefixBytes:])
	}
	if _, err := io.WriteString(b.output, text); err != nil {
		b.recordErr = errors.Join(b.recordErr, err)
	}
}

func (b *FailureBundle) redactOutput(output Output) Output {
	prefix, suffix := output.Data[:output.PrefixBytes], output.Data[output.PrefixBytes:]
	if output.Truncated && len(b.secrets) != 0 {
		// Omit enough bytes at each truncation boundary that even a partially
		// retained variable value cannot escape exact-value redaction.
		guard := len(b.secrets[0]) - 1
		prefix = prefix[:max(0, len(prefix)-guard)]
		suffix = suffix[min(guard, len(suffix)):]
	}
	redacted := NewBuffer(maximumBundleOutput)
	if _, err := io.WriteString(redacted, b.redact(string(prefix))); err != nil {
		b.recordErr = errors.Join(b.recordErr, err)
	}
	if output.Truncated {
		if _, err := fmt.Fprintf(redacted, "\n[omitted %d subprocess output bytes]\n", output.Total-int64(len(prefix)+len(suffix))); err != nil {
			b.recordErr = errors.Join(b.recordErr, err)
		}
		if _, err := io.WriteString(redacted, b.redact(string(suffix))); err != nil {
			b.recordErr = errors.Join(b.recordErr, err)
		}
	}
	return redacted.Snapshot()
}

// Finish preserves the primary diagnostic and adds a path only after its
// owner-only file and containing directory have been synced. It deliberately
// does not use the request context: disconnect cancellation must preserve the
// evidence already collected. Recording performs only bounded local file I/O.
func (b *FailureBundle) Finish(cause error) error {
	if cause == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	result := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image build failed", Cause: cause}
	if primary := diagnostic.Primary(cause); primary != nil {
		copy := *primary
		copy.Fields = append([]diagnostic.Field(nil), primary.Fields...)
		// Keep any causes attached outside the primary structured diagnostic.
		copy.Related = append(append([]error(nil), primary.Related...), cause)
		result = &copy
	}
	hasPhase := false
	for _, field := range result.Fields {
		hasPhase = hasPhase || field.Label == "phase"
	}
	if !hasPhase {
		result.Fields = append(result.Fields, diagnostic.Field{Label: "phase", Value: b.phase})
	}
	path, err := b.persist(cause)
	if err != nil {
		result.Fields = append(result.Fields, diagnostic.Field{Label: "failure bundle error", Value: "could not preserve the build failure: " + debugProblem(err)})
		return diagnostic.WithRelated(result, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image build failure bundle could not be saved", Cause: err})
	}
	result.Fields = append(result.Fields, diagnostic.Field{Label: "failure bundle", Value: path})
	return result
}

// Each daemon has one writer per process. Serialize pruning and creation so
// concurrent failures cannot exceed the retention limit or delete a new file.
var bundlePersistence sync.Mutex

func (b *FailureBundle) persist(cause error) (path string, returnErr error) {
	if b.recordErr != nil {
		return "", b.recordErr
	}
	bundlePersistence.Lock()
	defer bundlePersistence.Unlock()
	directory, _, err := secureDirectory(b.directory, os.Geteuid())
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := root.Close(); err != nil {
			path = ""
			returnErr = errors.Join(returnErr, err)
		}
	}()
	directoryFile, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := directoryFile.Close(); err != nil {
			path = ""
			returnErr = errors.Join(returnErr, err)
		}
	}()
	entries, err := directoryFile.ReadDir(-1)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "image-build-") && strings.HasSuffix(entry.Name(), ".log") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for len(names) >= maximumRetainedBundles {
		if err := root.Remove(names[0]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		names = names[1:]
	}
	suffix := make([]byte, 12)
	if _, err := io.ReadFull(rand.Reader, suffix); err != nil {
		return "", err
	}
	name := "image-build-" + time.Now().UTC().Format("20060102T150405.000000000Z") + "-" + hex.EncodeToString(suffix) + ".log"
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	complete, closed := false, false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, file.Close())
		}
		if !complete {
			if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				returnErr = errors.Join(returnErr, err)
			}
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		return "", err
	}
	detail := NewBuffer(maximumBundleDiagnostic)
	if _, err := fmt.Fprintf(detail, "operation: %s\nphase: %s\nstarted: %s\nfinished: %s\nerror:\n%s\n", b.operation, b.phase, b.started.Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano), b.redact(cause.Error())); err != nil {
		return "", err
	}
	diagnosticOutput := detail.Snapshot()
	if _, err := file.Write(diagnosticOutput.Data[:diagnosticOutput.PrefixBytes]); err != nil {
		return "", err
	}
	if diagnosticOutput.Truncated {
		if _, err := fmt.Fprintf(file, "\n[omitted %d diagnostic bytes]\n", diagnosticOutput.Total-int64(len(diagnosticOutput.Data))); err != nil {
			return "", err
		}
		if _, err := file.Write(diagnosticOutput.Data[diagnosticOutput.PrefixBytes:]); err != nil {
			return "", err
		}
	}
	output := b.output.Snapshot()
	if _, err := writeOutputHeader(file, "utf-8", output); err != nil {
		return "", err
	}
	if _, err := file.Write(output.Data[:output.PrefixBytes]); err != nil {
		return "", err
	}
	if output.Truncated {
		if _, err := fmt.Fprintf(file, "\n[omitted %d transcript bytes]\n", output.Total-int64(len(output.Data))); err != nil {
			return "", err
		}
		if _, err := file.Write(output.Data[output.PrefixBytes:]); err != nil {
			return "", err
		}
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	closed = true
	if err := directoryFile.Sync(); err != nil {
		return "", err
	}
	complete = true
	return filepath.Join(directory, name), nil
}
