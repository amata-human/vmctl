// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package action

import (
	"context"
	"errors"
)

type Controller interface {
	Before(context.Context, string) error
	After(context.Context, string, Outcome) error
}

type Outcome struct {
	Failed bool
}

type controllerContextKey struct{}

func WithController(ctx context.Context, controller Controller) context.Context {
	return context.WithValue(ctx, controllerContextKey{}, controller)
}

func Do(ctx context.Context, description string, effect func() error) error {
	if err := validateDescription(description); err != nil {
		return err
	}
	controller := controllerFromContext(ctx)
	if controller == nil {
		return effect()
	}
	if err := controller.Before(ctx, description); err != nil {
		return err
	}
	effectErr := effect()
	return errors.Join(effectErr, controller.After(ctx, description, Outcome{Failed: effectErr != nil}))
}

func DoValue[T any](ctx context.Context, description string, effect func() (T, error)) (T, error) {
	if err := validateDescription(description); err != nil {
		var zero T
		return zero, err
	}
	controller := controllerFromContext(ctx)
	if controller == nil {
		return effect()
	}
	if err := controller.Before(ctx, description); err != nil {
		var zero T
		return zero, err
	}
	value, effectErr := effect()
	return value, errors.Join(effectErr, controller.After(ctx, description, Outcome{Failed: effectErr != nil}))
}

func controllerFromContext(ctx context.Context) Controller {
	controller, _ := ctx.Value(controllerContextKey{}).(Controller)
	return controller
}
