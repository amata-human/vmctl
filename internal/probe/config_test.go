// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDecodeRegistrationNormalizesProviders(t *testing.T) {
	registration, err := DecodeRegistration(`{
	  "version": 1,
	  "readiness": {"provider":"http", "transport":"vsock", "port":8080, "path":"/readyz"},
	  "health": {"provider":"guest-agent", "command":["/bin/true"]}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := registration.Readiness.Timeout.Duration(); got != 3*time.Second {
		t.Fatalf("timeout = %s", got)
	}
	if len(registration.Readiness.SuccessStatuses) != 100 || registration.Readiness.Method != "GET" {
		t.Fatalf("HTTP defaults not normalized: %#v", registration.Readiness)
	}
	if registration.Health.Attempts != 1 {
		t.Fatalf("attempts = %d", registration.Health.Attempts)
	}
}

func TestDecodeRegistrationRejectsInvalidSchemas(t *testing.T) {
	tests := []struct{ name, raw, want string }{
		{"version", `{"version":2,"readiness":{"provider":"ssh"}}`, "unsupported version"},
		{"unknown field", `{"version":1,"readiness":{"provider":"ssh","wat":true}}`, "unknown field"},
		{"provider field", `{"version":1,"readiness":{"provider":"ssh","port":22}}`, "incompatible"},
		{"network HTTP", `{"version":1,"readiness":{"provider":"http","transport":"network","port":80}}`, "only vsock"},
		{"cloud health", `{"version":1,"health":{"provider":"cloud-init","success_marker":"READY","failure_marker":"ERROR"}}`, "readiness-only"},
		{"numeric duration", `{"version":1,"readiness":{"provider":"ssh","timeout":3}}`, "duration string"},
		{"health reboots", `{"version":1,"health":{"provider":"ssh","reboots":1}}`, "readiness-only"},
		{"HTTP reboots", `{"version":1,"readiness":{"provider":"http","port":80,"reboots":1}}`, "incompatible"},
		{"trailing", `{"version":1,"readiness":{"provider":"ssh"}} {}`, "trailing"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := DecodeRegistration(test.raw)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestReadOverrideDisablesAndReplacesWholeSlots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probes.yaml")
	if err := os.WriteFile(path, []byte("version: 1\nreadiness: disabled\nhealth:\n  provider: ssh\n  user: operator\n  command: [true]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	override, err := ReadOverride(path)
	if err != nil {
		t.Fatal(err)
	}
	defaults := &domain.ProbeRegistration{Version: 1, Readiness: &domain.ProbeSpec{Provider: "ssh"}, Health: &domain.ProbeSpec{Provider: "http", Port: 80}}
	resolved := Resolve(defaults, override)
	if resolved.Readiness != nil {
		t.Fatal("disabled readiness survived")
	}
	if resolved.Health.Provider != "ssh" || resolved.Health.User != "operator" || resolved.Health.Port != 0 {
		t.Fatalf("override was partially merged: %#v", resolved.Health)
	}
}

func TestReadOverrideRejectsUnknownYAMLField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probes.yaml")
	if err := os.WriteFile(path, []byte("health:\n  provider: ssh\n  mystery: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOverride(path); err == nil || !strings.Contains(err.Error(), "mystery") {
		t.Fatalf("error = %v", err)
	}
}

func TestRejectReturnsErrorForIncompleteFieldDefinition(t *testing.T) {
	if err := reject(nil, "readiness", "dangling"); err == nil || !strings.Contains(err.Error(), "definition is incomplete") {
		t.Fatalf("reject error = %v", err)
	}
}
