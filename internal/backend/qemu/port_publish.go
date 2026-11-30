// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"

	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func (b *Backend) Publish(ctx context.Context, machine domain.Machine, publication domain.PortPublication) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	err = b.tool().PublishPort(ctx, target, portForward(publication))
	return publicationDiagnostic("port publication failed", machine, publication, err)
}

func (b *Backend) Unpublish(ctx context.Context, machine domain.Machine, publication domain.PortPublication) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	err = b.tool().UnpublishPort(ctx, target, portForward(publication))
	return publicationDiagnostic("port publication could not be removed", machine, publication, err)
}

func portForwards(publications []domain.PortPublication) []toolqemu.PortForward {
	var forwards []toolqemu.PortForward
	for _, publication := range publications {
		forwards = append(forwards, portForward(publication))
	}
	return forwards
}

func portForward(publication domain.PortPublication) toolqemu.PortForward {
	return toolqemu.PortForward{ListenAddress: publication.ListenAddress, HostPort: publication.HostPort, GuestPort: publication.GuestPort, Protocol: publication.Protocol}
}

func publicationDiagnostic(summary string, machine domain.Machine, publication domain.PortPublication, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
		return processIdentityDiagnostic(machine, err)
	}
	var control *toolqemu.ControlError
	if errors.As(err, &control) {
		return qmpControlError(machine, control.Operation, control.Cause)
	}
	return publicationError(summary, machine, publication, err)
}

func publicationError(summary string, machine domain.Machine, publication domain.PortPublication, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{
		{Label: "machine", Value: machine.Name},
		{Label: "host endpoint", Value: publication.Endpoint().HostPort()},
		{Label: "guest endpoint", Value: fmt.Sprintf("%d/%s", publication.GuestPort, publication.Protocol)},
	}, Cause: cause}
}
