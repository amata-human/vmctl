// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type Manager interface {
	Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error)
	Release(context.Context, domain.NetworkAttachment) error
	Destroy(context.Context, domain.Network) error
}

// NICManager exposes the per-attachment primitive used by live machine
// attachment without expanding the whole-machine lifecycle interface.
type NICManager interface {
	PrepareNIC(context.Context, domain.Machine, domain.MachineNIC) (domain.NICAttachment, error)
	ReleaseNIC(context.Context, domain.NICAttachment) error
}

type NICRuntimeObservation struct {
	NamespaceAlive bool
	NamespaceOwned bool
	TapPresent     bool
}

type NICObserver interface {
	ObserveNIC(context.Context, domain.RuntimeNIC) (NICRuntimeObservation, error)
}

type ExportManager interface {
	Publish(context.Context, domain.Network, domain.NetworkExport) error
	Hide(context.Context, domain.Network, domain.NetworkExport) error
	Observe(context.Context, domain.Network, domain.NetworkExport) (domain.ExportRuntimeState, error)
}

type LinkManager interface {
	Observe(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) (domain.NetworkLinkRuntimeState, error)
	Ensure(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) error
	Remove(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) error
}

type LinkPreflighter interface {
	Preflight(context.Context, domain.Network, domain.NetworkExport, domain.NetworkLink) error
}

type HostPrivilegeError struct {
	Network    string
	Operation  string
	Capability string
	Err        error
}

func (e *HostPrivilegeError) Error() string {
	return fmt.Sprintf("network %q failed to %s: %v", e.Network, e.Operation, e.Err)
}

func (e *HostPrivilegeError) Unwrap() error { return e.Err }

func (e *HostPrivilegeError) RequiredCapability() string {
	if e.Capability == "" {
		return "CAP_NET_ADMIN"
	}
	return e.Capability
}
