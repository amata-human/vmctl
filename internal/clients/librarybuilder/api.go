// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package librarybuilder adapts the repository's library planning tool to
// short-lived external build commands.
package librarybuilder

import "context"

type Client interface {
	Run(context.Context, string, string, ...string) error
	ResolveArtifact(context.Context, string) (Artifact, error)
}

type Artifact struct {
	Digest string
	Found  bool
}
