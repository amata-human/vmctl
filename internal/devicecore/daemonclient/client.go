// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package daemonclient supplies scoped vmd capabilities to native attachments.
package daemonclient

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"sync"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type Client struct {
	powerControl []string
	childrenMu   sync.Mutex
	children     map[*Client]struct{}
	childrenErr  error
	consoleOnly  bool
	config       deviceipc.Configuration
	grants       map[string][]string
	console      chan []byte
	stopping     chan struct{}
	conn         net.Conn
	wire         *deviceipc.Stream
	chips        []string
	observe      bool
	events       chan device.HostEvent
	replies      chan deviceipc.Message
	done         chan struct{}
	gate         chan struct{}
	watchMu      sync.Mutex
	watching     bool
	closeOnce    sync.Once
	closeErr     error
	err          error // published by closing done
}

// Open authenticates one runtime attachment. It never reconnects or replays
// power requests: a new attachment is a new policy lifetime.
func Open(ctx context.Context, config deviceipc.Configuration) (*Client, error) {
	return open(ctx, config, false)
}
func open(ctx context.Context, config deviceipc.Configuration, consoleOnly bool) (_ *Client, returnErr error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unixpacket", config.Socket)
	if err != nil {
		return nil, failure("device daemon cannot be reached", err)
	}
	c := &Client{consoleOnly: consoleOnly, config: config, console: make(chan []byte, 1), stopping: make(chan struct{}), conn: conn, wire: deviceipc.New(conn), events: make(chan device.HostEvent, 32), replies: make(chan deviceipc.Message, 1), done: make(chan struct{}), gate: make(chan struct{}, 1)}
	interrupt := deviceipc.Interrupt(ctx, conn)
	defer func() {
		returnErr = errors.Join(returnErr, interrupt(), ctx.Err())
		if returnErr != nil {
			returnErr = errors.Join(returnErr, c.closeTransport())
		}
	}()
	if err := c.wire.Send(deviceipc.Message{Version: deviceipc.DaemonProtocolVersion, Operation: deviceipc.Operation, Device: &config.Attachment}); err != nil {
		return nil, err
	}
	hello, err := c.wire.Receive()
	if err != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	if err := hello.Error.Err(); err != nil {
		return nil, err
	}
	if hello.Method != "attached" {
		return nil, failure("device daemon returned an invalid attachment", nil)
	}
	c.chips, c.observe, c.grants, c.powerControl = hello.Chips, hello.Observe, hello.Grants, hello.PowerControl
	go c.read()
	return c, nil
}

func (c *Client) read() {
	var result error
	defer func() {
		transportErr := c.closeTransport()
		c.childrenErr = c.closeChildren()
		c.err = errors.Join(result, transportErr, c.childrenErr)
		close(c.done)
	}()
	for {
		m, err := c.wire.Receive()
		if err != nil {
			result = err
			return
		}
		switch m.Method {
		case "host":
			if c.consoleOnly {
				continue
			}
			if !c.observe || (m.Event != device.HostPowerOn && m.Event != device.HostReset) {
				result = failure("device daemon returned an invalid host event", nil)
				return
			}
			select {
			case c.events <- m.Event:
			default:
				result = failure("device host event queue is full", nil)
				return
			}
		case "console_data":
			if len(m.Data) == 0 || len(m.Data) > 4096 {
				result = failure("device daemon returned an invalid console packet", nil)
				return
			}
			select {
			case c.console <- m.Data:
			case <-c.stopping:
				return
			}
		case "ensure_on", "reset", "power_off", "observe_state", "console", "boot", "boot_data", "boot_done":
			select {
			case c.replies <- m:
			default:
				result = failure("device daemon returned an unexpected power response", nil)
				return
			}
		case "ended":
			result = m.Error.Err()
			if result == nil {
				result = failure("device host observation ended", nil)
			}
			return
		default:
			result = failure("device daemon returned an unsupported message", nil)
			return
		}
	}
}

func (c *Client) closeTransport() error {
	c.closeOnce.Do(func() {
		close(c.stopping)
		if err := c.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			c.closeErr = failure("device daemon connection cannot be closed", err)
		}
	})
	return c.closeErr
}
func (c *Client) Close() error {
	err := c.closeTransport()
	<-c.done
	return errors.Join(err, c.childrenErr)
}

func (c *Client) Chip(port string) (device.ChipPower, error) {
	if !slices.Contains(c.chips, port) && !slices.Contains(c.grants[port], "console") && !slices.Contains(c.grants[port], "reset") && !slices.Contains(c.grants[port], "observe_state") {
		return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device chip power is not granted", Fields: []diagnostic.Field{{Label: "port", Value: port}}}
	}
	return chip{c, port}, nil
}

func (c *Client) WatchHost(ctx context.Context, notify func(context.Context, device.HostEvent) error) (returnErr error) {
	c.watchMu.Lock()
	if c.watching || !c.observe || notify == nil {
		c.watchMu.Unlock()
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device host observation is unavailable"}
	}
	c.watching = true
	c.watchMu.Unlock()
	defer func() { returnErr = errors.Join(returnErr, c.Close()) }()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return c.err
		case event := <-c.events:
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := notify(ctx, event); err != nil {
				return err
			}
		}
	}
}

type chip struct {
	client *Client
	port   string
}

func (p chip) EnsureOn(ctx context.Context) error { _, err := p.request(ctx, "ensure_on"); return err }
func (p chip) Reset(ctx context.Context) error    { _, err := p.request(ctx, "reset"); return err }
func (p chip) PowerOff(ctx context.Context) error { _, err := p.request(ctx, "power_off"); return err }
func (p chip) State(ctx context.Context) (device.ChipState, error) {
	m, err := p.request(ctx, "observe_state")
	if err != nil {
		return device.ChipState{}, err
	}
	if m.State == nil {
		return device.ChipState{}, failure("device daemon returned no chip state", nil)
	}
	return *m.State, nil
}
func (p chip) request(ctx context.Context, method string) (message deviceipc.Message, returnErr error) {
	c := p.client
	powerOperation := method == "ensure_on" || method == "reset" || method == "power_off" || method == "observe_state" || method == "boot"
	if !slices.Contains(c.grants[p.port], method) && !(method == "ensure_on" && slices.Contains(c.chips, p.port)) && !(powerOperation && slices.Contains(c.powerControl, p.port)) {
		return message, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device chip capability is not granted", Fields: []diagnostic.Field{{Label: "port", Value: p.port}, {Label: "capability", Value: method}}}
	}
	select {
	case <-ctx.Done():
		return message, ctx.Err()
	case <-c.done:
		return message, c.err
	case c.gate <- struct{}{}:
	}
	defer func() { <-c.gate }()
	if err := ctx.Err(); err != nil {
		return message, err
	}
	interrupt := deviceipc.Interrupt(ctx, c.conn)
	defer func() {
		returnErr = errors.Join(returnErr, interrupt())
		if ctx.Err() != nil {
			returnErr = errors.Join(ctx.Err(), returnErr, c.Close())
		}
	}()
	if err := c.wire.Send(deviceipc.Message{Method: method, Port: p.port}); err != nil {
		return message, err
	}
	select {
	case <-ctx.Done():
		return message, ctx.Err()
	case <-c.done:
		return message, c.err
	case m := <-c.replies:
		if m.Method != method {
			return message, failure("device daemon returned a mismatched response", nil)
		}
		return m, m.Error.Err()
	}
}

func failure(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Cause: cause}
}

// Console uses a separate authenticated attachment with bounded queues. Closing
// the stream releases the daemon lease; no power requests share its backpressure.
func (p chip) Console(ctx context.Context) (io.ReadWriteCloser, error) {
	c, err := open(ctx, p.client.config, true)
	if err != nil {
		return nil, err
	}
	if _, err := (chip{c, p.port}).request(ctx, "console"); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	if err := p.client.addChild(c); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	stream := &consoleStream{client: c, parent: p.client}
	stream.stop = context.AfterFunc(ctx, func() { stream.close() })
	return stream, nil
}

type consoleStream struct {
	client    *Client
	parent    *Client
	pending   []byte
	readMu    sync.Mutex
	writeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
	stop      func() bool
}

func (s *consoleStream) Read(p []byte) (int, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if len(s.pending) == 0 {
		select {
		case s.pending = <-s.client.console:
		case <-s.client.done:
			return 0, s.client.err
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}
func (s *consoleStream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n := 0
	for len(p) > 0 {
		count := min(len(p), 4096)
		if err := s.client.wire.Send(deviceipc.Message{Method: "console_data", Data: p[:count]}); err != nil {
			return n, err
		}
		n += count
		p = p[count:]
	}
	return n, nil
}
func (s *consoleStream) close() {
	s.closeOnce.Do(func() {
		s.closeErr = s.client.Close()
		s.parent.childrenMu.Lock()
		delete(s.parent.children, s.client)
		s.parent.childrenMu.Unlock()
	})
}
func (s *consoleStream) Close() error {
	if s.stop != nil {
		s.stop()
	}
	s.close()
	return s.closeErr
}

func (c *Client) closeChildren() (returnErr error) {
	c.childrenMu.Lock()
	children := c.children
	c.children = nil
	c.childrenMu.Unlock()
	for child := range children {
		returnErr = errors.Join(returnErr, child.Close())
	}
	return returnErr
}
