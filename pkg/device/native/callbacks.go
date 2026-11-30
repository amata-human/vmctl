// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

// callbackFamily is immutable after publication. Separate physical functions
// have separate guards; a VF borrows its PF's guard for shared model state.
// This protects model callbacks only. The frontend must still drain callbacks
// before deleting a handle and synchronize its own DMA/interrupt state.
func (i *deviceInstance) callbackFamily() *deviceInstance {
	if i.family != nil {
		return i.family
	}
	return i
}
