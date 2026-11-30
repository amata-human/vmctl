// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// SaveExecution saves RAM, CPU and migratable device state (including the TPM
// emulator) through QEMU's migration stream. The source must already be paused.
func (c *Live) SaveExecution(ctx context.Context, target Target, destination string, bandwidth uint64) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	monitor, ok := c.monitor().(interface {
		SaveExecution(context.Context, string, string, uint64) error
	})
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU execution capture is unavailable"}
	}
	if err := monitor.SaveExecution(ctx, target.Runtime.QMPPath, destination, bandwidth); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU execution capture failed", Fields: []diagnostic.Field{{Label: "machine", Value: target.Name}}, Cause: err}
	}
	return nil
}

func (m qmpMonitor) SaveExecution(ctx context.Context, socket, destination string, bandwidth uint64) (resultErr error) {
	if bandwidth == 0 || bandwidth > math.MaxInt64 {
		return errors.New("checkpoint migration bandwidth must be between 1 and 9223372036854775807 bytes/s")
	}
	state, err := m.Status(ctx, socket)
	if err != nil {
		return err
	}
	if state != RuntimePaused {
		return errors.New("execution capture requires a paused machine")
	}
	parameters, err := m.execute(ctx, socket, "query-migrate-parameters", nil)
	if err != nil {
		return err
	}
	var original struct {
		MaxBandwidth *uint64 `json:"max-bandwidth"`
	}
	if err := json.Unmarshal(parameters, &original); err != nil {
		return fmt.Errorf("decode QEMU migration parameters: %w", err)
	}
	if original.MaxBandwidth == nil {
		return errors.New("QEMU migration parameters omit max-bandwidth")
	}
	// Register before setting: a failed response may still have changed QEMU.
	// The later migration cancellation defer runs first, even if ctx is cancelled.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := m.execute(cleanup, socket, "migrate-set-parameters", map[string]any{"max-bandwidth": *original.MaxBandwidth}); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("restore QEMU migration bandwidth: %w", err))
		}
	}()
	if _, err := m.execute(ctx, socket, "migrate-set-parameters", map[string]any{"max-bandwidth": bandwidth}); err != nil {
		return err
	}
	// Create owner-only before giving QEMU the pathname. QEMU opens this file
	// itself; no shell command or exec migration URI is involved.
	root, err := os.OpenRoot(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	f, err := root.OpenFile(filepath.Base(destination), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_, err := m.execute(cleanup, socket, "migrate_cancel", nil)
		resultErr = errors.Join(resultErr, err)
	}()
	if _, err := m.execute(ctx, socket, "migrate", map[string]any{"uri": "file:" + destination}); err != nil {
		return err
	}
	for {
		response, err := m.execute(ctx, socket, "query-migrate", nil)
		if err != nil {
			return err
		}
		var status struct {
			Status string `json:"status"`
			Error  string `json:"error-desc"`
		}
		if err := json.Unmarshal(response, &status); err != nil {
			return err
		}
		switch status.Status {
		case "completed":
			completed = true
			file, err := root.OpenFile(filepath.Base(destination), os.O_RDWR, 0)
			if err != nil {
				return err
			}
			return errors.Join(file.Sync(), file.Close())
		case "failed", "cancelled":
			return fmt.Errorf("execution capture %s: %s", status.Status, status.Error)
		}
		if err := waitCapturePoll(ctx); err != nil {
			return err
		}
	}
}

// WaitRestore gates lifecycle observation on a completed incoming migration.
// In particular, inmigrate must never be mistaken for a loaded, paused guest.
func (m qmpMonitor) WaitRestore(ctx context.Context, socket string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		// Device post-load can delay QMP negotiation on QEMU's main loop.
		// Use the restore deadline rather than the shorter capture exchange limit.
		response, err := m.execute(ctx, socket, "query-migrate", nil)
		if err != nil {
			return err
		}
		var status struct {
			Status string `json:"status"`
			Error  string `json:"error-desc"`
		}
		if err := json.Unmarshal(response, &status); err != nil {
			return err
		}
		switch status.Status {
		case "completed":
			state, err := m.Status(ctx, socket)
			if err != nil {
				return err
			}
			if state != RuntimePaused {
				return errors.New("restored execution did not remain paused")
			}
			return nil
		case "failed", "cancelled":
			return fmt.Errorf("incoming execution restore %s: %s", status.Status, status.Error)
		}
		if err := waitCapturePoll(ctx); err != nil {
			return err
		}
	}
}

// SetDeviceFrozen changes one native attachment only after the VM is paused.
func (c *Live) SetDeviceFrozen(ctx context.Context, target Target, index int, frozen bool) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return err
	}
	m, ok := c.monitor().(interface {
		SetDeviceFrozen(context.Context, string, int, bool) error
	})
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device checkpoint control is unavailable"}
	}
	if err := m.SetDeviceFrozen(ctx, target.Runtime.QMPPath, index, frozen); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device checkpoint control failed", Fields: []diagnostic.Field{{Label: "machine", Value: target.Name}}, Cause: err}
	}
	return nil
}

func (m qmpMonitor) SetDeviceFrozen(ctx context.Context, socket string, index int, frozen bool) error {
	state, err := m.Status(ctx, socket)
	if err != nil {
		return err
	}
	if state != RuntimePaused {
		return errors.New("device checkpoint control requires a paused machine")
	}
	_, err = m.execute(ctx, socket, "qom-set", map[string]any{"path": "/machine/peripheral/" + nativeDeviceID(index), "property": "checkpoint-frozen", "value": frozen})
	return err
}
