// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmd

import (
	"context"
	"io"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type deviceBootExecutor interface {
	BootDeviceMedia(context.Context, string, string, func(context.Context) error, domain.Volume, io.Reader, vmdconfig.VMDConfig) error
}

func (s *Server) serveDeviceBoot(ctx context.Context, wire *deviceipc.Stream, scope deviceScope, request deviceipc.Message, requests <-chan deviceipc.Message) error {
	upload := &deviceBootReader{ctx: ctx, wire: wire, requests: requests}
	operationErr := func() error {
		executor, ok := s.devices.executor.(deviceBootExecutor)
		if !ok {
			return deviceFailure("device boot executor is unavailable", nil)
		}
		if request.Boot == nil || request.Boot.SizeBytes <= 0 || request.Boot.SizeBytes > 4<<30 || len(request.Boot.SHA256) != 64 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device boot media declaration is invalid"}
		}
		return s.withDeviceGrant(ctx, scope, request.Port, "boot", func(ctx context.Context, target string, authorize func(context.Context) error, config vmdconfig.VMDConfig) error {
			owner := domain.Volume{OwnerTargetID: target, ContentSHA256: request.Boot.SHA256, SizeBytes: request.Boot.SizeBytes, OwnerDevice: &domain.DeviceMediaOwner{DeviceID: scope.device.ID, Port: request.Port, Epoch: scope.device.LifecycleEpoch}}
			for _, p := range scope.device.Ports {
				if p.Name == request.Port {
					owner.OwnerDevice.BindingID = p.BindingID
				}
			}
			upload.ctx = ctx
			return executor.BootDeviceMedia(ctx, scope.attachment.Directory, target, authorize, owner, upload, config)
		})
	}()
	method := "boot"
	if upload.ready {
		method = "boot_done"
	}
	if err := wire.Send(deviceipc.Message{Method: method, Error: deviceipc.Error(operationErr)}); err != nil {
		return err
	}
	// Keep the reply readable until its client closes the dedicated channel.
	// The caller's receiver observes EOF and cancels ctx.
	select {
	case <-ctx.Done():
		return nil
	case <-requests:
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device boot channel received data after completion"}
	}
}

type deviceBootReader struct {
	ctx          context.Context
	wire         *deviceipc.Stream
	requests     <-chan deviceipc.Message
	ready, ended bool
	pending      []byte
}

func (r *deviceBootReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.ended {
		return 0, io.EOF
	}
	if !r.ready {
		if err := r.wire.Send(deviceipc.Message{Method: "boot"}); err != nil {
			return 0, err
		}
		r.ready = true
	}
	if len(r.pending) == 0 {
		var request deviceipc.Message
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case request = <-r.requests:
		}
		switch request.Method {
		case "boot_data":
			if len(request.Data) == 0 || len(request.Data) > deviceipc.BootChunkBytes {
				return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device boot packet is invalid"}
			}
			r.pending = request.Data
		case "boot_commit":
			if len(request.Data) != 0 {
				return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device boot commit contains unexpected data"}
			}
			r.ended = true
			return 0, io.EOF
		default:
			return 0, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device boot stream message is invalid"}
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) == 0 {
		if err := r.wire.Send(deviceipc.Message{Method: "boot_data"}); err != nil {
			return n, err
		}
	}
	return n, nil
}
