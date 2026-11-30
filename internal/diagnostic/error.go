// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package diagnostic

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Code is a stable, machine-comparable classification for an error. It is not
// rendered in the default human-readable message.
type Code string

const (
	CodeInvalidInput Code = "invalid_input"
	CodeNotFound     Code = "not_found"
	CodeConflict     Code = "conflict"
	CodePermission   Code = "permission_denied"
	CodeUnavailable  Code = "unavailable"
	CodeTimeout      Code = "timeout"
	CodeCorrupt      Code = "corrupt"
	CodeInternal     Code = "internal"
)

// Field is one line of structured context in a human-readable error.
type Field struct {
	Label string
	Value string
	Lines []string
}

// Error carries a user-facing message while retaining its underlying cause.
// Without an actionable hint, Error renders the cause as system-error context;
// callers can suppress that rendering for sensitive causes while preserving
// errors.Is and errors.As behavior.
type Error struct {
	Code    Code
	Summary string
	Fields  []Field
	Hint    string
	Cause   error
	// CauseSensitive suppresses default system-error rendering when the wrapped
	// cause may contain secrets or resolved credentials. The cause remains
	// available to errors.Is and errors.As.
	CauseSensitive bool
	Related        []error
}

type relatedError struct {
	primary error
	related []error
}

func (e *relatedError) Error() string { return e.primary.Error() }

func (e *relatedError) Unwrap() []error {
	causes := make([]error, 0, 1+len(e.related))
	causes = append(causes, e.primary)
	return append(causes, e.related...)
}

type debugArtifact interface {
	DebugLogPath() string
	DebugLogProblem() string
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	var message strings.Builder
	writeString(&message, e.Summary)
	for _, field := range e.Fields {
		writeField(&message, field)
	}
	if artifact := findDebugArtifact(e.Cause, e.Related); artifact != nil {
		if path := artifact.DebugLogPath(); path != "" {
			writeField(&message, Field{Label: "debug log", Value: path})
		} else if problem := artifact.DebugLogProblem(); problem != "" {
			writeField(&message, Field{Label: "debug log failure", Value: problem})
		}
	}
	if e.Hint != "" {
		writeString(&message, "\n  hint: ")
		writeString(&message, e.Hint)
	} else if e.Cause != nil && !e.CauseSensitive {
		writeSystemError(&message, e.Cause)
	}
	return message.String()
}

func writeSystemError(message *strings.Builder, cause error) {
	detail := strings.TrimSpace(cause.Error())
	if detail == "" {
		return
	}
	lines := strings.Split(detail, "\n")
	if len(lines) == 1 {
		writeField(message, Field{Label: "system error", Value: lines[0]})
		return
	}
	writeField(message, Field{Label: "system error", Lines: lines})
}

func writeField(message *strings.Builder, field Field) {
	if field.Label == "" || (field.Value == "" && len(field.Lines) == 0) {
		return
	}
	writeString(message, "\n  ")
	writeString(message, field.Label)
	writeString(message, ":")
	if field.Value != "" {
		writeString(message, " ")
		writeString(message, field.Value)
	}
	for _, line := range field.Lines {
		if line == "" {
			continue
		}
		writeString(message, "\n    ")
		writeString(message, line)
	}
}

func writeString(message *strings.Builder, value string) {
	if _, err := message.WriteString(value); err != nil {
		log.Printf("diagnostic rendering failed: %v", err)
	}
}

func findDebugArtifact(cause error, related []error) debugArtifact {
	var artifact debugArtifact
	if errors.As(cause, &artifact) {
		return artifact
	}
	for _, err := range related {
		if errors.As(err, &artifact) {
			return artifact
		}
	}
	return nil
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *Error) Is(target error) bool {
	for _, related := range e.Related {
		if errors.Is(related, target) {
			return true
		}
	}
	return false
}

func (e *Error) As(target any) bool {
	value := reflect.ValueOf(target)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return false
	}
	for _, related := range e.Related {
		if errors.As(related, target) {
			return true
		}
	}
	return false
}

func IsCode(err error, code Code) bool {
	if err == nil {
		return false
	}
	if structured, ok := err.(*Error); ok && structured.Code == code {
		return true
	}
	if structured, ok := err.(*Error); ok {
		if IsCode(structured.Cause, code) {
			return true
		}
		for _, related := range structured.Related {
			if IsCode(related, code) {
				return true
			}
		}
		return false
	}
	if wrapped, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range wrapped.Unwrap() {
			if IsCode(cause, code) {
				return true
			}
		}
		return false
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return IsCode(wrapped.Unwrap(), code)
	}
	return false
}

// Primary returns the first structured diagnostic on the primary error path.
// For multi-cause errors the first cause is the primary failure; later causes
// are cleanup or rollback failures and must not replace the user-facing error.
func Primary(err error) *Error {
	for err != nil {
		if structured, ok := err.(*Error); ok {
			return structured
		}
		if wrapped, ok := err.(interface{ Unwrap() []error }); ok {
			causes := wrapped.Unwrap()
			if len(causes) == 0 {
				return nil
			}
			err = causes[0]
			continue
		}
		if wrapped, ok := err.(interface{ Unwrap() error }); ok {
			err = wrapped.Unwrap()
			continue
		}
		return nil
	}
	return nil
}

// IsPrimary reports whether target matches the primary error path. Unlike
// errors.Is, it does not allow a cleanup or rollback cause in a multi-cause
// error to change classification of the operation that actually failed.
func IsPrimary(err, target error) bool {
	for err != nil {
		value := reflect.ValueOf(err)
		if value.IsValid() && value.Type().Comparable() && err == target {
			return true
		}
		// Error.Is deliberately exposes Related failures to errors.Is. They are
		// not part of the primary path, so follow Cause directly here instead of
		// invoking that matcher.
		if structured, ok := err.(*Error); ok {
			err = structured.Cause
			continue
		}
		if wrapped, ok := err.(interface{ Unwrap() []error }); ok {
			causes := wrapped.Unwrap()
			if len(causes) == 0 {
				return false
			}
			err = causes[0]
			continue
		}
		if matcher, ok := err.(interface{ Is(error) bool }); ok && matcher.Is(target) {
			return true
		}
		if wrapped, ok := err.(interface{ Unwrap() error }); ok {
			err = wrapped.Unwrap()
			continue
		}
		return false
	}
	return false
}

// WithRelated preserves a primary error while attaching cleanup or rollback
// failures for errors.Is/errors.As traversal. Structured diagnostics retain
// their user-facing message and classification.
func WithRelated(primary error, related ...error) error {
	if primary == nil {
		return nil
	}
	filtered := make([]error, 0, len(related))
	for _, err := range related {
		if err != nil {
			filtered = append(filtered, err)
		}
	}
	if len(filtered) == 0 {
		return primary
	}
	if structured, ok := primary.(*Error); ok {
		copy := *structured
		copy.Related = append(append([]error(nil), structured.Related...), filtered...)
		return &copy
	}
	return &relatedError{primary: primary, related: filtered}
}

// WithTimeoutSetting names the configuration setting behind a phase deadline.
// When the phase's own deadline expired, as opposed to its parent's, it
// annotates the primary timeout diagnostic of err with the configured value and
// a hint to raise the setting. Diagnostics that already carry a hint and every
// other error are returned unchanged. The rest of err's chain, such as related
// cleanup failures and surrounding context, stays rendered and reachable by
// errors.Is and errors.As. Leading fields are rendered before the diagnostic's own fields.
func WithTimeoutSetting(parent, phase context.Context, err error, setting string, timeout time.Duration, leading ...Field) error {
	if err == nil || parent.Err() != nil || !errors.Is(context.Cause(phase), context.DeadlineExceeded) {
		return err
	}
	primary := Primary(err)
	if primary == nil || primary.Code != CodeTimeout || primary.Hint != "" {
		return err
	}
	annotated := *primary
	annotated.Fields = append(slices.Clone(leading), primary.Fields...)
	if !slices.ContainsFunc(annotated.Fields, func(field Field) bool { return field.Label == "configured timeout" }) {
		annotated.Fields = append(annotated.Fields, Field{Label: "configured timeout", Value: timeout.String()})
	}
	annotated.Fields = append(annotated.Fields, Field{Label: "timeout setting", Value: "timeouts." + setting})
	annotated.Hint = fmt.Sprintf("increase timeouts.%s in .vm.cfg and retry", setting)
	if primary == err {
		return &annotated
	}
	return &annotatedError{original: err, primary: primary, annotated: &annotated}
}

// annotatedError presents an error chain with its primary diagnostic replaced
// by an annotated copy while keeping every other cause of the chain.
type annotatedError struct {
	original  error
	primary   *Error
	annotated *Error
}

func (e *annotatedError) Error() string {
	original, primary := e.original.Error(), e.primary.Error()
	if !strings.Contains(original, primary) {
		return e.annotated.Error()
	}
	return strings.Replace(original, primary, e.annotated.Error(), 1)
}

// Unwrap lists the annotated diagnostic first so Primary and IsPrimary see it.
func (e *annotatedError) Unwrap() []error { return []error{e.annotated, e.original} }
