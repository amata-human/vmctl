// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"golang.org/x/sys/unix"
)

type Server struct {
	devices      deviceServices
	Config       vmdconfig.VMDConfig
	SocketPath   string
	EffectiveUID func() int
	Stderr       io.Writer
	LogFile      *os.File
	Registry     StateRegistry
	RunCommand   CommandRunner
	Power        PowerServer
	Media        PowerServer
	Startup      func(context.Context) ([]error, error)
	Background   func(context.Context) error
	Ready        func() error
	StateRemoval StateRemoval
	EvictStore   func(string) error
	CloseStores  func() error
	stateMu      stateAccess
	warningMu    sync.Mutex
}

func NewServer(stderr io.Writer, configs ...vmdconfig.VMDConfig) *Server {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	registry := NewFileStateRegistry()
	server := &Server{Config: config, EffectiveUID: os.Geteuid, Stderr: stderr, Registry: registry}
	power := NewPowerService(registry, nil, config)
	power.connections = &bmcConnectionLimits{}
	server.Power = power
	if broker, ok := power.Broker.(*PowerBroker); ok {
		media := NewMediaService(broker, config)
		media.connections = power.connections
		server.Media = media
	}
	if file, ok := stderr.(*os.File); ok {
		server.SetLogFile(file)
	}
	return server
}

// SetLogFile selects the daemon-owned output used by command request logging.
func (s *Server) SetLogFile(file *os.File) {
	s.LogFile = file
}

// SetCommandRunner installs the in-process runner for CLI requests.
func (s *Server) SetCommandRunner(runner CommandRunner) {
	s.RunCommand = runner
}

// SetPowerExecutor binds BMC requests directly to typed application operations.
func (s *Server) SetPowerExecutor(executor PowerExecutor) {
	s.devices.executor, _ = executor.(DevicePowerExecutor)
	power, ok := s.Power.(*PowerService)
	if !ok {
		return
	}
	broker, ok := power.Broker.(*PowerBroker)
	if ok {
		broker.Executor = executor
	}
}

// SetStoreOpener shares daemon state stores with command and BMC goroutines.
func (s *Server) SetStoreOpener(open state.StoreOpener) {
	s.devices.open = open
	power, ok := s.Power.(*PowerService)
	if !ok {
		return
	}
	broker, ok := power.Broker.(*PowerBroker)
	if ok {
		broker.OpenStore = open
	}
}

// SetPowerReconcileRequester connects accepted BMC restart requests to the
// daemon-owned background reconciliation queue.
func (s *Server) SetPowerReconcileRequester(request func(string, vmdconfig.VMDConfig, string)) {
	power, ok := s.Power.(*PowerService)
	if !ok {
		return
	}
	broker, ok := power.Broker.(*PowerBroker)
	if ok {
		broker.RequestReconcile = request
	}
}

// SetStorePool gives the daemon lifetime ownership of its state databases.
func (s *Server) SetStorePool(pool *state.SharedStores) {
	if pool == nil {
		s.SetStoreOpener(nil)
		s.EvictStore = nil
		s.CloseStores = nil
		return
	}
	s.SetStoreOpener(pool.Open)
	s.EvictStore = pool.Remove
	s.CloseStores = pool.Close
}

// ServeCommands serves the local command socket without binding the host-wide
// guest BMC power port. It is intended for an isolated command runner when a
// full host daemon already owns that AF_VSOCK endpoint.
func (s *Server) ServeCommands(ctx context.Context) error {
	return s.serve(ctx, false)
}

func (s *Server) Serve(ctx context.Context) (returnErr error) {
	return s.serve(ctx, true)
}

func (s *Server) serve(ctx context.Context, servePower bool) (returnErr error) {
	if s.CloseStores != nil {
		defer func() {
			if closeErr := s.CloseStores(); closeErr != nil {
				returnErr = retainCleanup(returnErr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon state databases could not be closed", Cause: closeErr})
			}
		}()
	}
	socketPath := s.SocketPath
	if socketPath == "" {
		var err error
		socketPath, err = RuntimeSocketPath()
		if err != nil {
			return err
		}
	}
	uid := os.Geteuid()
	if s.EffectiveUID != nil {
		uid = s.EffectiveUID()
	}
	if err := prepareRuntimeDirectory(ctx, socketPath, uid); err != nil {
		return err
	}
	lock, err := action.DoValue(ctx, "acquire vm daemon runtime lock", func() (*os.File, error) {
		return acquireRuntimeLock(filepath.Join(filepath.Dir(socketPath), LockName))
	})
	if err != nil {
		if lock != nil {
			err = errors.Join(err, action.Do(context.WithoutCancel(ctx), "release unacknowledged vm daemon runtime lock", func() error {
				return releaseRuntimeLock(lock)
			}))
		}
		return err
	}
	defer func() {
		unlockErr := action.Do(context.WithoutCancel(ctx), "release vm daemon runtime lock", func() error {
			return releaseRuntimeLock(lock)
		})
		if unlockErr != nil {
			cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon runtime lock could not be released", Fields: []diagnostic.Field{{Label: "expected path", Value: lock.Name()}}, Cause: unlockErr}
			returnErr = retainCleanup(returnErr, cleanup)
		}
	}()
	if s.Startup != nil {
		warnings, startupErr := s.Startup(ctx)
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), startupErr, errors.Join(warnings...))
		}
		if startupErr != nil {
			warnings = append(warnings, startupErr)
		}
		for _, warning := range warnings {
			if warning == nil {
				continue
			}
			if warningErr := s.writeWarning("startup reconciliation", warning); warningErr != nil {
				return warningErr
			}
		}
	}
	if err := action.Do(ctx, "remove stale vm daemon socket", func() error {
		return removeStaleSocket(socketPath)
	}); err != nil {
		return err
	}
	listener, err := action.DoValue(ctx, "open vm daemon command socket", func() (*net.UnixListener, error) {
		return net.ListenUnix("unixpacket", &net.UnixAddr{Name: socketPath, Net: "unixpacket"})
	})
	if err != nil {
		if listener != nil {
			closeErr := action.Do(context.WithoutCancel(ctx), "close unacknowledged vm daemon command socket", listener.Close)
			removeErr := action.Do(context.WithoutCancel(ctx), "remove unacknowledged vm daemon command socket", func() error {
				return os.Remove(socketPath)
			})
			err = errors.Join(err, closeErr, removeErr)
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon socket cannot be opened", Fields: []diagnostic.Field{{Label: "expected socket", Value: socketPath}}, Cause: err}
	}
	defer func() {
		var cleanup []error
		closeErr := action.Do(context.WithoutCancel(ctx), "close vm daemon command socket", listener.Close)
		if closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			cleanup = append(cleanup, closeErr)
		}
		removeErr := action.Do(context.WithoutCancel(ctx), "remove vm daemon command socket", func() error {
			return os.Remove(socketPath)
		})
		if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			cleanup = append(cleanup, removeErr)
		}
		if err := errors.Join(cleanup...); err != nil {
			returnErr = retainCleanup(returnErr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon socket cleanup failed", Fields: []diagnostic.Field{{Label: "expected socket", Value: socketPath}}, Cause: err})
		}
	}()
	if err := action.Do(ctx, "protect vm daemon command socket", func() error {
		return os.Chmod(socketPath, 0o600)
	}); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon socket cannot be protected", Fields: []diagnostic.Field{{Label: "expected socket", Value: socketPath}, {Label: "expected permissions", Value: "0600"}}, Cause: err}
	}
	var handlers sync.WaitGroup
	defer handlers.Wait()
	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()
	s.devices.start(serveCtx)
	defer s.devices.close()
	var backgroundResult chan error
	backgroundResultRead := false
	backgroundCtx, cancelBackground := context.WithCancel(serveCtx)
	defer func() {
		cancelBackground()
		if backgroundResult != nil && !backgroundResultRead {
			if backgroundErr := <-backgroundResult; backgroundErr != nil && returnErr == nil {
				returnErr = backgroundErr
			}
		}
	}()
	if s.Background != nil {
		backgroundResult = make(chan error, 1)
		go func() {
			backgroundErr := s.Background(backgroundCtx)
			if cause := context.Cause(backgroundCtx); cause != nil && errors.Is(backgroundErr, cause) {
				backgroundErr = nil
			}
			if context.Cause(backgroundCtx) == nil {
				if backgroundErr == nil {
					backgroundErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon background service stopped unexpectedly"}
				} else {
					backgroundErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon background service failed", Cause: backgroundErr}
				}
			}
			backgroundResult <- backgroundErr
			if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				log.Printf("vm daemon: close command listener after background service failure: %v", closeErr)
			}
		}()
	}
	requestFailure := make(chan error, 1)
	var powerResult chan error
	powerResultRead := false
	powerCtx, cancelPower := context.WithCancel(serveCtx)
	var mediaResult chan error
	mediaResultRead := false
	mediaCtx, cancelMedia := context.WithCancel(serveCtx)
	defer func() {
		cancelPower()
		cancelMedia()
		if powerResult != nil && !powerResultRead {
			if powerErr := <-powerResult; powerErr != nil && returnErr == nil {
				returnErr = powerErr
			}
		}
		if mediaResult != nil && !mediaResultRead {
			if mediaErr := <-mediaResult; mediaErr != nil && returnErr == nil {
				returnErr = mediaErr
			}
		}
	}()
	if servePower && s.Power != nil {
		if power, ok := s.Power.(*PowerService); ok {
			power.stateMu = &s.stateMu
		}
		powerResult = make(chan error, 1)
		go func() {
			powerErr := s.Power.Serve(powerCtx)
			if powerErr == nil && context.Cause(powerCtx) == nil {
				powerErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power service stopped unexpectedly"}
			}
			powerResult <- powerErr
			if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				log.Printf("vm daemon: close command listener after BMC power failure: %v", closeErr)
			}
		}()
	}
	if servePower && s.Media != nil {
		if media, ok := s.Media.(*MediaService); ok {
			media.stateMu = &s.stateMu
		}
		mediaResult = make(chan error, 1)
		go func() {
			mediaErr := s.Media.Serve(mediaCtx)
			if mediaErr == nil && context.Cause(mediaCtx) == nil {
				mediaErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media service stopped unexpectedly"}
			}
			mediaResult <- mediaErr
			if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				log.Printf("vm daemon: close command listener after BMC virtual media failure: %v", closeErr)
			}
		}()
	}

	stopAccept := context.AfterFunc(serveCtx, func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			log.Printf("vm daemon: close listener after cancellation: %v", closeErr)
		}
	})
	defer stopAccept()
	if s.Ready != nil {
		if err := s.Ready(); err != nil {
			return &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "vm daemon readiness could not be reported",
				Fields: []diagnostic.Field{{Label: "expected socket", Value: socketPath}},
				Hint:   "inspect vm-daemon.service with 'systemctl --user status vm-daemon.service', then restart it",
				Cause:  err,
			}
		}
	}
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			select {
			case requestErr := <-requestFailure:
				return requestErr
			default:
			}
			if backgroundResult != nil {
				select {
				case backgroundErr := <-backgroundResult:
					backgroundResultRead = true
					if backgroundErr != nil {
						return backgroundErr
					}
				default:
				}
			}
			if powerResult != nil {
				select {
				case powerErr := <-powerResult:
					powerResultRead = true
					if powerErr != nil {
						return powerErr
					}
				default:
				}
			}
			if mediaResult != nil {
				select {
				case mediaErr := <-mediaResult:
					mediaResultRead = true
					if mediaErr != nil {
						return mediaErr
					}
				default:
				}
			}
			if context.Cause(serveCtx) != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon cannot accept requests", Fields: []diagnostic.Field{{Label: "socket", Value: socketPath}}, Cause: err}
		}
		handlers.Add(1)
		go func(connection *net.UnixConn) {
			defer handlers.Done()
			if err := s.handleConnection(serveCtx, connection, uid); err != nil {
				if warningErr := s.writeRequestWarning(err); warningErr != nil {
					select {
					case requestFailure <- warningErr:
						if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
							log.Printf("vm daemon: close listener after warning failure: %v", closeErr)
						}
					default:
						log.Printf("vm daemon: additional request warning failure: %v", warningErr)
					}
				}
			}
		}(connection)
	}
}

func (s *Server) writeRequestWarning(requestErr error) error {
	return s.writeWarning("request could not be completed", requestErr)
}

func (s *Server) writeWarning(stage string, warning error) error {
	if s.Stderr == nil {
		log.Printf("vm daemon: warning: %s: %v", stage, warning)
		return nil
	}
	s.warningMu.Lock()
	defer s.warningMu.Unlock()
	if _, err := fmt.Fprintf(s.Stderr, "vm daemon: warning: %s: %v\n", stage, warning); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon warning cannot be written", Cause: errors.Join(warning, err)}
	}
	return nil
}

func (s *Server) handleConnection(ctx context.Context, connection *net.UnixConn, uid int) (returnErr error) {
	stopCancellation := context.AfterFunc(ctx, func() {
		if deadlineErr := connection.SetDeadline(time.Now()); deadlineErr != nil && !errors.Is(deadlineErr, net.ErrClosed) {
			log.Printf("vm daemon: interrupt request after cancellation: %v", deadlineErr)
		}
	})
	defer stopCancellation()
	defer func() {
		if closeErr := connection.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			returnErr = errors.Join(returnErr, fmt.Errorf("close request connection: %w", closeErr))
		}
	}()
	if err := verifyPeerUID(connection, uid); err != nil {
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(err)})
	}
	received, files, err := readRequest(connection)
	if err != nil {
		if closeErr := closeFiles(files); closeErr != nil {
			err = diagnostic.WithRelated(err, fmt.Errorf("close invalid request streams: %w", closeErr))
		}
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(err)})
	}
	defer func() {
		if closeErr := closeFiles(files); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close request streams: %w", closeErr))
		}
	}()
	if err := validateRequest(received); err != nil {
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(err)})
	}
	if received.Operation == deviceipc.Operation {
		return s.serveDevice(ctx, connection, *received.Device)
	}
	timeout := received.Configuration.Value.RequestTimeout
	if received.Operation != requestOperationCommand {
		timeout = s.Config.RequestTimeout
		if timeout <= 0 {
			timeout = vmdconfig.Default().RequestTimeout
		}
	}
	deadlineCtx, cancelDeadline := context.WithTimeout(ctx, timeout)
	defer cancelDeadline()
	requestCtx, cancel := context.WithCancelCause(deadlineCtx)
	defer cancel(nil)
	disconnected := make(chan struct{})
	go watchDisconnect(connection, cancel, disconnected)
	var stopOnce sync.Once
	var stopErr error
	stopWatching := func() error {
		stopOnce.Do(func() {
			if err := connection.SetReadDeadline(time.Now()); err != nil {
				stopErr = fmt.Errorf("stop disconnect watcher: %w", err)
				// Closing also releases the watcher if setting its deadline failed.
				stopErr = errors.Join(stopErr, connection.Close())
			}
			<-disconnected
		})
		return stopErr
	}
	defer func() { returnErr = errors.Join(returnErr, stopWatching()) }()
	if received.Operation != requestOperationCommand {
		return s.handleStateManagement(requestCtx, connection, received)
	}
	stopOutputs, err := interruptibleRequestOutputs(requestCtx, files)
	if err != nil {
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(err)})
	}
	defer func() { returnErr = errors.Join(returnErr, stopOutputs()) }()
	if err := s.stateMu.RLock(requestCtx); err != nil {
		return err
	}
	defer s.stateMu.RUnlock()
	if s.Registry != nil {
		if err := s.Registry.Register(requestCtx, received.StateDir, received.Configuration.Value); err != nil {
			failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm command state directory could not be registered with the daemon", Fields: []diagnostic.Field{{Label: "state directory", Value: received.StateDir}}, Hint: "repair the user configuration directory, then run the command again", Cause: err}
			return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(failure)})
		}
	}
	runner := s.RunCommand
	if runner == nil {
		failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon command runner is unavailable"}
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(failure)})
	}

	logOutput := s.Stderr
	if s.LogFile != nil {
		logOutput = s.LogFile
	}
	if logOutput != nil {
		logger, err := logging.New(logOutput, received.Configuration.Value.LogLevel)
		if err != nil {
			failure := &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request logging could not be configured", Cause: err}
			return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(failure)})
		}
		requestCtx = logging.WithLogger(requestCtx, logger)
	}
	exitCode, commandErr := runner(requestCtx, CommandInvocation{
		Arguments: append([]string(nil), received.Arguments...), Directory: received.Directory,
		Environment: append([]string(nil), received.Environment...), StateDir: received.StateDir,
		Configuration: received.Configuration.Value,
		Stdin:         files[0], Stdout: files[1], Stderr: files[2],
	})
	if err := stopWatching(); err != nil {
		return errors.Join(commandErr, err)
	}
	result := response{Version: protocolVersion, ExitCode: exitCode}
	if context.Cause(requestCtx) != nil {
		result.ExitCode = 130
	} else if commandErr != nil {
		result.ExitCode = 1
		result.Error = encodeError(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon command could not be executed", Cause: commandErr})
	} else if exitCode < 0 || exitCode > 255 {
		result.ExitCode = 1
		result.Error = encodeError(&diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "vm daemon command returned an invalid exit status", Fields: []diagnostic.Field{{Label: "exit status", Value: fmt.Sprint(exitCode)}}})
	}
	return s.writeResponse(connection, result)
}

func (s *Server) handleStateManagement(ctx context.Context, connection *net.UnixConn, received request) error {
	if received.Operation == requestOperationStateRemove {
		if err := s.stateMu.Lock(ctx); err != nil {
			return err
		}
		defer s.stateMu.Unlock()
	} else {
		if err := s.stateMu.RLock(ctx); err != nil {
			return err
		}
		defer s.stateMu.RUnlock()
	}
	registry, ok := s.Registry.(StateManagementRegistry)
	if !ok {
		err := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon state registry management is unavailable"}
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(err)})
	}
	var states []RegisteredState
	var err error
	switch received.Operation {
	case requestOperationStateList:
		states, err = registry.States()
	case requestOperationStateDefault:
		var selected RegisteredState
		selected, err = registry.SetDefault(ctx, received.Target)
		if err == nil {
			states = []RegisteredState{selected}
		}
	case requestOperationStateRemove:
		remove := s.StateRemoval
		if remove == nil {
			remove = RemoveRegisteredStateDirectory
		}
		if s.EvictStore != nil {
			removeState := remove
			remove = func(removeCtx context.Context, directory string, config vmdconfig.VMDConfig, registryPath string) error {
				if err := s.EvictStore(directory); err != nil {
					return err
				}
				return removeState(removeCtx, directory, config, registryPath)
			}
		}
		var selected RegisteredState
		selected, err = registry.Remove(ctx, received.Target, remove)
		if err == nil {
			states = []RegisteredState{selected}
		}
	default:
		err = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "operation is unsupported"}}}
	}
	if err != nil {
		return s.writeResponse(connection, response{Version: protocolVersion, ExitCode: 1, Error: encodeError(err)})
	}
	if states == nil {
		states = []RegisteredState{}
	}
	return s.writeResponse(connection, response{Version: protocolVersion, States: states})
}

func watchDisconnect(connection *net.UnixConn, cancel context.CancelCauseFunc, done chan<- struct{}) {
	defer close(done)
	var packet [1]byte
	if _, _, _, _, err := connection.ReadMsgUnix(packet[:], nil); err != nil {
		var networkError net.Error
		if !errors.As(err, &networkError) || !networkError.Timeout() {
			cancel(fmt.Errorf("%w: %w", invocation.ErrClientDisconnected, err))
		}
	} else {
		// The protocol permits one request per connection. Any additional packet
		// must terminate the request rather than silently disabling its watcher.
		cancel(invocation.ErrClientDisconnected)
	}
}

func (s *Server) writeResponse(connection *net.UnixConn, result response) error {
	payload, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode daemon response: %w", err)
	}
	written, err := connection.Write(payload)
	if err != nil {
		return fmt.Errorf("write daemon response: %w", err)
	}
	if written != len(payload) {
		return fmt.Errorf("write daemon response: %w", io.ErrShortWrite)
	}
	return nil
}

func readRequest(connection *net.UnixConn) (request, []*os.File, error) {
	packet := make([]byte, maximumPacketBytes+1)
	control := make([]byte, unix.CmsgSpace(3*4))
	count, controlCount, flags, _, err := connection.ReadMsgUnix(packet, control)
	if err != nil {
		return request{}, nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon request could not be received", Cause: err}
	}
	if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 || count > maximumPacketBytes {
		return request{}, nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "request data or stream handles were truncated"}}}
	}
	rights, err := parseRights(control[:controlCount])
	if err != nil {
		return request{}, nil, err
	}
	files := make([]*os.File, 0, len(rights))
	for index, descriptor := range rights {
		files = append(files, os.NewFile(uintptr(descriptor), fmt.Sprintf("vm-daemon-stream-%d", index)))
	}
	var decoded request
	if err := json.Unmarshal(packet[:count], &decoded); err != nil {
		return request{}, files, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "request was not valid JSON"}}, Cause: err}
	}
	expectedFiles := 0
	if decoded.Operation == requestOperationCommand {
		expectedFiles = 3
	}
	if len(files) != expectedFiles {
		if closeErr := closeFiles(files); closeErr != nil {
			return request{}, nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon request stream cleanup failed", Cause: closeErr}
		}
		expected := "no streams"
		if expectedFiles == 3 {
			expected = "standard input, standard output, and standard error"
		}
		return request{}, nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "expected streams", Value: expected}}}
	}
	return decoded, files, nil
}

func closeFiles(files []*os.File) error {
	var closeErrors []error
	for _, file := range files {
		if file == nil {
			continue
		}
		if closeErr := file.Close(); closeErr != nil {
			closeErrors = append(closeErrors, closeErr)
		}
	}
	return errors.Join(closeErrors...)
}

func parseRights(control []byte) ([]int, error) {
	messages, err := unix.ParseSocketControlMessage(control)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "stream handles were invalid"}}, Cause: err}
	}
	var descriptors []int
	for _, message := range messages {
		rights, err := unix.ParseUnixRights(&message)
		if err != nil {
			cause := errors.Join(err, closeDescriptors(descriptors))
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "stream handles were invalid"}}, Cause: cause}
		}
		descriptors = append(descriptors, rights...)
	}
	return descriptors, nil
}

func closeDescriptors(descriptors []int) error {
	var closeErrors []error
	for _, descriptor := range descriptors {
		if closeErr := unix.Close(descriptor); closeErr != nil {
			closeErrors = append(closeErrors, closeErr)
		}
	}
	return errors.Join(closeErrors...)
}

func retainCleanup(primary, cleanup error) error {
	if primary == nil {
		return cleanup
	}
	return diagnostic.WithRelated(primary, cleanup)
}

func validateRequest(received request) error {
	if received.Version != protocolVersion {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "vm daemon protocol version does not match", Hint: "restart vm-daemon.service so it uses the same vm executable"}
	}
	switch received.Operation {
	case deviceipc.Operation:
		if received.Device == nil {
			return devicePermission("native device attachment is missing")
		}
		return received.Device.Validate()
	case requestOperationStateList:
		if received.Target != "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "state list target must be empty"}}}
		}
		return nil
	case requestOperationStateDefault:
		if strings.TrimSpace(received.Target) == "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "default state target is required"}}}
		}
		return nil
	case requestOperationStateRemove:
		if strings.TrimSpace(received.Target) == "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "state removal ID is required"}}}
		}
		return nil
	case requestOperationCommand:
	default:
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "operation is unsupported"}}}
	}
	if err := received.Configuration.validate(); err != nil {
		return err
	}
	// The in-process CLI authorizes the resolved urfave Action. This boundary
	// validates transport data before the request goroutine starts.
	if !filepath.IsAbs(received.Directory) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon working directory is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: received.Directory}, {Label: "expected", Value: "an absolute directory path"}}}
	}
	if !filepath.IsAbs(received.StateDir) || filepath.Clean(received.StateDir) != received.StateDir {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon state directory is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: received.StateDir}, {Label: "expected", Value: "a clean absolute directory path"}}}
	}
	info, err := os.Stat(received.Directory)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon working directory cannot be accessed", Fields: []diagnostic.Field{{Label: "expected path", Value: received.Directory}}, Cause: err}
	}
	if !info.IsDir() {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon working directory is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: received.Directory}, {Label: "expected", Value: "a directory"}}}
	}
	for _, entry := range received.Environment {
		if strings.IndexByte(entry, 0) >= 0 || !strings.Contains(entry, "=") {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon environment is invalid", Fields: []diagnostic.Field{{Label: "expected", Value: "NAME=VALUE entries without NUL bytes"}}}
		}
	}
	return nil
}

func verifyPeerUID(connection *net.UnixConn, expected int) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon caller identity cannot be inspected", Cause: err}
	}
	var credential *unix.Ucred
	var credentialErr error
	if err := raw.Control(func(descriptor uintptr) {
		credential, credentialErr = unix.GetsockoptUcred(int(descriptor), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon caller identity cannot be inspected", Cause: err}
	}
	if credentialErr != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon caller identity cannot be inspected", Cause: credentialErr}
	}
	if credential == nil || int(credential.Uid) != expected {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon request was denied", Fields: []diagnostic.Field{{Label: "expected user ID", Value: fmt.Sprint(expected)}}}
	}
	return nil
}

func acquireRuntimeLock(path string) (*os.File, error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the caller supplies the validated per-user runtime lock path
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon runtime lock cannot be opened", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	if err := lock.Chmod(0o600); err != nil {
		return nil, diagnostic.WithRelated(&diagnostic.Error{Code: diagnostic.CodePermission, Summary: "vm daemon runtime lock cannot be protected", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}, lock.Close())
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		code := diagnostic.CodeUnavailable
		summary := "vm daemon runtime lock cannot be acquired"
		hint := "inspect the user service and retry"
		if errors.Is(err, unix.EWOULDBLOCK) {
			code, summary, hint = diagnostic.CodeConflict, "vm daemon is already running", "use 'systemctl --user status vm-daemon.service' to inspect it"
		}
		return nil, diagnostic.WithRelated(&diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: hint, Cause: err}, lock.Close())
	}
	return lock, nil
}

func releaseRuntimeLock(lock *os.File) error {
	return errors.Join(unix.Flock(int(lock.Fd()), unix.LOCK_UN), lock.Close())
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon socket cannot be inspected", Fields: []diagnostic.Field{{Label: "expected socket", Value: path}}, Cause: err}
	}
	if info.Mode()&os.ModeSocket == 0 {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "vm daemon socket path is occupied", Fields: []diagnostic.Field{{Label: "expected socket", Value: path}, {Label: "found", Value: "a non-socket filesystem entry"}}, Hint: "move the conflicting entry and restart vm-daemon.service"}
	}
	if err := os.Remove(path); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "stale vm daemon socket cannot be removed", Fields: []diagnostic.Field{{Label: "expected socket", Value: path}}, Cause: err}
	}
	return nil
}
