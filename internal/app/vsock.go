// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"io"
	"net"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type DialVsock func(context.Context, uint32, uint32) (net.Conn, error)
type ConnectVsock func(context.Context, ConnectVsockRequest) (ConnectVsockResponse, error)

type ConnectVsockRequest struct {
	CID       uint32
	Port      uint32
	CIDLabel  string
	PortLabel string
	Input     io.Reader
	Output    io.Writer
}

type ConnectVsockResponse struct{}

type VsockService struct {
	Connect ConnectVsock
}

func NewVsockService(dial DialVsock, configs ...vmdconfig.VMDConfig) VsockService {
	if dial == nil {
		return VsockService{}
	}
	config := vmdconfig.Default()
	if len(configs) > 0 {
		config = normalizedVMDConfig(configs[0])
	}
	return VsockService{Connect: func(ctx context.Context, request ConnectVsockRequest) (_ ConnectVsockResponse, returnErr error) {
		dialCtx, cancelDial := context.WithTimeout(ctx, config.RuntimeControlTimeout)
		connection, err := dial(dialCtx, request.CID, request.Port)
		cancelDial()
		if err != nil {
			return ConnectVsockResponse{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vsock endpoint could not be connected", Fields: []diagnostic.Field{{Label: "CID", Value: request.CIDLabel}, {Label: "port", Value: request.PortLabel}}, Cause: err}
		}
		closeResult := make(chan error, 1)
		stopCancellation := context.AfterFunc(ctx, func() {
			closeResult <- connection.Close()
		})
		defer func() {
			var closeErr error
			if stopCancellation() {
				closeErr = connection.Close()
			} else {
				closeErr = <-closeResult
			}
			if closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
				cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vsock connection could not be closed", Fields: []diagnostic.Field{{Label: "CID", Value: request.CIDLabel}, {Label: "port", Value: request.PortLabel}}, Cause: closeErr}
				if returnErr == nil {
					returnErr = cleanup
				} else {
					returnErr = diagnostic.WithRelated(returnErr, cleanup)
				}
			}
		}()
		writeDone := make(chan error, 1)
		go func() {
			_, copyErr := io.Copy(connection, request.Input)
			writeDone <- copyErr
		}()
		if _, err := io.Copy(request.Output, connection); err != nil {
			if cancellationErr := context.Cause(ctx); cancellationErr != nil {
				return ConnectVsockResponse{}, cancellationErr
			}
			return ConnectVsockResponse{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vsock stream failed", Fields: []diagnostic.Field{{Label: "direction", Value: "guest to standard output"}}, Cause: err}
		}
		if cancellationErr := context.Cause(ctx); cancellationErr != nil {
			return ConnectVsockResponse{}, cancellationErr
		}
		select {
		case err := <-writeDone:
			if err != nil {
				return ConnectVsockResponse{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vsock stream failed", Fields: []diagnostic.Field{{Label: "direction", Value: "standard input to guest"}}, Cause: err}
			}
		default:
		}
		return ConnectVsockResponse{}, nil
	}}
}
