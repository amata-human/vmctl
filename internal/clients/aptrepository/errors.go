// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package aptrepository

import (
	"errors"

	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
)

var (
	ErrInvalidConfiguration = errors.New("apt repository configuration is invalid")
	ErrInvalidSigningKey    = errors.New("apt repository signing key is invalid")
	ErrContextCanceled      = errors.New("apt repository operation context canceled")
	ErrNetworkUnavailable   = internalerrors.ErrNetworkUnavailable
	ErrPermissionDenied     = internalerrors.ErrPermissionDenied
	ErrResourceExhausted    = internalerrors.ErrResourceExhausted
	ErrLocalResource        = internalerrors.ErrLocalResource
	ErrFailure              = internalerrors.ErrFailure
)
