// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	clientvsock "github.com/NVIDIA/vmctl/internal/clients/vsock"
)

type admissionConnection struct {
	net.Conn
	client    net.Conn
	cid       uint32
	closed    chan struct{}
	deadlines chan time.Time
	once      sync.Once
}

func (c *admissionConnection) PeerCID() uint32 { return c.cid }
func (c *admissionConnection) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
func (c *admissionConnection) SetDeadline(deadline time.Time) error {
	c.deadlines <- deadline
	return c.Conn.SetDeadline(deadline)
}

type admissionListener struct {
	connections chan clientvsock.Conn
	failure     chan error
	closed      chan struct{}
	once        sync.Once
}

func (l *admissionListener) Accept() (clientvsock.Conn, error) {
	select {
	case c := <-l.connections:
		return c, nil
	case err := <-l.failure:
		return nil, err
	case <-l.closed:
		return nil, io.ErrClosedPipe
	}
}
func (l *admissionListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func newAdmissionListener() *admissionListener {
	return &admissionListener{connections: make(chan clientvsock.Conn, 128), failure: make(chan error, 1), closed: make(chan struct{})}
}
func admissionPipe(t *testing.T, cid uint32) *admissionConnection {
	t.Helper()
	server, client := net.Pipe()
	c := &admissionConnection{Conn: server, client: client, cid: cid, closed: make(chan struct{}), deadlines: make(chan time.Time, 4)}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}
func serveAdmission(t *testing.T, kind string, l *admissionListener, supplied ...PowerServer) (chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	listen := func(uint32) (PowerListener, error) { return l, nil }
	var service PowerServer
	if kind == "power" {
		service = &PowerService{Listen: listen, Broker: &PowerBroker{}}
	} else {
		service = &MediaService{Listen: listen, Broker: &recordingMediaBroker{}}
	}
	if len(supplied) > 0 {
		service = supplied[0]
	}
	go func() { done <- service.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("service did not stop")
		}
	})
	return done, cancel
}
func awaitAdmission(t *testing.T, c *admissionConnection) time.Time {
	t.Helper()
	select {
	case deadline := <-c.deadlines:
		return deadline
	case <-time.After(time.Second):
		t.Fatal("connection not admitted")
		return time.Time{}
	}
}
func TestBMCConnectionsBoundSilentGuest(t *testing.T) {
	for _, kind := range []string{"power", "media"} {
		t.Run(kind, func(t *testing.T) {
			l := newAdmissionListener()
			serveAdmission(t, kind, l)
			for i := 0; i < 4; i++ {
				c := admissionPipe(t, 88)
				l.connections <- c
				awaitAdmission(t, c)
			}
			excess := admissionPipe(t, 88)
			l.connections <- excess
			select {
			case <-excess.closed:
			case <-time.After(300 * time.Millisecond):
				t.Fatal("fifth silent connection from the same guest was not rejected")
			}
			other := admissionPipe(t, 89)
			l.connections <- other
			awaitAdmission(t, other)
		})
	}
}
func TestBMCConnectionsUseShortHeaderDeadline(t *testing.T) {
	for _, kind := range []string{"power", "media"} {
		t.Run(kind, func(t *testing.T) {
			l := newAdmissionListener()
			serveAdmission(t, kind, l)
			c := admissionPipe(t, 88)
			start := time.Now()
			l.connections <- c
			deadline := awaitAdmission(t, c)
			if deadline.After(start.Add(6 * time.Second)) {
				t.Fatalf("header timeout = %v, want at most 5s", deadline.Sub(start))
			}
		})
	}
}
func TestBMCConnectionsCancelHandlersOnAcceptFailure(t *testing.T) {
	for _, kind := range []string{"power", "media"} {
		t.Run(kind, func(t *testing.T) {
			l := newAdmissionListener()
			done, cancel := serveAdmission(t, kind, l)
			c := admissionPipe(t, 88)
			l.connections <- c
			awaitAdmission(t, c)
			failure := errors.New("accept failed")
			l.failure <- failure
			select {
			case err := <-done:
				if !errors.Is(err, failure) {
					t.Fatalf("error = %v", err)
				}
				done <- err
			case <-time.After(300 * time.Millisecond):
				cancel()
				t.Fatal("listener failure waits for silent handlers without canceling them")
			}
		})
	}
}

func TestBMCConnectionsShareGlobalBudgetAndReuseSlots(t *testing.T) {
	server := NewServer(io.Discard)
	power := server.Power.(*PowerService)
	media := server.Media.(*MediaService)
	power.Broker = &PowerBroker{}
	media.Broker = &recordingMediaBroker{}
	listeners := []*admissionListener{newAdmissionListener(), newAdmissionListener()}
	power.Listen = func(uint32) (PowerListener, error) { return listeners[0], nil }
	media.Listen = func(uint32) (PowerListener, error) { return listeners[1], nil }
	serveAdmission(t, "power", listeners[0], power)
	serveAdmission(t, "media", listeners[1], media)
	var first *admissionConnection
	for i := 0; i < 64; i++ {
		c := admissionPipe(t, uint32(100+i/4))
		if i == 0 {
			first = c
		}
		listeners[i%2].connections <- c
		awaitAdmission(t, c)
	}
	for i, l := range listeners {
		excess := admissionPipe(t, 999)
		l.connections <- excess
		select {
		case <-excess.closed:
		case <-time.After(time.Second):
			t.Fatalf("port %d bypassed shared global limit", i)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		power.connections.mu.Lock()
		total := power.connections.total
		power.connections.mu.Unlock()
		if total == 63 {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatal("closed connection did not release its slot")
		}
	}
	replacement := admissionPipe(t, 100)
	listeners[1].connections <- replacement
	awaitAdmission(t, replacement)
}

func TestBMCConnectionsExpireSilentHeaders(t *testing.T) {
	for _, kind := range []string{"power", "media"} {
		t.Run(kind, func(t *testing.T) {
			l := newAdmissionListener()
			listen := func(uint32) (PowerListener, error) { return l, nil }
			var service PowerServer
			if kind == "power" {
				service = &PowerService{Listen: listen, Broker: &PowerBroker{}, Deadline: 20 * time.Millisecond}
			} else {
				service = &MediaService{Listen: listen, Broker: &recordingMediaBroker{}, Deadline: 20 * time.Millisecond}
			}
			serveAdmission(t, kind, l, service)
			c := admissionPipe(t, 88)
			l.connections <- c
			awaitAdmission(t, c)
			select {
			case <-c.closed:
			case <-time.After(time.Second):
				t.Fatal("silent header did not expire")
			}
		})
	}
}

func TestBMCConnectionsRestoreOperationDeadline(t *testing.T) {
	for _, kind := range []string{"power", "media", "upload"} {
		t.Run(kind, func(t *testing.T) {
			l := newAdmissionListener()
			listen := func(uint32) (PowerListener, error) { return l, nil }
			var service PowerServer
			request := `{"operation":"state"}`
			timeout := time.Hour
			if kind == "power" {
				service = &PowerService{Listen: listen, Broker: &PowerBroker{}, Deadline: timeout}
			} else {
				service = &MediaService{Listen: listen, Broker: &recordingMediaBroker{}, Deadline: timeout, UploadDeadline: 2 * time.Hour}
				request = `{"version":1,"operation":"list"}` + "\n"
				if kind == "upload" {
					timeout = 2 * time.Hour
					request = fmt.Sprintf(`{"version":1,"operation":"create","size_bytes":1,"sha256":"%064d"}`, 0) + "\nx"
				}
			}
			serveAdmission(t, kind, l, service)
			c := admissionPipe(t, 88)
			l.connections <- c
			awaitAdmission(t, c)
			writeDone := make(chan error, 1)
			go func() { _, err := io.WriteString(c.client, request); writeDone <- err }()
			deadline := awaitAdmission(t, c)
			if remaining := time.Until(deadline); remaining < timeout-time.Minute || remaining > timeout {
				t.Fatalf("operation deadline = %v, expected %v", remaining, timeout)
			}
			select {
			case err := <-writeDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("request write did not finish")
			}
		})
	}
}
