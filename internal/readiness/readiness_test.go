// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package readiness

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type fakeDialer struct {
	attempts  int
	serverErr chan error
}

func (d *fakeDialer) DialContext(context.Context, uint32, uint32) (net.Conn, error) {
	d.attempts++
	if d.attempts == 1 {
		return nil, errors.New("not ready")
	}
	client, server := net.Pipe()
	go func() {
		_, writeErr := server.Write([]byte("SSH-"))
		d.serverErr <- errors.Join(writeErr, server.Close())
	}()
	return client, nil
}

type sequenceDialer struct {
	attempts  int
	readyAt   map[int]bool
	serverErr chan error
}

type deadlineFailureConn struct {
	net.Conn
	err error
}

func (c deadlineFailureConn) SetReadDeadline(time.Time) error { return c.err }

type deadlineFailureDialer struct{ err error }

func (d deadlineFailureDialer) DialContext(context.Context, uint32, uint32) (net.Conn, error) {
	client, server := net.Pipe()
	if err := server.Close(); err != nil {
		closeErr := client.Close()
		return nil, errors.Join(err, closeErr)
	}
	return deadlineFailureConn{Conn: client, err: d.err}, nil
}

func (d *sequenceDialer) DialContext(context.Context, uint32, uint32) (net.Conn, error) {
	d.attempts++
	if !d.readyAt[d.attempts] {
		return nil, errors.New("not ready")
	}
	client, server := net.Pipe()
	go func() {
		_, writeErr := server.Write([]byte("SSH-"))
		d.serverErr <- errors.Join(writeErr, server.Close())
	}()
	return client, nil
}

func TestWaitRetriesUntilSSHBanner(t *testing.T) {
	dialer := &fakeDialer{serverErr: make(chan error, 1)}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := (SSH{Dialer: dialer, RetryInterval: time.Millisecond}).Wait(ctx, domain.Machine{Name: "node", VsockCID: 42})
	if err != nil {
		t.Fatal(err)
	}
	if dialer.attempts != 2 {
		t.Fatalf("attempts = %d, want 2", dialer.attempts)
	}
	if err := <-dialer.serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestWaitReportsReadDeadlineConfigurationFailure(t *testing.T) {
	deadlineErr := errors.New("deadline unsupported")
	err := (SSH{Dialer: deadlineFailureDialer{err: deadlineErr}, RetryInterval: time.Millisecond}).Wait(t.Context(), domain.Machine{Name: "node", VsockCID: 42})
	if !errors.Is(err, deadlineErr) {
		t.Fatalf("Wait error = %v, want deadline failure", err)
	}
	if got, want := err.Error(), "configure SSH readiness deadline: deadline unsupported"; got != want {
		t.Fatalf("Wait error = %q, want %q", got, want)
	}
}

func TestPXEWaitRequiresSSHAfterInstallerReboot(t *testing.T) {
	dialer := &sequenceDialer{readyAt: map[int]bool{1: true, 2: true, 4: true}, serverErr: make(chan error, 3)}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := (SSH{Dialer: dialer, RetryInterval: time.Millisecond}).Wait(ctx, domain.Machine{
		Name: "node", VsockCID: 42, BootOnceNetwork: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dialer.attempts != 4 {
		t.Fatalf("attempts = %d, want installer banners, reboot, and target banner", dialer.attempts)
	}
	for range 3 {
		if err := <-dialer.serverErr; err != nil {
			t.Fatal(err)
		}
	}
}
