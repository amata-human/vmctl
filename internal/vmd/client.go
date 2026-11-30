// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"golang.org/x/sys/unix"
)

type Client struct {
	SocketPath     string
	StateDirectory string
	Config         vmdconfig.VMDConfig
	Getwd          func() (string, error)
	Environ        func() []string
}

func NewClient() *Client {
	return &Client{Config: vmdconfig.Default(), Getwd: os.Getwd, Environ: os.Environ}
}

func (c *Client) Execute(ctx context.Context, arguments []string, stdin, stdout, stderr *os.File) (exitCode int, returnErr error) {
	snapshot, err := newConfigurationSnapshot(c.Config)
	if err != nil {
		return 1, err
	}
	directory, err := c.currentDirectory()
	if err != nil {
		return 1, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "command working directory cannot be determined", Cause: err}
	}
	result, err := c.exchange(ctx, request{
		Version: protocolVersion, Arguments: arguments, Directory: directory,
		Environment: c.environment(), StateDir: c.StateDirectory, Configuration: snapshot,
	}, []*os.File{stdin, stdout, stderr})
	if err != nil {
		return 1, err
	}
	if result.Error != nil {
		return result.ExitCode, result.Error.diagnostic()
	}
	return result.ExitCode, nil
}

func (c *Client) States(ctx context.Context) ([]RegisteredState, error) {
	result, err := c.exchange(ctx, request{Version: protocolVersion, Operation: requestOperationStateList}, nil)
	if err != nil {
		return nil, err
	}
	if result.Error != nil {
		return nil, result.Error.diagnostic()
	}
	if result.ExitCode != 0 {
		return nil, invalidStateManagementResponse("state list response had a nonzero exit status without an error")
	}
	return result.States, nil
}

func (c *Client) SetDefaultState(ctx context.Context, target string) (RegisteredState, error) {
	if !filepath.IsAbs(target) && strings.ContainsRune(target, filepath.Separator) {
		directory, err := c.currentDirectory()
		if err != nil {
			return RegisteredState{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "command working directory cannot be determined", Cause: err}
		}
		target = filepath.Join(directory, target)
	}
	result, err := c.exchange(ctx, request{Version: protocolVersion, Operation: requestOperationStateDefault, Target: target}, nil)
	if err != nil {
		return RegisteredState{}, err
	}
	if result.Error != nil {
		return RegisteredState{}, result.Error.diagnostic()
	}
	if result.ExitCode != 0 {
		return RegisteredState{}, invalidStateManagementResponse("default state response had a nonzero exit status without an error")
	}
	if len(result.States) != 1 {
		return RegisteredState{}, invalidStateManagementResponse("default state response did not contain one state directory")
	}
	return result.States[0], nil
}

func (c *Client) RemoveState(ctx context.Context, id string) (RegisteredState, error) {
	result, err := c.exchange(ctx, request{Version: protocolVersion, Operation: requestOperationStateRemove, Target: id}, nil)
	if err != nil {
		return RegisteredState{}, err
	}
	if result.Error != nil {
		return RegisteredState{}, result.Error.diagnostic()
	}
	if result.ExitCode != 0 {
		return RegisteredState{}, invalidStateManagementResponse("state removal response had a nonzero exit status without an error")
	}
	if len(result.States) != 1 {
		return RegisteredState{}, invalidStateManagementResponse("state removal response did not contain one state directory")
	}
	return result.States[0], nil
}

func invalidStateManagementResponse(reason string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon response violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: reason}}}
}

func (c *Client) exchange(ctx context.Context, requested request, streams []*os.File) (result response, returnErr error) {
	config := c.Config
	if config == (vmdconfig.VMDConfig{}) {
		config = vmdconfig.Default()
	}
	if err := config.Validate(); err != nil {
		return response{}, err
	}
	requestCtx, cancelRequest := context.WithTimeout(ctx, config.RequestTimeout)
	defer cancelRequest()
	ctx = requestCtx
	socketPath := c.SocketPath
	if socketPath == "" {
		var err error
		socketPath, err = RuntimeSocketPath()
		if err != nil {
			return response{}, err
		}
	}
	payload, err := json.Marshal(requested)
	if err != nil {
		return response{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "vm daemon request cannot be encoded", Cause: err}
	}
	if len(payload) > maximumPacketBytes {
		return response{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm daemon request is too large", Fields: []diagnostic.Field{{Label: "maximum size", Value: "1 MiB"}}}
	}
	address := &net.UnixAddr{Name: socketPath, Net: "unixpacket"}
	connection, err := net.DialUnix("unixpacket", nil, address)
	if err != nil {
		code := diagnostic.CodeUnavailable
		if errors.Is(err, os.ErrPermission) {
			code = diagnostic.CodePermission
		}
		return response{}, &diagnostic.Error{
			Code: code, Summary: "vm daemon is unavailable",
			Fields: []diagnostic.Field{{Label: "expected socket", Value: socketPath}},
			Hint:   "run 'vm setup' as the current user, then retry", Cause: err,
		}
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			cleanup := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon connection could not be closed", Fields: []diagnostic.Field{{Label: "socket", Value: socketPath}}, Cause: closeErr}
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()
	stopCancellation := context.AfterFunc(ctx, func() {
		if deadlineErr := connection.SetDeadline(time.Now()); deadlineErr != nil && !errors.Is(deadlineErr, net.ErrClosed) {
			log.Printf("vm daemon client: interrupt request wait: %v", deadlineErr)
		}
	})
	defer stopCancellation()

	written, controlWritten, expectedControl, err := writeRequest(connection, payload, streams)
	if err != nil || written != len(payload) || controlWritten != expectedControl {
		if err == nil {
			err = io.ErrShortWrite
		}
		if ctxErr := context.Cause(ctx); ctxErr != nil {
			return response{}, ctxErr
		}
		return response{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon request could not be sent", Fields: []diagnostic.Field{{Label: "socket", Value: socketPath}}, Hint: "check the user service with 'systemctl --user status vm-daemon.service'", Cause: err}
	}

	responsePacket := make([]byte, maximumPacketBytes+1)
	count, _, flags, _, err := connection.ReadMsgUnix(responsePacket, nil)
	if err != nil {
		if ctxErr := context.Cause(ctx); ctxErr != nil {
			return response{}, ctxErr
		}
		return response{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon response could not be received", Fields: []diagnostic.Field{{Label: "socket", Value: socketPath}}, Hint: "check the user service with 'systemctl --user status vm-daemon.service'", Cause: err}
	}
	if flags&unix.MSG_TRUNC != 0 {
		return response{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon response violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "response packet was truncated"}}}
	}
	if err := json.Unmarshal(responsePacket[:count], &result); err != nil {
		return response{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon response violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "response was not valid JSON"}}, Cause: err}
	}
	if result.Version != protocolVersion {
		return response{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "vm daemon protocol version does not match", Fields: []diagnostic.Field{{Label: "socket", Value: socketPath}}, Hint: "restart vm-daemon.service so it uses the same vm executable"}
	}
	if result.ExitCode < 0 || result.ExitCode > 255 {
		return response{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon response violated the protocol", Fields: []diagnostic.Field{{Label: "reason", Value: "exit status was outside 0 through 255"}}}
	}
	return result, nil
}

func writeRequest(connection *net.UnixConn, payload []byte, streams []*os.File) (written, controlWritten, expectedControl int, returnErr error) {
	if len(streams) == 0 {
		written, returnErr = connection.Write(payload)
		return written, 0, 0, returnErr
	}
	if len(streams) != 3 || streams[0] == nil || streams[1] == nil || streams[2] == nil {
		return 0, 0, 0, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "vm daemon request streams are invalid"}
	}
	rights := unix.UnixRights(int(streams[0].Fd()), int(streams[1].Fd()), int(streams[2].Fd()))
	written, controlWritten, returnErr = connection.WriteMsgUnix(payload, rights, nil)
	return written, controlWritten, len(rights), returnErr
}

func (c *Client) currentDirectory() (string, error) {
	getwd := c.Getwd
	if getwd == nil {
		getwd = os.Getwd
	}
	directory, err := getwd()
	if err != nil {
		return "", err
	}
	return filepath.Abs(directory)
}

func (c *Client) environment() []string {
	environ := c.Environ
	if environ == nil {
		environ = os.Environ
	}
	return environ()
}
