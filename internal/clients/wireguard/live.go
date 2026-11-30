// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package wireguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type linkClient interface {
	EnsureWireGuardLink(context.Context, int, toolip.WireGuardLink) error
	EnsureVXLAN(context.Context, int, toolip.VXLAN) error
	ObserveOverlay(context.Context, int, toolip.Overlay) (toolip.OverlayObservation, error)
	RemoveOwnedLink(context.Context, int, toolip.OwnedLink) error
}

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
	Output(context.Context, subprocess.Spec) ([]byte, error)
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}
func (liveRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	return subprocess.Output(ctx, spec)
}

type Live struct {
	links  linkClient
	runner commandRunner
}

var _ Client = (*Live)(nil)

func NewLive(links toolip.Client) *Live { return &Live{links: links, runner: liveRunner{}} }

func (c *Live) Configure(ctx context.Context, request ConfigureRequest) error {
	if err := c.links.EnsureWireGuardLink(ctx, request.NamespacePID, ipWireGuard(request.Interface)); err != nil {
		return fmt.Errorf("configure WireGuard link: %w", err)
	}
	privateKey, err := os.ReadFile(request.Interface.PrivateKeyPath)
	if err != nil {
		return fmt.Errorf("open WireGuard private key: %w", err)
	}
	arguments := []string{"--target", strconv.Itoa(request.NamespacePID), "--net", "--", "wg", "set", request.Interface.Name,
		"listen-port", strconv.Itoa(request.Interface.ListenPort), "private-key", "/dev/stdin",
		"peer", request.Peer.PublicKey, "allowed-ips", request.Peer.AllowedIP,
	}
	if request.Peer.Endpoint != "" {
		arguments = append(arguments, "endpoint", request.Peer.Endpoint)
	}
	arguments = append(arguments, "persistent-keepalive", strconv.Itoa(request.Peer.PersistentKeepalive))
	if err := action.Do(ctx, "configure WireGuard peer", func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "configure WireGuard peer", Executable: "nsenter", Arguments: arguments,
			Stdin: bytes.NewReader(privateKey),
		})
	}); err != nil {
		return fmt.Errorf("configure WireGuard peer: %w", err)
	}
	for _, segment := range request.Segments {
		if err := c.links.EnsureVXLAN(ctx, request.NamespacePID, ipVXLAN(request.Interface.Name, segment)); err != nil {
			return fmt.Errorf("configure VXLAN segment %s: %w", segment.Name, err)
		}
	}
	return nil
}

func (c *Live) Observe(ctx context.Context, request ObserveRequest) (Observation, error) {
	result := Observation{Runtime: RuntimeReady}
	for _, segment := range request.Segments {
		observed, err := c.links.ObserveOverlay(ctx, request.NamespacePID, toolip.Overlay{
			WireGuard: ipWireGuard(request.Interface), VXLAN: ipVXLAN(request.Interface.Name, segment),
		})
		if err != nil {
			return Observation{}, fmt.Errorf("inspect overlay links: %w", err)
		}
		if observed.State == toolip.OverlayPartial && result.Runtime == RuntimeReady {
			result.Runtime = RuntimePartial
			result.Detail = observed.Detail
		}
	}
	if result.Detail == "wireguard-absent" {
		return result, nil
	}
	arguments := []string{"--target", strconv.Itoa(request.NamespacePID), "--net", "--", "wg", "show", request.Interface.Name, "dump"}
	data, err := c.commandRunner().Output(ctx, subprocess.Spec{Operation: "inspect WireGuard peer", Executable: "nsenter", Arguments: arguments})
	if err != nil {
		return Observation{}, fmt.Errorf("inspect WireGuard peer: %w", err)
	}
	peer, found, err := parsePeer(data, request.Peer.PublicKey, request.Peer.AllowedIP)
	if err != nil {
		return Observation{}, err
	}
	if !found {
		if result.Runtime == RuntimeReady {
			result.Runtime = RuntimePartial
			result.Detail = "wireguard-peer-absent"
		}
		return result, nil
	}
	result.ObservedEndpoint = peer.endpoint
	if peer.handshake > 0 {
		result.LatestHandshake = timeFromUnix(peer.handshake)
	}
	result.ReceivedBytes = peer.received
	result.TransmittedBytes = peer.transmitted
	return result, nil
}

type peerObservation struct {
	endpoint    string
	handshake   int64
	received    uint64
	transmitted uint64
}

func parsePeer(data []byte, publicKey, allowedIP string) (peerObservation, bool, error) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, line := range lines {
		fields := strings.Split(line, "\t")
		if len(fields) != 8 || fields[0] != publicKey || fields[3] != allowedIP {
			continue
		}
		handshake, handshakeErr := strconv.ParseInt(fields[4], 10, 64)
		received, receivedErr := strconv.ParseUint(fields[5], 10, 64)
		transmitted, transmittedErr := strconv.ParseUint(fields[6], 10, 64)
		if handshakeErr != nil || handshake < 0 || receivedErr != nil || transmittedErr != nil {
			return peerObservation{}, false, errors.New("WireGuard returned an invalid peer observation")
		}
		endpoint := fields[2]
		if endpoint == "(none)" {
			endpoint = ""
		}
		return peerObservation{endpoint: endpoint, handshake: handshake, received: received, transmitted: transmitted}, true, nil
	}
	return peerObservation{}, false, nil
}

func (c *Live) Remove(ctx context.Context, request RemoveRequest) error {
	for _, segment := range request.Segments {
		if err := c.links.RemoveOwnedLink(ctx, request.NamespacePID, toolip.OwnedLink{Name: segment.Name, Alias: segment.Alias}); err != nil {
			return fmt.Errorf("remove VXLAN segment %s: %w", segment.Name, err)
		}
	}
	if err := c.links.RemoveOwnedLink(ctx, request.NamespacePID, toolip.OwnedLink{Name: request.Interface.Name, Alias: request.Interface.Alias}); err != nil {
		return fmt.Errorf("remove WireGuard interface: %w", err)
	}
	return nil
}

func ipWireGuard(value Interface) toolip.WireGuardLink {
	return toolip.WireGuardLink{Name: value.Name, Alias: value.Alias, Address: value.Address, MTU: value.MTU}
}

func ipVXLAN(device string, value Segment) toolip.VXLAN {
	return toolip.VXLAN{
		Name: value.Name, Alias: value.Alias, Bridge: value.Bridge, Device: device,
		LocalIP: value.LocalIP, RemoteIP: value.RemoteIP, VNI: value.VNI, Port: value.Port, MTU: value.MTU,
	}
}

func (c *Live) commandRunner() commandRunner {
	if c.runner == nil {
		return liveRunner{}
	}
	return c.runner
}
