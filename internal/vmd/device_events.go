// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"path/filepath"
	"sync"

	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// DevicePowerExecutor uses the ordinary lifecycle engine. Authorization runs
// under the target machine's operation claim, immediately before mutation.
type DevicePowerExecutor interface {
	EnsureDeviceOn(context.Context, string, string, func(context.Context) error, vmdconfig.VMDConfig) error
}

type deviceServices struct {
	open     state.StoreOpener
	executor DevicePowerExecutor
	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	watches  map[string]*deviceWatch
	wg       sync.WaitGroup
}
type deviceWatch struct {
	generation  string
	cancel      context.CancelFunc
	ready       chan struct{}
	done        chan struct{}
	err         error
	subscribers map[*deviceSubscription]struct{}
}
type deviceSubscription struct {
	events chan device.HostEvent
	ctx    context.Context
	cancel context.CancelCauseFunc
}

func (s *deviceServices) start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.watches = make(map[string]*deviceWatch)
}
func (s *deviceServices) close() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// ObserveDeviceHost connects QMP before a new VM's CPUs run. This hook is owned
// by vmd; neither the device model nor a discovery loop observes VM processes.
func (s *Server) ObserveDeviceHost(ctx context.Context, request toolqemu.StartRequest, runtime toolqemu.Runtime) error {
	// Use the same catalog identity sent to native attachments. Invocation
	// directories are CLI working directories, not the selected state catalog;
	// background starts may have no invocation at all.
	var directory string
	for _, attachment := range request.Devices {
		if attachment.Daemon == nil {
			continue
		}
		if !filepath.IsAbs(attachment.Daemon.Directory) {
			return deviceFailure("device host has no state directory", nil)
		}
		if directory != "" && directory != attachment.Daemon.Directory {
			return deviceFailure("device host attachments have different state directories", nil)
		}
		directory = attachment.Daemon.Directory
	}
	if directory == "" {
		return deviceFailure("device host has no state directory", nil)
	}
	_, err := s.devices.watch(ctx, directory, request.ID, runtime.Generation, runtime.QMPPath)
	return err
}

func (s *deviceServices) watch(ctx context.Context, directory, machine, generation, qmp string) (*deviceWatch, error) {
	key := directory + "\x00" + machine
	s.mu.Lock()
	if s.ctx == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, deviceFailure("device daemon is unavailable", nil)
	}
	w := s.watches[key]
	if w != nil && w.generation != generation {
		w.cancel()
		w = nil
	}
	if w == nil {
		watchCtx, cancel := context.WithCancel(s.ctx)
		w = &deviceWatch{generation: generation, cancel: cancel, ready: make(chan struct{}), done: make(chan struct{}), subscribers: make(map[*deviceSubscription]struct{})}
		s.watches[key] = w
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			err := toolqemu.WatchLifecycle(watchCtx, toolqemu.LifecycleSocket(qmp), func(toolqemu.MachinePowerState) error {
				close(w.ready)
				return nil
			}, func(event toolqemu.LifecycleObservation) error {
				if event.Kind == toolqemu.LifecycleReset {
					s.publish(w, device.HostReset)
				}
				return nil
			})
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.watches[key] == w {
				delete(s.watches, key)
			}
			w.err = err
			if w.err == nil {
				w.err = deviceFailure("device host stopped", nil)
			}
			select {
			case <-w.ready:
			default:
				close(w.ready)
			}
			close(w.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.ready:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.err != nil {
		return nil, w.err
	}
	return w, nil
}

func (s *deviceServices) publish(w *deviceWatch, event device.HostEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for subscriber := range w.subscribers {
		select {
		case subscriber.events <- event:
		default:
			subscriber.cancel(deviceFailure("device host event queue is full", nil))
		}
	}
}

func (s *deviceServices) subscribe(ctx context.Context, w *deviceWatch) (*deviceSubscription, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithCancelCause(ctx)
	sub := &deviceSubscription{ctx: ctx, cancel: cancel, events: make(chan device.HostEvent, 32)}
	// Initial reconciliation covers events before attachment activation. Events
	// after registration are queued atomically, never inferred from snapshots.
	sub.events <- device.HostPowerOn
	w.subscribers[sub] = struct{}{}
	return sub, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(w.subscribers, sub)
		cancel(context.Canceled)
	}
}

func deviceFailure(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Cause: cause}
}
