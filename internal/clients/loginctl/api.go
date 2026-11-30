// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package loginctl

import "context"

type Client interface {
	LingerEnabled(context.Context, string) (bool, error)
}
