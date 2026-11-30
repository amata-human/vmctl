// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

const MaxMessage = device.MaxMessageSize
const QueueSize = 256

type Link struct {
	mu          sync.Mutex
	connected   bool
	tx          chan []byte
	txBuffers   chan []byte // bounded cache initialized before workers start
	rx          chan []byte
	cancel      context.CancelFunc
	done        chan error
	listener    net.Listener
	closeOnce   sync.Once
	closeErr    error
	changes     *notifications
	ownChanges  bool
	sendBlocked bool
}

// Open starts the framework transport. A listening endpoint binds immediately;
// a connecting endpoint can start before its peer. Authentication finishes before
// Connected becomes true or any application message is delivered.
func Open(c Config) (*Link, error) {
	l, err := open(c, &notifications{})
	if err != nil {
		return nil, err
	}
	l.ownChanges = true
	return l, nil
}

func open(c Config, changes *notifications) (*Link, error) {
	tlsConfig, err := c.TLS()
	if err != nil {
		return nil, err
	}
	l := &Link{tx: make(chan []byte, QueueSize), txBuffers: make(chan []byte, QueueSize), rx: make(chan []byte, QueueSize), done: make(chan error, 1), changes: changes}
	if c.Server {
		l.listener, err = net.Listen(c.Network, c.Address)
		if err != nil {
			return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device peer listener cannot be opened", Cause: err}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	go func() { l.done <- l.run(ctx, c, tlsConfig) }()
	return l, nil
}

func (l *Link) Connected() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.connected }
func (l *Link) Pending() int    { return len(l.rx) }
func (l *Link) TrySend(data []byte) device.SendResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(data) == 0 || len(data) > MaxMessage {
		return device.SendInvalid
	}
	if !l.connected {
		return device.SendDisconnected
	}
	// Producers hold mu; only the consumer can change available capacity.
	if cap(l.tx) > 0 && len(l.tx) == cap(l.tx) {
		l.sendBlocked = true
		return device.SendFull
	}
	owned := l.copyTX(data)
	select {
	case l.tx <- owned:
		return device.SendQueued
	default:
		l.releaseTX(owned)
		l.sendBlocked = true
		return device.SendFull
	}
}

// SendConsume consumes data on every result, including admission failure.
func (l *Link) SendConsume(data []byte) (result device.SendResult) {
	defer func() {
		if result != device.SendQueued {
			device.ReleasePacketConsume(data)
		}
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(data) == 0 || len(data) > MaxMessage {
		return device.SendInvalid
	}
	if !l.connected {
		return device.SendDisconnected
	}
	select {
	case l.tx <- data:
		return device.SendQueued
	default:
		l.sendBlocked = true
		return device.SendFull
	}
}

func (l *Link) TryReceive() ([]byte, bool) {
	select {
	case data := <-l.rx:
		return data, true
	default:
		return nil, false
	}
}

func (l *Link) Close() error {
	l.closeOnce.Do(func() {
		l.cancel()
		if l.listener != nil {
			l.closeErr = closeListener(l.listener)
		}
		l.closeErr = errors.Join(l.closeErr, <-l.done)
		if l.ownChanges {
			l.changes.close()
		}
	})
	return l.closeErr
}

func closeListener(listener net.Listener) error {
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device peer listener cannot be closed", Cause: err}
	}
	return nil
}

func closeConn(conn net.Conn) error {
	if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device peer connection cannot be closed", Cause: err}
	}
	return nil
}

// TLS handshake cancellation may also call Close. Cache the underlying result
// so the session owner can still return that failure after joining cleanup.
type sessionConn struct {
	net.Conn
	closeOnce sync.Once
	closeErr  error
}

func (c *sessionConn) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.Conn.Close() })
	return c.closeErr
}

func (l *Link) run(ctx context.Context, c Config, tc *tls.Config) error {
	for ctx.Err() == nil {
		err := l.connect(ctx, c, tc)
		if ctx.Err() != nil {
			return err
		}
		if err != nil {
			log.Printf("vmctl device transport: warning: %v; retrying", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (l *Link) connect(ctx context.Context, c Config, tc *tls.Config) (returnErr error) {
	defer func() {
		if returnErr != nil && diagnostic.Primary(returnErr) == nil {
			returnErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device peer transport failed", Cause: returnErr}
		}
	}()
	var raw net.Conn
	var err error
	if c.Server {
		raw, err = l.listener.Accept()
	} else {
		raw, err = (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, c.Network, c.Address)
	}
	if err != nil {
		return transportIOError(ctx, "connect device peer", err)
	}
	raw = &sessionConn{Conn: raw}
	var readErr chan error
	var endSession context.CancelFunc
	closed := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		closed <- closeConn(raw)
	})
	defer func() {
		if endSession != nil {
			endSession()
		}
		// Exactly one owner closes the connection. Join cancellation cleanup
		// before returning so shutdown cannot lose it or report it twice.
		if stop() {
			returnErr = errors.Join(returnErr, closeConn(raw))
		} else {
			returnErr = errors.Join(returnErr, <-closed)
		}
		if readErr != nil {
			returnErr = errors.Join(returnErr, <-readErr)
		}
		if endSession != nil {
			// The reader must exit before queues are drained so an old session
			// cannot leave a late message for its replacement.
			l.mu.Lock()
			defer l.mu.Unlock()
			l.connected = false
			l.sendBlocked = false
			l.discardTX()
			drain(l.rx)
			l.changes.notify()
		}
	}()
	var conn *tls.Conn
	if c.Server {
		conn = tls.Server(raw, tc)
	} else {
		conn = tls.Client(raw, tc)
	}
	handshakeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = conn.HandshakeContext(handshakeCtx)
	cancel()
	if err != nil {
		return transportIOError(ctx, "authenticate device peer", err)
	}
	l.mu.Lock()
	l.connected = true
	l.mu.Unlock()
	l.changes.notify()
	session, end := context.WithCancel(ctx)
	endSession = end
	readErr = make(chan error, 1)
	go func(result chan<- error) { result <- l.read(session, conn) }(readErr)
	var frame []byte
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			readErr = nil
			return err
		case data := <-l.tx:
			frame = l.prepareTX(frame, data)
			l.sendCapacityRestored()
			if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return transportIOError(ctx, "set device write deadline", err)
			}
			if _, err := conn.Write(frame); err != nil {
				return transportIOError(ctx, "write device message", err)
			}
		}
	}
}

// Suppress only the I/O interruption caused by our own cancellation. Cleanup
// errors are joined separately and must survive even during normal shutdown.
func transportIOError(ctx context.Context, operation string, err error) error {
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)) {
		return nil
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func drain(queue chan []byte) {
	for {
		select {
		case data := <-queue:
			device.ReleasePacketConsume(data)
		default:
			return
		}
	}
}

func (l *Link) read(ctx context.Context, conn net.Conn) error {
	for {
		var header [4]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			// EOF between frames is a peer disconnect. A truncated frame still
			// returns io.ErrUnexpectedEOF and must reach the owning runner.
			if errors.Is(err, io.EOF) {
				return nil
			}
			return transportIOError(ctx, "read device frame", err)
		}
		size := binary.BigEndian.Uint32(header[:])
		if size == 0 || size > MaxMessage {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device peer sent an invalid frame length"}
		}
		data := device.AcquirePacket(int(size))
		if _, err := io.ReadFull(conn, data); err != nil {
			device.ReleasePacketConsume(data)
			return transportIOError(ctx, "read device payload", err)
		}
		select {
		case l.rx <- data:
			l.changes.notify()
		case <-ctx.Done():
			device.ReleasePacketConsume(data)
			return nil
		}
	}
}

func (l *Link) sendCapacityRestored() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sendBlocked {
		l.sendBlocked = false
		l.changes.notify()
	}
}
