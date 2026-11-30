// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProbeDurationJSONAndTextRoundTrip(t *testing.T) {
	want := ProbeDuration(1500 * time.Millisecond)
	if want.Duration() != 1500*time.Millisecond {
		t.Fatalf("Duration() = %s", want.Duration())
	}
	encoded, err := json.Marshal(want)
	if err != nil || string(encoded) != `"1.5s"` {
		t.Fatalf("MarshalJSON = %q, %v", encoded, err)
	}
	text, err := want.MarshalText()
	if err != nil || string(text) != "1.5s" {
		t.Fatalf("MarshalText = %q, %v", text, err)
	}
	var fromJSON, fromText ProbeDuration
	if err := json.Unmarshal(encoded, &fromJSON); err != nil {
		t.Fatal(err)
	}
	if err := fromText.UnmarshalText(text); err != nil {
		t.Fatal(err)
	}
	if fromJSON != want || fromText != want {
		t.Fatalf("round trips = %s and %s, want %s", fromJSON.Duration(), fromText.Duration(), want.Duration())
	}
}

func TestProbeDurationRejectsInvalidRepresentations(t *testing.T) {
	for name, data := range map[string][]byte{
		"JSON number":   []byte(`1500`),
		"bad JSON text": []byte(`"soon"`),
	} {
		t.Run(name, func(t *testing.T) {
			var duration ProbeDuration
			if err := json.Unmarshal(data, &duration); err == nil {
				t.Fatalf("UnmarshalJSON(%s) succeeded", data)
			} else if name == "JSON number" && !strings.Contains(err.Error(), "duration string") {
				t.Fatalf("error = %q", err)
			}
		})
	}
	var duration ProbeDuration
	if err := duration.UnmarshalText([]byte("eventually")); err == nil {
		t.Fatal("UnmarshalText accepted invalid duration")
	}
}
