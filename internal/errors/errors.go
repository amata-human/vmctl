// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package errors

import (
	stderrors "errors"
	"syscall"
)

var (
	// ErrResourceExhausted should be used when an operation fails because a
	// host process, memory, file-descriptor, storage, or quota resource is
	// exhausted.
	ErrResourceExhausted = stderrors.New("host resources exhausted")

	// ErrFailure should be used for an internal VM failure that the user cannot
	// remediate except by providing debug information to the developers.
	ErrFailure = stderrors.New("internal failure")

	// ErrPermissionDenied should be used when the OS or an external tool rejects
	// an operation because the caller lacks the required authority.
	ErrPermissionDenied = stderrors.New("permission denied")

	// ErrOperationNotSupported should be used when the host OS, kernel, or
	// external tool does not support the requested operation.
	ErrOperationNotSupported = stderrors.New("operation not supported")

	// ErrNetworkUnavailable should be used when an external network service
	// cannot be reached because connectivity, DNS, or proxy access failed.
	ErrNetworkUnavailable = stderrors.New("network unavailable")

	// ErrExternalToolFailure should be used when an external CLI fails and the
	// client cannot safely assign a more specific classification. Callers should
	// preserve the tool's original error instead of presenting this as a VM bug.
	ErrExternalToolFailure = stderrors.New("external tool failure")

	// ErrInformational should be used when the requested effect completed but a
	// reporting or logging side effect failed, so the caller may warn and proceed.
	ErrInformational = stderrors.New("informational failure")

	// ErrLocalResource should be used when a local filesystem or I/O resource
	// fails and the caller should not automatically retry the operation.
	ErrLocalResource = stderrors.New("local resource failure")

	// ErrRetry should be used when an operation was transiently interrupted and
	// the caller should ask the user to retry without retrying automatically.
	ErrRetry = stderrors.New("retry requested")
)

// CLIInvocationClassification identifies the shared sentinel and traits for a
// non-interactive CLI failure.
type CLIInvocationClassification struct {
	Sentinel error
	Traits   []error
}

// ClassifyCLIInvocation maps operating-system failures whose meaning is the
// same for every non-interactive CLI client. The client still owns the error
// boundary and must wrap the returned sentinel with its operation and cause.
func ClassifyCLIInvocation(err error) CLIInvocationClassification {
	switch {
	case stderrors.Is(err, syscall.EAGAIN), stderrors.Is(err, syscall.ENOMEM),
		stderrors.Is(err, syscall.EMFILE), stderrors.Is(err, syscall.ENFILE):
		return CLIInvocationClassification{Sentinel: ErrResourceExhausted}
	case stderrors.Is(err, syscall.EIO), stderrors.Is(err, syscall.ESTALE):
		return CLIInvocationClassification{Sentinel: ErrLocalResource}
	case stderrors.Is(err, syscall.ETXTBSY):
		return CLIInvocationClassification{Sentinel: ErrLocalResource, Traits: []error{ErrRetry}}
	default:
		return CLIInvocationClassification{}
	}
}
