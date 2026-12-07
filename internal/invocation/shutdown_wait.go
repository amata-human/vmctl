// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package invocation

import (
	"context"
	"errors"
)

var ErrShutdownWaitInterrupted = errors.New("machine force request changed during graceful shutdown")

type shutdownWaitKey struct{}

// WithShutdownWait supplies a separate observation context. QMP commands and
// post-exit cleanup continue to use the operation's original context.
func WithShutdownWait(ctx, wait context.Context) context.Context {
	return context.WithValue(ctx, shutdownWaitKey{}, wait)
}

func ShutdownWait(ctx context.Context) context.Context {
	if wait, ok := ctx.Value(shutdownWaitKey{}).(context.Context); ok {
		return wait
	}
	return ctx
}
