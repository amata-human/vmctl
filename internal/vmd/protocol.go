// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"errors"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const (
	protocolVersion              = deviceipc.DaemonProtocolVersion
	maximumPacketBytes           = 1 << 20
	requestOperationCommand      = ""
	requestOperationStateList    = "state-list"
	requestOperationStateDefault = "state-default"
	requestOperationStateRemove  = "state-remove"
)

type request struct {
	Device        *deviceipc.Attachment `json:"device,omitempty"`
	Version       int                   `json:"version"`
	Operation     string                `json:"operation,omitempty"`
	Target        string                `json:"target,omitempty"`
	Arguments     []string              `json:"arguments"`
	Directory     string                `json:"directory"`
	Environment   []string              `json:"environment"`
	StateDir      string                `json:"state_directory"`
	Configuration configurationSnapshot `json:"configuration"`
}

type response struct {
	Version  int               `json:"version"`
	ExitCode int               `json:"exit_code"`
	Error    *wireError        `json:"error,omitempty"`
	States   []RegisteredState `json:"states,omitempty"`
}

type wireError struct {
	Code        diagnostic.Code    `json:"code"`
	Summary     string             `json:"summary"`
	Fields      []diagnostic.Field `json:"fields,omitempty"`
	Hint        string             `json:"hint,omitempty"`
	SystemError string             `json:"system_error,omitempty"`
}

func encodeError(err error) *wireError {
	if err == nil {
		return nil
	}
	if structured := diagnostic.Primary(err); structured != nil {
		encoded := &wireError{Code: structured.Code, Summary: structured.Summary, Fields: structured.Fields, Hint: structured.Hint}
		if structured.Hint == "" && structured.Cause != nil && !structured.CauseSensitive {
			encoded.SystemError = structured.Cause.Error()
		}
		return encoded
	}
	return &wireError{Code: diagnostic.CodeInternal, Summary: err.Error()}
}

func (e *wireError) diagnostic() error {
	if e == nil {
		return nil
	}
	var cause error
	if e.SystemError != "" {
		cause = errors.New(e.SystemError)
	}
	return &diagnostic.Error{Code: e.Code, Summary: e.Summary, Fields: e.Fields, Hint: e.Hint, Cause: cause}
}
