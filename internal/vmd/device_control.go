// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type deviceControlExecutor interface {
	ControlDevice(context.Context, string, string, string, func(context.Context) error, vmdconfig.VMDConfig) (device.ChipState, io.ReadWriteCloser, error)
}

func (s *Server) deviceControl(ctx context.Context, scope deviceScope, port, action string) (snapshot device.ChipState, console io.ReadWriteCloser, returnErr error) {
	executor, ok := s.devices.executor.(deviceControlExecutor)
	if !ok {
		return snapshot, nil, deviceFailure("device lifecycle executor is unavailable", nil)
	}
	returnErr = s.withDeviceGrant(ctx, scope, port, action, func(ctx context.Context, target string, authorize func(context.Context) error, config vmdconfig.VMDConfig) error {
		var err error
		snapshot, console, err = executor.ControlDevice(ctx, scope.attachment.Directory, target, action, authorize, config)
		return err
	})
	if returnErr != nil && console != nil {
		returnErr = errors.Join(returnErr, console.Close())
		console = nil
	}
	return
}

func (s *Server) controlDevice(ctx context.Context, scope deviceScope, port, action string) (*device.ChipState, error) {
	state, _, err := s.deviceControl(ctx, scope, port, action)
	if err != nil {
		return nil, err
	}
	return &state, nil
}

// A console connection carries only bounded console packets. It is independent
// of the command channel, so a blocked serial peer cannot prevent reset. The
// daemon rechecks source authority, binding identity, and target generation;
// disconnecting a device never leaves an unauthenticated console descriptor.
func (s *Server) serveDeviceConsole(ctx context.Context, wire *deviceipc.Stream, conn net.Conn, scope deviceScope, port string, requests <-chan deviceipc.Message) (returnErr error) {
	state, console, err := s.deviceControl(ctx, scope, port, "console")
	if err != nil {
		return wire.Send(deviceipc.Message{Method: "console", Error: deviceipc.Error(err)})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	interrupt := deviceipc.Interrupt(ctx, conn)
	defer func() { returnErr = errors.Join(returnErr, interrupt()) }()
	// Closing serial and interrupting IPC unblock both relay directions before join.
	stopResult := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { stopResult <- console.Close() })
	defer func() {
		cancel()
		if stop() {
			returnErr = errors.Join(returnErr, console.Close())
		} else {
			returnErr = errors.Join(returnErr, <-stopResult)
		}
	}()
	if err := wire.Send(deviceipc.Message{Method: "console", State: &state}); err != nil {
		return err
	}

	results := make(chan error, 2)
	relay := func(operation func() error) {
		err := operation()
		if ctx.Err() != nil {
			err = nil
		}
		results <- err
	}
	go relay(func() error {
		buf := make([]byte, 4096)
		for {
			n, err := console.Read(buf)
			if n > 0 {
				if sendErr := wire.Send(deviceipc.Message{Method: "console_data", Data: buf[:n]}); sendErr != nil {
					return sendErr
				}
			}
			if err != nil {
				return deviceFailure("device chip console ended", err)
			}
		}
	})
	go relay(func() error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case request := <-requests:
				if request.Method != "console_data" || len(request.Data) == 0 || len(request.Data) > 4096 {
					return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device console packet is invalid"}
				}
				n, err := console.Write(request.Data)
				if err != nil {
					return deviceFailure("device chip console input failed", err)
				}
				if n != len(request.Data) {
					return deviceFailure("device chip console input failed", io.ErrShortWrite)
				}
			}
		}
	})
	remaining := 2
	defer func() {
		cancel()
		for range remaining {
			returnErr = errors.Join(returnErr, <-results)
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	end := func(err error) error {
		if deadlineErr := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); deadlineErr != nil {
			return errors.Join(err, deviceFailure("device console cannot be interrupted", deadlineErr))
		}
		return wire.Send(deviceipc.Message{Method: "ended", Error: deviceipc.Error(err)})
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-results:
			remaining--
			if ctx.Err() != nil {
				return nil
			}
			return end(err)
		case <-tick.C:
			err := s.withDeviceGrant(ctx, scope, port, "console", func(ctx context.Context, target string, authorize func(context.Context) error, config vmdconfig.VMDConfig) (returnErr error) {
				if err := authorize(ctx); err != nil {
					return err
				}
				store, release, err := s.devices.open(scope.attachment.Directory, config)
				if err != nil {
					return err
				}
				defer func() { returnErr = errors.Join(returnErr, release()) }()
				machine, err := store.Resolve(ctx, target)
				if err != nil {
					return err
				}
				if machine.Runtime == nil || machine.Runtime.Generation != state.Generation {
					return deviceFailure("device chip console runtime changed", nil)
				}
				return nil
			})
			if err != nil {
				return end(err)
			}
		}
	}
}
