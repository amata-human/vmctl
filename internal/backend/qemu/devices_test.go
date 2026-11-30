// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestNativeDevicesKeepIndependentMembership(t *testing.T) {
	var attachments []domain.DeviceAttachment
	for i := 0; i < 2; i++ {
		attachments = append(attachments, domain.DeviceAttachment{
			Port: "left", Library: fmt.Sprintf("/devices/%d.so", i), PCIAddress: fmt.Sprintf("0000:%02x:00.0", i+2),
			Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports("left", "right")},
			Policy:     transport.Config{Version: 1, BindingID: fmt.Sprintf("local%d", i), Port: "left", PeerID: fmt.Sprintf("remote%d", i), Network: "unix", Address: fmt.Sprintf("/run/device%d.sock", i), Server: true},
		})
	}
	request := startRequest(domain.Machine{Devices: attachments}, domain.NetworkAttachment{}, backend.StartOptions{})
	if len(request.Devices) != 2 {
		t.Fatalf("devices=%d", len(request.Devices))
	}
	for i, got := range request.Devices {
		want := attachments[i]
		if got.PCIAddress != want.PCIAddress || got.Library != want.Library || !reflect.DeepEqual(got.Interface, want.Descriptor.Ports[want.Port]) || got.Configuration.Port != want.Port || len(got.Configuration.Peers) != 1 || got.Configuration.Peers[0].Port != "right" || !reflect.DeepEqual(got.Configuration.Peers[0].Transport, want.Policy) {
			t.Fatalf("device %d lost its library, PCI identity or peer authorization", i)
		}
	}
}

func TestNativeFilesystemGrantsFollowDeviceIdentity(t *testing.T) {
	attachments := []domain.DeviceAttachment{
		{DeviceID: "first", Port: "left", Descriptor: domain.DeviceDescriptor{Filesystem: true}},
		{DeviceID: "first", Port: "right", Descriptor: domain.DeviceDescriptor{Filesystem: true}},
		{DeviceID: "second", Port: "left", Descriptor: domain.DeviceDescriptor{Filesystem: true}},
	}
	options := backend.StartOptions{DeviceFilesystems: map[string]string{"first": "/private/first/files", "second": "/private/second/files"}}
	request := startRequest(domain.Machine{Devices: attachments}, domain.NetworkAttachment{}, options)
	for i, attached := range attachments {
		if !request.Devices[i].Filesystem || request.Devices[i].FilesystemDirectory != options.DeviceFilesystems[attached.DeviceID] {
			t.Fatal("filesystem grant changed")
		}
	}
}

func TestNativePairPolicyBecomesCoreMembership(t *testing.T) {
	for _, port := range []string{"host", "bmc"} {
		peerPort := "host"
		if port == "host" {
			peerPort = "bmc"
		}
		policy := transport.Config{Version: 1, BindingID: "local", Port: port, PeerID: "remote", Network: "tcp", Address: "192.0.2.1:7443", Server: port == "host"}
		attachment := domain.DeviceAttachment{Port: port, Library: "/devices/model.so", Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports("host", "bmc")}, Policy: policy}
		request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{attachment}}, domain.NetworkAttachment{}, backend.StartOptions{})
		got := request.Devices[0].Configuration
		if got.Port != port || len(got.Peers) != 1 || got.Peers[0].Port != peerPort || !reflect.DeepEqual(got.Peers[0].Transport, policy) {
			t.Fatalf("incorrect core membership for %s", port)
		}
	}
}

func TestNativeThreePortMembershipReachesLaunch(t *testing.T) {
	attachment := domain.DeviceAttachment{Port: "dpu", Library: "/devices/model.so", Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports("host", "dpu", "server")}}
	for _, remote := range []string{"host", "server"} {
		attachment.Peers = append(attachment.Peers, transport.PeerConfig{Port: remote, Transport: transport.Config{BindingID: "dpu-id", Port: "dpu", PeerID: remote + "-id", Network: "unix", Address: "@" + remote}})
	}
	request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{attachment}}, domain.NetworkAttachment{}, backend.StartOptions{})
	if got := request.Devices[0].Configuration; got.Port != "dpu" || !reflect.DeepEqual(got.Peers, attachment.Peers) {
		t.Fatal("launch dropped or replaced authorized local peers")
	}
}

func TestInvalidNativePortCountDoesNotBecomeEmptyMembership(t *testing.T) {
	// A zero-port descriptor is structurally corrupt: the attachment's own
	// "host" port cannot exist in it. A four-port descriptor is a legitimate
	// shape, but with no persisted Peers (HydrateLocalPeers never ran here),
	// an empty membership would wrongly look "correct" instead of corrupt.
	for _, ports := range [][]string{nil, {"a", "b", "c", "d"}} {
		attachment := domain.DeviceAttachment{Port: "host", Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports(ports...)}}
		request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{attachment}}, domain.NetworkAttachment{}, backend.StartOptions{})
		if err := request.Devices[0].Configuration.Validate(); err == nil {
			t.Fatalf("invalid ports %q became valid empty membership", ports)
		}
	}
}

func TestSinglePortDeviceHasNoPeers(t *testing.T) {
	// Unlike three-or-more-port devices, a single-port device has no other
	// port to peer with; an empty membership is the correct, valid shape.
	attachment := domain.DeviceAttachment{Port: "host", Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports("host")}}
	request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{attachment}}, domain.NetworkAttachment{}, backend.StartOptions{})
	if err := request.Devices[0].Configuration.Validate(); err != nil {
		t.Fatalf("single-port device should have valid empty membership: %v", err)
	}
	if len(request.Devices[0].Configuration.Peers) != 0 {
		t.Fatalf("single-port device should have no peers: %+v", request.Devices[0].Configuration.Peers)
	}
}

func TestFourPortDeviceUsesItsHydratedMembership(t *testing.T) {
	// Real launches only reach here after HydrateLocalPeers has populated
	// Peers with the full N-1 set; this must pass through unchanged, not be
	// collapsed into the two-port single-peer fallback.
	hydrated := []transport.PeerConfig{
		{Port: "dpu", Transport: transport.Config{PeerID: "p-dpu"}},
		{Port: "server", Transport: transport.Config{PeerID: "p-server"}},
		{Port: "dpu-b", Transport: transport.Config{PeerID: "p-dpu-b"}},
	}
	attachment := domain.DeviceAttachment{
		Port: "host", Descriptor: domain.DeviceDescriptor{Ports: devicetest.Ports("host", "dpu", "server", "dpu-b")}, Peers: hydrated,
	}
	request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{attachment}}, domain.NetworkAttachment{}, backend.StartOptions{})
	if !reflect.DeepEqual(request.Devices[0].Configuration.Peers, hydrated) {
		t.Fatalf("four-port device must use its hydrated membership unchanged: %+v", request.Devices[0].Configuration.Peers)
	}
}

func TestNativeAttachmentSelectsItsPortInterface(t *testing.T) {
	ports := devicetest.Ports("client", "server")
	server := ports["server"]
	server.PCI.DeviceID++
	server.PCI.ClassID = 0x0200
	server.PCI.Revision = 1
	server.BARs = []uint64{8192, 4096}
	server.DMA = true
	ports["server"] = server
	var attachments []domain.DeviceAttachment
	for _, port := range []string{"server", "client"} {
		attachments = append(attachments, domain.DeviceAttachment{Port: port, Library: "/devices/model.so", Descriptor: domain.DeviceDescriptor{Ports: ports}})
	}
	request := startRequest(domain.Machine{Devices: attachments}, domain.NetworkAttachment{}, backend.StartOptions{})
	for i, want := range []string{"server", "client"} {
		if !reflect.DeepEqual(request.Devices[i].Interface, ports[want]) {
			t.Fatalf("attachment %d selected the wrong interface: %+v", i, request.Devices[i].Interface)
		}
	}
}

func TestNativeAttachmentsRetainPCIAndEnableLifecycleObservation(t *testing.T) {
	controller := domain.DeviceAttachment{Descriptor: domain.DeviceDescriptor{}, Lifecycle: []string{"observe"}}
	request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{controller}}, domain.NetworkAttachment{}, backend.StartOptions{})
	if !request.ObserveLifecycle || len(request.Devices) != 1 {
		t.Fatalf("request=%+v", request)
	}
	controller.Lifecycle = []string{"ensure_on"}
	request = startRequest(domain.Machine{Devices: []domain.DeviceAttachment{controller}}, domain.NetworkAttachment{}, backend.StartOptions{})
	if request.ObserveLifecycle || len(request.Devices) != 1 {
		t.Fatalf("target gets observation or PCI device: %+v", request)
	}
}

func TestChipEndpointCreatesNoNativeFrontendOrPeer(t *testing.T) {
	descriptor := domain.DeviceDescriptor{Ports: map[string]device.PCIInterface{"host": {PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}}, "chip": {Chip: true}}}
	chip := domain.DeviceAttachment{DeviceID: "power", Port: "chip", Descriptor: descriptor, Lifecycle: []string{"ensure_on"}}
	request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{chip}}, domain.NetworkAttachment{}, backend.StartOptions{})
	if len(request.Devices) != 0 || request.ObserveLifecycle {
		t.Fatalf("chip has frontend: %+v", request)
	}
	host := domain.DeviceAttachment{DeviceID: "power", Port: "host", Descriptor: descriptor, Lifecycle: []string{"observe"}}
	request = startRequest(domain.Machine{Devices: []domain.DeviceAttachment{host}}, domain.NetworkAttachment{}, backend.StartOptions{DeviceStateDirectory: "/catalog"})
	if len(request.Devices) != 1 || !request.ObserveLifecycle {
		t.Fatalf("missing host frontend: %+v", request)
	}
	native := request.Devices[0]
	if len(native.Configuration.Peers) != 0 {
		t.Fatal("chip has peer transport")
	}
	if native.Daemon == nil || native.Daemon.DeviceID != "power" || native.Daemon.Directory != "/catalog" || native.Daemon.Port != "host" {
		t.Fatalf("wrong scope: %+v", native.Daemon)
	}
}

func TestChipControllerGetsDaemonWithoutHostObservation(t *testing.T) {
	host := domain.DeviceAttachment{DeviceID: "board", Port: "host", Descriptor: domain.DeviceDescriptor{Ports: map[string]device.PCIInterface{"host": {}, "chip": {Chip: true}}}}
	request := startRequest(domain.Machine{Devices: []domain.DeviceAttachment{host}}, domain.NetworkAttachment{}, backend.StartOptions{DeviceStateDirectory: "/catalog"})
	if len(request.Devices) != 1 || request.Devices[0].Daemon == nil || request.ObserveLifecycle {
		t.Fatalf("scoped chip control missing or implicit host observation: %+v", request)
	}
}
