// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestVsockServiceClassifiesDialFailure(t *testing.T) {
	wantErr := errors.New("dial failed")
	service := NewVsockService(func(context.Context, uint32, uint32) (net.Conn, error) {
		return nil, wantErr
	})
	_, err := service.Connect(t.Context(), ConnectVsockRequest{
		CID: 7, Port: 22, CIDLabel: "007", PortLabel: "22", Input: strings.NewReader(""), Output: &bytes.Buffer{},
	})
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "CID: 007") {
		t.Fatalf("Connect() error = %v", err)
	}
}

func TestVsockServicePreservesAbsentCapability(t *testing.T) {
	if service := NewVsockService(nil); service.Connect != nil {
		t.Fatalf("VsockService = %#v", service)
	}
}

func TestVsockServiceCancellationInterruptsStream(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() {
		if err := server.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close server connection: %v", err)
		}
	})
	dialed := make(chan struct{})
	service := NewVsockService(func(context.Context, uint32, uint32) (net.Conn, error) {
		close(dialed)
		return client, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		_, err := service.Connect(ctx, ConnectVsockRequest{
			CID: 7, Port: 22, CIDLabel: "7", PortLabel: "22", Input: strings.NewReader(""), Output: &bytes.Buffer{},
		})
		result <- err
	}()
	<-dialed
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Connect() error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Connect() did not stop after cancellation")
	}
}
