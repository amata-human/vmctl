// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import "errors"

// Provider error sentinels classify failures at the probe provider boundary.
// Callers use these classifications for control flow while the original cause
// remains available through errors.Is and errors.As.
var (
	ErrInvalidConfiguration  = errors.New("probe configuration is invalid")
	ErrDependencyUnavailable = errors.New("probe dependency is unavailable")
	ErrTransportUnavailable  = errors.New("probe transport is unavailable")
	ErrProtocolViolation     = errors.New("probe protocol violation")
	ErrCleanupFailed         = errors.New("probe cleanup failed")
)

var providerFailureSentinels = [...]error{
	ErrInvalidConfiguration,
	ErrDependencyUnavailable,
	ErrTransportUnavailable,
	ErrProtocolViolation,
	ErrCleanupFailed,
}

// providerFailure keeps the semantic classification out of the rendered
// system error while retaining both the sentinel and the underlying cause.
type providerFailure struct {
	kind  error
	cause error
}

func (e *providerFailure) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.kind.Error()
}

func (e *providerFailure) Is(target error) bool { return errors.Is(e.kind, target) }

func (e *providerFailure) Unwrap() error { return e.cause }

func classifyProviderFailure(kind, cause error) error {
	for _, sentinel := range providerFailureSentinels {
		if errors.Is(cause, sentinel) {
			return cause
		}
	}
	return &providerFailure{kind: kind, cause: cause}
}

func isTerminalProviderFailure(err error) bool {
	return isPrimaryProviderFailure(err, ErrInvalidConfiguration) ||
		isPrimaryProviderFailure(err, ErrDependencyUnavailable) ||
		isPrimaryProviderFailure(err, ErrProtocolViolation)
}

func isRetryableProviderFailure(err error) bool {
	return isPrimaryProviderFailure(err, ErrTransportUnavailable) ||
		isPrimaryProviderFailure(err, ErrCleanupFailed)
}
