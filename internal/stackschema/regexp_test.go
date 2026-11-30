// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackschema

import (
	"encoding/json"
	"os"
	"testing"
)

func TestRegexpParityWithDocumentationValidator(t *testing.T) {
	// Expectations were generated with Python's re.search, the matcher used by
	// the documentation's jsonschema validator. Keep this package-local corpus
	// independent of Go's matching implementation.
	data, err := os.ReadFile("testdata/pattern_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Values   []string
		Patterns []struct {
			Pattern string
			Matches []bool
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, test := range fixture.Patterns {
		compiled, err := compileRegexp(test.Pattern)
		if err != nil {
			t.Fatalf("%s: %v", test.Pattern, err)
		}
		if len(test.Matches) != len(fixture.Values) {
			t.Fatal("invalid parity fixture")
		}
		for index, value := range fixture.Values {
			if got := compiled.MatchString(value); got != test.Matches[index] {
				t.Errorf("pattern %q value %q = %t; Python validator expected %t", test.Pattern, value, got, test.Matches[index])
			}
		}
	}
}

func TestPositiveLookaheadDoesNotSearchPastNewline(t *testing.T) {
	compiled, err := compileRegexp(`^(?=.*[1-9])[^x]*(?![\s\S])`)
	if err != nil {
		t.Fatal(err)
	}
	if compiled.MatchString("zero\n1") {
		t.Fatal("digit after LF incorrectly satisfied the lookahead")
	}
	if !compiled.MatchString("1\nzero") {
		t.Fatal("digit before LF should satisfy the lookahead")
	}
}

func TestUnsupportedAssertionsFailRatherThanWeakenValidation(t *testing.T) {
	for _, pattern := range []string{`a(?=b)`, `a(?!b)`, `(?<=a)b`, `(?<!a)b`} {
		if _, err := compileRegexp(pattern); err == nil {
			t.Fatalf("unsupported assertion compiled: %s", pattern)
		}
	}
}
