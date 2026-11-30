// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package schema contains the authored stack schemas distributed with vmctl.
package schema

import "embed"

// Sources includes the tracked YAML modules, so ordinary Go builds do not
// require generated JSON or a Python build step.
//
//go:embed source/*.yaml
var Sources embed.FS
