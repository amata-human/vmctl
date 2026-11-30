// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package logging provides the process-wide structured logger used by vm and
// request-scoped loggers for concurrent daemon goroutines.
package logging

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

type Level string

type loggerContextKey struct{}

const (
	LevelDebug Level = "debug"
	LevelInfo  Level = "info"
	LevelWarn  Level = "warn"
	LevelError Level = "error"
)

func ParseLevel(value string) (Level, error) {
	level := Level(strings.ToLower(strings.TrimSpace(value)))
	if !level.Valid() {
		return "", fmt.Errorf("unsupported log level %q", value)
	}
	return level, nil
}

func (l Level) Valid() bool {
	switch l {
	case LevelDebug, LevelInfo, LevelWarn, LevelError:
		return true
	default:
		return false
	}
}

func New(output io.Writer, level Level) (*slog.Logger, error) {
	if output == nil {
		return nil, fmt.Errorf("log output is unavailable")
	}
	configured, err := slogLevel(level)
	if err != nil {
		return nil, err
	}
	return slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: configured})).With("process_pid", os.Getpid()), nil
}

func Configure(output io.Writer, level Level) error {
	logger, err := New(output, level)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)
	return nil
}

func WithLogger(ctx context.Context, logger *slog.Logger) context.Context {
	if logger == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerContextKey{}, logger)
}

func Debug(ctx context.Context, message string, arguments ...any) {
	fromContext(ctx).DebugContext(ctx, message, arguments...)
}

func Info(ctx context.Context, message string, arguments ...any) {
	fromContext(ctx).InfoContext(ctx, message, arguments...)
}

func Warn(ctx context.Context, message string, arguments ...any) {
	fromContext(ctx).WarnContext(ctx, message, arguments...)
}

func Error(ctx context.Context, message string, arguments ...any) {
	fromContext(ctx).ErrorContext(ctx, message, arguments...)
}

func fromContext(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if logger, ok := ctx.Value(loggerContextKey{}).(*slog.Logger); ok && logger != nil {
			return logger
		}
	}
	return slog.Default()
}

func ProcessIdentity(prefix string, pid int, startTime uint64, hostBootID string) []any {
	if prefix != "" && !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}
	return []any{
		prefix + "pid", pid,
		prefix + "process_start_time", startTime,
		prefix + "host_boot_id", hostBootID,
	}
}

func slogLevel(level Level) (slog.Level, error) {
	switch level {
	case LevelDebug:
		return slog.LevelDebug, nil
	case LevelInfo:
		return slog.LevelInfo, nil
	case LevelWarn:
		return slog.LevelWarn, nil
	case LevelError:
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("unsupported log level %q", level)
	}
}
