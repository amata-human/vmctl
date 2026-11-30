// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

var ErrDestructionChanged = errors.New("machine changed during destruction")

type DestructionStore interface {
	Dir() string
	Resolve(context.Context, string) (domain.Machine, error)
	ValidateMachineRemoval(domain.Machine) error
	Remove(context.Context, string) (domain.Machine, error)
}

type MediaCleaner interface {
	DestroyOwnedByMachine(context.Context, string) error
}

type DestructionRequest struct {
	Target             string
	Force              bool
	RemovePublications bool
	AllowStackManaged  bool
}

type destructionSnapshot struct {
	MachineID    string
	MachineName  string
	State        domain.MachineState
	Runtime      *domain.Runtime
	Publications []domain.PortPublication
	Stack        string
}

type destructionChange struct {
	snapshot           destructionSnapshot
	storagePath        string
	force              bool
	removePublications bool
	allowStackManaged  bool
	clearPublications  bool
	killRuntime        bool
	killChange         transitionChange
}

type destructionService struct {
	Store         DestructionStore
	Transitions   transitionService
	Publications  publicationService
	Media         MediaCleaner
	removeStorage func(string) error
}

func (s destructionService) prepare(ctx context.Context, request DestructionRequest) (destructionChange, error) {
	if s.Store == nil {
		return destructionChange{}, invalidDestructionOperation("machine store is unavailable")
	}
	machine, err := s.Store.Resolve(ctx, request.Target)
	if err != nil {
		return destructionChange{}, err
	}
	if machine.Stack != "" && !request.AllowStackManaged {
		return destructionChange{}, managedMachineError(machine)
	}

	candidate := machine
	if request.RemovePublications {
		candidate.Publications = nil
	}
	if request.Force {
		candidate.State = domain.MachineStopped
		candidate.Runtime = nil
	}
	if err := s.Store.ValidateMachineRemoval(candidate); err != nil {
		return destructionChange{}, err
	}
	if request.RemovePublications && len(machine.Publications) != 0 &&
		(machine.State == domain.MachineRunning || machine.State == domain.MachineFrozen) && s.Publications.Runtime == nil {
		return destructionChange{}, publicationUnsupported()
	}
	if request.Force && machine.Runtime != nil && s.Transitions.Backend == nil {
		return destructionChange{}, invalidDestructionOperation("machine runtime is unavailable")
	}

	storagePath, err := destructionStoragePath(s.Store.Dir(), machine.ID)
	if err != nil {
		return destructionChange{}, err
	}
	change := destructionChange{
		snapshot: snapshotDestructionMachine(machine), storagePath: storagePath,
		force: request.Force, removePublications: request.RemovePublications,
		allowStackManaged: request.AllowStackManaged,
		clearPublications: request.RemovePublications && len(machine.Publications) != 0,
	}
	if request.Force && machine.Runtime != nil {
		killChange, err := s.Transitions.prepareKill(ctx, machine.ID)
		if err != nil {
			return destructionChange{}, err
		}
		change.killRuntime = true
		change.killChange = killChange
	}
	return change, nil
}

func (s destructionService) execute(ctx context.Context, change destructionChange) (domain.Machine, error) {
	if err := s.validateChange(change); err != nil {
		return domain.Machine{}, err
	}
	machine, err := s.Store.Resolve(ctx, change.snapshot.MachineID)
	if err != nil {
		return domain.Machine{}, err
	}
	if !destructionSnapshotEqual(machine, change.snapshot) {
		return domain.Machine{}, destructionChanged(change, "saved lifecycle, ownership, or publication state changed")
	}

	if change.clearPublications {
		if _, err := s.Publications.Clear(ctx, machine.ID); err != nil {
			return domain.Machine{}, err
		}
	}
	if change.killRuntime {
		if _, err := s.Transitions.execute(ctx, change.killChange); err != nil {
			return domain.Machine{}, err
		}
	}
	if s.Media != nil {
		if err := s.Media.DestroyOwnedByMachine(ctx, machine.ID); err != nil {
			return domain.Machine{}, err
		}
	}
	removeStorage := s.removeStorage
	if removeStorage == nil {
		removeStorage = os.RemoveAll
	}
	// The TPM state holds the machine's endorsement key. Remove it while the
	// record still exists, so an interrupted delete is retried rather than
	// leaving the key in storage that nothing resolves any more.
	for _, name := range machineTPMDirectories {
		path := filepath.Join(change.storagePath, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return domain.Machine{}, machineTPMStateError(machine, path, err)
		}
		if err := action.Do(ctx, "remove machine TPM state", func() error {
			return removeStorage(path)
		}); err != nil {
			return domain.Machine{}, machineTPMStateError(machine, path, err)
		}
	}
	removed, err := s.Store.Remove(ctx, machine.ID)
	if err != nil {
		return domain.Machine{}, err
	}
	if err := action.Do(ctx, "remove machine storage", func() error {
		return removeStorage(change.storagePath)
	}); err != nil {
		return domain.Machine{}, deletedMachineStorageError(removed, change.storagePath, err)
	}
	return removed, nil
}

func (s destructionService) validateChange(change destructionChange) error {
	if s.Store == nil {
		return invalidDestructionOperation("machine store is unavailable")
	}
	if change.snapshot.MachineID == "" || change.snapshot.MachineName == "" {
		return invalidDestructionOperation("resolved destruction inputs are incomplete")
	}
	expectedPath, err := destructionStoragePath(s.Store.Dir(), change.snapshot.MachineID)
	if err != nil {
		return err
	}
	if change.storagePath != expectedPath {
		return invalidDestructionOperation("machine storage target changed")
	}
	if change.clearPublications && !change.removePublications {
		return invalidDestructionOperation("publication cleanup was not authorized")
	}
	if change.killRuntime && !change.force {
		return invalidDestructionOperation("forced runtime termination was not authorized")
	}
	if change.killRuntime && (!validTransition(change.killChange) || change.killChange.target.MachineID != change.snapshot.MachineID || change.killChange.target.CurrentState != change.snapshot.State) {
		return invalidDestructionOperation("forced runtime termination does not match the machine snapshot")
	}
	if change.snapshot.Stack != "" && !change.allowStackManaged {
		return invalidDestructionOperation("managed machine removal was not authorized")
	}
	return nil
}

func snapshotDestructionMachine(machine domain.Machine) destructionSnapshot {
	return destructionSnapshot{
		MachineID: machine.ID, MachineName: machine.Name, State: machine.State,
		Runtime:      cloneRuntime(machine.Runtime),
		Publications: append([]domain.PortPublication(nil), machine.Publications...),
		Stack:        machine.Stack,
	}
}

func destructionSnapshotEqual(machine domain.Machine, snapshot destructionSnapshot) bool {
	return machine.ID == snapshot.MachineID && machine.Name == snapshot.MachineName &&
		machine.State == snapshot.State && machine.Stack == snapshot.Stack &&
		reflect.DeepEqual(machine.Runtime, snapshot.Runtime) &&
		reflect.DeepEqual(machine.Publications, snapshot.Publications)
}

func destructionStoragePath(stateDir, machineID string) (string, error) {
	stateDir = filepath.Clean(strings.TrimSpace(stateDir))
	if stateDir == "." || !filepath.IsAbs(stateDir) {
		return "", invalidDestructionOperation("state directory is unavailable")
	}
	if machineID == "" || filepath.Base(machineID) != machineID || machineID == "." {
		return "", invalidDestructionOperation("machine storage identity is unsafe")
	}
	return filepath.Join(stateDir, "machines", machineID), nil
}

func cloneRuntime(runtime *domain.Runtime) *domain.Runtime {
	if runtime == nil {
		return nil
	}
	copied := *runtime
	copied.NICs = append([]domain.RuntimeNIC(nil), runtime.NICs...)
	return &copied
}

func managedMachineError(machine domain.Machine) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine is managed by a stack",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "stack", Value: machine.Stack}},
		Hint:   fmt.Sprintf("use 'vm stack rm %q' to destroy the owning stack", machine.Stack),
	}
}

func invalidDestructionOperation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine destruction operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func destructionChanged(operation destructionChange, change string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine changed during destruction",
		Fields: []diagnostic.Field{{Label: "machine", Value: operation.snapshot.MachineName}, {Label: "change", Value: change}},
		Hint:   "inspect the machine and retry destruction", Cause: ErrDestructionChanged,
	}
}

func machineTPMStateError(machine domain.Machine, path string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine TPM state could not be removed",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "TPM state", Value: path}},
		Hint:   "retry the delete; the machine is kept until its TPM state is removed", Cause: cause,
	}
}

func deletedMachineStorageError(machine domain.Machine, path string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine was deleted but its storage could not be removed",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "orphaned path", Value: path}},
		Hint:   "inspect and remove the orphaned directory manually", Cause: cause,
	}
}
