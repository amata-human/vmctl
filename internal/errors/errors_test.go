// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package errors

import (
	stderrors "errors"
	"fmt"
	"syscall"
	"testing"
)

func TestSentinelsRemainMatchableWhenJoinedWithCause(t *testing.T) {
	for _, sentinel := range []error{ErrResourceExhausted, ErrFailure, ErrPermissionDenied, ErrOperationNotSupported, ErrNetworkUnavailable, ErrExternalToolFailure, ErrInformational, ErrLocalResource, ErrRetry} {
		err := stderrors.Join(sentinel, stderrors.New("system cause"))
		if !stderrors.Is(err, sentinel) {
			t.Fatalf("error = %v, want %v", err, sentinel)
		}
	}
}

func TestClassifyCLIInvocation(t *testing.T) {
	tests := []struct {
		name     string
		cause    error
		sentinel error
		retry    bool
	}{
		{name: "process limit", cause: syscall.EAGAIN, sentinel: ErrResourceExhausted},
		{name: "memory", cause: syscall.ENOMEM, sentinel: ErrResourceExhausted},
		{name: "process file descriptors", cause: syscall.EMFILE, sentinel: ErrResourceExhausted},
		{name: "system file descriptors", cause: syscall.ENFILE, sentinel: ErrResourceExhausted},
		{name: "input output", cause: syscall.EIO, sentinel: ErrLocalResource},
		{name: "stale handle", cause: syscall.ESTALE, sentinel: ErrLocalResource},
		{name: "executable busy", cause: syscall.ETXTBSY, sentinel: ErrLocalResource, retry: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			wrapped := fmt.Errorf("invoke tool: %w", test.cause)
			got := ClassifyCLIInvocation(wrapped)
			if got.Sentinel != test.sentinel || contains(got.Traits, ErrRetry) != test.retry {
				t.Fatalf("ClassifyCLIInvocation() = %#v, want sentinel %v, retry %v", got, test.sentinel, test.retry)
			}
		})
	}
	if got := ClassifyCLIInvocation(syscall.EINVAL); got.Sentinel != nil || len(got.Traits) != 0 {
		t.Fatalf("ClassifyCLIInvocation(EINVAL) = %#v, want empty classification", got)
	}
}

func contains(values []error, target error) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
