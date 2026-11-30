// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestSystemPrunePreservesScopeAndCompletedResults(t *testing.T) {
	for _, all := range []bool{false, true} {
		var calls []string
		cause := errors.New("second bundle could not be removed")
		service := NewSystemService(SystemServiceConfig{

			PruneImages: func(_ context.Context, receivedAll bool) ([]domain.Image, error) {
				calls = append(calls, "images")
				if receivedAll != all {
					t.Fatalf("all = %t, want %t", receivedAll, all)
				}
				return []domain.Image{{ID: "removed-image"}}, nil
			},
			PruneFailureBundles: func(context.Context) ([]string, error) {
				calls = append(calls, "bundles")
				return []string{"removed.log"}, cause
			},
		})
		response, err := service.Prune(t.Context(), PruneSystemRequest{All: all})
		if !errors.Is(err, cause) || len(response.Images) != 1 || len(response.FailureBundles) != 1 {
			t.Fatalf("response/error = %#v, %v", response, err)
		}
		if !reflect.DeepEqual(calls, []string{"images", "bundles"}) {
			t.Fatalf("calls = %v", calls)
		}
	}
}

func TestSystemPruneStopsBeforeLaterDeletionsOnFailure(t *testing.T) {
	for _, phase := range []string{"images", "cancellation"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cause := errors.New("cleanup failed")
			if phase == "cancellation" {
				cause = context.Canceled
			}
			service := NewSystemService(SystemServiceConfig{

				PruneImages: func(context.Context, bool) ([]domain.Image, error) {
					if phase == "cancellation" {
						cancel()
						return nil, nil
					}
					return nil, cause
				},
				PruneFailureBundles: func(context.Context) ([]string, error) {
					t.Fatal("failure bundles deleted after earlier failure")
					return nil, nil
				},
			})
			if _, err := service.Prune(ctx, PruneSystemRequest{All: true}); !errors.Is(err, cause) {
				t.Fatalf("error = %v, want %v", err, cause)
			}
		})
	}
}
