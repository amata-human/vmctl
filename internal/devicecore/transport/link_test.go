// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func captureTransportLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	writer, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})
	return &output
}

// Close releases Accept with the selected result, reproducing cancellation
// racing an independent listener failure without relying on scheduler timing.
type shutdownListener struct {
	net.Listener
	started chan struct{}
	stopped chan struct{}
	failure error
}

func (l *shutdownListener) Accept() (net.Conn, error) {
	close(l.started)
	<-l.stopped
	return nil, l.failure
}

func (l *shutdownListener) Close() error {
	close(l.stopped)
	return nil
}

func TestShutdownPreservesConcurrentTransportFailure(t *testing.T) {
	cause := errors.New("listener failed")
	for _, failure := range []error{net.ErrClosed, cause} {
		t.Run(failure.Error(), func(t *testing.T) {
			output := captureTransportLog(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			listener := &shutdownListener{started: make(chan struct{}), stopped: make(chan struct{}), failure: failure}
			link := &Link{cancel: cancel, done: make(chan error, 1), listener: listener}
			go func() { link.done <- link.run(ctx, Config{Server: true}, nil) }()
			<-listener.started
			err := link.Close()
			if failure == net.ErrClosed {
				if err != nil {
					t.Fatalf("normal shutdown failed: %v", err)
				}
			} else {
				if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) {
					t.Fatalf("shutdown lost transport failure: %v", err)
				}
				if got, want := err.Error(), "device peer transport failed\n  system error: connect device peer: listener failed"; got != want {
					t.Fatalf("diagnostic = %q, want %q", got, want)
				}
			}
			if output.Len() != 0 {
				t.Fatalf("shutdown logged an error that belongs to the caller: %s", output)
			}
		})
	}
}

type acceptedListener struct {
	net.Listener
	conn net.Conn
}

func (l acceptedListener) Accept() (net.Conn, error) { return l.conn, nil }
func (acceptedListener) Close() error                { return nil }

type closeFailureConn struct {
	net.Conn
	reading chan struct{}
	once    sync.Once
	closes  atomic.Int32
	failure error
}

func (c *closeFailureConn) Read(data []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(data)
}

func (c *closeFailureConn) Close() error {
	c.closes.Add(1)
	return errors.Join(c.Conn.Close(), c.failure)
}

func TestShutdownReturnsConnectionCleanupFailureOnce(t *testing.T) {
	output := captureTransportLog(t)
	local, remote := net.Pipe()
	t.Cleanup(func() {
		if err := remote.Close(); err != nil {
			t.Error(err)
		}
	})
	cause := errors.New("connection cleanup failed")
	conn := &closeFailureConn{Conn: local, reading: make(chan struct{}), failure: cause}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	link := &Link{cancel: cancel, done: make(chan error, 1), listener: acceptedListener{conn: conn}}
	config, _ := pairForTest(identityForTest(t, "host"), identityForTest(t, "dpu"))
	tlsConfig, err := config.Transport.TLS()
	if err != nil {
		t.Fatal(err)
	}
	go func() { link.done <- link.run(ctx, config.Transport, tlsConfig) }()
	<-conn.reading
	err = link.Close()
	if !errors.Is(err, cause) {
		t.Fatalf("shutdown lost cleanup failure: %v", err)
	}
	if got, want := err.Error(), "device peer connection cannot be closed\n  system error: connection cleanup failed"; got != want {
		t.Fatalf("diagnostic = %q, want %q", got, want)
	}
	if calls := conn.closes.Load(); calls != 1 {
		t.Fatalf("connection closed %d times", calls)
	}
	if !errors.Is(link.Close(), cause) || conn.closes.Load() != 1 {
		t.Fatal("repeated close lost the failure or repeated cleanup")
	}
	if output.Len() != 0 {
		t.Fatalf("cleanup failure was also logged: %s", output)
	}
}

type readerConn struct {
	net.Conn
	input io.Reader
}

func (c readerConn) Read(data []byte) (int, error) { return c.input.Read(data) }

func TestPeerDisconnectDoesNotHideTruncatedFrames(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want error
	}{
		{"between frames", nil, nil},
		{"partial header", []byte{0, 0}, io.ErrUnexpectedEOF},
		{"partial payload", []byte{0, 0, 0, 2, 1}, io.ErrUnexpectedEOF},
		{"missing payload", []byte{0, 0, 0, 2}, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := &Link{rx: make(chan []byte, 1)}
			err := link.read(t.Context(), readerConn{input: bytes.NewReader(tc.data)})
			if !errors.Is(err, tc.want) {
				t.Fatalf("read failure = %v, want %v", err, tc.want)
			}
			if len(link.rx) != 0 {
				t.Fatal("disconnected peer delivered an incomplete frame")
			}
		})
	}
}
