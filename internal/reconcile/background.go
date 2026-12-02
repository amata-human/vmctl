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
	directory string
	machineID string
	config    vmdconfig.VMDConfig
}

type backgroundRequestKey struct {
	directory string
	machineID string
}

// BackgroundService coalesces reconciliation requests by state directory and
// performs them outside command request lifetimes.
type BackgroundService struct {
	Open     StartupRuntimeFactory
	Priority *BackgroundPriority

	mu               sync.Mutex
	pending          map[backgroundRequestKey]vmdconfig.VMDConfig
	pendingOrder     []backgroundRequestKey
	activeExact      map[backgroundRequestKey]struct{}
	wake             chan struct{}
	nextActiveID     uint64
	activeFullID     uint64
	activeFullCancel context.CancelCauseFunc
}

var errFullReconciliationPreempted = errors.New("full reconciliation preempted by exact machine recovery")

func NewBackgroundService(open StartupRuntimeFactory, priorities ...*BackgroundPriority) *BackgroundService {
	service := &BackgroundService{
		Open:    open,
		pending: make(map[backgroundRequestKey]vmdconfig.VMDConfig),
		wake:    make(chan struct{}, 1),
	}
	if len(priorities) != 0 {
		service.Priority = priorities[0]
	}
	return service
}

// Request schedules one pass. Repeated requests for the same directory before
// it is selected for work collapse into one pass with the newest config.
func (s *BackgroundService) Request(directory string, config vmdconfig.VMDConfig) {
	s.request(directory, "", config)
}

// RequestMachine schedules one exact machine reconciliation. Exact requests
// remain ahead of full directory sweeps so failure recovery is not delayed by
// an already queued maintenance pass.
func (s *BackgroundService) RequestMachine(directory string, config vmdconfig.VMDConfig, machineID string) {
	s.request(directory, strings.TrimSpace(machineID), config)
}

func (s *BackgroundService) request(directory, machineID string, config vmdconfig.VMDConfig) {
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return
	}
	s.mu.Lock()
	s.initializeLocked()
	s.enqueueLocked(backgroundRequestKey{directory: directory, machineID: machineID}, config)
	wake := s.wake
	var preempt context.CancelCauseFunc
	if machineID != "" {
		preempt = s.activeFullCancel
	}
	s.mu.Unlock()
	if preempt != nil {
		preempt(errFullReconciliationPreempted)
	}
	select {
	case wake <- struct{}{}:
	default:
	}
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
	defer workers.Wait()
	var delay time.Duration
	for {
		if !waitForBackgroundPriority(ctx, wake, delay) {
			return nil
		}
		delay = 0
		blocked := make(map[string]bool)
		for {
			if ctx.Err() != nil {
				return nil
			}
			request, ok := s.take(blocked)
			if !ok {
				break
			}
			workCtx, done, retryAfter, available := s.Priority.BeginBackground(ctx, request.directory)
			if !available {
				s.requeue(request)
				blocked[request.directory] = true
				if delay == 0 || retryAfter < delay {
					delay = retryAfter
				}
				continue
			}
			if request.machineID != "" {
				key := backgroundRequestKey{directory: request.directory, machineID: request.machineID}
				s.mu.Lock()
				s.activeExact[key] = struct{}{}
				s.mu.Unlock()
				workers.Add(1)
				go func() {
					defer workers.Done()
					s.runRequest(ctx, workCtx, request, done)
					s.mu.Lock()
					delete(s.activeExact, key)
					s.mu.Unlock()
					select {
					case wake <- struct{}{}:
					default:
					}
				}()
				continue
			}
			fullCtx, finishFull := s.beginFull(workCtx)
			s.runRequest(ctx, fullCtx, request, done)
			finishFull()
		}
	}
}

func (s *BackgroundService) runRequest(ctx, workCtx context.Context, request backgroundRequest, done func()) {
	defer done()
	for attempt := 0; ; attempt++ {
		if backgroundWorkWasPreempted(workCtx) {
			s.requeue(request)
			return
		}
		err := s.reconcile(workCtx, request)
		if backgroundWorkWasPreempted(workCtx) {
			s.requeue(request)
			return
		}
		if err == nil || ctx.Err() != nil {
			return
		}
		// Directory sweeps must yield to other registered directories. The
		// runtime monitor schedules accepted boots as exact machine requests.
		if request.machineID == "" {
			logging.Warn(ctx, "background runtime reconciliation failed", "state_directory", request.directory, "error", err)
			return
		}
		delay := 100 * time.Millisecond
		for n := 0; n < attempt && delay < 5*time.Second; n++ {
			delay *= 2
		}
		if delay > 5*time.Second {
			delay = 5 * time.Second
		}
		logging.Warn(ctx, "background runtime reconciliation failed; retrying", "state_directory", request.directory, "machine_id", request.machineID, "retry_count", attempt+1, "retry_after", delay, "next_action", "observe accepted runtime", "error", err)
		timer := time.NewTimer(delay)
		select {
		case <-workCtx.Done():
			timer.Stop()
			if backgroundWorkWasPreempted(workCtx) {
				s.requeue(request)
			}
			return
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}

}

func waitForBackgroundPriority(ctx context.Context, wake <-chan struct{}, delay time.Duration) bool {
	var ready <-chan time.Time
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		ready = timer.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-ready:
		return true
	}
}

func (s *BackgroundService) initializeLocked() {
	if s.pending == nil {
		s.pending = make(map[backgroundRequestKey]vmdconfig.VMDConfig)
	}
	if s.activeExact == nil {
		s.activeExact = make(map[backgroundRequestKey]struct{})
	}
	if s.wake == nil {
		s.wake = make(chan struct{}, 1)
	}
}

func (s *BackgroundService) take(blocked map[string]bool) (backgroundRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return backgroundRequest{}, false
	}
	// Preserve arrival order within each priority class. Exact machine work
	// continues to preempt directory sweeps, including while it is active.
	exactPending := false
	exactIndex, fullIndex := -1, -1
	for index, key := range s.pendingOrder {
		if key.machineID != "" {
			exactPending = true
		}
		if _, active := s.activeExact[key]; active || blocked[key.directory] {
			continue
		}
		if key.machineID != "" && exactIndex < 0 {
			exactIndex = index
		} else if key.machineID == "" && fullIndex < 0 {
			fullIndex = index
		}
	}
	index := exactIndex
	if index < 0 {
		if exactPending || len(s.activeExact) != 0 || fullIndex < 0 {
			return backgroundRequest{}, false
		}
		index = fullIndex
	}
	key := s.pendingOrder[index]
	s.pendingOrder = slices.Delete(s.pendingOrder, index, index+1)
	config := s.pending[key]
	delete(s.pending, key)
	return backgroundRequest{directory: key.directory, machineID: key.machineID, config: config}, true
}

func (s *BackgroundService) beginFull(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	s.mu.Lock()
	s.nextActiveID++
	id := s.nextActiveID
	s.activeFullID = id
	s.activeFullCancel = cancel
	exactPending := false
	for key := range s.pending {
		if key.machineID != "" {
			exactPending = true
			break
		}
	}
	s.mu.Unlock()
	if exactPending {
		cancel(errFullReconciliationPreempted)
	}
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			s.mu.Lock()
			if s.activeFullID == id {
				s.activeFullID = 0
				s.activeFullCancel = nil
			}
			s.mu.Unlock()
			cancel(nil)
		})
	}
}

func backgroundWorkWasPreempted(ctx context.Context) bool {
	return backgroundWasPreempted(ctx) || errors.Is(context.Cause(ctx), errFullReconciliationPreempted)
}

func (s *BackgroundService) requeue(request backgroundRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := backgroundRequestKey{directory: request.directory, machineID: request.machineID}
	if _, exists := s.pending[key]; !exists {
		s.enqueueLocked(key, request.config)
	}
}

func (s *BackgroundService) reconcile(ctx context.Context, request backgroundRequest) error {
	runtime, err := s.Open(request.directory, request.config)
	if err != nil {
		return fmt.Errorf("open state directory for background reconciliation: %w", err)
	}
	timeout := request.config.ReconciliationTimeout
	if timeout <= 0 {
		timeout = vmdconfig.Default().ReconciliationTimeout
	}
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

// enqueueLocked preserves waiting work when updates coalesce or a pass retries.
func (s *BackgroundService) enqueueLocked(key backgroundRequestKey, config vmdconfig.VMDConfig) {
	if _, exists := s.pending[key]; !exists {
		s.pendingOrder = append(s.pendingOrder, key)
	}
	s.pending[key] = config
}
