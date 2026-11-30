// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	devapi "github.com/NVIDIA/vmctl/pkg/device"
)

func threePortDevice(t *testing.T) (Service, domain.VirtualDevice) {
	t.Helper()
	s, _ := testService(t)
	source, _ := s.Packages.Compiler.(devicetest.Sources).Add(t, domain.DeviceDescriptor{ABI: 2, Name: "triple", Ports: devicetest.Ports("host", "dpu", "server")})
	d, err := s.PrepareBuild(t.Context(), "lab", "triple", source)
	if err != nil {
		t.Fatal(err)
	}
	return s, d
}

func TestThreePortProvisioning(t *testing.T) {
	_, d := threePortDevice(t)
	if len(d.Ports) != 3 {
		t.Fatalf("ports=%d; want 3", len(d.Ports))
	}
}

func TestThreeLocalIdentitiesSurviveReopenAndAuthenticate(t *testing.T) {
	s, d := threePortDevice(t)
	byPort := make(map[string]domain.DevicePort)
	for _, p := range d.Ports {
		byPort[p.Name] = p
		if len(p.Peers) != 2 || len(p.PeerIDs) != 2 {
			t.Fatalf("membership for %s is incomplete", p.Name)
		}
		for _, peer := range p.Peers {
			if !bytes.Equal(peer.Transport.PrivateKey, p.Policy.PrivateKey) || peer.Transport.BindingID != p.BindingID || peer.Port == p.Name {
				t.Fatal("launch membership mixed attachment identities")
			}
		}
	}
	for _, machinePorts := range [][]string{{"host"}, {"dpu", "server"}} {
		m := domain.Machine{ID: machinePorts[0], Name: machinePorts[0], Stack: "lab", State: domain.MachineStopped}
		for _, port := range machinePorts {
			m.Devices = append(m.Devices, domain.DeviceAttachment{Name: port, DeviceID: d.ID, Source: d.Name, Library: d.Library, Port: port})
		}
		if err := s.Store.Add(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := s.Resolve(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range reopened.Ports {
		if !reflect.DeepEqual(p.Peers, byPort[p.Name].Peers) {
			t.Fatal("membership changed on reopen")
		}
	}
	for _, machineID := range []string{"host", "dpu"} {
		m, err := s.Store.Resolve(t.Context(), machineID)
		if err != nil {
			t.Fatal(err)
		}
		wantCount := 1
		if machineID == "dpu" {
			wantCount = 2
		}
		if len(m.Devices) != wantCount {
			t.Fatalf("%s attachments = %d", machineID, len(m.Devices))
		}
		for _, a := range m.Devices {
			if !reflect.DeepEqual(a.Peers, byPort[a.Port].Peers) {
				t.Fatal("machine hydration lost authenticated membership")
			}
		}
		encoded, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), "private_key") || strings.Contains(string(encoded), "certificate") {
			t.Fatal("machine inspection leaked launch credentials")
		}
	}
	links := make(map[string]*transport.Peers)
	for _, p := range reopened.Ports {
		link, err := transport.OpenPeers(transport.Configuration{Port: p.Name, Peers: p.Peers})
		if err != nil {
			t.Fatal(err)
		}
		links[p.Name] = link
		t.Cleanup(func() {
			if err := link.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	waitFor(t, "all three local attachments to authenticate", func() bool {
		for _, link := range links {
			for _, peer := range link.List() {
				if !peer.Connected {
					return false
				}
			}
		}
		return true
	})
	for _, from := range []string{"host", "dpu", "server"} {
		for _, to := range []string{"host", "dpu", "server"} {
			if from == to {
				continue
			}
			payload := from + "->" + to
			if result := links[from].TrySend(devapi.PeerID(byPort[to].BindingID), []byte(payload)); result != devapi.SendQueued {
				t.Fatalf("%s: %v", payload, result)
			}
			waitFor(t, payload, func() bool {
				message, ok := links[to].TryReceive()
				if ok && (message.From != devapi.PeerID(byPort[from].BindingID) || string(message.Data) != payload) {
					t.Fatalf("incorrect sender or payload for %s", payload)
				}
				return ok
			})
		}
	}
}

func TestThreePortPairingRejectedWithoutChangingIdentity(t *testing.T) {
	s, d := threePortDevice(t)
	want := "cross-catalog device pairing requires a two-port device"
	if _, err := s.Offer(t.Context(), "lab/triple:host", "127.0.0.1:7443", "127.0.0.1:7443"); err == nil || err.Error() != want {
		t.Fatalf("offer: %v", err)
	}
	p := d.Ports[0]
	if err := s.Store.SetDevicePeer(t.Context(), d.ID, p.Name, "", "offer", p.Policy, p.Policy); err == nil || err.Error() != want {
		t.Fatalf("direct pairing mutation: %v", err)
	}
	loaded, err := s.Resolve(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Ports, loaded.Ports) {
		t.Fatal("rejected pairing changed local identities")
	}
}

func TestThreePortMembershipFailsClosed(t *testing.T) {
	_, original := threePortDevice(t)
	for _, change := range []func(*domain.VirtualDevice){
		func(d *domain.VirtualDevice) { d.Ports = d.Ports[:2] },
		func(d *domain.VirtualDevice) { d.Ports[0].Name = "unexpected" },
		func(d *domain.VirtualDevice) { d.Ports[0].BindingID = d.Ports[1].BindingID },
		func(d *domain.VirtualDevice) { d.Ports[0].Policy.Port = "server" },
		func(d *domain.VirtualDevice) { d.Ports[0].Policy.PeerID = "untrusted" },
		func(d *domain.VirtualDevice) { d.Ports[0].Offer = "pending" },
	} {
		d := original
		d.Ports = append([]domain.DevicePort(nil), original.Ports...)
		change(&d)
		if err := d.HydrateLocalPeers(); err == nil || err.Error() != "local device membership is invalid\n  device ID: "+original.ID {
			t.Fatalf("corrupt membership: %v", err)
		}
	}
	d := domain.VirtualDevice{Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports()}}
	if err := preparePorts(&d); err == nil || err.Error() != "device requires at least one port" {
		t.Fatalf("port count 0: %v", err)
	}
}

func TestThreePortMalformedCredentialsKeepTheirCause(t *testing.T) {
	_, original := threePortDevice(t)
	for _, change := range []func(*transport.Config){
		func(c *transport.Config) { c.PrivateKey = []byte("invalid key") },
		func(c *transport.Config) { c.Certificate = []byte("invalid certificate") },
	} {
		d := original
		d.Ports = append([]domain.DevicePort(nil), original.Ports...)
		change(&d.Ports[0].Policy)
		err := d.HydrateLocalPeers()
		var diagnosticError *diagnostic.Error
		if !errors.As(err, &diagnosticError) || diagnosticError.Code != diagnostic.CodeCorrupt || errors.Unwrap(err) == nil {
			t.Fatalf("missing corruption classification or wrapped cause: %v", err)
		}
		if strings.Contains(err.Error(), "invalid key") || strings.Contains(err.Error(), "invalid certificate") {
			t.Fatal("diagnostic leaked credential contents")
		}
	}
}
