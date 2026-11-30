// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package apt

import (
	"errors"

	internalerrors "github.com/NVIDIA/vmctl/internal/errors"
)

var (
	ErrContextCanceled = errors.New("apt operation context canceled")

	// ErrPackageStateRecoveryRequired is used when apt reports that dpkg state
	// must be repaired before package operations can continue.
	ErrPackageStateRecoveryRequired = errors.New("apt package state recovery required")

	// ErrRepositoryConfiguration is used when apt sources or signing-key
	// configuration is invalid and must be repaired by the user.
	ErrRepositoryConfiguration = errors.New("apt repository configuration is invalid")

	// ErrDependencyResolution is used when apt reports unmet or broken package
	// dependencies that must be repaired before installation can continue.
	ErrDependencyResolution = errors.New("apt dependency resolution failed")

	ErrOperationNotSupported = internalerrors.ErrOperationNotSupported
	ErrNetworkUnavailable    = internalerrors.ErrNetworkUnavailable
	ErrExternalToolFailure   = internalerrors.ErrExternalToolFailure
	ErrResourceExhausted     = internalerrors.ErrResourceExhausted
	ErrLocalResource         = internalerrors.ErrLocalResource
	ErrRetry                 = internalerrors.ErrRetry
	ErrPermissionDenied      = internalerrors.ErrPermissionDenied
	ErrInformational         = internalerrors.ErrInformational
	ErrFailure               = internalerrors.ErrFailure
)
