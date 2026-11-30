// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"time"

	"github.com/NVIDIA/vmctl/internal/logging"
)

// Stage events contain identifiers and timings only, never captured state or
// credentials. Nested stages are intentionally reported separately: their
// durations must not be added to the enclosing stage's duration.
func captureStage(ctx context.Context, machine, phase string) func(error) {
	started := time.Now()
	logging.Info(ctx, "checkpoint stage", "machine", machine, "phase", phase, "event", "start")
	return func(err error) {
		logging.Info(ctx, "checkpoint stage", "machine", machine, "phase", phase, "event", "finish", "duration_seconds", time.Since(started).Seconds(), "success", err == nil)
	}
}

func measureCapture(ctx context.Context, machine, phase string, fn func() error) (resultErr error) {
	finish := captureStage(ctx, machine, phase)
	defer func() { finish(resultErr) }()
	return fn()
}
