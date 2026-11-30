// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import "testing"

func TestRegistrationRequiresExactlyOneSetup(t *testing.T) {
	t.Cleanup(resetRegistration)
	if _, err := open("unused"); err == nil || err.Error() != "native device has no registered setup callback" {
		t.Fatalf("missing setup: %v", err)
	}
	want := "native device must register exactly one setup callback"
	if err := RegisterSetup("test", []string{"left", "right"}, nil); err == nil || err.Error() != want {
		t.Fatalf("nil setup: %v", err)
	}
	if err := RegisterSetup("test", []string{"left", "right"}, basicSetup); err != nil {
		t.Fatal(err)
	}
	if err := RegisterSetup("test", []string{"left", "right"}, basicSetup); err == nil || err.Error() != want {
		t.Fatalf("duplicate setup: %v", err)
	}
}

func resetRegistration() {
	registration.Lock()
	registration.definition = nil
	registration.Unlock()
}
