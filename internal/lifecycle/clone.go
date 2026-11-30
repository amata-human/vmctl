// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/vsock"
)

var ErrCloneChanged = errors.New("machine changed during clone")

type CloneStore interface {
	Dir() string
	Resolve(context.Context, string) (domain.Machine, error)
	ValidateMachineClone(domain.Machine) error
	ValidateMachineRegistration(context.Context, domain.Machine) error
	CloneIf(context.Context, string, domain.Machine, func(domain.Machine) error) (domain.Machine, error)
}

type DiskCopier interface {
	Copy(context.Context, string, string) (string, error)
}

type MachineDisk interface {
	DiskPreparer
	DiskCopier
}

type CloneRequest struct {
	Source string
	Name   string
}

type cloneSnapshot struct {
	SourceID    string
	SourceName  string
	State       domain.MachineState
	HasDisk     bool
	HasGuestEnv bool
	Definition  [sha256.Size]byte
}

type cloneChange struct {
	snapshot    cloneSnapshot
	target      domain.Machine
	storagePath string
}

type cloneService struct {
	store CloneStore
	disk  DiskCopier

	newID             func() (string, error)
	now               func() time.Time
	createConfigDrive func(context.Context, string, string, map[string]string) (string, error)
	removeStorage     func(string) error
}

func newCloneService(store CloneStore, disk DiskCopier) cloneService {
	return cloneService{
		store: store, disk: disk, newID: identifier.New, now: time.Now,
		createConfigDrive: guestenv.CreateConfigDrive, removeStorage: os.RemoveAll,
	}
}

func (s cloneService) prepare(ctx context.Context, request CloneRequest) (cloneChange, error) {
	if s.store == nil {
		return cloneChange{}, invalidCloneOperation("machine store is unavailable")
	}
	if request.Source == "" {
		return cloneChange{}, invalidCloneOperation("clone source is empty")
	}
	if request.Name == "" {
		return cloneChange{}, invalidCloneOperation("clone name is empty")
	}
	source, err := s.store.Resolve(ctx, request.Source)
	if err != nil {
		return cloneChange{}, err
	}
	if err := s.store.ValidateMachineClone(source); err != nil {
		return cloneChange{}, err
	}
	if source.DiskPath != "" && s.disk == nil {
		return cloneChange{}, invalidCloneOperation("disk copier is unavailable")
	}
	if len(source.Env) != 0 && s.createConfigDrive == nil {
		return cloneChange{}, invalidCloneOperation("config drive preparer is unavailable")
	}
	if (source.DiskPath != "" || len(source.Env) != 0) && s.removeStorage == nil {
		return cloneChange{}, invalidCloneOperation("machine storage cleanup is unavailable")
	}
	idGenerator := s.newID
	if idGenerator == nil {
		idGenerator = identifier.New
	}
	id, err := idGenerator()
	if err != nil {
		return cloneChange{}, err
	}
	now := s.now
	if now == nil {
		now = time.Now
	}
	target := domain.Machine{
		ID: id, Name: request.Name, VsockCID: vsock.CIDForID(id),
		State: domain.MachineStopped, CreatedAt: now().UTC(),
	}
	if err := s.store.ValidateMachineRegistration(ctx, target); err != nil {
		return cloneChange{}, err
	}
	storagePath, err := destructionStoragePath(s.store.Dir(), id)
	if err != nil {
		return cloneChange{}, err
	}
	digest, err := cloneDefinitionDigest(source)
	if err != nil {
		return cloneChange{}, err
	}
	return cloneChange{
		target: target, storagePath: storagePath,
		snapshot: cloneSnapshot{
			SourceID: source.ID, SourceName: source.Name, State: source.State,
			HasDisk: source.DiskPath != "", HasGuestEnv: len(source.Env) != 0, Definition: digest,
		},
	}, nil
}

func (s cloneService) execute(ctx context.Context, change cloneChange) (domain.Machine, error) {
	if err := s.validateChange(change); err != nil {
		return domain.Machine{}, err
	}
	source, err := s.store.Resolve(ctx, change.snapshot.SourceID)
	if err != nil {
		return domain.Machine{}, err
	}
	digest, err := cloneDefinitionDigest(source)
	if err != nil {
		return domain.Machine{}, err
	}
	if digest != change.snapshot.Definition {
		return domain.Machine{}, cloneChanged(change, "source definition or lifecycle state changed")
	}
	if err := s.store.ValidateMachineClone(source); err != nil {
		return domain.Machine{}, err
	}
	if err := s.store.ValidateMachineRegistration(ctx, change.target); err != nil {
		return domain.Machine{}, err
	}

	target := change.target
	if change.snapshot.HasDisk {
		target.DiskPath, err = s.disk.Copy(ctx, source.DiskPath, change.storagePath)
		if err != nil {
			return domain.Machine{}, s.withStorageCleanup(ctx, change, "copy machine disk", err)
		}
	}
	if change.snapshot.HasGuestEnv {
		target.ConfigDrivePath, err = s.createConfigDrive(ctx, change.storagePath, target.ID, source.Env)
		if err != nil {
			return domain.Machine{}, s.withStorageCleanup(ctx, change, "prepare config drive", err)
		}
	}
	clone, err := s.store.CloneIf(ctx, source.ID, target, func(current domain.Machine) error {
		currentDigest, digestErr := cloneDefinitionDigest(current)
		if digestErr != nil {
			return digestErr
		}
		if currentDigest != change.snapshot.Definition {
			return cloneChanged(change, "source definition or lifecycle state changed during storage preparation")
		}
		return nil
	})
	if err != nil {
		if !change.snapshot.HasDisk && !change.snapshot.HasGuestEnv {
			return domain.Machine{}, err
		}
		return domain.Machine{}, s.withStorageCleanup(ctx, change, "register machine", err)
	}
	return clone, nil
}

func (s cloneService) validateChange(change cloneChange) error {
	if s.store == nil {
		return invalidCloneOperation("machine store is unavailable")
	}
	if change.snapshot.SourceID == "" || change.snapshot.SourceName == "" || change.snapshot.State != domain.MachineStopped ||
		change.target.ID == "" || change.target.Name == "" || change.target.State != domain.MachineStopped ||
		change.target.Runtime != nil || change.target.VsockCID == 0 || change.target.CreatedAt.IsZero() {
		return invalidCloneOperation("resolved clone inputs are incomplete")
	}
	expectedPath, err := destructionStoragePath(s.store.Dir(), change.target.ID)
	if err != nil {
		return err
	}
	if change.storagePath != expectedPath {
		return invalidCloneOperation("machine storage target changed")
	}
	if change.snapshot.HasDisk {
		if s.disk == nil {
			return invalidCloneOperation("disk copier is unavailable")
		}
	}
	if change.snapshot.HasGuestEnv {
		if s.createConfigDrive == nil {
			return invalidCloneOperation("config drive preparer is unavailable")
		}
	}
	if (change.snapshot.HasDisk || change.snapshot.HasGuestEnv) && s.removeStorage == nil {
		return invalidCloneOperation("machine storage cleanup is unavailable")
	}
	return nil
}

func (s cloneService) withStorageCleanup(ctx context.Context, change cloneChange, stage string, primary error) error {
	err := action.Do(context.WithoutCancel(ctx), "remove incomplete cloned machine storage", func() error {
		return s.removeStorage(change.storagePath)
	})
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeInternal, Summary: "machine clone failed and cleanup was incomplete",
			Fields: []diagnostic.Field{
				{Label: "machine", Value: change.target.Name}, {Label: "failed stage", Value: stage},
				{Label: "expected path", Value: change.storagePath},
			},
			Hint: "inspect the machine storage directory before retrying", Cause: primary, Related: []error{err},
		}
	}
	return primary
}

func cloneDefinitionDigest(machine domain.Machine) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal(machine)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func invalidCloneOperation(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine clone operation is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func cloneChanged(operation cloneChange, change string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine changed during cloning",
		Fields: []diagnostic.Field{{Label: "machine", Value: operation.snapshot.SourceName}, {Label: "change", Value: change}},
		Hint:   "inspect the source machine and retry cloning it", Cause: ErrCloneChanged,
	}
}
