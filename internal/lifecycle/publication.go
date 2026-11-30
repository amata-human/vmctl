// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

var (
	ErrPublicationChanged  = errors.New("machine changed during port publication")
	ErrPublicationExists   = errors.New("host port is already published")
	ErrPublicationNotFound = errors.New("host port is not published")
)

type publicationChange struct {
	operation     operation
	snapshot      publicationSnapshot
	publication   domain.PortPublication
	updateRuntime bool
}

type PublicationResult struct {
	Machine     domain.Machine
	Publication domain.PortPublication
}

type publicationSnapshot struct {
	MachineID    string
	MachineName  string
	State        domain.MachineState
	AllowEgress  bool
	Runtime      *domain.Runtime
	Publications []domain.PortPublication
}

type PublicationStore interface {
	Resolve(context.Context, string) (domain.Machine, error)
	List(context.Context) ([]domain.Machine, error)
	Update(context.Context, string, func(*domain.Machine) error) (domain.Machine, error)
}

type publicationService struct {
	Store   PublicationStore
	Runtime backend.PortPublisher
}

func (s publicationService) preparePublish(ctx context.Context, target string, publication domain.PortPublication) (publicationChange, error) {
	if s.Store == nil {
		return publicationChange{}, invalidPublicationOperation("machine store is unavailable")
	}
	machine, err := s.Store.Resolve(ctx, target)
	if err != nil {
		return publicationChange{}, err
	}
	if machine.State != domain.MachineRunning {
		return publicationChange{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "port cannot be published for a stopped machine",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "current state", Value: string(machine.State)}, {Label: "required state", Value: "running"}},
			Hint:   fmt.Sprintf("start the machine with 'vm start %s' and retry", machine.Name),
		}
	}
	if !machine.AllowEgress {
		return publicationChange{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "port publishing requires an egress NIC",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "add '--allow-egress' when creating or running the machine",
		}
	}
	for _, existing := range machine.Publications {
		if existing.Endpoint().ConflictsWith(publication.Endpoint()) {
			return publicationChange{}, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "host port is already published",
				Fields: []diagnostic.Field{{Label: "host endpoint", Value: existing.Endpoint().HostPort()}, {Label: "existing machine", Value: machine.Name}, {Label: "existing guest port", Value: strconv.Itoa(existing.GuestPort)}},
				Hint:   "choose another host port or remove the existing publication", Cause: ErrPublicationExists,
			}
		}
	}
	if s.Runtime == nil {
		return publicationChange{}, publicationUnsupported()
	}
	return publicationChange{
		operation: operationPublish, snapshot: snapshotPublicationMachine(machine), publication: publication, updateRuntime: true,
	}, nil
}

func (s publicationService) prepareUnpublish(ctx context.Context, listener domain.PublicationEndpoint) (publicationChange, error) {
	if s.Store == nil {
		return publicationChange{}, invalidPublicationOperation("machine store is unavailable")
	}
	machines, err := s.Store.List(ctx)
	if err != nil {
		return publicationChange{}, err
	}
	for _, machine := range machines {
		for _, publication := range machine.Publications {
			if publication.Endpoint() == listener {
				return s.prepareUnpublishForMachine(machine, publication)
			}
		}
	}
	return publicationChange{}, publicationNotFound(listener)
}

func (s publicationService) prepareUnpublishForMachine(machine domain.Machine, publication domain.PortPublication) (publicationChange, error) {
	updateRuntime := machine.State == domain.MachineRunning || machine.State == domain.MachineFrozen
	if updateRuntime {
		if s.Runtime == nil {
			return publicationChange{}, publicationUnsupported()
		}
	}
	return publicationChange{
		operation: operationUnpublish, snapshot: snapshotPublicationMachine(machine), publication: publication, updateRuntime: updateRuntime,
	}, nil
}

func (s publicationService) execute(ctx context.Context, change publicationChange) (PublicationResult, error) {
	if err := s.validateChange(change); err != nil {
		return PublicationResult{}, err
	}
	machine, err := s.Store.Resolve(ctx, change.snapshot.MachineID)
	if err != nil {
		return PublicationResult{}, err
	}
	if !publicationSnapshotEqual(machine, change.snapshot) {
		return PublicationResult{}, publicationChanged(change, "saved machine state or publications changed")
	}

	switch change.operation {
	case operationPublish:
		return s.executePublish(ctx, change, machine)
	case operationUnpublish:
		return s.executeUnpublish(ctx, change, machine)
	default:
		return PublicationResult{}, invalidPublicationOperation("port publication operation is unknown")
	}
}

func (s publicationService) executePublish(ctx context.Context, change publicationChange, machine domain.Machine) (PublicationResult, error) {
	runtime := s.Runtime
	if err := runtime.Publish(ctx, machine, change.publication); err != nil {
		if !s.runtimePublicationMatches(ctx, machine, change.publication, true) {
			return PublicationResult{}, err
		}
	}
	updated, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		current.Publications = append(current.Publications, change.publication)
		return nil
	})
	if err == nil {
		return PublicationResult{Machine: updated, Publication: change.publication}, nil
	}
	if observed, observeErr := s.Store.Resolve(ctx, machine.ID); observeErr == nil && publicationSaved(observed, change.publication) {
		return PublicationResult{Machine: observed, Publication: change.publication}, nil
	}
	rollbackErr := runtime.Unpublish(ctx, machine, change.publication)
	if rollbackErr == nil {
		return PublicationResult{}, &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "port publication could not be saved",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "host endpoint", Value: change.publication.Endpoint().HostPort()}, {Label: "recovery", Value: "the runtime change was rolled back"}},
			Hint:   "retry the operation", Cause: err,
		}
	}
	return PublicationResult{}, publicationStateDisagreement(machine, change.publication, "publish port", "port is not published", "port is published", err, rollbackErr)
}

func (s publicationService) executeUnpublish(ctx context.Context, change publicationChange, machine domain.Machine) (PublicationResult, error) {
	runtimeRemoved := false
	if change.updateRuntime {
		runtime := s.Runtime
		if err := runtime.Unpublish(ctx, machine, change.publication); err != nil {
			if !s.runtimePublicationMatches(ctx, machine, change.publication, false) {
				return PublicationResult{}, err
			}
		}
		runtimeRemoved = true
	}
	updated, err := s.Store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		kept := current.Publications[:0]
		for _, candidate := range current.Publications {
			if candidate.Endpoint() != change.publication.Endpoint() {
				kept = append(kept, candidate)
			}
		}
		current.Publications = kept
		return nil
	})
	if err != nil {
		if observed, observeErr := s.Store.Resolve(ctx, machine.ID); observeErr == nil && !publicationSaved(observed, change.publication) {
			return PublicationResult{Machine: observed, Publication: change.publication}, nil
		}
	}
	if err != nil && runtimeRemoved {
		return PublicationResult{}, publicationStateDisagreement(machine, change.publication, "remove port publication", "port is published", "port is not published", err)
	}
	if err != nil {
		return PublicationResult{}, err
	}
	return PublicationResult{Machine: updated, Publication: change.publication}, nil
}

func (s publicationService) runtimePublicationMatches(ctx context.Context, machine domain.Machine, publication domain.PortPublication, want bool) bool {
	observer, ok := s.Runtime.(backend.PortPublicationObserver)
	if !ok {
		return false
	}
	present, err := observer.PublicationPresent(ctx, machine, publication)
	return err == nil && present == want
}

func publicationSaved(machine domain.Machine, publication domain.PortPublication) bool {
	for _, candidate := range machine.Publications {
		if reflect.DeepEqual(candidate, publication) {
			return true
		}
	}
	return false
}

func (s publicationService) List(ctx context.Context, target string) ([]PublicationResult, error) {
	if s.Store == nil {
		return nil, invalidPublicationOperation("machine store is unavailable")
	}
	var machines []domain.Machine
	if target == "" {
		listed, err := s.Store.List(ctx)
		if err != nil {
			return nil, err
		}
		machines = listed
	} else {
		machine, err := s.Store.Resolve(ctx, target)
		if err != nil {
			return nil, err
		}
		machines = []domain.Machine{machine}
	}
	var result []PublicationResult
	for _, machine := range machines {
		for _, publication := range machine.Publications {
			result = append(result, PublicationResult{Machine: machine, Publication: publication})
		}
	}
	return result, nil
}

func (s publicationService) Clear(ctx context.Context, target string) (domain.Machine, error) {
	if s.Store == nil {
		return domain.Machine{}, invalidPublicationOperation("machine store is unavailable")
	}
	for {
		machine, err := s.Store.Resolve(ctx, target)
		if err != nil {
			return domain.Machine{}, err
		}
		if len(machine.Publications) == 0 {
			return machine, nil
		}
		change, err := s.prepareUnpublishForMachine(machine, machine.Publications[0])
		if err != nil {
			return domain.Machine{}, err
		}
		if _, err := s.execute(ctx, change); err != nil {
			return domain.Machine{}, err
		}
	}
}

func (s publicationService) validateChange(change publicationChange) error {
	if s.Store == nil {
		return invalidPublicationOperation("machine store is unavailable")
	}
	if change.snapshot.MachineID == "" || change.publication.Protocol == "" {
		return invalidPublicationOperation("resolved port publication inputs are incomplete")
	}
	switch change.operation {
	case operationPublish:
		if change.snapshot.State != domain.MachineRunning || !change.updateRuntime {
			return invalidPublicationOperation("publishing requires a running machine")
		}
		if s.Runtime == nil {
			return invalidPublicationOperation("port publication runtime is unavailable")
		}
	case operationUnpublish:
		if change.updateRuntime {
			if s.Runtime == nil {
				return invalidPublicationOperation("port publication runtime is unavailable")
			}
		}
	default:
		return invalidPublicationOperation("port publication operation is unknown")
	}
	return nil
}

func snapshotPublicationMachine(machine domain.Machine) publicationSnapshot {
	var runtime *domain.Runtime
	if machine.Runtime != nil {
		runtime = cloneRuntime(machine.Runtime)
	}
	return publicationSnapshot{
		MachineID: machine.ID, MachineName: machine.Name, State: machine.State,
		AllowEgress: machine.AllowEgress, Runtime: runtime,
		Publications: append([]domain.PortPublication(nil), machine.Publications...),
	}
}

func publicationSnapshotEqual(current domain.Machine, expected publicationSnapshot) bool {
	return current.ID == expected.MachineID && current.Name == expected.MachineName && current.State == expected.State &&
		current.AllowEgress == expected.AllowEgress && reflect.DeepEqual(current.Runtime, expected.Runtime) &&
		reflect.DeepEqual(current.Publications, expected.Publications)
}

func publicationUnsupported() error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "port publishing is not supported by this VM backend"}
}

func publicationNotFound(listener domain.PublicationEndpoint) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeNotFound, Summary: "host port is not published",
		Fields: []diagnostic.Field{{Label: "host endpoint", Value: listener.HostPort() + "/" + listener.Protocol}},
		Hint:   "run 'vm publish list' to see active publications", Cause: ErrPublicationNotFound,
	}
}

func invalidPublicationOperation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "port publication operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func publicationChanged(operation publicationChange, change string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine changed during port publication",
		Fields: []diagnostic.Field{{Label: "machine", Value: operation.snapshot.MachineName}, {Label: "operation", Value: string(operation.operation)}, {Label: "change", Value: change}},
		Hint:   "inspect the machine and retry the operation", Cause: ErrPublicationChanged,
	}
}

func publicationStateDisagreement(machine domain.Machine, publication domain.PortPublication, operation, saved, possible string, primary error, related ...error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine runtime and saved state may disagree",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "operation", Value: operation}, {Label: "host endpoint", Value: publication.Endpoint().HostPort()}, {Label: "saved state", Value: saved}, {Label: "possible runtime state", Value: possible}},
		Hint:   "inspect the machine before retrying", Cause: primary, Related: related,
	}
}
