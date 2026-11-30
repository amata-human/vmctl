// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"encoding/json"
)

// Checkpointer opts a native model into execution checkpoints. The author must
// explicitly select its serializable state, including guest-visible resource
// identities, queues and steering rules. Host handles and connections must be
// recreated. Transport sessions and in-flight network traffic need not survive.
//
// Callbacks are serialized with frontend callbacks. Freeze must stop and join
// state-mutating workers without waiting for another frontend callback. A failed
// freeze leaves the device gated; Resume is the explicit recovery operation.
// Deserialize runs on a frozen, newly constructed model and must validate its
// input before replacing live state. Resume restarts workers only after restore
// has loaded the whole stack. The pinned device package defines the JSON shape;
// cross-package checkpoint compatibility is not supported.
type Checkpointer interface {
	Freeze(context.Context) error
	Serialize() (json.RawMessage, error)
	Deserialize(json.RawMessage) error
	Resume(context.Context) error
}
