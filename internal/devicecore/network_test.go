// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicecore

import (
	"bytes"
	"errors"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type networkNotifier struct{ count atomic.Int64 }

func (n *networkNotifier) Notify() { n.count.Add(1) }
func TestNetworkEndpointFramesAndClose(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	peer := os.NewFile(uintptr(fds[1]), "peer")
	t.Cleanup(func() {
		if err := peer.Close(); err != nil {
			t.Error(err)
		}
	})
	notify := &networkNotifier{}
	endpoint, err := openNetworkEndpoint(fds[0], notify)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := endpoint.Close(); err != nil {
			t.Error(err)
		}
	})
	frame := bytes.Repeat([]byte{0x42}, 9216)
	if !endpoint.TryTransmit(frame) {
		t.Fatal("frame rejected")
	}
	frame[0] = 0x11
	received := make([]byte, 10000)
	n, err := peer.Read(received)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(frame) || received[0] != 0x42 {
		t.Fatal("frame ownership or length changed")
	}
	if _, err := peer.Write(frame); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		if got, ok := endpoint.TryReceive(); ok {
			if !bytes.Equal(got, frame) {
				t.Fatal("receive corrupt")
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("receive stalled")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	if notify.count.Load() == 0 {
		t.Fatal("no frontend wakeup")
	}
	if err := endpoint.Close(); err != nil {
		t.Fatal(err)
	}
	if endpoint.TryTransmit(frame) {
		t.Fatal("closed endpoint accepted data")
	}
}
func TestNetworkBackpressureAndTerminalFailure(t *testing.T) {
	e := &networkEndpoint{tx: make(chan []byte, 2), rx: make(chan []byte, 2), stop: make(chan struct{}), errors: make(chan error, 1), notifier: &networkNotifier{}}
	frame := make([]byte, 64)
	if e.TryTransmit(nil) || !e.TryTransmit(frame) || !e.TryTransmit(frame) || e.TryTransmit(frame) {
		t.Fatal("queue bound violated")
	}
	<-e.tx
	if !e.TryTransmit(frame) {
		t.Fatal("capacity not restored")
	}
	e.rx <- append([]byte(nil), frame...)
	e.Reset()
	if len(e.tx) != 0 || len(e.rx) != 0 {
		t.Fatal("reset retained packets")
	}
	cause := errors.New("test failure")
	e.fail(cause)
	err := <-e.Errors()
	if !errors.Is(err, cause) || err.Error() != "device network stopped\n  system error: test failure" {
		t.Fatalf("diagnostic: %v", err)
	}
	if e.TryTransmit(frame) {
		t.Fatal("failed endpoint accepted data")
	}
	e.fail(cause)
	select {
	case <-e.Errors():
		t.Fatal("terminal error repeated")
	default:
	}
}
func TestNetworkGrantRequiresTAP(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "not-tap")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	s := &services{networkFD: int(f.Fd())}
	if _, err := s.Network(&networkNotifier{}); err == nil || !errors.Is(err, syscall.ENOTTY) {
		t.Fatalf("invalid grant: %v", err)
	}
	unbound := &services{}
	if n, err := unbound.Network(&networkNotifier{}); n != nil || err != nil {
		t.Fatalf("unbound: %v, %v", n, err)
	}
}

func TestNetworkCannotBeAcquiredTwice(t *testing.T) {
	s := &services{network: &networkEndpoint{}}
	if _, err := s.Network(&networkNotifier{}); err == nil || err.Error() != "device network is already open" {
		t.Fatalf("second acquisition: %v", err)
	}
}
