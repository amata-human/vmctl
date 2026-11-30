// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type unixDialer interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}

type GuestAgentProvider struct {
	PollInterval time.Duration
	Dialer       unixDialer
}

type agentResponse struct {
	Return json.RawMessage `json:"return"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error"`
}

func (p GuestAgentProvider) Check(ctx context.Context, machine domain.Machine, spec domain.ProbeSpec) (domain.ProbeObservation, error) {
	if machine.Runtime == nil || machine.Runtime.GuestAgentPath == "" {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "QEMU guest agent transport is not exposed"}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent transport is not exposed",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "run 'vm inspect " + machine.Name + "' to check the guest-agent transport",
			Cause:  classifyProviderFailure(ErrDependencyUnavailable, nil),
		}
	}
	if len(spec.Command) == 0 {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "guest-agent probe has no command"}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "QEMU guest agent probe has no command",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "configure a command for the guest-agent probe and retry",
			Cause:  classifyProviderFailure(ErrInvalidConfiguration, nil),
		}
	}
	dialer := p.Dialer
	if dialer == nil {
		dialer = &net.Dialer{}
	}
	conn, err := dialer.DialContext(ctx, "unix", machine.Runtime.GuestAgentPath)
	if err != nil {
		detail, cause := connectionReason(ctx, err)
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: detail}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent transport could not be opened", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: machine.Runtime.GuestAgentPath}}, Cause: classifyProviderFailure(ErrTransportUnavailable, cause)}
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			observation := domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "QEMU guest agent check setup failed"}
			failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent check could not be configured", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrDependencyUnavailable, err)}
			return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
		}
	}
	client := agentClient{conn: conn, reader: bufio.NewReader(conn)}
	if err := client.sync(); err != nil {
		observation := domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "QEMU guest agent synchronization failed"}
		failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent synchronization failed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
		return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
	}
	var info struct {
		Supported []struct {
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
		} `json:"supported_commands"`
	}
	if err := client.call("guest-info", nil, &info); err != nil {
		observation := domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "QEMU guest agent capabilities are unavailable"}
		failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent capabilities could not be read", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
		return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
	}
	for _, required := range []string{"guest-exec", "guest-exec-status"} {
		found := false
		for _, command := range info.Supported {
			if command.Name == required && command.Enabled {
				found = true
			}
		}
		if !found {
			failure := &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "required QEMU guest agent RPC is disabled",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "RPC", Value: required}},
				Hint:   "enable the required guest-agent RPC and retry",
				Cause:  classifyProviderFailure(ErrDependencyUnavailable, nil),
			}
			return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "guest agent RPC " + required + " is disabled"}, failure, conn, "QEMU guest agent connection")
		}
	}
	arguments := map[string]any{"path": spec.Command[0], "capture-output": true}
	if len(spec.Command) > 1 {
		arguments["arg"] = spec.Command[1:]
	}
	var started struct {
		PID int `json:"pid"`
	}
	if err := client.call("guest-exec", arguments, &started); err != nil {
		observation := domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "guest command was rejected"}
		failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent rejected the probe command", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
		return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
	}
	interval := p.PollInterval
	if interval == 0 {
		interval = 100 * time.Millisecond
	}
	for {
		var status struct {
			Exited   bool   `json:"exited"`
			ExitCode int    `json:"exitcode"`
			OutData  string `json:"out-data"`
			ErrData  string `json:"err-data"`
		}
		if err := client.call("guest-exec-status", map[string]any{"pid": started.PID}, &status); err != nil {
			if ctx.Err() != nil {
				observation := domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: "host timeout; guest process may still be running"}
				failure := &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "QEMU guest agent probe timed out", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrTransportUnavailable, diagnostic.WithRelated(ctx.Err(), err))}
				return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
			}
			observation := domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "guest command status is unavailable"}
			failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU guest agent command status could not be read", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
			return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
		}
		if status.Exited {
			if status.ExitCode == 0 {
				return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeHealthy, ExitCode: &status.ExitCode, Detail: "command completed"}, nil, conn, "QEMU guest agent connection")
			}
			return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeUnhealthy, ExitCode: &status.ExitCode, Detail: fmt.Sprintf("command exited with status %d", status.ExitCode)}, nil, conn, "QEMU guest agent connection")
		}
		if !waitInterval(ctx, interval) {
			_, contextErr := probeContextReason(ctx)
			observation := domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: "host timeout; guest process may still be running"}
			failure := &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "QEMU guest agent probe timed out", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrTransportUnavailable, contextErr)}
			return closeProbeResource(observation, failure, conn, "QEMU guest agent connection")
		}
	}
}

type agentClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

func (c agentClient) sync() error {
	if _, err := c.conn.Write([]byte{0xff}); err != nil {
		return classifyProviderFailure(ErrTransportUnavailable, fmt.Errorf("guest agent synchronize: %w", err))
	}
	request, err := json.Marshal(map[string]any{"execute": "guest-sync-delimited", "arguments": map[string]any{"id": 1}})
	if err != nil {
		return classifyProviderFailure(ErrInvalidConfiguration, err)
	}
	if _, err := c.conn.Write(append(request, '\n')); err != nil {
		return classifyProviderFailure(ErrTransportUnavailable, fmt.Errorf("guest agent synchronize: %w", err))
	}
	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			return classifyProviderFailure(ErrTransportUnavailable, fmt.Errorf("guest agent synchronize: %w", err))
		}
		delimiter := bytes.LastIndexByte(line, 0xff)
		if delimiter >= 0 {
			line = line[delimiter+1:]
		}
		var response agentResponse
		if err := json.Unmarshal(line, &response); err != nil {
			if delimiter >= 0 {
				return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent synchronize response: %w", err))
			}
			continue
		}
		if delimiter < 0 {
			continue
		}
		if response.Error != nil {
			return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent synchronize: %s: %s", response.Error.Class, response.Error.Desc))
		}
		var result int
		if err := json.Unmarshal(response.Return, &result); err != nil {
			return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent synchronize result: %w", err))
		}
		if result != 1 {
			return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent synchronize returned id %d", result))
		}
		return nil
	}
}

func (c agentClient) call(command string, arguments any, result any) error {
	request := map[string]any{"execute": command}
	if arguments != nil {
		request["arguments"] = arguments
	}
	data, err := json.Marshal(request)
	if err != nil {
		return classifyProviderFailure(ErrInvalidConfiguration, err)
	}
	data = append(data, '\n')
	if _, err := c.conn.Write(data); err != nil {
		return classifyProviderFailure(ErrTransportUnavailable, fmt.Errorf("guest agent %s: %w", command, err))
	}
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		return classifyProviderFailure(ErrTransportUnavailable, fmt.Errorf("guest agent %s: %w", command, err))
	}
	for len(line) != 0 && line[0] == 0xff {
		line = line[1:]
	}
	var response agentResponse
	if err := json.Unmarshal(line, &response); err != nil {
		return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent %s response: %w", command, err))
	}
	if response.Error != nil {
		return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent %s: %s: %s", command, response.Error.Class, response.Error.Desc))
	}
	if result != nil && len(response.Return) != 0 {
		if err := json.Unmarshal(response.Return, result); err != nil {
			return classifyProviderFailure(ErrProtocolViolation, fmt.Errorf("guest agent %s result: %w", command, err))
		}
	}
	return nil
}
