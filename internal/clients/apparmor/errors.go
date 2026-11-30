// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package apparmor

import (
	"errors"

	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
)

var (
	ErrExecutableNotFound    = errors.New("AppArmor executable not found")
	ErrInvalidInstallation   = errors.New("AppArmor installation is invalid")
	ErrContextCanceled       = errors.New("AppArmor operation context canceled")
	ErrResourceExhausted     = internalerrors.ErrResourceExhausted
	ErrLocalResource         = internalerrors.ErrLocalResource
	ErrRetry                 = internalerrors.ErrRetry
	ErrPermissionDenied      = internalerrors.ErrPermissionDenied
	ErrOperationNotSupported = internalerrors.ErrOperationNotSupported
	ErrInformational         = internalerrors.ErrInformational
	ErrFailure               = internalerrors.ErrFailure
)
