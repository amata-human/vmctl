// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type backgroundRequest struct {
	retryCount int
	directory  string
	machineID  string
	config     vmdconfig.VMDConfig
}

type observationJob struct {
	done     chan struct{}
	failures int
}

type queuedPass struct {
	retryCount int
	delayed    bool
	config     vmdconfig.VMDConfig
	done       chan struct{}
}

type backgroundRequestKey struct {
	directory string
	machineID string
}

// BackgroundService coalesces reconciliation requests by state directory and
// performs them outside command request lifetimes.
type BackgroundService struct {
	Open StartupRuntimeFactory

	mu           sync.Mutex
	pending      map[backgroundRequestKey]queuedPass
	pendingOrder []backgroundRequestKey
	active       map[backgroundRequestKey]chan struct{}
	observations map[backgroundRequestKey]observationJob // spans attempts until success or shutdown
	wake         chan struct{}
}

func NewBackgroundService(open StartupRuntimeFactory) *BackgroundService {
	return &BackgroundService{Open: open}
}

// ActiveMachineDone returns a completion signal for the current machine job.
// A started job includes any pending retry until it succeeds or the daemon exits.
func (s *BackgroundService) ActiveMachineDone(directory, machineID string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observations[backgroundRequestKey{directory: directory, machineID: machineID}].done
}

// MachineRetryCounts reports consecutive failed attempts for outstanding machine jobs.
func (s *BackgroundService) MachineRetryCounts(directory string) map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := make(map[string]int)
	for key, job := range s.observations {
		if key.directory == directory && job.failures > 0 {
			counts[key.machineID] = job.failures
		}
	}
	return counts
}

// Request schedules one pass. Repeated requests for the same directory before
// it is selected for work collapse into one pass with the newest config.
func (s *BackgroundService) Request(directory string, config vmdconfig.VMDConfig) {
	s.request(directory, "", config)
}

// RequestMachine schedules one exact machine reconciliation. The machine claim serializes
// side effects with foreground operations and directory maintenance.
func (s *BackgroundService) RequestMachine(directory string, config vmdconfig.VMDConfig, machineID string) {
	s.request(directory, strings.TrimSpace(machineID), config)
}

func (s *BackgroundService) request(directory, machineID string, config vmdconfig.VMDConfig) {
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return
	}
	s.schedule(backgroundRequestKey{directory: directory, machineID: machineID}, config, false)
}

// CheckMachines joins or schedules one observation per listed machine, then
// waits for those attempts to finish. A failed attempt schedules its own retry.
func (s *BackgroundService) CheckMachines(ctx context.Context, directory string, config vmdconfig.VMDConfig, ids []string) error {
	passes := make([]<-chan struct{}, 0, len(ids))
	for _, id := range ids {
		passes = append(passes, s.schedule(backgroundRequestKey{directory: directory, machineID: id}, config, true))
	}
	for _, done := range passes {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		}
	}
	return ctx.Err()
}

func (s *BackgroundService) schedule(key backgroundRequestKey, config vmdconfig.VMDConfig, join bool) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initializeLocked()
	if join && s.active[key] != nil {
		return s.active[key]
	}
	pass, exists := s.pending[key]
	if !exists {
		pass.done = make(chan struct{})
		s.pendingOrder = append(s.pendingOrder, key)
	}
	// Multiple producers can request the same exact operation. A periodic
	// notification cannot shorten a power transaction's execution budget.
	if key.machineID != "" {
		config.ReconciliationTimeout = reconciliationBudget(config)
		if exists {
			config.ReconciliationTimeout = max(config.ReconciliationTimeout, pass.config.ReconciliationTimeout)
		}
	}
	if !join {
		pass.delayed = false
	}
	pass.config = config
	s.pending[key] = pass
	s.signalLocked()
	return pass.done
}

// Run processes requests until the daemon context is canceled. A failure in
// one state directory is recoverable: it is logged before work continues.
func (s *BackgroundService) Run(ctx context.Context) error {
	if s == nil || s.Open == nil {
		return errors.New("background reconciliation runtime factory is unavailable")
	}
	s.mu.Lock()
	s.initializeLocked()
	wake := s.wake
	s.mu.Unlock()
	var workers sync.WaitGroup
	defer func() {
		workers.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		for key, job := range s.observations {
			close(job.done)
			delete(s.observations, key)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		}
		for {
			if ctx.Err() != nil {
				return nil
			}
			request, ok := s.take()
			if !ok {
				break
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				s.runRequest(ctx, request)
			}()
		}
	}
}

func (s *BackgroundService) runRequest(ctx context.Context, request backgroundRequest) {
	err := s.reconcile(ctx, request)
	retry := err != nil && ctx.Err() == nil && request.machineID != ""
	var delay time.Duration
	if retry {
		delay = 100 * time.Millisecond
		for n := 0; n < request.retryCount && delay < 5*time.Second; n++ {
			delay *= 2
		}
		delay = min(delay, 5*time.Second)
		logging.Warn(ctx, "background runtime reconciliation failed; retrying", "state_directory", request.directory, "machine_id", request.machineID, "retry_count", request.retryCount+1, "retry_after", delay, "next_action", "observe accepted runtime", "error", err)
	} else if err != nil && ctx.Err() == nil {
		logging.Warn(ctx, "background runtime reconciliation failed", "state_directory", request.directory, "error", err)
	}
	key := backgroundRequestKey{directory: request.directory, machineID: request.machineID}
	s.mu.Lock()
	close(s.active[key])
	delete(s.active, key)
	var delayed chan struct{}
	if retry {
		pass, exists := s.pending[key]
		if !exists {
			pass = queuedPass{config: request.config, done: make(chan struct{}), delayed: true}
			delayed = pass.done
			s.pendingOrder = append(s.pendingOrder, key)
		}
		pass.config.ReconciliationTimeout = max(reconciliationBudget(request.config), reconciliationBudget(pass.config))
		pass.retryCount = request.retryCount + 1
		s.pending[key] = pass
		job := s.observations[key]
		job.failures = pass.retryCount
		s.observations[key] = job
	} else if job := s.observations[key]; job.done != nil {
		close(job.done)
		delete(s.observations, key)
	}
	s.signalLocked()
	s.mu.Unlock()
	if delayed == nil {
		return
	}

	// A fresh exact request can run immediately. An old timer may only release
	// the pass it originally delayed.
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-delayed:
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if pass := s.pending[key]; pass.done == delayed && pass.delayed {
		pass.delayed = false
		s.pending[key] = pass
		s.signalLocked()
	}
}

func (s *BackgroundService) signalLocked() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *BackgroundService) initializeLocked() {
	if s.pending == nil {
		s.pending = make(map[backgroundRequestKey]queuedPass)
	}
	if s.active == nil {
		s.active = make(map[backgroundRequestKey]chan struct{})
	}
	if s.observations == nil {
		s.observations = make(map[backgroundRequestKey]observationJob)
	}
	if s.wake == nil {
		s.wake = make(chan struct{}, 1)
	}
}

func (s *BackgroundService) take() (backgroundRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return backgroundRequest{}, false
	}
	index := slices.IndexFunc(s.pendingOrder, func(key backgroundRequestKey) bool {
		return s.active[key] == nil && !s.pending[key].delayed
	})
	if index < 0 {
		return backgroundRequest{}, false
	}
	key := s.pendingOrder[index]
	s.active[key] = s.pending[key].done
	if key.machineID != "" && s.observations[key].done == nil {
		s.observations[key] = observationJob{done: make(chan struct{})}
	}
	s.pendingOrder = slices.Delete(s.pendingOrder, index, index+1)
	pass := s.pending[key]
	delete(s.pending, key)
	return backgroundRequest{directory: key.directory, machineID: key.machineID, config: pass.config, retryCount: pass.retryCount}, true
}

func reconciliationBudget(config vmdconfig.VMDConfig) time.Duration {
	if config.ReconciliationTimeout > 0 {
		return config.ReconciliationTimeout
	}
	return vmdconfig.Default().ReconciliationTimeout
}

func (s *BackgroundService) reconcile(ctx context.Context, request backgroundRequest) error {
	runtime, err := s.Open(request.directory, request.config)
	if err != nil {
		return fmt.Errorf("open state directory for background reconciliation: %w", err)
	}
	timeout := reconciliationBudget(request.config)
	reconcileCtx, cancel := context.WithTimeout(ctx, timeout)
	var reconcileErr error
	if request.machineID != "" {
		if runtime.ReconcileMachine == nil {
			reconcileErr = errors.New("background machine reconciliation operation is unavailable")
		} else {
			reconcileErr = runtime.ReconcileMachine(reconcileCtx, request.machineID)
		}
	} else if runtime.Reconcile == nil {
		reconcileErr = errors.New("background reconciliation operation is unavailable")
	} else {
		reconcileErr = runtime.Reconcile(reconcileCtx)
	}
	reconcileErr = diagnostic.WithTimeoutSetting(ctx, reconcileCtx, reconcileErr, "reconciliation", timeout)
	cancel()
	var closeErr error
	if runtime.Close != nil {
		closeErr = runtime.Close()
	}
	if ctx.Err() != nil {
		if errors.Is(reconcileErr, ctx.Err()) {
			reconcileErr = nil
		} else if cause := context.Cause(ctx); cause != nil && errors.Is(reconcileErr, cause) {
			reconcileErr = nil
		}
	}
	if reconcileErr != nil {
		reconcileErr = fmt.Errorf("reconcile state directory in background: %w", reconcileErr)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("close state directory after background reconciliation: %w", closeErr)
	}
	return errors.Join(reconcileErr, closeErr)
}
