// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package architecture

import (
	"errors"
	"testing"
)

func TestResolveUsesHostAndNormalizesAliases(t *testing.T) {
	tests := []struct {
		requested string
		host      string
		want      string
	}{
		{host: "amd64", want: X86_64},
		{requested: "host", host: "arm64", want: AArch64},
		{requested: "x86", host: "arm64", want: X86_64},
		{requested: "amd64", host: "arm64", want: X86_64},
		{requested: "aarch", host: "amd64", want: AArch64},
		{requested: "arm64", host: "amd64", want: AArch64},
	}
	for _, test := range tests {
		got, err := Resolve(test.requested, test.host)
		if err != nil || got != test.want {
			t.Fatalf("Resolve(%q, %q) = %q, %v; want %q", test.requested, test.host, got, err, test.want)
		}
	}
}

func TestResolveRejectsUnsupportedArchitecture(t *testing.T) {
	_, err := Resolve("mips", "amd64")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Resolve error = %v, want ErrUnsupported", err)
	}
}

func TestSelectionRetainsHostAndCanonicalizesExplicitISA(t *testing.T) {
	for input, want := range map[string]string{"": "", "HOST": "host", "x86": X86_64, "arm64": AArch64} {
		got, err := Selection(input)
		if err != nil || got != want {
			t.Fatalf("Selection(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
}
