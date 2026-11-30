// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestBridgeForwardingMaskCommands(t *testing.T) {
	for _, mask := range []uint16{0, 16384} {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			runner := &recordingCommandRunner{}
			client := &Live{runner: runner}
			if err := client.EnsureBridge(t.Context(), 4242, Bridge{Name: "vmbfabric", MTU: 1500, GroupForwardMask: mask}); err != nil {
				t.Fatal(err)
			}
			args := runner.specs[0].Arguments
			command := strings.Join(args, " ")
			if !strings.Contains(command, `ip link set dev "$1" type bridge group_fwd_mask "$3"`) || args[len(args)-1] != fmt.Sprint(mask) {
				t.Fatalf("bridge configuration = %q", command)
			}
		})
	}
}

func TestBridgeConfigurationFailurePreservesCause(t *testing.T) {
	cause := errors.New("permission denied")
	client := &Live{runner: &recordingCommandRunner{failAt: 1, err: cause}}
	err := client.EnsureBridge(t.Context(), 4242, Bridge{Name: "vmbfabric", MTU: 1500, GroupForwardMask: 16384})
	var detail *diagnostic.Error
	if !errors.Is(err, cause) || !errors.As(err, &detail) {
		t.Fatalf("error = %v, want diagnostic wrapping cause", err)
	}
	const want = "network bridge could not be configured\n  bridge: vmbfabric\n  system error: permission denied"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestHostBridgeForwardingMaskDriftIsRepaired(t *testing.T) {
	for _, tt := range []struct {
		name             string
		current, desired uint16
	}{
		{"enable", 0, 16384}, {"disable", 16384, 0}, {"unchanged", 16384, 16384},
	} {
		t.Run(tt.name, func(t *testing.T) {
			links := []byte(fmt.Sprintf(`[
{"ifname":"uplink0","master":"vmllink","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}},
{"ifname":"vmxexport","master":"vmllink","ifalias":"vm-export:export-id","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}},
{"ifname":"vmllink","ifalias":"vm-network-link:link-id","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"bridge","info_data":{"group_fwd_mask":"0x%x"}}}
]`, tt.current))
			runner := &recordingCommandRunner{outputs: [][]byte{links, nil, nil, links, nil, nil}}
			client := &Live{runner: runner}
			link := HostNetworkLink{Bridge: "vmllink", Alias: "vm-network-link:link-id", ExternalInterface: "uplink0", ExportInterface: "vmxexport", ExportAlias: "vm-export:export-id", MTU: 1500, GroupForwardMask: tt.desired}
			observation, err := client.ObserveHostNetworkLink(t.Context(), link)
			if err != nil {
				t.Fatal(err)
			}
			want := HostNetworkLinkReady
			if tt.current != tt.desired {
				want = HostNetworkLinkPartial
				if observation.Detail != "bridge group forwarding mask differs from the network options" {
					t.Fatalf("detail = %q", observation.Detail)
				}
			}
			if observation.State != want {
				t.Fatalf("observation = %#v, want %s", observation, want)
			}
			if err := client.EnsureHostNetworkLink(t.Context(), link); err != nil {
				t.Fatal(err)
			}
			var mutations []string
			for _, spec := range runner.specs {
				if len(spec.Arguments) > 0 && spec.Arguments[0] == "link" {
					mutations = append(mutations, strings.Join(spec.Arguments, " "))
				}
			}
			if tt.current == tt.desired {
				if len(mutations) != 0 {
					t.Fatalf("ready bridge mutated: %v", mutations)
				}
			} else if len(mutations) != 2 || mutations[0] != fmt.Sprintf("link set dev vmllink type bridge group_fwd_mask %d", tt.desired) || mutations[1] != "link set dev vmllink mtu 1500 up" {
				t.Fatalf("repair commands = %v", mutations)
			}
		})
	}
}

func TestBridgeForwardingMaskDecoding(t *testing.T) {
	for _, tt := range []struct {
		input   string
		want    bridgeForwardMask
		invalid bool
	}{
		{`"0x4000"`, 16384, false}, {`"0"`, 0, false}, {`16384`, 16384, false},
		{`"not-a-mask"`, 0, true}, {`65536`, 0, true}, {`"0x10000"`, 0, true},
	} {
		t.Run(tt.input, func(t *testing.T) {
			var got bridgeForwardMask
			err := json.Unmarshal([]byte(tt.input), &got)
			if tt.invalid {
				if err == nil {
					t.Fatal("invalid mask accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("mask = %d, want %d", got, tt.want)
			}
		})
	}
}
