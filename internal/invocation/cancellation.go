// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package invocation

import "errors"

// ErrClientDisconnected distinguishes cancellation of client-owned work from
// a daemon shutdown or phase timeout, which may leave durable recovery intent.
var ErrClientDisconnected = errors.New("client disconnected")

// ErrOperationPreempted identifies a graceful wait superseded by a force
// operation for the same machine. The successor still acquires the usual claim.
var ErrOperationPreempted = errors.New("machine operation superseded by a force request")
