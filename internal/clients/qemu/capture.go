// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

// ErrStandaloneRoot allows the checkpoint layer to perform a verified legacy
// conversion. A different, nonempty backing file must never take this path.
var ErrStandaloneRoot = errors.New("live root disk is standalone")

// CaptureDisk makes a point-in-time copy without changing the source graph.
func (c *Live) CaptureDisk(ctx context.Context, target Target, source, parent, destination string) error {
	if err := c.validateSavedProcessIdentity(ctx, target.Runtime); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine process could not be verified for capture", Fields: []diagnostic.Field{{Label: "machine", Value: target.Name}}, Cause: err}
	}
	monitor, ok := c.monitor().(interface {
		CaptureDisk(context.Context, string, string, string, string) error
	})
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU disk capture is unavailable"}
	}
	if err := monitor.CaptureDisk(ctx, target.Runtime.QMPPath, source, parent, destination); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU disk capture failed", Fields: []diagnostic.Field{{Label: "machine", Value: target.Name}}, Cause: err}
	}
	return nil
}

type captureJob struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

func (m qmpMonitor) CaptureDisk(ctx context.Context, socket, source, parent, destination string) (returnErr error) {
	result, err := m.captureExecute(ctx, socket, "query-block", nil)
	if err != nil {
		return err
	}
	var devices []struct {
		Device   string `json:"device"`
		Inserted struct {
			File  string `json:"file"`
			Image struct {
				Filename string `json:"filename"`
				Backing  string `json:"full-backing-filename"`
			} `json:"image"`
		} `json:"inserted"`
	}
	if err := json.Unmarshal(result, &devices); err != nil {
		return fmt.Errorf("decode QMP block devices: %w", err)
	}
	device := ""
	for _, candidate := range devices {
		if filepath.Clean(candidate.Inserted.Image.Filename) != filepath.Clean(source) {
			continue
		}
		if parent != "" && candidate.Inserted.Image.Backing == "" {
			return ErrStandaloneRoot
		}
		if parent != "" && filepath.Clean(candidate.Inserted.Image.Backing) != filepath.Clean(parent) {
			return errors.New("live root disk does not reference the recorded immutable parent")
		}
		if device != "" {
			return errors.New("live root disk has multiple block devices")
		}
		device = candidate.Device
	}
	if device == "" {
		return errors.New("live root disk was not found")
	}
	id, err := identifier.New()
	if err != nil {
		return err
	}
	jobID := "vm-capture-" + id
	// Retain the completed job until its terminal result has been inspected.
	// Cleanup also runs after an uncertain start acknowledgement.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		returnErr = errors.Join(returnErr, m.cleanupCapture(cleanupCtx, socket, jobID))
	}()
	syncMode := "top"
	if parent == "" {
		syncMode = "full"
	}
	if _, err := m.captureExecute(ctx, socket, "drive-backup", map[string]any{
		"job-id": jobID, "device": device, "target": destination, "format": "qcow2",
		"sync": syncMode, "mode": "absolute-paths", "auto-dismiss": false,
		"on-source-error": "report", "on-target-error": "report",
	}); err != nil {
		return err
	}
	for {
		job, found, err := m.captureJob(ctx, socket, jobID)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("QEMU capture job disappeared before its result was verified")
		}
		if job.Status == "concluded" {
			if job.Error != "" {
				return fmt.Errorf("QEMU capture job failed: %s", job.Error)
			}
			return nil
		}
		if err := waitCapturePoll(ctx); err != nil {
			return err
		}
	}
}

func (m qmpMonitor) captureJob(ctx context.Context, socket, id string) (captureJob, bool, error) {
	result, err := m.captureExecute(ctx, socket, "query-jobs", nil)
	if err != nil {
		return captureJob{}, false, err
	}
	var jobs []captureJob
	if err := json.Unmarshal(result, &jobs); err != nil {
		return captureJob{}, false, fmt.Errorf("decode QMP capture jobs: %w", err)
	}
	for _, job := range jobs {
		if job.ID == id {
			return job, true, nil
		}
	}
	return captureJob{}, false, nil
}

func (m qmpMonitor) cleanupCapture(ctx context.Context, socket, id string) error {
	cancelled := false
	for {
		job, found, err := m.captureJob(ctx, socket, id)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		if job.Status == "concluded" {
			_, err := m.captureExecute(ctx, socket, "job-dismiss", map[string]any{"id": id})
			return err
		}
		if !cancelled {
			if _, err := m.captureExecute(ctx, socket, "job-cancel", map[string]any{"id": id}); err != nil {
				return err
			}
			cancelled = true
		}
		if err := waitCapturePoll(ctx); err != nil {
			return err
		}
	}
}

func waitCapturePoll(ctx context.Context) error {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Bound each QMP exchange independently so cancellation cannot leave capture
// blocked on a monitor read for the entire image-build timeout.
func (m qmpMonitor) captureExecute(ctx context.Context, socket, command string, arguments map[string]any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	exchangeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return m.execute(exchangeCtx, socket, command, arguments)
}
