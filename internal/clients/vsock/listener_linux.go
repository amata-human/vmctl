// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package vsock

import (
	"errors"
	"io"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

type Listener struct {
	mu   sync.Mutex
	file *os.File
	raw  syscall.RawConn
}

type Connection struct {
	mu      sync.Mutex
	file    *os.File
	peerCID uint32
}

type Conn interface {
	io.ReadWriteCloser
	PeerCID() uint32
	SetDeadline(time.Time) error
}

func Listen(port uint32) (*Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, listenerError("BMC power listener socket cannot be opened", port, err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		return nil, errors.Join(listenerError("BMC power listener port cannot be bound", port, err), closeDescriptor(fd))
	}
	if err := unix.Listen(fd, 128); err != nil {
		return nil, errors.Join(listenerError("BMC power listener cannot accept connections", port, err), closeDescriptor(fd))
	}
	listener, err := newListener(fd)
	if err != nil {
		return nil, listenerError("BMC power listener cannot use asynchronous I/O", port, err)
	}
	return listener, nil
}

func newListener(fd int) (*Listener, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, errors.Join(err, closeDescriptor(fd))
	}
	file := os.NewFile(uintptr(fd), "bmc-power-vsock-listener")
	if file == nil {
		return nil, errors.Join(errors.New("wrap BMC power listener file descriptor"), closeDescriptor(fd))
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &Listener{file: file, raw: raw}, nil
}

func (l *Listener) Accept() (Conn, error) {
	l.mu.Lock()
	raw := l.raw
	l.mu.Unlock()
	if raw == nil {
		return nil, io.ErrClosedPipe
	}
	accepted := -1
	var address unix.Sockaddr
	var acceptErr error
	if err := raw.Read(func(fd uintptr) bool {
		for {
			accepted, address, acceptErr = unix.Accept4(int(fd), unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
			if errors.Is(acceptErr, unix.EINTR) {
				continue
			}
			return !errors.Is(acceptErr, unix.EAGAIN) && !errors.Is(acceptErr, unix.EWOULDBLOCK)
		}
	}); err != nil {
		if l.closed() {
			return nil, io.ErrClosedPipe
		}
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power listener cannot accept a guest connection", Cause: err}
	}
	if acceptErr != nil {
		if l.closed() || errors.Is(acceptErr, unix.EBADF) || errors.Is(acceptErr, unix.EINVAL) {
			return nil, io.ErrClosedPipe
		}
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power listener cannot accept a guest connection", Cause: acceptErr}
	}
	peer, ok := address.(*unix.SockaddrVM)
	if !ok {
		closeErr := closeDescriptor(accepted)
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power peer identity violated the transport contract", Cause: errors.Join(errors.New("accepted address was not AF_VSOCK"), closeErr)}
	}
	connection, err := newConnection(accepted, peer.CID)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power connection cannot use asynchronous I/O", Cause: err}
	}
	return connection, nil
}

func (l *Listener) Close() error {
	l.mu.Lock()
	file := l.file
	l.file = nil
	l.raw = nil
	l.mu.Unlock()
	if file == nil {
		return nil
	}
	if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power listener cannot be closed", Cause: err}
	}
	return nil
}

func (l *Listener) closed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.file == nil
}

func newConnection(fd int, peerCID uint32) (*Connection, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, errors.Join(err, closeDescriptor(fd))
	}
	file := os.NewFile(uintptr(fd), "bmc-power-vsock-connection")
	if file == nil {
		return nil, errors.Join(errors.New("wrap BMC power connection file descriptor"), closeDescriptor(fd))
	}
	return &Connection{file: file, peerCID: peerCID}, nil
}

func (c *Connection) PeerCID() uint32 { return c.peerCID }

func (c *Connection) Read(payload []byte) (int, error) {
	file, err := c.openFile()
	if err != nil {
		return 0, err
	}
	count, readErr := file.Read(payload)
	if readErr == nil || errors.Is(readErr, io.EOF) {
		return count, readErr
	}
	if errors.Is(readErr, os.ErrClosed) || c.closed() {
		return count, io.ErrClosedPipe
	}
	return count, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power request cannot be read", Cause: readErr}
}

func (c *Connection) Write(payload []byte) (int, error) {
	file, err := c.openFile()
	if err != nil {
		return 0, err
	}
	count, writeErr := file.Write(payload)
	if writeErr == nil {
		return count, nil
	}
	if errors.Is(writeErr, os.ErrClosed) || c.closed() {
		return count, io.ErrClosedPipe
	}
	return count, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power response cannot be written", Cause: writeErr}
}

func (c *Connection) SetDeadline(deadline time.Time) error {
	file, err := c.openFile()
	if err != nil {
		return err
	}
	if err := file.SetDeadline(deadline); err != nil {
		if errors.Is(err, os.ErrClosed) || c.closed() {
			return io.ErrClosedPipe
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power connection deadline cannot be set", Cause: err}
	}
	return nil
}

func (c *Connection) Close() error {
	c.mu.Lock()
	file := c.file
	c.file = nil
	c.mu.Unlock()
	if file == nil {
		return nil
	}
	if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power connection cannot be closed", Cause: err}
	}
	return nil
}

func (c *Connection) openFile() (*os.File, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return nil, io.ErrClosedPipe
	}
	return c.file, nil
}

func (c *Connection) closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.file == nil
}

func closeDescriptor(fd int) error {
	if err := unix.Close(fd); err != nil && !errors.Is(err, unix.EBADF) {
		return err
	}
	return nil
}

func listenerError(summary string, port uint32, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, unix.EACCES) || errors.Is(cause, unix.EPERM) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "host vsock port", Value: strconv.FormatUint(uint64(port), 10)}}, Hint: "stop any legacy NICo power controller using this port, then restart vm-daemon.service", Cause: cause}
}
