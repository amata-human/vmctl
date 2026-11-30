// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package deviceipc owns the private device protocol on vmd's command socket.
package deviceipc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

const DaemonProtocolVersion = 7
const Operation = "device"
const BootChunkBytes = 32 << 10

type Attachment struct {
	Directory  string `json:"state_directory"`
	DeviceID   string `json:"device_id"`
	Port       string `json:"port"`
	Generation string `json:"generation"`
}

type Configuration struct {
	Socket string `json:"socket"`
	Attachment
}

func (a Attachment) Validate() error {
	if !filepath.IsAbs(a.Directory) || a.DeviceID == "" || a.Port == "" || a.Generation == "" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native device attachment is invalid"}
	}
	return nil
}

func (c Configuration) Validate(port string) error {
	if !filepath.IsAbs(c.Socket) || c.Port != port {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native device daemon configuration is invalid"}
	}
	return c.Attachment.Validate()
}

type Message struct {
	Boot         *device.BootMedia   `json:"boot,omitempty"`
	PowerControl []string            `json:"power_control,omitempty"`
	Version      int                 `json:"version,omitempty"`
	Operation    string              `json:"operation,omitempty"`
	Device       *Attachment         `json:"device,omitempty"`
	Method       string              `json:"method,omitempty"`
	Grants       map[string][]string `json:"grants,omitempty"`
	State        *device.ChipState   `json:"state,omitempty"`
	Data         []byte              `json:"data,omitempty"`
	Chips        []string            `json:"chips,omitempty"`
	Observe      bool                `json:"observe,omitempty"`
	Port         string              `json:"port,omitempty"`
	Event        device.HostEvent    `json:"event,omitempty"`
	Error        *Fault              `json:"error,omitempty"`
}

type Fault struct {
	Code        diagnostic.Code    `json:"code"`
	Summary     string             `json:"summary"`
	Fields      []diagnostic.Field `json:"fields,omitempty"`
	Hint        string             `json:"hint,omitempty"`
	SystemError string             `json:"system_error,omitempty"`
}

func Error(err error) *Fault {
	if err == nil {
		return nil
	}
	d := diagnostic.Primary(err)
	if d == nil {
		return &Fault{Code: diagnostic.CodeUnavailable, Summary: err.Error()}
	}
	f := &Fault{Code: d.Code, Summary: d.Summary, Fields: d.Fields, Hint: d.Hint}
	if d.Cause != nil && !d.CauseSensitive {
		f.SystemError = d.Cause.Error()
	}
	return f
}

func (f *Fault) Err() error {
	if f == nil {
		return nil
	}
	var cause error
	if f.SystemError != "" {
		cause = errors.New(f.SystemError)
	}
	return &diagnostic.Error{Code: f.Code, Summary: f.Summary, Fields: f.Fields, Hint: f.Hint, Cause: cause}
}

// Stream preserves unixpacket boundaries and serializes concurrent responses
// and host notifications. It has exactly one reader.
type Stream struct {
	conn net.Conn
	mu   sync.Mutex
}

func New(conn net.Conn) *Stream { return &Stream{conn: conn} }
func (s *Stream) Send(m Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.Marshal(m)
	if err != nil {
		return failure("device daemon message cannot be encoded", err)
	}
	n, err := s.conn.Write(data)
	if err != nil {
		return failure("device daemon message cannot be sent", err)
	}
	if n != len(data) {
		return failure("device daemon message cannot be sent", io.ErrShortWrite)
	}
	return nil
}
func (s *Stream) Receive() (Message, error) {
	var m Message
	data := make([]byte, 64<<10)
	n, err := s.conn.Read(data)
	if err != nil {
		return m, failure("device daemon connection ended", err)
	}
	if n == len(data) {
		return m, failure("device daemon message is too large", nil)
	}
	if err := json.Unmarshal(data[:n], &m); err != nil {
		return m, failure("device daemon message is invalid", err)
	}
	return m, nil
}

// Interrupt unblocks socket I/O on cancellation. The caller joins its cleanup
// error with the operation result; it does not close a caller-owned connection.
func Interrupt(ctx context.Context, conn net.Conn) func() error {
	done := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { done <- conn.SetDeadline(time.Now()) })
	return func() error {
		if stop() {
			return nil
		}
		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			return failure("device daemon connection cannot be interrupted", err)
		}
		return nil
	}
}

func failure(summary string, err error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Cause: err}
}
