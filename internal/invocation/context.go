// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package invocation carries process-like request state without mutating the
// daemon's process-wide working directory or environment.
package invocation

import (
	"context"
	"strings"
)

type contextKey struct{}

type values struct {
	directory   string
	environment []string
}

// WithProcessState records the client working directory and environment for
// one in-process daemon command.
func WithProcessState(ctx context.Context, directory string, environment []string) context.Context {
	return context.WithValue(ctx, contextKey{}, values{directory: directory, environment: append([]string(nil), environment...)})
}

// Directory returns the request-scoped working directory when one is set.
func Directory(ctx context.Context) (string, bool) {
	state, ok := ctx.Value(contextKey{}).(values)
	return state.directory, ok && state.directory != ""
}

// Environ returns a private copy of the request-scoped environment.
func Environ(ctx context.Context) ([]string, bool) {
	state, ok := ctx.Value(contextKey{}).(values)
	if !ok {
		return nil, false
	}
	return append([]string(nil), state.environment...), true
}

// LookupEnv resolves one value from the request-scoped environment. The last
// occurrence wins, matching the environment presented to a child process.
func LookupEnv(ctx context.Context, name string) (string, bool) {
	state, ok := ctx.Value(contextKey{}).(values)
	if !ok {
		return "", false
	}
	prefix := name + "="
	for index := len(state.environment) - 1; index >= 0; index-- {
		if strings.HasPrefix(state.environment[index], prefix) {
			return strings.TrimPrefix(state.environment[index], prefix), true
		}
	}
	return "", false
}
