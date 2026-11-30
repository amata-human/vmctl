// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package acceleration

import (
	"errors"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		input string
		want  Policy
	}{
		{input: "", want: Auto},
		{input: "auto", want: Auto},
		{input: " KVM ", want: KVM},
		{input: "tcg", want: TCG},
	}
	for _, test := range tests {
		policy, err := Parse(test.input)
		if err != nil {
			t.Fatalf("Parse(%q): %v", test.input, err)
		}
		if policy != test.want {
			t.Fatalf("Parse(%q) = %q, want %q", test.input, policy, test.want)
		}
	}
}

func TestParseRejectsInvalidPolicy(t *testing.T) {
	_, err := Parse("hvf")
	var policyError *PolicyError
	if !errors.Is(err, ErrInvalidPolicy) || !errors.As(err, &policyError) || policyError.Received != "hvf" {
		t.Fatalf("Parse() error = %#v", err)
	}
}
