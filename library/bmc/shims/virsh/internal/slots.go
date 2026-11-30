// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

// OSMediaTarget is bmc-mock's operating-system virtual CD ("Cd"); ConfigMediaTarget
// is its configuration CD ("ConfigCd"). A BMC can insert one medium into each.
const OSMediaTarget = "sdb"

var mediaTargetSerial = map[string]string{OSMediaTarget: "Cd", ConfigMediaTarget: configMediaSerial}

// defaultMediaSlotsFile records which vm media ID backs each bmc-mock target.
// Inserted media outlive the BMC container, so the record lives on the named
// Podman volume run-bmc-mock mounts into every container it creates.
const defaultMediaSlotsFile = "/var/lib/vm-bmc-virsh/media-slots.json"

type mediaSlots map[string]string

func validMediaTarget(target string) bool {
	_, ok := mediaTargetSerial[target]
	return ok
}

func (c Client) mediaSlotsFile() string {
	if c.MediaSlotsPath != "" {
		return c.MediaSlotsPath
	}
	return defaultMediaSlotsFile
}

// loadMediaSlots reads the target record. A missing record means no medium has
// been inserted through a target since the record was created.
func loadMediaSlots(path string) (mediaSlots, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the shim's own record path, fixed by the Client
	if errors.Is(err, os.ErrNotExist) {
		return mediaSlots{}, nil
	}
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be read",
			Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	slots := mediaSlots{}
	if err := json.Unmarshal(data, &slots); err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media target record is invalid",
			Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	for target := range slots {
		if !validMediaTarget(target) {
			delete(slots, target)
		}
	}
	return slots, nil
}

func (s mediaSlots) save(path string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be encoded", Cause: err}
	}
	if err := ensureMediaSlotsDir(path); err != nil {
		return err
	}
	pending, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.pending")
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be saved",
			Fields: []diagnostic.Field{{Label: "expected directory", Value: filepath.Dir(path)}}, Cause: err}
	}
	_, writeErr := pending.Write(data)
	if err := errors.Join(writeErr, pending.Close()); err != nil {
		return errors.Join(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be saved",
			Fields: []diagnostic.Field{{Label: "expected path", Value: pending.Name()}}, Cause: err}, removePending(pending.Name()))
	}
	if err := os.Rename(pending.Name(), path); err != nil {
		return errors.Join(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be saved",
			Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}, removePending(pending.Name()))
	}
	return nil
}

func removePending(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "unsaved BMC virtual media targets cannot be removed",
			Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	return nil
}

// ensureMediaSlotsDir creates the record's directory when it is missing.
// run-bmc-mock mounts a named volume there so the record outlives the
// container; a BMC run without that volume still records its media, but the
// record then lasts only as long as the container.
func ensureMediaSlotsDir(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media target directory cannot be created",
			Fields: []diagnostic.Field{{Label: "expected directory", Value: dir}}, Cause: err}
	}
	return nil
}

// lockMediaSlots serializes the commands that change the target record.
// bmc-mock can run two virsh commands at once, and each one reads the record,
// changes the daemon's media and rewrites the record. The returned function
// releases the lock.
func lockMediaSlots(path string) (func() error, error) {
	if err := ensureMediaSlotsDir(path); err != nil {
		return nil, err
	}
	lockPath := path + ".lock"
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the shim's own lock path next to its record
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be locked",
			Fields: []diagnostic.Field{{Label: "expected path", Value: lockPath}}, Cause: err}
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX); err != nil {
		return nil, errors.Join(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be locked",
			Fields: []diagnostic.Field{{Label: "expected path", Value: lockPath}}, Cause: err}, file.Close())
	}
	return func() error {
		if err := errors.Join(unix.Flock(int(file.Fd()), unix.LOCK_UN), file.Close()); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media targets cannot be unlocked",
				Fields: []diagnostic.Field{{Label: "expected path", Value: lockPath}}, Cause: err}
		}
		return nil
	}, nil
}

// targetFor returns the bmc-mock target recorded for a media ID. Unrecorded media
// (inserted before OS media support, or before the record moved out of the
// container) are the configuration target's, which was the only target before.
func (s mediaSlots) targetFor(mediaID string) string {
	for target, id := range s {
		if id == mediaID {
			return target
		}
	}
	return ConfigMediaTarget
}

// removable selects the media to remove for a target: those that targetFor
// assigns to it. The other target's medium is never touched.
func (s mediaSlots) removable(target string, media []mediaDevice) []mediaDevice {
	var selected []mediaDevice
	for _, device := range media {
		if s.targetFor(device.ID) == target {
			selected = append(selected, device)
		}
	}
	return selected
}
