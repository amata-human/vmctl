// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func pendingStackResource(stack, id string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack teardown still has pending resources",
		Fields: []diagnostic.Field{{Label: "stack", Value: stack}, {Label: "resource ID", Value: id}},
		Hint:   "retry 'vm stack down' to finish cleanup"}
}

// Keep the actual runtime locator atomically with catalog removal. Even if the
// process exits before namespace cleanup, the stack still owns that work.
func recordStackNetworkCleanup(ctx context.Context, r sqlRunner, network domain.Network) error {
	plan, err := loadStackTeardown(ctx, r, network.Stack)
	if errors.Is(err, identifier.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !slices.Contains(plan.Networks, network.ID) {
		return stackDeleting(network.Stack)
	}
	for i, pending := range plan.NetworkCleanups {
		if pending.ID == network.ID {
			plan.NetworkCleanups[i] = network
			return saveStackTeardown(ctx, r, plan)
		}
	}
	plan.NetworkCleanups = append(plan.NetworkCleanups, network)
	return saveStackTeardown(ctx, r, plan)
}

// A failed network deletion may restore its exact catalog snapshot. This is
// recovery of an existing child, so it must remain possible behind the fence.
func rejectStackNetworkCreation(ctx context.Context, r sqlRunner, network domain.Network) error {
	plan, err := loadStackTeardown(ctx, r, network.Stack)
	if errors.Is(err, identifier.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, pending := range plan.NetworkCleanups {
		if !pending.CreatedAt.Equal(network.CreatedAt) {
			continue
		}
		pending.CreatedAt = network.CreatedAt
		if pending == network {
			return nil
		}
	}
	return stackDeleting(network.Stack)
}

// CompleteStackNetworkRemoval acknowledges runtime cleanup separately from
// catalog removal. Until both complete, FinishStackTeardown must refuse.
func (s *Store) CompleteStackNetworkRemoval(ctx context.Context, stack, id string) error {
	return s.write(ctx, "finish stack network cleanup", func(r *sql.Conn) error {
		plan, err := loadStackTeardown(ctx, r, stack)
		if err != nil {
			return err
		}
		var count int
		if err := r.QueryRowContext(ctx, "SELECT count(*) FROM networks WHERE id = ?", id).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return pendingStackResource(stack, id)
		}
		plan.NetworkCleanups = slices.DeleteFunc(plan.NetworkCleanups, func(n domain.Network) bool { return n.ID == id })
		return saveStackTeardown(ctx, r, plan)
	})
}
