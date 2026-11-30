// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

var ErrExportChanged = errors.New("network export changed during operation")

type ExportStore interface {
	NetworkExport(context.Context, string) (domain.NetworkExport, error)
	AddNetworkExport(context.Context, domain.NetworkExport) error
	UpdateNetworkExport(context.Context, domain.NetworkExport) error
	RemoveNetworkExport(context.Context, string) error
}

type ExportService struct {
	Store   ExportStore
	Runtime ExportManager
	NewID   func() (string, error)
	Now     func() time.Time
}

func NewExportService(store ExportStore, runtime ExportManager) ExportService {
	return ExportService{Store: store, Runtime: runtime, NewID: identifier.New, Now: time.Now}
}

type exportOperation string

const (
	exportNetwork   exportOperation = "export"
	unexportNetwork exportOperation = "unexport"
)

type exportChange struct {
	operation exportOperation
	network   domain.Network
	export    domain.NetworkExport
	previous  domain.NetworkExport
	create    bool
}

type ExportResult struct {
	Network  domain.Network
	Export   domain.NetworkExport
	Observed domain.ExportRuntimeState
}

func (s ExportService) Export(ctx context.Context, network domain.Network) (ExportResult, error) {
	change, err := s.prepareExport(ctx, network)
	if err != nil {
		return ExportResult{}, err
	}
	return s.execute(ctx, change)
}

func (s ExportService) Unexport(ctx context.Context, network domain.Network) (ExportResult, error) {
	change, err := s.prepareUnexport(ctx, network)
	if err != nil {
		return ExportResult{}, err
	}
	return s.execute(ctx, change)
}

func (s ExportService) prepareExport(ctx context.Context, network domain.Network) (exportChange, error) {
	if err := s.validate(network); err != nil {
		return exportChange{}, err
	}
	export, err := s.Store.NetworkExport(ctx, network.ID)
	create := false
	if errors.Is(err, identifier.ErrNotFound) {
		newID := s.NewID
		if newID == nil {
			newID = identifier.New
		}
		id, idErr := newID()
		if idErr != nil {
			return exportChange{}, idErr
		}
		export = NewExport(network, id, s.now())
		create = true
	} else if err != nil {
		return exportChange{}, err
	}
	return exportChange{
		operation: exportNetwork, network: network, export: export,
		previous: export, create: create,
	}, nil
}

func (s ExportService) prepareUnexport(ctx context.Context, network domain.Network) (exportChange, error) {
	if err := s.validate(network); err != nil {
		return exportChange{}, err
	}
	export, err := s.Store.NetworkExport(ctx, network.ID)
	if errors.Is(err, identifier.ErrNotFound) {
		return exportChange{}, &diagnostic.Error{
			Code: diagnostic.CodeNotFound, Summary: "network has not been exported",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}},
			Hint:   fmt.Sprintf("run 'vm network export %s' to export it", network.Name), Cause: err,
		}
	}
	if err != nil {
		return exportChange{}, err
	}
	return exportChange{
		operation: unexportNetwork, network: network, export: export, previous: export,
	}, nil
}

func (s ExportService) execute(ctx context.Context, change exportChange) (ExportResult, error) {
	current, err := s.Store.NetworkExport(ctx, change.network.ID)
	if change.create {
		if err == nil || !errors.Is(err, identifier.ErrNotFound) {
			if err != nil {
				return ExportResult{}, err
			}
			return ExportResult{}, exportChanged(change.network, "network export identity changed")
		}
	} else {
		if err != nil {
			return ExportResult{}, err
		}
		if current != change.previous {
			return ExportResult{}, exportChanged(change.network, "saved network export changed")
		}
	}

	export := change.export
	export.OperationState = domain.ExportApplying
	export.UpdatedAt = s.now()
	if change.create {
		if err := s.Store.AddNetworkExport(ctx, export); err != nil {
			return ExportResult{}, err
		}
	} else if err := s.Store.UpdateNetworkExport(ctx, export); err != nil {
		return ExportResult{}, err
	}

	var runtimeErr error
	switch change.operation {
	case exportNetwork:
		runtimeErr = s.Runtime.Publish(ctx, change.network, export)
	case unexportNetwork:
		runtimeErr = s.Runtime.Hide(ctx, change.network, export)
	}
	if runtimeErr != nil {
		if rollbackErr := s.restore(context.WithoutCancel(ctx), change); rollbackErr != nil {
			return ExportResult{}, exportCompensationError(change, runtimeErr, rollbackErr)
		}
		return ExportResult{}, runtimeErr
	}

	if change.operation == exportNetwork {
		export.DesiredState = domain.ExportVisible
	} else {
		export.DesiredState = domain.ExportHidden
	}
	export.OperationState = domain.ExportReady
	export.UpdatedAt = s.now()
	if err := s.Store.UpdateNetworkExport(ctx, export); err != nil {
		return ExportResult{}, exportStateDisagreement(change, err)
	}
	result := ExportResult{Network: change.network, Export: export}
	if change.operation == unexportNetwork {
		return result, nil
	}
	observed, err := s.Runtime.Observe(ctx, change.network, export)
	if err != nil {
		return result, &diagnostic.Error{
			Code:    diagnostic.CodeUnavailable,
			Summary: "network was exported but its runtime could not be inspected",
			Fields:  []diagnostic.Field{{Label: "network", Value: change.network.Name}, {Label: "saved state", Value: "exported"}},
			Hint:    fmt.Sprintf("run 'vm network inspect %s' to inspect it", change.network.Name), Cause: err,
		}
	}
	result.Observed = observed
	return result, nil
}

func (s ExportService) validate(network domain.Network) error {
	if s.Store == nil {
		return invalidExportOperation("network export store is unavailable")
	}
	if s.Runtime == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network exports are not supported by this VM backend"}
	}
	if network.ID == "" || network.Name == "" {
		return invalidExportOperation("network identity is incomplete")
	}
	return nil
}

func (s ExportService) restore(ctx context.Context, change exportChange) error {
	if change.create {
		return s.Store.RemoveNetworkExport(ctx, change.export.ID)
	}
	previous := change.previous
	previous.OperationState = domain.ExportReady
	previous.UpdatedAt = s.now()
	return s.Store.UpdateNetworkExport(ctx, previous)
}

func (s ExportService) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now().UTC()
}

func invalidExportOperation(reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "network export operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: reason}},
	}
}

func exportChanged(network domain.Network, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network export changed during the operation",
		Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "change", Value: reason}},
		Hint:   "inspect the network and retry the operation", Cause: ErrExportChanged,
	}
}

func exportCompensationError(change exportChange, cause, rollback error) error {
	return &diagnostic.Error{
		Code:    diagnostic.CodeInternal,
		Summary: "network export operation failed and its saved state could not be restored",
		Fields:  []diagnostic.Field{{Label: "network", Value: change.network.Name}, {Label: "operation", Value: string(change.operation)}},
		Hint:    fmt.Sprintf("run 'vm network inspect %s' before retrying", change.network.Name),
		Cause:   cause, Related: []error{rollback},
	}
}

func exportStateDisagreement(change exportChange, cause error) error {
	observed, saved := "exported", "hidden"
	if change.operation == unexportNetwork {
		observed, saved = "hidden", "exported"
	}
	return &diagnostic.Error{
		Code:    diagnostic.CodeInternal,
		Summary: "network export changed but its saved state could not be updated",
		Fields:  []diagnostic.Field{{Label: "network", Value: change.network.Name}, {Label: "observed runtime state", Value: observed}, {Label: "saved state", Value: saved}},
		Hint:    fmt.Sprintf("run 'vm network inspect %s' before retrying", change.network.Name), Cause: cause,
	}
}
