// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/pkg/device"
	"github.com/NVIDIA/vmctl/pkg/device/firmware"
)

type stalledFirmwareUpload struct {
	ctx              context.Context
	reader           *bytes.Reader
	entered, release chan struct{}
	once             sync.Once
	first            bool
}

func (r *stalledFirmwareUpload) Read(p []byte) (int, error) {
	if !r.first {
		r.first = true
		return r.reader.Read(p[:1])
	}
	r.once.Do(func() { close(r.entered) })
	select {
	case <-r.release:
		return r.reader.Read(p)
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
}
func firmwareUploadFixture(t *testing.T) (*MediaBroker, string, string, *recordingPowerExecutor) {
	t.Helper()
	directory := t.TempDir()
	store := state.MustNew(directory)
	board := firmwareBoard("board", "target", "dpu")
	if err := store.AddDevice(t.Context(), board); err != nil {
		t.Fatal(err)
	}
	target := domain.Machine{ID: "target", Name: "target", State: domain.MachineRunning, Devices: []domain.DeviceAttachment{{Name: "board", Source: "board", DeviceID: "board", Port: "dpu"}}}
	bmc := domain.Machine{ID: "bmc", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
	for _, m := range []domain.Machine{target, bmc} {
		if err := store.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	path, err := devicefs.Path(directory, board.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	executor := &recordingPowerExecutor{machines: map[string]domain.Machine{target.ID: target, bmc.ID: bmc}, applied: make(chan string, 1)}
	broker := &MediaBroker{Power: &PowerBroker{Registry: fixedStateRegistry{directories: []string{directory}}, Executor: executor}}
	t.Cleanup(broker.Power.StopWorkers)
	return broker, directory, path, executor
}
func uploadManifest(payload []byte) firmware.Manifest {
	hash := sha256.Sum256(payload)
	digest := hex.EncodeToString(hash[:])
	return firmware.Manifest{PSID: "MT_0000001774", Version: "test", SHA256: digest, Size: int64(len(payload)), Components: []firmware.Component{{Name: "nic", Version: "test", SHA256: digest, Size: int64(len(payload))}}}
}
func beginStalledFirmwareUpload(t *testing.T, b *MediaBroker) (chan struct{}, <-chan error, context.CancelFunc) {
	t.Helper()
	payload := []byte("a complete firmware package")
	manifest := uploadManifest(payload)
	ctx, cancel := context.WithCancel(t.Context())
	reader := &stalledFirmwareUpload{ctx: ctx, reader: bytes.NewReader(payload), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := b.Firmware(ctx, 88, "firmware-stage", &manifest, "", reader); done <- err }()
	t.Cleanup(cancel)
	select {
	case <-reader.entered:
	case err := <-done:
		t.Fatalf("upload did not reach reader: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("upload did not start")
	}
	return reader.release, done, cancel
}
func TestFirmwareSlowUploadDoesNotBlockControlOrFlash(t *testing.T) {
	broker, directory, path, executor := firmwareUploadFixture(t)
	release, done, _ := beginStalledFirmwareUpload(t, broker)
	check := func(name string, fn func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := fn(ctx); err != nil {
			t.Errorf("stalled upload blocked %s: %v", name, err)
		}
	}
	check("firmware-state", func(ctx context.Context) error {
		_, err := broker.Firmware(ctx, 88, "firmware-state", nil, "", nil)
		return err
	})
	check("independent flash reader", func(ctx context.Context) (result error) {
		owner, err := devicefs.Open(path)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, owner.Close()) }()
		grant, err := owner.FS()
		if err != nil {
			return err
		}
		_, err = (firmware.Store{FS: grant.(device.LockedFileSystem), PSID: "MT_0000001774"}).Read(ctx, false)
		return err
	})
	check("lifecycle claim", func(ctx context.Context) (result error) {
		store := state.MustNew(directory)
		defer func() { result = errors.Join(result, store.Close()) }()
		unlock, err := store.ClaimMachineOperation(ctx, "target")
		if err != nil {
			return err
		}
		return unlock()
	})
	check("ForceOff", func(ctx context.Context) error { _, err := broker.Power.Apply(ctx, 88, "ForceOff"); return err })
	select {
	case <-executor.applied:
	case <-time.After(time.Second):
		t.Error("force-off did not reach executor during upload")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	snapshot, err := broker.Firmware(t.Context(), 88, "firmware-state", nil, "", nil)
	if err != nil || snapshot.Pending == nil {
		t.Fatal(snapshot, err)
	}
}
func TestFirmwareUploadRejectsChangedAuthorizationOrBoard(t *testing.T) {
	for _, change := range []string{"binding", "board", "cancel"} {
		t.Run(change, func(t *testing.T) {
			broker, directory, _, _ := firmwareUploadFixture(t)
			original := []byte("previous pending package")
			m := uploadManifest(original)
			if _, err := broker.Firmware(t.Context(), 88, "firmware-stage", &m, "", bytes.NewReader(original)); err != nil {
				t.Fatal(err)
			}
			release, done, cancel := beginStalledFirmwareUpload(t, broker)
			store := state.MustNew(directory)
			switch change {
			case "binding":
				if err := store.ConfigurePowerBinding(t.Context(), "bmc", "target", time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			case "board":
				if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error { m.Devices = nil; return nil }); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				cancel()
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			close(release)
			err := <-done
			if err == nil {
				t.Fatal("changed/canceled upload committed")
			}
			if change == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			path, pathErr := devicefs.Path(directory, "board")
			if pathErr != nil {
				t.Fatal(pathErr)
			}
			owner, openErr := devicefs.Open(path)
			if openErr != nil {
				t.Fatal(openErr)
			}
			grant, grantErr := owner.FS()
			if grantErr != nil {
				t.Fatal(grantErr)
			}
			snapshot, readErr := (firmware.Store{FS: grant.(device.LockedFileSystem), PSID: m.PSID}).Read(t.Context(), true)
			if err := errors.Join(readErr, owner.Close()); err != nil {
				t.Fatal(err)
			}
			if snapshot.Pending == nil || snapshot.Pending.SHA256 != m.SHA256 {
				t.Fatal("previous pending selection changed", snapshot)
			}
		})
	}
}

var _ io.Reader = (*stalledFirmwareUpload)(nil)
