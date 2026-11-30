// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
)

type CreationStore interface {
	MachineStore
	Dir() string
	ValidateMachineRegistration(context.Context, domain.Machine) error
	RegisterMachine(context.Context, domain.Machine) (domain.Machine, error)
	Remove(context.Context, string) (domain.Machine, error)
}

type DiskPreparer interface {
	Clone(context.Context, domain.Image, string) (string, error)
}

type CreationRequest struct {
	Machine      domain.Machine
	Image        *domain.Image
	Start        bool
	StartOptions backend.StartOptions
}

type creationChange struct {
	prepareDisk        bool
	prepareConfigDrive bool
	start              bool
	startChange        transitionChange
}

type creationService struct {
	store     CreationStore
	disk      DiskPreparer
	lifecycle transitionService

	createConfigDrive func(context.Context, string, string, map[string]string) (string, error)
	removeStorage     func(string) error
}

func newCreationService(store CreationStore, disk DiskPreparer, runtime transitionService) creationService {
	runtime.Store = store
	return creationService{
		store: store, disk: disk, lifecycle: runtime,
		createConfigDrive: guestenv.CreateConfigDrive,
		removeStorage:     os.RemoveAll,
	}
}

func (s creationService) prepare(ctx context.Context, request CreationRequest) (creationChange, error) {
	if err := s.validateRequest(request); err != nil {
		return creationChange{}, err
	}
	if err := s.store.ValidateMachineRegistration(ctx, request.Machine); err != nil {
		return creationChange{}, err
	}
	change := creationChange{
		prepareDisk:        request.Image != nil,
		prepareConfigDrive: request.Image != nil && len(request.Machine.Env) != 0,
		start:              request.Start,
	}
	if request.Start {
		if err := s.lifecycle.verifyMachineImage(ctx, request.Machine); err != nil {
			return creationChange{}, err
		}
		startChange, err := s.lifecycle.startChange(request.Machine, request.StartOptions)
		if err != nil {
			return creationChange{}, err
		}
		change.startChange = startChange
	}
	return change, nil
}

func (s creationService) execute(ctx context.Context, change creationChange, request CreationRequest) (domain.Machine, error) {
	if err := s.validateRequest(request); err != nil {
		return domain.Machine{}, err
	}
	if err := validateCreationChange(change, request); err != nil {
		return domain.Machine{}, err
	}
	if err := s.store.ValidateMachineRegistration(ctx, request.Machine); err != nil {
		return domain.Machine{}, err
	}

	machine := request.Machine
	machineDir := ""
	if change.prepareDisk {
		machineDir = filepath.Join(s.store.Dir(), "machines", machine.ID)
		diskPath, err := s.disk.Clone(ctx, *request.Image, machineDir)
		if err != nil {
			return domain.Machine{}, s.withStorageCleanup(ctx, machine, machineDir, "prepare machine disk", err)
		}
		machine.DiskPath = diskPath
	}
	if change.prepareConfigDrive {
		configDrivePath, err := s.createConfigDrive(ctx, machineDir, machine.ID, machine.Env)
		if err != nil {
			return domain.Machine{}, s.withStorageCleanup(ctx, machine, machineDir, "prepare config drive", err)
		}
		machine.ConfigDrivePath = configDrivePath
	}
	registered, err := s.store.RegisterMachine(ctx, machine)
	if err != nil {
		if machineDir == "" {
			return domain.Machine{}, err
		}
		return domain.Machine{}, s.withStorageCleanup(ctx, machine, machineDir, "register machine", err)
	}
	machine = registered
	if !request.Start {
		return machine, nil
	}

	running, err := s.lifecycle.execute(ctx, change.startChange)
	if err == nil {
		return running, nil
	}
	observed, observeErr := s.store.Resolve(context.WithoutCancel(ctx), machine.ID)
	if observeErr != nil {
		return domain.Machine{}, diagnostic.WithRelated(err, observeErr)
	}
	if observed.BootIntent != nil {
		return domain.Machine{}, err
	}
	if errors.Is(err, ErrRuntimeStateDisagreement) {
		return domain.Machine{}, err
	}
	registrationRemoved, registrationErr := s.removeRegistration(context.WithoutCancel(ctx), machine)
	cleanupErrs := []error{registrationErr}
	if registrationRemoved && machineDir != "" {
		cleanupErrs = append(cleanupErrs, s.removeMachineStorage(context.WithoutCancel(ctx), machine.ID, machineDir))
	}
	return domain.Machine{}, creationCleanupError(machine, "start machine", err, cleanupErrs...)
}

func (s creationService) validateRequest(request CreationRequest) error {
	if s.store == nil {
		return invalidCreationOperation("machine store is unavailable")
	}
	if request.Machine.ID == "" {
		return invalidCreationOperation("machine ID is empty")
	}
	if request.Machine.Name == "" && request.Machine.Stack != "" {
		return invalidCreationOperation("machine name is empty")
	}
	if request.Machine.State != domain.MachineStopped || request.Machine.Runtime != nil {
		return invalidCreationOperation("machine does not describe a stopped registration")
	}
	if request.Machine.DiskPath != "" || request.Machine.ConfigDrivePath != "" {
		return invalidCreationOperation("prepared storage paths are already populated")
	}
	if request.Image == nil && request.Machine.BackingImageID != "" {
		return invalidCreationOperation("machine backing image is unresolved")
	}
	if request.Image != nil && (request.Machine.Image != request.Image.Tag ||
		request.Machine.BackingImageID != request.Image.ID ||
		request.Machine.BackingImageHash != request.Image.Hash) {
		return invalidCreationOperation("resolved image does not match the machine registration")
	}
	if request.Image != nil && s.disk == nil {
		return invalidCreationOperation("disk preparer is unavailable")
	}
	if request.Image != nil && s.removeStorage == nil {
		return invalidCreationOperation("machine storage cleanup is unavailable")
	}
	if request.Image != nil && len(request.Machine.Env) != 0 && s.createConfigDrive == nil {
		return invalidCreationOperation("config drive preparer is unavailable")
	}
	if request.Start && request.Image == nil {
		return invalidCreationOperation("run requires a resolved image")
	}
	if request.Start && s.lifecycle.Backend == nil {
		return invalidCreationOperation("machine runtime is unavailable")
	}
	if err := guestenv.Validate(request.Machine.Env); err != nil {
		return err
	}
	return nil
}

func validateCreationChange(change creationChange, request CreationRequest) error {
	normalizedOptions, err := normalizedStartOptions(request.StartOptions)
	if err != nil {
		return err
	}
	if change.prepareDisk != (request.Image != nil) ||
		change.prepareConfigDrive != (request.Image != nil && len(request.Machine.Env) != 0) ||
		change.start != request.Start {
		return invalidCreationOperation("resolved creation inputs are inconsistent")
	}
	if request.Start && (change.startChange.operation != operationStart ||
		change.startChange.target != (transitionTarget{MachineID: request.Machine.ID, CurrentState: domain.MachineStopped, ResultState: domain.MachineRunning}) ||
		!reflect.DeepEqual(change.startChange.startOptions, normalizedOptions)) {
		return invalidCreationOperation("resolved start inputs are inconsistent")
	}
	return nil
}

func (s creationService) withStorageCleanup(ctx context.Context, machine domain.Machine, machineDir, stage string, primary error) error {
	return creationCleanupError(machine, stage, primary, s.removeMachineStorage(context.WithoutCancel(ctx), machine.ID, machineDir))
}

func (s creationService) removeMachineStorage(ctx context.Context, machineID, machineDir string) error {
	if machineDir == "" {
		return nil
	}
	if err := action.Do(ctx, "remove incomplete machine storage", func() error {
		return s.removeStorage(machineDir)
	}); err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine storage could not be removed",
			Fields: []diagnostic.Field{{Label: "machine", Value: machineID}, {Label: "expected path", Value: machineDir}},
			Hint:   "inspect the machine storage directory before retrying", Cause: err,
		}
	}
	return nil
}

func (s creationService) removeRegistration(ctx context.Context, machine domain.Machine) (bool, error) {
	var cleanupErr error
	if len(machine.Publications) != 0 {
		if _, err := s.store.Update(ctx, machine.ID, func(current *domain.Machine) error {
			current.Publications = nil
			return nil
		}); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	if _, err := s.store.Remove(ctx, machine.ID); err != nil {
		return false, errors.Join(cleanupErr, err)
	}
	return true, cleanupErr
}

func creationCleanupError(machine domain.Machine, stage string, primary error, cleanupErrs ...error) error {
	related := cleanupErrs[:0]
	for _, err := range cleanupErrs {
		if err != nil {
			related = append(related, err)
		}
	}
	if len(related) == 0 {
		return primary
	}
	identity := diagnostic.Field{Label: "machine", Value: machine.Name}
	if machine.Name == "" {
		identity = diagnostic.Field{Label: "machine ID", Value: machine.ID}
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine creation failed and cleanup was incomplete",
		Fields: []diagnostic.Field{
			identity,
			{Label: "failed stage", Value: stage},
			{Label: "recovery", Value: "machine registration or storage was preserved for inspection"},
		},
		Hint:  "inspect saved machine state and its storage directory before retrying",
		Cause: primary, Related: related,
	}
}

func invalidCreationOperation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine creation operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
		Hint:   "retry the operation",
	}
}
