// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package egress owns per-runtime external network configuration and lifecycle.
package egress

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/passt"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const manifestName = "egress.json"

type manifest struct {
	Version  int             `json:"version"`
	Forwards []passt.Forward `json:"forwards"`
	// During a live replacement, Forwards records the last accepted bindings.
	// They can be restored even if the worker exits before the new helper is ready.
	Restore bool `json:"restore,omitempty"`
}

type Manager struct {
	Client passt.Client
	mu     sync.Mutex
}

func New() *Manager                  { return &Manager{Client: passt.NewLive()} }
func Socket(directory string) string { return filepath.Join(directory, "egress.sock") }

func (m *Manager) Start(ctx context.Context, directory string, forwards []passt.Forward) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	desired := manifest{Version: 1, Forwards: slices.Clone(forwards), Restore: true}
	if _, err := passt.Arguments(passt.Config{Forwards: desired.Forwards}); err != nil {
		return err
	}
	if err := save(directory, desired); err != nil {
		return err
	}
	return m.replace(ctx, directory, desired)
}
func (m *Manager) start(ctx context.Context, directory string, desired manifest) (returnErr error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return failure("external network directory could not be opened", directory, err)
	}
	defer closeRoot(root, directory, &returnErr)
	path := Socket(directory)
	for _, artifact := range []string{"egress.sock", "passt.pid"} {
		if err := root.Remove(artifact); err != nil && !errors.Is(err, os.ErrNotExist) {
			return failure("stale external network artifact could not be removed", directory, err)
		}
	}
	if err := m.Client.Start(ctx, passt.Config{Directory: directory, Socket: path, Forwards: desired.Forwards}); err != nil {
		return err
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := root.Lstat("egress.sock")
		if err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				return failure("external network socket has an unexpected type", directory, fmt.Errorf("expected socket, got %s", info.Mode()))
			}
			// passt writes its PID only after all configured listeners have
			// initialized. The socket alone appears before port binding.
			data, readErr := root.ReadFile("passt.pid")
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return failure("external network readiness could not be read", directory, readErr)
			}
			if readErr == nil && len(data) > 0 {
				pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
				if parseErr != nil {
					return failure("external network readiness is invalid", directory, parseErr)
				}
				if pid <= 0 {
					return failure("external network readiness is invalid", directory, fmt.Errorf("expected positive PID, got %d", pid))
				}
				running, err := m.Client.Running(ctx, directory)
				if err != nil {
					return err
				}
				if running {
					return nil
				}
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return failure("external network socket could not be inspected", directory, err)
		}
		select {
		case <-ctx.Done():
			return failure("external network startup was canceled", directory, ctx.Err())
		case <-timer.C:
			return failure("external network process did not become ready", directory, context.DeadlineExceeded)
		case <-ticker.C:
		}
	}
}

// Managed distinguishes new passt runtimes from already-running SLIRP guests.
func (m *Manager) Managed(directory string) (bool, error) {
	_, found, err := load(directory)
	return found, err
}
func (m *Manager) Stop(ctx context.Context, directory string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, found, err := load(directory)
	if err != nil || !found {
		return err
	}
	return m.Client.Stop(ctx, directory)
}
func (m *Manager) Present(ctx context.Context, directory string, forward passt.Forward) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	desired, found, err := load(directory)
	if err != nil || !found {
		return false, err
	}
	if desired.Restore {
		return false, failure("external network publications are awaiting recovery", directory, nil)
	}
	running, err := m.Client.Running(ctx, directory)
	if err != nil {
		return false, err
	}
	listed := slices.Contains(desired.Forwards, forward)
	if listed && !running {
		return false, failure("external network helper is stopped with a saved publication", directory, nil)
	}
	return listed, nil
}

func load(directory string) (value manifest, found bool, returnErr error) {
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return value, false, nil
	}
	if err != nil {
		return value, false, failure("external network directory could not be opened", directory, err)
	}
	defer closeRoot(root, directory, &returnErr)
	data, err := root.ReadFile(manifestName)
	if errors.Is(err, os.ErrNotExist) {
		return value, false, nil
	}
	if err != nil {
		return value, false, failure("external network configuration could not be read", directory, err)
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return value, false, failure("external network configuration is invalid", directory, err)
	}
	if value.Version != 1 {
		return value, false, failure("external network configuration version is unsupported", directory, fmt.Errorf("expected version 1, got %d", value.Version))
	}
	return value, true, nil
}
func save(directory string, value manifest) (returnErr error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return failure("external network directory could not be opened", directory, err)
	}
	defer closeRoot(root, directory, &returnErr)
	data, err := json.Marshal(value)
	if err != nil {
		return failure("external network configuration could not be encoded", directory, err)
	}
	name := ".egress-" + rand.Text()
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return failure("external network configuration could not be created", directory, err)
	}
	defer func() {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, failure("temporary external network configuration could not be removed", directory, err))
		}
	}()
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	writeErr = errors.Join(writeErr, f.Close())
	if writeErr != nil {
		return failure("external network configuration could not be written", directory, writeErr)
	}
	if err := root.Rename(name, manifestName); err != nil {
		return failure("external network configuration could not be installed", directory, err)
	}
	dir, err := root.Open(".")
	if err != nil {
		return failure("external network directory could not be opened", directory, err)
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return failure("external network configuration could not be synchronized", directory, err)
	}
	return nil
}
func failure(summary, directory string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary,
		Fields: []diagnostic.Field{{Label: "runtime directory", Value: directory}}, Cause: cause}
}

// Update restarts only this runtime's transport. Existing flows are lost;
// QEMU reconnects to the new socket without restarting the guest.
func (m *Manager) Update(ctx context.Context, directory string, forward passt.Forward, add bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	previous, found, err := load(directory)
	if err != nil {
		return err
	}
	if !found {
		return failure("external network configuration is missing", directory, os.ErrNotExist)
	}
	if previous.Restore {
		if err := m.replace(ctx, directory, previous); err != nil {
			return err
		}
		previous.Restore = false
	}
	desired := manifest{Version: 1, Forwards: slices.Clone(previous.Forwards)}
	index := slices.Index(desired.Forwards, forward)
	if add && index < 0 {
		desired.Forwards = append(desired.Forwards, forward)
	}
	if !add && index >= 0 {
		desired.Forwards = slices.Delete(desired.Forwards, index, index+1)
	}
	if slices.Equal(previous.Forwards, desired.Forwards) {
		running, err := m.Client.Running(ctx, directory)
		if err != nil {
			return err
		}
		if running {
			return nil
		}
	}
	if _, err := passt.Arguments(passt.Config{Forwards: desired.Forwards}); err != nil {
		return err
	}
	previous.Restore = true
	if err := save(directory, previous); err != nil {
		return err
	}
	changeErr := m.replace(ctx, directory, desired)
	if changeErr == nil {
		return nil
	}
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	// A failed manifest sync can follow a successful rename. Restore the
	// recovery intent before attempting to replace the helper again.
	markerErr := save(directory, previous)
	rollbackErr := m.replace(rollbackCtx, directory, previous)
	return errors.Join(changeErr, markerErr, rollbackErr)
}

func (m *Manager) replace(ctx context.Context, directory string, desired manifest) error {
	if err := m.Client.Stop(ctx, directory); err != nil {
		return err
	}
	err := m.start(ctx, directory, desired)
	if err == nil {
		desired.Restore = false
		err = save(directory, desired)
	}
	if err == nil {
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return errors.Join(err, m.Client.Stop(cleanupCtx, directory))
}

// Keep every artifact operation relative to the opened runtime directory,
// including atomic replacement and synchronization. os.Root rejects symlinks
// that would escape that directory.
func closeRoot(root *os.Root, directory string, returnErr *error) {
	if err := root.Close(); err != nil {
		*returnErr = errors.Join(*returnErr, failure("external network directory could not be closed", directory, err))
	}
}

// Ensure repairs a lost transport only for a runtime the caller has verified is
// still running. The daemon's reconciliation runner owns retries and logging.
func (m *Manager) Ensure(ctx context.Context, directory string, forwards []passt.Forward) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved, found, err := load(directory)
	if err != nil || !found {
		return err
	}
	if !saved.Restore && sameForwards(saved.Forwards, forwards) {
		running, err := m.Client.Running(ctx, directory)
		if err != nil || running {
			return err
		}
	}
	// SQLite is authoritative under the machine claim. The runtime manifest
	// can be ahead of SQLite if the daemon exited after replacing the helper.
	desired := manifest{Version: 1, Forwards: slices.Clone(forwards), Restore: true}
	if err := save(directory, desired); err != nil {
		return err
	}
	return m.replace(ctx, directory, desired)
}

func sameForwards(saved, current []passt.Forward) bool {
	if len(saved) != len(current) {
		return false
	}
	if slices.Equal(saved, current) {
		return true
	}
	seen := make(map[passt.Forward]bool, len(saved))
	for _, forward := range saved {
		seen[forward] = true
	}
	for _, forward := range current {
		if !seen[forward] {
			return false
		}
		delete(seen, forward)
	}
	return true
}
