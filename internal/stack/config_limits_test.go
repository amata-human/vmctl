// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"fmt"
	"strings"
	"testing"
)

func TestStackNICCountHasNoConfiguredMaximum(t *testing.T) {
	for _, version := range []string{"0.1", "0.2", "0.3", "0.4", "0.5", "0.6", "0.7"} {
		data := fmt.Sprintf("version: %q\nname: lab\nvms:\n  node:\n    image: base\n    nics:\n", version)
		for i := 0; i < 64; i++ {
			data += fmt.Sprintf("      - network: net%d\n", i)
		}
		config, err := decode("/lab/stack.yaml", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if len(config.VMs["node"].NICs) != 64 {
			t.Fatal("NICs lost")
		}
	}
}
func TestRemovedNICCapacityReportsMigration(t *testing.T) {
	_, err := decode("/lab/stack.yaml", []byte("name: lab\nvms:\n  node:\n    image: base\n    max_nic_slots: 8\n"))
	if err == nil || !strings.Contains(err.Error(), "remove max_nic_slots") {
		t.Fatalf("error = %v", err)
	}
}

func TestStackNICCapacityExcludesEgressAndNativeUplinks(t *testing.T) {
	for _, nics := range []string{"[]", "[{network: default}]"} {
		_, err := Load(writeConfig(t, `version: "0.6"
name: lab
networks:
  uplink: {}
devices:
  nic: {image: registry.example/nic:latest}
vms:
  node:
    image: base
    nics: `+nics+`
    allow_egress: true
    devices:
      nic: {source: nic, port: host, network: uplink}
`))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestStackEncodedEnvironmentLimit(t *testing.T) {
	value := strings.Repeat("'", 16384)
	if _, err := Load(writeConfig(t, fmt.Sprintf("name: lab\nvms:\n  node:\n    image: base\n    env:\n      A: {value: %q}\n", value))); err == nil {
		t.Fatal("Load accepted an encoded literal exceeding 64 KiB")
	}
	config, err := Load(writeConfig(t, "name: lab\nvms:\n  node:\n    image: base\n    env:\n      A: {valueFrom: {env: SOURCE}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.VMs["node"].ResolveEnv(func(string) (string, bool) { return value, true })
	if err == nil || err.Error() != "guest environment is too large\n  maximum encoded size: 65536 bytes" {
		t.Fatalf("resolved environment error = %v", err)
	}
}
