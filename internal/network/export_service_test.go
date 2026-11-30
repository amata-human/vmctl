// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type recordingExportRuntime struct {
	publishes  int
	hides      int
	observes   int
	publishErr error
	hideErr    error
	observeErr error
	observed   domain.ExportRuntimeState
	cancel     context.CancelFunc
}

func (r *recordingExportRuntime) Publish(context.Context, domain.Network, domain.NetworkExport) error {
	r.publishes++
	if r.cancel != nil {
		r.cancel()
	}
	return r.publishErr
}

func (r *recordingExportRuntime) Hide(context.Context, domain.Network, domain.NetworkExport) error {
	r.hides++
	return r.hideErr
}

func (r *recordingExportRuntime) Observe(context.Context, domain.Network, domain.NetworkExport) (domain.ExportRuntimeState, error) {
	r.observes++
	return r.observed, r.observeErr
}

type failingExportStore struct {
	*state.Store
	removeErr error
}

func (s *failingExportStore) RemoveNetworkExport(ctx context.Context, id string) error {
	if s.removeErr != nil {
		return s.removeErr
	}
	return s.Store.RemoveNetworkExport(ctx, id)
}

func exportTestNetwork(t *testing.T, store *state.Store) domain.Network {
	t.Helper()
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	return network
}

func TestExportRollsBackAfterRequestCancellation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := exportTestNetwork(t, store)
	runtimeErr := errors.New("publish failed")
	ctx, cancel := context.WithCancel(t.Context())
	service := NewExportService(store, &recordingExportRuntime{publishErr: runtimeErr, cancel: cancel})
	service.NewID = func() (string, error) { return "export-id", nil }
	if _, err := service.Export(ctx, network); !errors.Is(err, runtimeErr) {
		t.Fatalf("Export() error = %v, want runtime failure", err)
	}
	exports, err := store.ListNetworkExports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(exports) != 0 {
		t.Fatalf("exports after canceled operation = %#v, want rollback", exports)
	}
}

func TestExportRetainsRuntimeAndCompensationFailures(t *testing.T) {
	base := state.MustNew(t.TempDir())
	network := exportTestNetwork(t, base)
	applyErr := errors.New("publish failed")
	rollbackErr := errors.New("remove intent failed")
	store := &failingExportStore{Store: base, removeErr: rollbackErr}
	runtime := &recordingExportRuntime{publishErr: applyErr}
	service := NewExportService(store, runtime)
	service.NewID = func() (string, error) { return "export-id", nil }
	_, err := service.Export(t.Context(), network)
	if !errors.Is(err, applyErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("Export error = %v, want primary and rollback causes", err)
	}
	if !strings.Contains(err.Error(), "saved state could not be restored") {
		t.Fatalf("Export error = %q", err)
	}
	saved, lookupErr := base.NetworkExport(t.Context(), network.ID)
	if lookupErr != nil || saved.OperationState != domain.ExportApplying {
		t.Fatalf("saved export = %#v, %v", saved, lookupErr)
	}
}

func TestExportClassifiesPostCommitObservationFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	network := exportTestNetwork(t, store)
	observeErr := errors.New("inspection failed")
	runtime := &recordingExportRuntime{observeErr: observeErr}
	service := NewExportService(store, runtime)
	service.NewID = func() (string, error) { return "export-id", nil }
	result, err := service.Export(t.Context(), network)
	if !errors.Is(err, observeErr) || result.Export.ID != "export-id" {
		t.Fatalf("result = %#v, error = %v", result, err)
	}
	saved, lookupErr := store.NetworkExport(t.Context(), network.ID)
	if lookupErr != nil || saved.DesiredState != domain.ExportVisible || saved.OperationState != domain.ExportReady {
		t.Fatalf("saved export = %#v, %v", saved, lookupErr)
	}
	if runtime.publishes != 1 || runtime.observes != 1 {
		t.Fatalf("runtime calls = publish %d observe %d", runtime.publishes, runtime.observes)
	}
}
