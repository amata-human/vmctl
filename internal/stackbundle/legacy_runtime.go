// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package stackbundle

import "context"

type legacyRuntimeKey struct{}

// WithLegacyRuntimeOverride explicitly accepts a potentially mislabeled legacy
// device-less checkpoint. Checkpoints containing a BuildID remain strict.
func WithLegacyRuntimeOverride(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyRuntimeKey{}, true)
}
func legacyRuntimeOverride(ctx context.Context) bool {
	enabled, _ := ctx.Value(legacyRuntimeKey{}).(bool)
	return enabled
}
