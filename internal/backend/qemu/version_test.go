// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"testing"

	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/clients/qemu/dryrun"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type versionClient struct {
	toolqemu.Client
	read func(context.Context, string) (string, error)
}

func (c versionClient) Version(ctx context.Context, arch string) (string, error) {
	return c.read(ctx, arch)
}

func TestVersionUsesConfiguredQEMUClient(t *testing.T) {
	cause := errors.New("QEMU inspection failed")
	for _, probeErr := range []error{nil, cause} {
		b := NewWithClient(versionClient{read: func(ctx context.Context, arch string) (string, error) {
			if ctx != t.Context() || arch != "arm64" {
				t.Fatal("version request lost its context or architecture")
			}
			return "9.2.4", probeErr
		}})
		version, err := b.Version(t.Context(), "arm64")
		if version != "9.2.4" || !errors.Is(err, probeErr) {
			t.Fatalf("version = %q, error = %v", version, err)
		}
	}
	_, err := NewWithClient(dryrun.New(t.TempDir())).Version(t.Context(), "amd64")
	if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != "QEMU version inspection is unavailable" {
		t.Fatalf("unsupported inspection = %v", err)
	}
}

type runningVersionClient struct {
	toolqemu.Client
	read func(context.Context, toolqemu.Target) (string, error)
}

func (c runningVersionClient) RunningVersion(ctx context.Context, target toolqemu.Target) (string, error) {
	return c.read(ctx, target)
}
func TestRunningVersionPreservesRuntimeIdentity(t *testing.T) {
	cause := errors.New("probe failed")
	b := NewWithClient(runningVersionClient{read: func(ctx context.Context, target toolqemu.Target) (string, error) {
		if ctx != t.Context() || target.Name != "node" || target.Runtime.PID != 123 || target.Runtime.ProcessStartTime != 42 || target.Runtime.HostBootID != "boot" {
			t.Fatalf("lost target: %+v", target)
		}
		return "", cause
	}})
	_, err := b.RunningVersion(t.Context(), domain.Machine{Name: "node", Runtime: &domain.Runtime{QMPPath: "socket", PID: 123, ProcessStartTime: 42, HostBootID: "boot"}})
	if !errors.Is(err, cause) {
		t.Fatalf("lost cause: %v", err)
	}
	_, err = NewWithClient(dryrun.New(t.TempDir())).RunningVersion(t.Context(), domain.Machine{Name: "node", Runtime: &domain.Runtime{QMPPath: "socket"}})
	if err == nil || err.Error() != "running QEMU version inspection is unavailable" {
		t.Fatalf("diagnostic: %v", err)
	}
}
