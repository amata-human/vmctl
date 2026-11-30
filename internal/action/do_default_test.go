// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !recoverytest

package action

import (
	"errors"
	"testing"
)

func TestDefaultDoPreservesEffectBehavior(t *testing.T) {
	want := errors.New("effect failed")
	calls := 0
	err := Do(t.Context(), "run test effect", func() error {
		calls++
		return want
	})
	if calls != 1 || !errors.Is(err, want) {
		t.Fatalf("Do() = %v after %d calls, want original error after one call", err, calls)
	}
}

func TestDefaultDoValuePreservesResult(t *testing.T) {
	value, err := DoValue(t.Context(), "produce test value", func() (string, error) {
		return "result", nil
	})
	if err != nil || value != "result" {
		t.Fatalf("DoValue() = %q, %v", value, err)
	}
}

func TestDefaultDoRequiresDescription(t *testing.T) {
	calls := 0
	err := Do(t.Context(), " ", func() error {
		calls++
		return nil
	})
	if !errors.Is(err, ErrDescriptionRequired) || calls != 0 {
		t.Fatalf("Do() = %v after %d calls, want description error before effect", err, calls)
	}
}
