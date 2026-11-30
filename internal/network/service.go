// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

var (
	ErrNetworkChanged           = errors.New("network changed during operation")
	ErrRuntimeStateDisagreement = errors.New("network runtime and saved state disagree")
)

type LifecycleStore interface {
	ResolveNetwork(context.Context, string) (domain.Network, error)
	AddNetwork(context.Context, domain.Network) error
	RemoveNetworkIf(context.Context, string, func(domain.Network) error) (domain.Network, error)
}

type RuntimeDestroyer interface {
	Destroy(context.Context, domain.Network) error
}

type NetworkService struct {
	Store   LifecycleStore
	Runtime RuntimeDestroyer
	NewID   func() (string, error)
	Now     func() time.Time
}

func NewNetworkService(store LifecycleStore, runtime RuntimeDestroyer) NetworkService {
	return NetworkService{Store: store, Runtime: runtime, NewID: identifier.New, Now: time.Now}
}

type CreationRequest struct {
	ID        string
	Name      string
	Bridge    string
	MTU       int
	Options   domain.NetworkOptions
	Stack     string
	CreatedAt time.Time
}

func (s NetworkService) Create(ctx context.Context, request CreationRequest) (domain.Network, error) {
	if s.Store == nil {
		return domain.Network{}, invalidNetworkOperation("network store is unavailable")
	}
	if request.MTU < 576 || request.MTU > 65535 {
		return domain.Network{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "network MTU is invalid",
			Fields: []diagnostic.Field{{Label: "received MTU", Value: strconv.Itoa(request.MTU)}, {Label: "expected range", Value: "576–65535"}},
		}
	}
	if request.Name == "" {
		return domain.Network{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "network name is required",
			Fields: []diagnostic.Field{{Label: "expected value", Value: "a non-empty network name"}},
		}
	}
	id := request.ID
	if id == "" {
		newID := s.NewID
		if newID == nil {
			newID = identifier.New
		}
		var err error
		id, err = newID()
		if err != nil {
			return domain.Network{}, err
		}
	}
	bridge := request.Bridge
	if bridge == "" {
		bridge = BridgeNameForID(id)
	}
	createdAt := request.CreatedAt
	if createdAt.IsZero() {
		now := s.Now
		if now == nil {
			now = time.Now
		}
		createdAt = now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}
	network := domain.Network{
		ID: id, Name: request.Name, Bridge: bridge, MTU: request.MTU,
		Options: request.Options,
		Stack:   request.Stack, CreatedAt: createdAt,
	}
	if err := s.Store.AddNetwork(ctx, network); err != nil {
		return domain.Network{}, err
	}
	return network, nil
}

type DestructionRequest struct {
	Target            string
	AllowStackManaged bool
}

func (s NetworkService) Destroy(ctx context.Context, request DestructionRequest) (domain.Network, error) {
	if s.Store == nil {
		return domain.Network{}, invalidNetworkOperation("network store is unavailable")
	}
	network, err := s.Store.ResolveNetwork(ctx, request.Target)
	if err != nil {
		return domain.Network{}, err
	}
	if network.Stack != "" && !request.AllowStackManaged {
		return domain.Network{}, managedNetworkError(network)
	}
	removed, err := s.Store.RemoveNetworkIf(ctx, network.ID, func(current domain.Network) error {
		if !reflect.DeepEqual(current, network) {
			return networkChanged(network, "saved network identity, ownership, or runtime locator changed")
		}
		return nil
	})
	if err != nil {
		_, observeErr := s.Store.ResolveNetwork(ctx, network.ID)
		if removed.ID != network.ID || !errors.Is(observeErr, identifier.ErrNotFound) {
			if observeErr != nil && !errors.Is(observeErr, identifier.ErrNotFound) {
				err = diagnostic.WithRelated(err, observeErr)
			}
			return domain.Network{}, err
		}
		if !reflect.DeepEqual(removed, network) {
			return domain.Network{}, networkChanged(network, "catalog removal returned a different network")
		}
	}
	if s.Runtime == nil {
		return removed, nil
	}
	if err := s.Runtime.Destroy(ctx, removed); err != nil {
		if rollbackErr := s.Store.AddNetwork(context.WithoutCancel(ctx), removed); rollbackErr != nil {
			return domain.Network{}, &diagnostic.Error{
				Code: diagnostic.CodeInternal, Summary: "network runtime cleanup failed and its saved state could not be restored",
				Fields: []diagnostic.Field{{Label: "network", Value: removed.Name}, {Label: "possible saved state", Value: "deleted"}, {Label: "possible runtime state", Value: "present"}},
				Hint:   "inspect the state database and network namespace before retrying", Cause: err,
				Related: []error{rollbackErr, ErrRuntimeStateDisagreement},
			}
		}
		cleanup := &RuntimeCleanupError{Network: removed, Cause: err}
		fields := []diagnostic.Field{{Label: "network", Value: removed.Name}, {Label: "recovery", Value: "the network record was restored"}}
		var privilege *HostPrivilegeError
		if errors.As(err, &privilege) {
			fields = append(fields, diagnostic.Field{Label: "required capability", Value: privilege.RequiredCapability()})
			return domain.Network{}, &diagnostic.Error{
				Code: diagnostic.CodePermission, Summary: "host privileges are required to delete the network",
				Fields: fields, Hint: "retry network destruction with host-network privileges", Cause: cleanup,
			}
		}
		return domain.Network{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network runtime cleanup failed",
			Fields: fields, Hint: "inspect the network runtime before retrying", Cause: cleanup,
		}
	}
	return removed, nil
}

type RuntimeCleanupError struct {
	Network domain.Network
	Cause   error
}

func (e *RuntimeCleanupError) Error() string { return e.Cause.Error() }
func (e *RuntimeCleanupError) Unwrap() error { return e.Cause }

func invalidNetworkOperation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "network operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func networkChanged(network domain.Network, change string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network changed during the operation",
		Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "change", Value: change}},
		Hint:   "inspect the network and retry the operation", Cause: ErrNetworkChanged,
	}
}

func managedNetworkError(network domain.Network) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network is managed by a stack",
		Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "stack", Value: network.Stack}},
		Hint:   fmt.Sprintf("use 'vm stack rm %q' to destroy the owning stack", network.Stack),
	}
}
