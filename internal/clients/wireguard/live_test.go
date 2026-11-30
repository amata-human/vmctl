// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package wireguard

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingLinks struct {
	wireguard []toolip.WireGuardLink
	vxlans    []toolip.VXLAN
	removed   []toolip.OwnedLink
	overlay   toolip.OverlayObservation
	err       error
}

func (l *recordingLinks) EnsureWireGuardLink(_ context.Context, _ int, link toolip.WireGuardLink) error {
	l.wireguard = append(l.wireguard, link)
	return l.err
}
func (l *recordingLinks) EnsureVXLAN(_ context.Context, _ int, link toolip.VXLAN) error {
	l.vxlans = append(l.vxlans, link)
	return l.err
}
func (l *recordingLinks) ObserveOverlay(_ context.Context, _ int, _ toolip.Overlay) (toolip.OverlayObservation, error) {
	return l.overlay, l.err
}
func (l *recordingLinks) RemoveOwnedLink(_ context.Context, _ int, link toolip.OwnedLink) error {
	l.removed = append(l.removed, link)
	return l.err
}

type recordingRunner struct {
	specs  []subprocess.Spec
	output []byte
	stdin  []byte
	err    error
}

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	if spec.Stdin != nil {
		data, err := io.ReadAll(spec.Stdin)
		if err != nil {
			return err
		}
		r.stdin = data
	}
	return r.err
}
func (r *recordingRunner) Output(_ context.Context, spec subprocess.Spec) ([]byte, error) {
	r.specs = append(r.specs, spec)
	return r.output, r.err
}

func TestLiveConfiguresTypedLinksAndWireGuardPeer(t *testing.T) {
	links := &recordingLinks{}
	runner := &recordingRunner{}
	client := &Live{links: links, runner: runner}
	request := testConfigureRequest()
	request.Interface.PrivateKeyPath = filepath.Join(t.TempDir(), "private.key")
	if err := os.WriteFile(request.Interface.PrivateKeyPath, []byte("private-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := client.Configure(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if len(links.wireguard) != 1 || links.wireguard[0] != (toolip.WireGuardLink{Name: "vmpair", Alias: "vm:pair:pair-id", Address: "fd6d::/127", MTU: 1380}) {
		t.Fatalf("WireGuard links = %#v", links.wireguard)
	}
	if len(links.vxlans) != 1 || links.vxlans[0].Device != "vmpair" || links.vxlans[0].Bridge != "vmbfabric" || links.vxlans[0].VNI != 7700 {
		t.Fatalf("VXLAN links = %#v", links.vxlans)
	}
	if len(runner.specs) != 1 {
		t.Fatalf("commands = %#v", runner.specs)
	}
	command := runner.specs[0]
	joined := command.Executable + " " + strings.Join(command.Arguments, " ")
	for _, want := range []string{
		"nsenter --target 4242 --net -- wg set vmpair", "listen-port 51820", "private-key /dev/stdin",
		"peer remote-key", "allowed-ips fd6d::1/128", "endpoint 203.0.113.20:51820", "persistent-keepalive 25",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("WireGuard command missing %q: %q", want, joined)
		}
	}
	if string(runner.stdin) != "private-key\n" {
		t.Fatalf("WireGuard stdin = %q", runner.stdin)
	}
}

func TestLiveReportsPrivateKeyOpenFailureBeforeRunningWireGuard(t *testing.T) {
	links := &recordingLinks{}
	runner := &recordingRunner{}
	client := &Live{links: links, runner: runner}
	request := testConfigureRequest()
	request.Interface.PrivateKeyPath = filepath.Join(t.TempDir(), "missing.key")

	err := client.Configure(t.Context(), request)

	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "open WireGuard private key") {
		t.Fatalf("Configure() error = %v", err)
	}
	if len(runner.specs) != 0 {
		t.Fatalf("commands = %#v, want none", runner.specs)
	}
}

func TestLiveObservesTypedPeerStatistics(t *testing.T) {
	links := &recordingLinks{overlay: toolip.OverlayObservation{State: toolip.OverlayReady}}
	runner := &recordingRunner{output: []byte(
		"private-key\tpublic-key\t51820\toff\n" +
			"remote-key\t(none)\t10.0.0.20:51820\tfd6d::1/128\t1786982400\t1234\t5678\t25\n",
	)}
	client := &Live{links: links, runner: runner}
	configured := testConfigureRequest()
	observed, err := client.Observe(t.Context(), ObserveRequest(configured))
	if err != nil {
		t.Fatal(err)
	}
	wantHandshake := time.Unix(1786982400, 0).UTC()
	if observed.Runtime != RuntimeReady || observed.ObservedEndpoint != "10.0.0.20:51820" ||
		!observed.LatestHandshake.Equal(wantHandshake) || observed.ReceivedBytes != 1234 || observed.TransmittedBytes != 5678 {
		t.Fatalf("observation = %#v", observed)
	}
}

func TestLiveObservationKeepsLinkFailureWhenPeerIsAbsent(t *testing.T) {
	links := &recordingLinks{overlay: toolip.OverlayObservation{State: toolip.OverlayPartial, Detail: "vxlan-detached"}}
	client := &Live{links: links, runner: &recordingRunner{output: []byte("private\tpublic\t51820\toff\n")}}
	configured := testConfigureRequest()
	observed, err := client.Observe(t.Context(), ObserveRequest(configured))
	if err != nil {
		t.Fatal(err)
	}
	if observed.Runtime != RuntimePartial || observed.Detail != "vxlan-detached" {
		t.Fatalf("observation = %#v", observed)
	}
}

func TestLiveRejectsMalformedPeerCounters(t *testing.T) {
	_, _, err := parsePeer([]byte("remote-key\t(none)\t(none)\tfd6d::1/128\tbad\t1\t2\t25\n"), "remote-key", "fd6d::1/128")
	if err == nil || !strings.Contains(err.Error(), "invalid peer observation") {
		t.Fatalf("parsePeer error = %v", err)
	}
}

func TestLiveRemovePreservesLinkFailure(t *testing.T) {
	cause := errors.New("ownership conflict")
	links := &recordingLinks{err: cause}
	client := &Live{links: links, runner: &recordingRunner{}}
	err := client.Remove(t.Context(), RemoveRequest{
		PairID: "pair-id", NamespacePID: 4242,
		Interface: Interface{Name: "vmpair", Alias: "vm:pair:pair-id"},
		Segments:  []Segment{{Name: "vmxsegment", Alias: "vm:segment:pair-id:segment-id"}},
	})
	if !errors.Is(err, cause) || len(links.removed) != 1 {
		t.Fatalf("Remove = %v, links = %#v", err, links.removed)
	}
}

func testConfigureRequest() ConfigureRequest {
	return ConfigureRequest{
		PairID: "pair-id", NamespacePID: 4242,
		Interface: Interface{
			Name: "vmpair", Alias: "vm:pair:pair-id", Address: "fd6d::/127", MTU: 1380,
			ListenPort: 51820, PrivateKeyPath: "/keys/pair",
		},
		Peer: Peer{
			PublicKey: "remote-key", AllowedIP: "fd6d::1/128", Endpoint: "203.0.113.20:51820", PersistentKeepalive: 25,
		},
		Segments: []Segment{{
			Name: "vmxsegment", Alias: "vm:segment:pair-id:segment-id", Bridge: "vmbfabric", MTU: 1300,
			VNI: 7700, Port: 4789, LocalIP: "fd6d::", RemoteIP: "fd6d::1",
		}},
	}
}
