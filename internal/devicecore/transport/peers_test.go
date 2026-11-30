// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func identityForTest(t *testing.T, port string) Config {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := rand.Text()
	certificate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: id}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, public, private)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Version: 1, BindingID: id, Port: port, Certificate: der, PrivateKey: key}
}

func pairForTest(local, remote Config) (PeerConfig, PeerConfig) {
	address := "@vmctl-core-test-" + rand.Text()
	local.PeerID, local.PeerCertificate = remote.BindingID, remote.Certificate
	remote.PeerID, remote.PeerCertificate = local.BindingID, local.Certificate
	local.Network, local.Address, local.Server = "unix", address, true
	remote.Network, remote.Address, remote.Server = "unix", address, false
	return PeerConfig{Port: remote.Port, Transport: local}, PeerConfig{Port: local.Port, Transport: remote}
}

func openPeersForTest(t *testing.T, config Configuration) *Peers {
	t.Helper()
	peers, err := OpenPeers(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := peers.Close(); err != nil {
			t.Error(err)
		}
	})
	return peers
}

func waitForTest(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out: " + description)
}

func TestThreeParticipantsAddressingAndSenderIdentity(t *testing.T) {
	for _, network := range []string{"unix", "tcp"} {
		t.Run(network, func(t *testing.T) { exerciseThreeParticipants(t, network) })
	}
}

func exerciseThreeParticipants(t *testing.T, network string) {
	hubIdentity := identityForTest(t, "hub")
	firstIdentity, secondIdentity := identityForTest(t, "worker"), identityForTest(t, "worker")
	hubFirst, firstHub := pairForTest(hubIdentity, firstIdentity)
	hubSecond, secondHub := pairForTest(hubIdentity, secondIdentity)
	if network == "tcp" {
		for _, pair := range [][2]*PeerConfig{{&hubFirst, &firstHub}, {&hubSecond, &secondHub}} {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			for _, peer := range pair {
				peer.Transport.Network, peer.Transport.Address = "tcp", address
			}
		}
	}

	hub := openPeersForTest(t, Configuration{Port: "hub", Peers: []PeerConfig{hubFirst, hubSecond}})
	firstID, secondID, hubID := device.PeerID(firstIdentity.BindingID), device.PeerID(secondIdentity.BindingID), device.PeerID(hubIdentity.BindingID)
	if got := hub.TrySend(firstID, []byte("offline")); got != device.SendDisconnected {
		t.Fatalf("offline=%v", got)
	}
	first := openPeersForTest(t, Configuration{Port: "worker", Peers: []PeerConfig{firstHub}})
	second := openPeersForTest(t, Configuration{Port: "worker", Peers: []PeerConfig{secondHub}})
	waitForTest(t, "all three participants", func() bool {
		return hub.List()[0].Connected && hub.List()[1].Connected && first.List()[0].Connected && second.List()[0].Connected
	})
	members := hub.List()
	if members[0].Port != "worker" || members[1].Port != "worker" || members[0].ID == members[1].ID {
		t.Fatalf("membership=%v", members)
	}
	members[0].Port = "mutated"
	if hub.List()[0].Port != "worker" {
		t.Fatal("List leaked mutable membership")
	}
	for _, send := range []struct {
		to    device.PeerID
		value string
	}{{firstID, "first-only"}, {secondID, "second-only"}} {
		if got := hub.TrySend(send.to, []byte(send.value)); got != device.SendQueued {
			t.Fatalf("send=%v", got)
		}
	}
	for _, receiver := range []struct {
		peers *Peers
		want  string
	}{{first, "first-only"}, {second, "second-only"}} {
		waitForTest(t, receiver.want, func() bool {
			message, ok := receiver.peers.TryReceive()
			if !ok {
				return false
			}
			if message.From != hubID || string(message.Data) != receiver.want {
				t.Fatalf("message=%v", message)
			}
			return true
		})
		if message, ok := receiver.peers.TryReceive(); ok {
			t.Fatalf("misrouted message=%v", message)
		}
	}
	for i := range 16 {
		if first.TrySend(hubID, []byte{byte(i)}) != device.SendQueued || second.TrySend(hubID, []byte{byte(i)}) != device.SendQueued {
			t.Fatal("send rejected")
		}
	}
	counts := map[device.PeerID]int{firstID: 0, secondID: 0}
	waitForTest(t, "per-sender order", func() bool {
		for {
			message, ok := hub.TryReceive()
			if !ok {
				break
			}
			expected, known := counts[message.From]
			if !known || len(message.Data) != 1 || int(message.Data[0]) != expected {
				t.Fatalf("wrong sender/order: %v", message)
			}
			counts[message.From]++
		}
		return counts[firstID] == 16 && counts[secondID] == 16
	})
	if got := first.TrySend(secondID, []byte("unauthorized")); got != device.SendUnauthorized {
		t.Fatalf("unauthorized=%v", got)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	waitForTest(t, "one peer disconnect", func() bool {
		for _, member := range hub.List() {
			if member.ID == firstID {
				return !member.Connected
			}
		}
		return false
	})
	if hub.TrySend(firstID, []byte("offline")) != device.SendDisconnected || hub.TrySend(secondID, []byte("still online")) != device.SendQueued {
		t.Fatal("one disconnect affected other peer")
	}
	waitForTest(t, "remaining peer delivery", func() bool {
		message, ok := second.TryReceive()
		if ok && (message.From != hubID || string(message.Data) != "still online") {
			t.Fatalf("message=%v", message)
		}
		return ok
	})
}

func TestPeerQueueIsolationResultsAndFairReceive(t *testing.T) {
	a := &Link{connected: true, tx: make(chan []byte, QueueSize), rx: make(chan []byte, QueueSize)}
	b := &Link{connected: true, tx: make(chan []byte, QueueSize), rx: make(chan []byte, QueueSize)}
	peers := &Peers{members: []member{{info: device.PeerInfo{ID: "a"}, link: a}, {info: device.PeerInfo{ID: "b"}, link: b}}, byID: map[device.PeerID]*Link{"a": a, "b": b}}
	payload := []byte("original")
	for range QueueSize {
		if peers.TrySend("a", payload) != device.SendQueued {
			t.Fatal("queue filled too early")
		}
	}
	payload[0] = 'X'
	if string(<-a.tx) != "original" {
		t.Fatal("send did not copy payload")
	}
	if peers.TrySend("a", payload) != device.SendQueued || peers.TrySend("a", payload) != device.SendFull {
		t.Fatal("incorrect queue capacity")
	}
	if peers.TrySend("b", payload) != device.SendQueued {
		t.Fatal("full peer blocked another peer")
	}
	if peers.TrySend("unknown", payload) != device.SendUnauthorized || peers.TrySend("a", nil) != device.SendInvalid || peers.TrySend("b", make([]byte, MaxMessage+1)) != device.SendInvalid {
		t.Fatal("incorrect send results")
	}
	for range QueueSize {
		a.rx <- []byte("a")
	}
	b.rx <- []byte("b")
	first, ok := peers.TryReceive()
	if !ok || first.From != "a" {
		t.Fatalf("first=%v", first)
	}
	second, ok := peers.TryReceive()
	if !ok || second.From != "b" {
		t.Fatalf("busy peer starved second=%v", second)
	}
}

func TestPeerMembershipValidationAndEmptySet(t *testing.T) {
	a, b := pairForTest(identityForTest(t, "hub"), identityForTest(t, "worker"))
	for _, tt := range []struct {
		config Configuration
		want   string
	}{
		{Configuration{}, "device attachment port is missing"},
		{Configuration{Port: "other", Peers: []PeerConfig{a}}, "device peer membership is invalid"},
		{Configuration{Port: "hub", Peers: []PeerConfig{a, a}}, "device peer identity is repeated"},
		{Configuration{Port: "hub", Peers: []PeerConfig{a, {Port: "hub", Transport: b.Transport}}}, "device peer membership is invalid"},
	} {
		_, err := OpenPeers(tt.config)
		if err == nil || err.Error() != tt.want {
			t.Fatalf("error=%v; want %s", err, tt.want)
		}
	}
	empty := openPeersForTest(t, Configuration{Port: "standalone"})
	if len(empty.List()) != 0 || empty.TrySend("unknown", []byte{1}) != device.SendUnauthorized {
		t.Fatal("invalid empty membership")
	}
	if _, ok := empty.TryReceive(); ok {
		t.Fatal("empty membership delivered data")
	}
}

func TestPartialPeerStartupClosesOpenedListeners(t *testing.T) {
	local := identityForTest(t, "hub")
	first, _ := pairForTest(local, identityForTest(t, "worker"))
	second, _ := pairForTest(local, identityForTest(t, "worker"))
	second.Transport.Address = first.Transport.Address
	peers, err := OpenPeers(Configuration{Port: "hub", Peers: []PeerConfig{first, second}})
	if err == nil {
		if err := peers.Close(); err != nil {
			t.Fatal(err)
		}
		t.Fatal("duplicate listener should fail")
	}
	listener, err := net.Listen("unix", first.Transport.Address)
	if err != nil {
		t.Fatalf("failed startup leaked listener: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestMixedRoleParticipantConnectsBothDirections reproduces the four-port
// mlx5nic topology's exact shape: one attachment (X, standing in for "dpu-b")
// is simultaneously the server for one peer and the client for another,
// within a single Peers object. Every prior test's "hub" is server for all
// its peers, or client for all its peers, never both at once.
func TestMixedRoleParticipantConnectsBothDirections(t *testing.T) {
	xIdentity := identityForTest(t, "x")
	yIdentity := identityForTest(t, "y")
	zIdentity := identityForTest(t, "z")
	// X is server relative to Y (X listens, Y dials).
	xForY, yForX := pairForTest(xIdentity, yIdentity)
	// Z is server relative to X (Z listens, X dials) - X is the client here.
	zForX, xForZ := pairForTest(zIdentity, xIdentity)

	x := openPeersForTest(t, Configuration{Port: "x", Peers: []PeerConfig{xForY, xForZ}})
	y := openPeersForTest(t, Configuration{Port: "y", Peers: []PeerConfig{yForX}})
	z := openPeersForTest(t, Configuration{Port: "z", Peers: []PeerConfig{zForX}})

	waitForTest(t, "mixed-role participant connects as both server and client", func() bool {
		xMembers := x.List()
		return len(xMembers) == 2 && xMembers[0].Connected && xMembers[1].Connected &&
			y.List()[0].Connected && z.List()[0].Connected
	})

	yID := device.PeerID(yIdentity.BindingID)
	zID := device.PeerID(zIdentity.BindingID)
	if got := x.TrySend(yID, []byte("to-y")); got != device.SendQueued {
		t.Fatalf("x->y send (x as server for this pair): %v", got)
	}
	if got := x.TrySend(zID, []byte("to-z")); got != device.SendQueued {
		t.Fatalf("x->z send (x as client for this pair): %v", got)
	}
	waitForTest(t, "y receives from x", func() bool {
		message, ok := y.TryReceive()
		return ok && string(message.Data) == "to-y"
	})
	waitForTest(t, "z receives from x", func() bool {
		message, ok := z.TryReceive()
		return ok && string(message.Data) == "to-z"
	})
}
