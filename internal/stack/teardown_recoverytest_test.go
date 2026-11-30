// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package stack

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
)

func TestDeviceStackTeardownRecoversAfterEveryAction(t *testing.T) {
	for _, withNetwork := range []bool{false, true} {
		for _, cancel := range []bool{false, true} {
			name := "error"
			if cancel {
				name = "cancellation"
			}
			if withNetwork {
				name = "network-" + name
			}
			t.Run(name, func(t *testing.T) {
				composeNetwork := func(f *deviceTeardownFixture) {
					if !withNetwork {
						return
					}
					marker := filepath.Join(f.store.Dir(), "test-namespace")
					f.stacks.Runtime = &interruptedNetworkRuntime{recordingRuntime: recordingRuntime{store: f.store}, cleanup: func(ctx context.Context) error {
						return action.Do(ctx, "remove test namespace", func() error { return os.RemoveAll(marker) })
					}}
				}
				wantPlan := []string{"set stack device lifecycle authority", "record stack teardown intent", "record virtual device deletion intent", "remove virtual device artifacts", "remove deleted virtual device state"}
				if withNetwork {
					wantPlan = append(wantPlan, "remove network state", "remove test namespace", "finish stack network cleanup")
				}
				wantPlan = append(wantPlan, "finish stack teardown")
				recoverymatrix.Exercise(t, recoverymatrix.Scenario[*deviceTeardownFixture]{
					CancelAtActions: cancel,
					New: func(t *testing.T) *deviceTeardownFixture {
						f := newDeviceTeardownFixture(t)
						if err := f.store.SetStackDeviceLifecycle(t.Context(), "lab", true); err != nil {
							t.Fatal(err)
						}
						if withNetwork {
							if err := f.store.AddNetwork(t.Context(), domain.Network{ID: "network", Name: "network", Stack: "lab"}); err != nil {
								t.Fatal(err)
							}
							if err := os.WriteFile(filepath.Join(f.store.Dir(), "test-namespace"), []byte("alive"), 0600); err != nil {
								t.Fatal(err)
							}
						}
						composeNetwork(f)
						return f
					},
					AttemptTimeout: 5 * time.Second,
					Run: func(ctx context.Context, f *deviceTeardownFixture) error {
						_, err := f.stacks.DownRegistered(ctx, "lab", DownOptions{})
						return err
					},
					BeforeRecover: func(t *testing.T, f *deviceTeardownFixture) {
						if _, err := os.Stat(f.artifacts(f.device)); err == nil {
							if _, err := f.devices.Resolve(t.Context(), f.device.ID); err != nil {
								t.Fatalf("artifact lost its owner: %v", err)
							}
							if _, err := f.store.StackRegistration(t.Context(), "lab"); err != nil {
								t.Fatalf("artifact lost its stack: %v", err)
							}
						} else if !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
						if withNetwork {
							if _, err := os.Stat(filepath.Join(f.store.Dir(), "test-namespace")); err == nil {
								if _, err := f.store.StackRegistration(t.Context(), "lab"); err != nil {
									t.Fatalf("live namespace lost its stack: %v", err)
								}
							} else if !errors.Is(err, os.ErrNotExist) {
								t.Fatal(err)
							}
						}
						f.reopen(t)
						composeNetwork(f)
					},
					Recover: func(ctx context.Context, f *deviceTeardownFixture) error {
						if err := f.stacks.Reconcile(ctx); err != nil {
							return err
						}
						// Failure before the first intent commit leaves no authorized
						// background work; an explicit retry can still finish teardown.
						_, err := f.store.StackRegistration(ctx, "lab")
						if errors.Is(err, identifier.ErrNotFound) {
							return nil
						}
						if err != nil {
							return err
						}
						_, err = f.stacks.DownRegistered(ctx, "lab", DownOptions{})
						return err
					},
					Verify: func(t *testing.T, f *deviceTeardownFixture) {
						if withNetwork {
							if _, err := os.Stat(filepath.Join(f.store.Dir(), "test-namespace")); !errors.Is(err, os.ErrNotExist) {
								t.Fatalf("namespace remains: %v", err)
							}
						}
						if _, err := f.store.StackRegistration(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
							t.Fatalf("stack remains: %v", err)
						}
						if _, err := f.store.StackTeardown(t.Context(), "lab"); !errors.Is(err, identifier.ErrNotFound) {
							t.Fatalf("intent remains: %v", err)
						}
						if _, err := f.devices.Resolve(t.Context(), f.device.ID); !errors.Is(err, identifier.ErrNotFound) {
							t.Fatalf("device remains: %v", err)
						}
						if _, err := os.Stat(f.artifacts(f.device)); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("artifact remains: %v", err)
						}
					},
					WantPlan: wantPlan,
				})
			})
		}
	}
}
