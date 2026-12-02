// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmdconfig

import (
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/logging"
)

func TestDefaultIsValidAndComplete(t *testing.T) {
	config := Default()
	if config.ReconciliationInterval != 30*time.Second {
		t.Fatalf("reconciliation interval = %s, want 30s", config.ReconciliationInterval)
	}
	if err := config.Validate(); err != nil {
		t.Fatalf("Default().Validate() error = %v", err)
	}
	if config.RequestTimeout != 24*time.Hour {
		t.Fatalf("RequestTimeout = %s, want 24h", config.RequestTimeout)
	}
	if config.LogLevel != logging.LevelInfo {
		t.Fatalf("LogLevel = %q, want info", config.LogLevel)
	}
	if config.ActionTimeout != 12*time.Hour {
		t.Fatalf("ActionTimeout = %s, want 12h", config.ActionTimeout)
	}
	if config.ImageValidationTimeout != 2*time.Hour {
		t.Fatalf("ImageValidationTimeout = %s, want 2h", config.ImageValidationTimeout)
	}
	if config.RuntimeLaunchTimeout != 5*time.Minute {
		t.Fatalf("RuntimeLaunchTimeout = %s, want 5m", config.RuntimeLaunchTimeout)
	}
	if config.PowerRequestTimeout != 5*time.Minute {
		t.Fatalf("PowerRequestTimeout = %s, want 5m", config.PowerRequestTimeout)
	}
	if config.DefaultImageRegistry != "" {
		t.Fatalf("DefaultImageRegistry = %q, want opt-in empty default", config.DefaultImageRegistry)
	}
	if config.StrictHostKeyChecking {
		t.Fatal("StrictHostKeyChecking is on by default, want opt-in")
	}
}

func TestValidateReconciliationInterval(t *testing.T) {
	for _, interval := range []time.Duration{0, -time.Second} {
		config := Default()
		config.ReconciliationInterval = interval
		err := config.Validate()
		want := "vm daemon configuration is invalid\n  setting: reconciliation_interval\n  received interval: " + interval.String() + "\n  expected: a duration greater than zero"
		if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) || err.Error() != want {
			t.Fatalf("Validate() error = %v, want %s", err, want)
		}
	}
	config := Default()
	config.ReconciliationInterval = config.RequestTimeout + time.Hour
	if err := config.Validate(); err != nil {
		t.Fatalf("interval must be independent of request/action budgets: %v", err)
	}
}

func TestValidateRejectsInvalidDefaultImageRegistry(t *testing.T) {
	config := Default()
	config.DefaultImageRegistry = "https://registry.example.com/team"
	err := config.Validate()
	want := "vm daemon configuration is invalid\n" +
		"  setting: default_image_registry\n" +
		"  problem: registry host is invalid\n" +
		"  hint: use an explicit registry host such as registry.example.com, or remove the setting"
	if err == nil || err.Error() != want {
		t.Fatalf("Validate() error = %q, want %q", err, want)
	}
}

func TestValidateRejectsUnsupportedLogLevel(t *testing.T) {
	config := Default()
	config.LogLevel = "trace"
	err := config.Validate()
	if err == nil || !strings.Contains(err.Error(), "setting: log_level") || !strings.Contains(err.Error(), "received value: trace") {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestValidateRejectsNonPositiveTimeout(t *testing.T) {
	config := Default()
	config.ImageValidationTimeout = 0
	err := config.Validate()
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("Validate() error = %v, want invalid input", err)
	}
	want := "vm daemon configuration is invalid\n" +
		"  setting: image_validation_timeout\n" +
		"  received timeout: 0s\n" +
		"  expected: a duration greater than zero"
	if err.Error() != want {
		t.Fatalf("Validate() error = %q, want %q", err, want)
	}
}

func TestValidateRejectsActionLongerThanRequest(t *testing.T) {
	config := Default()
	config.ActionTimeout = config.RequestTimeout + time.Second
	want := "vm daemon configuration is invalid\n" +
		"  setting: action_timeout\n" +
		"  received timeout: 24h0m1s\n" +
		"  expected: no greater than request_timeout (24h0m0s)"
	if err := config.Validate(); err == nil || err.Error() != want {
		t.Fatalf("Validate() error = %q, want %q", err, want)
	}
}

func TestValidateRejectsPhaseLongerThanAction(t *testing.T) {
	config := Default()
	config.ImageBuildTimeout = config.ActionTimeout + time.Second
	want := "vm daemon configuration is invalid\n" +
		"  setting: image_build_timeout\n" +
		"  received timeout: 12h0m1s\n" +
		"  expected: no greater than action_timeout (12h0m0s)"
	if err := config.Validate(); err == nil || err.Error() != want {
		t.Fatalf("Validate() error = %q, want %q", err, want)
	}
}

func TestValidateRejectsInvalidSnapshotCaptureWorkers(t *testing.T) {
	c := Default()
	c.SnapshotCaptureWorkers = 9
	err := c.Validate()
	want := "vm daemon configuration is invalid\n  setting: snapshot_capture_workers\n  received value: 9\n  expected: an integer between 1 and 8"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestSnapshotMigrationBandwidthValidation(t *testing.T) {
	c := Default()
	if c.SnapshotMigrationBandwidthMiB != 1024 {
		t.Fatal("unexpected bandwidth default")
	}
	c.SnapshotMigrationBandwidthMiB = 0
	err := c.Validate()
	want := "vm daemon configuration is invalid\n  setting: snapshot_migration_bandwidth_mib\n  received value: 0\n  expected: an integer between 1 and 8796093022207 MiB/s"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v; want %s", err, want)
	}
}
