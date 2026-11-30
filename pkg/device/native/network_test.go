// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestMetadataPeerSubscriptionsAndNetworkDeclaration(t *testing.T) {
	peers := metadataPeers{}
	a, b := peers.Subscribe(), peers.Subscribe()
	defer a.Close()
	defer b.Close()
	for _, ch := range []<-chan struct{}{a.Changes(), b.Changes()} {
		select {
		case <-ch:
		default:
			t.Fatal("missing initial notification")
		}
	}
	a.Close()
	a.Close()
	select {
	case _, ok := <-a.Changes():
		if ok {
			t.Fatal("subscription remained open")
		}
	default:
		t.Fatal("subscription did not close")
	}
	select {
	case <-b.Changes():
		t.Fatal("closing one subscription affected another")
	default:
	}
	s := &Setup{}
	if err := s.UseNetwork(); err != nil {
		t.Fatal(err)
	}
	if !s.layout.Network {
		t.Fatal("uplink declaration lost")
	}
	if err := s.UseNetwork(); err == nil || err.Error() != "device setup accepts exactly one network declaration" {
		t.Fatalf("error=%v", err)
	}
}
