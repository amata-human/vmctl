// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
)

func TestDeviceParametersRoundTrip(t *testing.T) {
	path, input := deviceStack(t)
	input = []byte(strings.Replace(string(input), "build: ./simple", "build: ./simple\n    parameters: {mac: '02:00:00:01:00:02', count: '2', empty: ''}", 1))
	c, err := decode(path, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	output, err := Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	again, err := decode(path, output)
	if err != nil {
		t.Fatal(err)
	}
	p := again.Devices["simple0"].Parameters
	if p["mac"] != "02:00:00:01:00:02" || p["count"] != "2" || len(p) != 3 {
		t.Fatalf("parameters lost: %v", p)
	}
}
func TestDeviceParametersRejectNonStringMapping(t *testing.T) {
	for _, value := range []string{"null", "[]", "{count: 2}", "{flag: true}", "{key: null}", "{1: 'value'}", "{'': 'value'}", "{nested: {x: y}}", "{x: a, x: b}"} {
		t.Run(value, func(t *testing.T) {
			path, input := deviceStack(t)
			input = []byte(strings.Replace(string(input), "build: ./simple", "build: ./simple\n    parameters: "+value, 1))
			if _, err := decode(path, input); err == nil {
				t.Fatal("accepted invalid parameters")
			}
		})
	}
}

func TestParameterMappingDiagnostics(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"parameters: []", "line 1: device parameters must be a string mapping"},
		{"parameters: {size: 2}", "line 1: device parameters require nonempty string keys and string values"},
	} {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(tc.input), &node); err != nil {
			t.Fatal(err)
		}
		if err := rejectCoercedStrings(&node); err == nil || err.Error() != tc.want {
			t.Fatalf("diagnostic: %v", err)
		}
	}
}
