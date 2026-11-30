// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !recoverytest

package action

import "context"

func Do(_ context.Context, description string, effect func() error) error {
	if err := validateDescription(description); err != nil {
		return err
	}
	return effect()
}

func DoValue[T any](_ context.Context, description string, effect func() (T, error)) (T, error) {
	if err := validateDescription(description); err != nil {
		var zero T
		return zero, err
	}
	return effect()
}
