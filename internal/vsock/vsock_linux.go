// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package vsock

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const afVsock = 40

// soVMSocketsConnectTimeout is SO_VM_SOCKETS_CONNECT_TIMEOUT (the _OLD value,
// which takes a native struct timeval) at the AF_VSOCK socket level.
const soVMSocketsConnectTimeout = 6

type rawSockaddrVM struct {
	Family    uint16
	Reserved1 uint16
	Port      uint32
	CID       uint32
	Flags     uint8
	Zero      [3]uint8
}

type Dialer struct{}

func (Dialer) DialContext(ctx context.Context, cid, port uint32) (net.Conn, error) {
	fd, err := syscall.Socket(afVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("create vsock: %w", err)
	}
	if err := configureConnectTimeout(ctx, fd); err != nil {
		return nil, errors.Join(fmt.Errorf("configure vsock connect timeout: %w", err), closeVsock(fd))
	}
	address := rawSockaddrVM{Family: afVsock, CID: cid, Port: port}
	_, _, errno := syscall.Syscall(syscall.SYS_CONNECT, uintptr(fd), uintptr(unsafe.Pointer(&address)), unsafe.Sizeof(address)) // #nosec G103 -- audited Linux AF_VSOCK sockaddr syscall boundary
	if errno != 0 && errno != syscall.EINPROGRESS {
		primary := fmt.Errorf("connect vsock %d:%d: %w", cid, port, errno)
		return nil, errors.Join(primary, closeVsock(fd))
	}
	if errno == syscall.EINPROGRESS {
		if err := waitConnected(ctx, fd); err != nil {
			primary := fmt.Errorf("connect vsock %d:%d: %w", cid, port, err)
			return nil, errors.Join(primary, closeVsock(fd))
		}
	}
	return newConn(fd, cid, port)
}

// configureConnectTimeout lets the caller's deadline, rather than the kernel,
// end the connection handshake. Linux otherwise fails a pending AF_VSOCK
// connect with ETIMEDOUT after two seconds, even when the caller allows much
// longer. Without a remaining deadline the kernel default stays in place and
// waitConnected reports the context error; cancellation still interrupts the
// wait either way.
func configureConnectTimeout(ctx context.Context, fd int) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return nil
	}
	timeout := syscall.NsecToTimeval(remaining.Nanoseconds())
	return syscall.SetsockoptTimeval(fd, afVsock, soVMSocketsConnectTimeout, &timeout)
}

func newConn(fd int, cid, port uint32) (*Conn, error) {
	// Keep the descriptor non-blocking when handing it to os.NewFile. That
	// registers the file with Go's network poller, which makes deadlines and
	// Close interrupt blocked reads and writes without changing their blocking
	// behavior to callers.
	if err := syscall.SetNonblock(fd, true); err != nil {
		return nil, errors.Join(fmt.Errorf("configure vsock: %w", err), closeVsock(fd))
	}
	file := os.NewFile(uintptr(fd), fmt.Sprintf("vsock-%d-%d", cid, port))
	if file == nil {
		return nil, errors.Join(errors.New("wrap vsock file descriptor"), closeVsock(fd))
	}
	return &Conn{File: file, remote: Addr{CID: cid, Port: port}}, nil
}

func closeVsock(fd int) error {
	if err := syscall.Close(fd); err != nil {
		return fmt.Errorf("close vsock: %w", err)
	}
	return nil
}

func waitConnected(ctx context.Context, fd int) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		var write syscall.FdSet
		if fd/64 >= len(write.Bits) {
			return fmt.Errorf("file descriptor %d exceeds select limit", fd)
		}
		write.Bits[fd/64] |= int64(1) << uint(fd%64)
		timeout := syscall.NsecToTimeval((100 * time.Millisecond).Nanoseconds())
		ready, err := syscall.Select(fd+1, nil, &write, nil, &timeout)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if ready == 0 {
			continue
		}
		result, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ERROR)
		if err != nil {
			return err
		}
		if result != 0 {
			return syscall.Errno(result)
		}
		return nil
	}
}

type Addr struct {
	CID  uint32
	Port uint32
}

func (a Addr) Network() string { return "vsock" }
func (a Addr) String() string  { return fmt.Sprintf("%d:%d", a.CID, a.Port) }

type Conn struct {
	*os.File
	remote Addr
}

func (c *Conn) LocalAddr() net.Addr                { return Addr{} }
func (c *Conn) RemoteAddr() net.Addr               { return c.remote }
func (c *Conn) SetDeadline(t time.Time) error      { return c.File.SetDeadline(t) }
func (c *Conn) SetReadDeadline(t time.Time) error  { return c.File.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.File.SetWriteDeadline(t) }

func CIDForID(id string) uint32 {
	// FNV-1a keeps this deterministic without another dependency.
	var hash uint32 = 2166136261
	for _, value := range []byte(id) {
		hash ^= uint32(value)
		hash *= 16777619
	}
	var encoded [4]byte
	binary.LittleEndian.PutUint32(encoded[:], hash)
	cid := binary.LittleEndian.Uint32(encoded[:])
	if cid < 3 {
		cid += 3
	}
	return cid
}
