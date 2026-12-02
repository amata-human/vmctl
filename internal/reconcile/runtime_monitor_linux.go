// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/logging"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"golang.org/x/sys/unix"
)

const (
	defaultRuntimeMonitorPollInterval = 25 * time.Millisecond
)

type runtimeWatchKey struct {
	directory string
	machineID string
}

type runtimeWatch struct {
	key        runtimeWatchKey
	config     vmdconfig.VMDConfig
	generation string
	identity   runtimeprocess.Identity
	fd         int
}

// RuntimeExitMonitor watches exact saved QEMU process identities through
// pidfds. An exit queues normal reconciliation; the monitor never mutates
// machine or network state itself.
type RuntimeExitMonitor struct {
	Open             state.StoreOpener
	RequestReconcile func(string, vmdconfig.VMDConfig)
	// RequestMachineReconcile avoids a full catalog walk for one observed
	// process exit. When nil, RequestReconcile remains the compatibility
	// fallback.
	RequestMachineReconcile func(string, vmdconfig.VMDConfig, string)
	Priority                *BackgroundPriority
	Inspector               runtimeprocess.Inspector
	PollInterval            time.Duration
	OpenPIDFD               func(int, int) (int, error)
	watchRegistered         func(runtimeWatch)

	mu           sync.Mutex
	pending      map[string]vmdconfig.VMDConfig
	pendingOrder []string
	directories  map[string]vmdconfig.VMDConfig
	lastSweep    map[string]time.Time
}

func NewRuntimeExitMonitor(open state.StoreOpener, request func(string, vmdconfig.VMDConfig), priority *BackgroundPriority) *RuntimeExitMonitor {
	return &RuntimeExitMonitor{
		Open: open, RequestReconcile: request, Priority: priority,
		Inspector: runtimeprocess.Live(),
		pending:   make(map[string]vmdconfig.VMDConfig), directories: make(map[string]vmdconfig.VMDConfig),
	}
}

// Request asks the monitor to refresh pidfds for one state directory. It is a
// non-blocking hint and repeated requests coalesce. Updating a configuration
// does not reset the last periodic sweep, so busy clients cannot postpone it.
func (m *RuntimeExitMonitor) Request(directory string, config vmdconfig.VMDConfig) {
	m.request(directory, config, true)
}

// Refresh updates process watches without replacing a configuration installed
// by a newer foreground request. Older background/BMC operations may finish later.
func (m *RuntimeExitMonitor) Refresh(directory string, config vmdconfig.VMDConfig) {
	m.request(directory, config, false)
}

func (m *RuntimeExitMonitor) request(directory string, config vmdconfig.VMDConfig, replaceConfig bool) {
	if m == nil {
		return
	}
	directory = strings.TrimSpace(directory)
	if directory == "" {
		return
	}
	m.mu.Lock()
	m.initializeLocked()
	if previous, registered := m.directories[directory]; !registered {
		m.lastSweep[directory] = time.Now()
	} else if !replaceConfig {
		config = previous
	}
	m.enqueueLocked(directory, config)
	m.directories[directory] = config
	m.mu.Unlock()
}

// Run watches pidfds until the daemon context is canceled. A periodic sweep
// refreshes watches and queues full reconciliation as a fallback for missed
// registrations and non-process runtime drift.
func (m *RuntimeExitMonitor) Run(ctx context.Context) (returnErr error) {
	if m == nil || m.Open == nil || m.RequestReconcile == nil {
		return errors.New("runtime exit monitor dependencies are unavailable")
	}
	epollFD, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime exit monitor cannot be started", Cause: err}
	}
	watches := make(map[runtimeWatchKey]*runtimeWatch)
	byFD := make(map[int]*runtimeWatch)
	defer func() {
		var cleanup []error
		keys := make([]runtimeWatchKey, 0, len(watches))
		for key := range watches {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].directory == keys[j].directory {
				return keys[i].machineID < keys[j].machineID
			}
			return keys[i].directory < keys[j].directory
		})
		for _, key := range keys {
			if closeErr := removeRuntimeWatch(watches, byFD, watches[key]); closeErr != nil {
				cleanup = append(cleanup, closeErr)
			}
		}
		if closeErr := unix.Close(epollFD); closeErr != nil {
			cleanup = append(cleanup, fmt.Errorf("close runtime exit monitor poller: %w", closeErr))
		}
		if cleanupErr := errors.Join(cleanup...); cleanupErr != nil {
			returnErr = errors.Join(returnErr, cleanupErr)
		}
	}()

	pollInterval := m.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultRuntimeMonitorPollInterval
	}
	events := make([]unix.EpollEvent, 128)
	for {
		if ctx.Err() != nil {
			return nil
		}
		for _, request := range m.queueSweep(time.Now()) {
			m.RequestReconcile(request.directory, request.config)
		}
		if request, ok := m.take(); ok {
			workCtx, done, _, available := m.Priority.BeginBackground(ctx, request.directory)
			if !available {
				m.requeue(request)
			} else {
				scanErr := m.scan(workCtx, epollFD, watches, byFD, request)
				preempted := backgroundWasPreempted(workCtx)
				done()
				if preempted {
					m.requeue(request)
				} else if scanErr != nil && ctx.Err() == nil {
					logging.Warn(ctx, "machine runtime exit monitoring refresh failed", "state_directory", request.directory, "error", scanErr)
				}
			}
		}

		timeoutMilliseconds := int((pollInterval + time.Millisecond - 1) / time.Millisecond)
		if timeoutMilliseconds < 1 {
			timeoutMilliseconds = 1
		}
		count, waitErr := unix.EpollWait(epollFD, events, timeoutMilliseconds)
		if waitErr != nil {
			if errors.Is(waitErr, unix.EINTR) {
				continue
			}
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime exits cannot be monitored", Cause: waitErr}
		}
		for _, event := range events[:count] {
			watch := byFD[int(event.Fd)]
			if watch == nil {
				continue
			}
			if closeErr := removeRuntimeWatch(watches, byFD, watch); closeErr != nil {
				logging.Warn(ctx, "machine runtime exit watch cleanup failed", "state_directory", watch.key.directory, "machine_id", watch.key.machineID, "error", closeErr)
			}
			m.requestMachineReconciliation(watch.key.directory, watch.config, watch.key.machineID)
		}
	}
}

func (m *RuntimeExitMonitor) scan(ctx context.Context, epollFD int, watches map[runtimeWatchKey]*runtimeWatch, byFD map[int]*runtimeWatch, request backgroundRequest) error {
	store, release, err := m.Open(request.directory, request.config)
	if err != nil {
		return fmt.Errorf("open state directory for runtime exit monitoring: %w", err)
	}
	machines, listErr := store.List(ctx)
	releaseErr := release()
	if listErr != nil || releaseErr != nil {
		return errors.Join(listErr, releaseErr)
	}
	seen := make(map[runtimeWatchKey]bool)
	var failures []error
	for _, machine := range machines {
		if err := ctx.Err(); err != nil {
			return errors.Join(err, errors.Join(failures...))
		}
		key := runtimeWatchKey{directory: request.directory, machineID: machine.ID}
		if machine.BootIntent != nil {
			m.requestMachineReconciliation(request.directory, request.config, machine.ID)
		}
		if machine.Runtime == nil {
			continue
		}
		identity := runtimeprocess.Identity{
			PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID,
		}
		if !identity.Complete() {
			m.requestMachineReconciliation(request.directory, request.config, machine.ID)
			continue
		}
		if current := watches[key]; current != nil && current.generation == machine.Runtime.Generation && current.identity == identity {
			current.config = request.config
			seen[key] = true
			continue
		}
		if current := watches[key]; current != nil {
			if closeErr := removeRuntimeWatch(watches, byFD, current); closeErr != nil {
				failures = append(failures, runtimeWatchDiagnostic(machine, closeErr))
			}
		}
		matched, _, inspectErr := m.Inspector.Match(identity)
		if inspectErr != nil {
			failures = append(failures, runtimeWatchDiagnostic(machine, inspectErr))
			continue
		}
		if !matched {
			m.requestMachineReconciliation(request.directory, request.config, machine.ID)
			continue
		}
		openPIDFD := m.OpenPIDFD
		if openPIDFD == nil {
			openPIDFD = unix.PidfdOpen
		}
		pidfd, openErr := openPIDFD(identity.PID, 0)
		if openErr != nil {
			if errors.Is(openErr, unix.ESRCH) {
				m.requestMachineReconciliation(request.directory, request.config, machine.ID)
				continue
			}
			failures = append(failures, runtimeWatchDiagnostic(machine, fmt.Errorf("open pidfd for process %d: %w", identity.PID, openErr)))
			continue
		}
		matched, _, inspectErr = m.Inspector.Match(identity)
		if inspectErr != nil || !matched {
			closeErr := unix.Close(pidfd)
			if inspectErr != nil {
				failures = append(failures, runtimeWatchDiagnostic(machine, errors.Join(inspectErr, closeErr)))
			} else if closeErr != nil {
				failures = append(failures, runtimeWatchDiagnostic(machine, closeErr))
			}
			m.requestMachineReconciliation(request.directory, request.config, machine.ID)
			continue
		}
		eventFD, descriptorErr := runtimeEpollFD(pidfd)
		if descriptorErr != nil {
			failures = append(failures, runtimeWatchDiagnostic(machine, errors.Join(descriptorErr, unix.Close(pidfd))))
			continue
		}
		if addErr := unix.EpollCtl(epollFD, unix.EPOLL_CTL_ADD, pidfd, &unix.EpollEvent{Events: unix.EPOLLIN | unix.EPOLLERR | unix.EPOLLHUP, Fd: eventFD}); addErr != nil {
			failures = append(failures, runtimeWatchDiagnostic(machine, errors.Join(fmt.Errorf("register pidfd for process %d: %w", identity.PID, addErr), unix.Close(pidfd))))
			continue
		}
		watch := &runtimeWatch{key: key, config: request.config, generation: machine.Runtime.Generation, identity: identity, fd: pidfd}
		watches[key] = watch
		byFD[pidfd] = watch
		seen[key] = true
		if m.watchRegistered != nil {
			m.watchRegistered(*watch)
		}
	}
	if ctx.Err() == nil {
		for key, watch := range watches {
			if key.directory != request.directory || seen[key] {
				continue
			}
			if closeErr := removeRuntimeWatch(watches, byFD, watch); closeErr != nil {
				failures = append(failures, closeErr)
			}
		}
	}
	return errors.Join(failures...)
}

func runtimeEpollFD(fd int) (int32, error) {
	if fd < 0 || int64(fd) > math.MaxInt32 {
		return -1, fmt.Errorf("runtime pidfd %d exceeds epoll descriptor range 0-%d", fd, math.MaxInt32)
	}
	return int32(fd), nil // #nosec G115 -- the range check above guarantees this conversion
}

func runtimeWatchDiagnostic(machine domain.Machine, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine runtime exit cannot be monitored",
		Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "machine ID", Value: machine.ID}}, Cause: cause,
	}
}

func (m *RuntimeExitMonitor) requestMachineReconciliation(directory string, config vmdconfig.VMDConfig, machineID string) {
	if m.RequestMachineReconcile != nil {
		m.RequestMachineReconcile(directory, config, machineID)
		return
	}
	m.RequestReconcile(directory, config)
}

func removeRuntimeWatch(watches map[runtimeWatchKey]*runtimeWatch, byFD map[int]*runtimeWatch, watch *runtimeWatch) error {
	if watch == nil {
		return nil
	}
	delete(watches, watch.key)
	delete(byFD, watch.fd)
	if err := unix.Close(watch.fd); err != nil {
		return fmt.Errorf("close pidfd for process %d: %w", watch.identity.PID, err)
	}
	return nil
}

func (m *RuntimeExitMonitor) initializeLocked() {
	if m.pending == nil {
		m.pending = make(map[string]vmdconfig.VMDConfig)
	}
	if m.directories == nil {
		m.directories = make(map[string]vmdconfig.VMDConfig)
	}
	if m.lastSweep == nil {
		m.lastSweep = make(map[string]time.Time)
	}
}

func (m *RuntimeExitMonitor) take() (backgroundRequest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initializeLocked()
	if len(m.pending) == 0 {
		return backgroundRequest{}, false
	}
	directory := m.pendingOrder[0]
	m.pendingOrder[0] = ""
	m.pendingOrder = m.pendingOrder[1:]
	config := m.pending[directory]
	delete(m.pending, directory)
	return backgroundRequest{directory: directory, config: config}, true
}

func (m *RuntimeExitMonitor) requeue(request backgroundRequest) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initializeLocked()
	if _, exists := m.pending[request.directory]; !exists {
		m.enqueueLocked(request.directory, request.config)
	}
}

func (m *RuntimeExitMonitor) queueSweep(now time.Time) []backgroundRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initializeLocked()
	var directories []string
	for directory, config := range m.directories {
		if !now.Before(m.lastSweep[directory].Add(config.ReconciliationInterval)) {
			directories = append(directories, directory)
		}
	}
	sort.Strings(directories)
	requests := make([]backgroundRequest, 0, len(directories))
	for _, directory := range directories {
		config := m.directories[directory]
		m.lastSweep[directory] = now
		m.enqueueLocked(directory, config)
		requests = append(requests, backgroundRequest{directory: directory, config: config})
	}
	return requests
}

// enqueueLocked coalesces configuration updates without moving waiting work.
// A directory taken for a scan rejoins at the tail if it becomes due again.
func (m *RuntimeExitMonitor) enqueueLocked(directory string, config vmdconfig.VMDConfig) {
	if _, exists := m.pending[directory]; !exists {
		m.pendingOrder = append(m.pendingOrder, directory)
	}
	m.pending[directory] = config
}
