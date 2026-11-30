// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

type stackHealthProbeRunner struct {
	mu           sync.Mutex
	observations map[string]domain.ProbeObservation
	checks       []string
	active       int
	maxActive    int
	delay        time.Duration
}

func (r *stackHealthProbeRunner) Check(ctx context.Context, machine domain.Machine, kind string) (domain.ProbeObservation, error) {
	r.mu.Lock()
	r.checks = append(r.checks, machine.Name)
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	observation := r.observations[machine.Name]
	r.mu.Unlock()

	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			observation = domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: ctx.Err().Error()}
		}
	}

	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	observation.Kind = kind
	observation.ObservedAt = time.Now().UTC()
	if machine.Runtime != nil {
		observation.BootID = machine.Runtime.BootID
	}
	return observation, nil
}

func (r *stackHealthProbeRunner) Wait(ctx context.Context, machine domain.Machine, kind string) (domain.ProbeObservation, error) {
	return r.Check(ctx, machine, kind)
}

func (r *stackHealthProbeRunner) snapshot() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.checks...), r.maxActive
}

func writeHealthStack(t *testing.T, dir string, names ...string) string {
	t.Helper()
	var config strings.Builder
	config.WriteString("name: health-test\nvms:\n")
	for _, name := range names {
		config.WriteString("  " + name + ": {image: test/base}\n")
	}
	path := filepath.Join(dir, "vm.yaml")
	if err := os.WriteFile(path, []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func healthMachine(name, stack string, status domain.MachineState, withProbe bool) domain.Machine {
	machine := domain.Machine{ID: name + "-id", Name: name, Image: "test/base", Stack: stack, State: status}
	if status == domain.MachineRunning {
		machine.Runtime = &domain.Runtime{BootID: name + "-boot"}
	}
	if withProbe {
		machine.Probes = &domain.ProbeRegistration{Version: domain.ProbeVersion, Health: &domain.ProbeSpec{
			Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1,
		}}
	}
	return machine
}

func TestStackPSWithoutCheckPerformsNoProbeIO(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := writeHealthStack(t, dir, "node")
	runner := &stackHealthProbeRunner{}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Probes = runner
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), healthMachine("node", "health-test", domain.MachineRunning, true)); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"stack", "ps", "-f", configPath}); code != 0 {
		t.Fatalf("stack ps code = %d, stderr = %q", code, stderr.String())
	}
	checks, _ := runner.snapshot()
	if len(checks) != 0 {
		t.Fatalf("plain stack ps performed checks: %#v", checks)
	}
	if !strings.Contains(stdout.String(), "NAME") || !strings.Contains(stdout.String(), "node") || strings.Contains(stdout.String(), "HEALTH") {
		t.Fatalf("plain stack ps output = %q", stdout.String())
	}
}

func TestStackPSCheckReportsOwnedMachinesInNameOrderAndPersistsObservations(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := writeHealthStack(t, dir, "alpha", "beta", "delta", "epsilon", "gamma")
	runner := &stackHealthProbeRunner{observations: map[string]domain.ProbeObservation{
		"alpha":   {Status: domain.ProbeHealthy, Detail: "HTTP 200"},
		"beta":    {Status: domain.ProbeUnhealthy, Detail: "HTTP 503\nnot ready"},
		"epsilon": {Status: domain.ProbeUnavailable, Detail: "provider unavailable"},
	}}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Probes = runner
	c.Reconciler = nil
	for _, machine := range []domain.Machine{
		healthMachine("gamma", "health-test", domain.MachineRunning, false),
		healthMachine("external", "another-stack", domain.MachineRunning, true),
		healthMachine("epsilon", "health-test", domain.MachineRunning, true),
		healthMachine("delta", "health-test", domain.MachineStopped, true),
		healthMachine("beta", "health-test", domain.MachineRunning, true),
		healthMachine("alpha", "health-test", domain.MachineRunning, true),
	} {
		if err := c.Store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}

	if code := c.Run(t.Context(), []string{"stack", "ps", "--check", "-f", configPath}); code != 1 {
		t.Fatalf("stack ps --check code = %d, stderr = %q", code, stderr.String())
	}
	output := stdout.String()
	for _, value := range []string{"HEALTH", "healthy", "unhealthy", "stopped", "unavailable", "unknown", "HTTP 503 not ready"} {
		if !strings.Contains(output, value) {
			t.Fatalf("stack ps --check output missing %q: %q", value, output)
		}
	}
	if strings.Contains(output, "external") || strings.Contains(output, "HTTP 503\n") {
		t.Fatalf("stack ps --check output is not scoped/one-line: %q", output)
	}
	positions := []int{
		strings.Index(output, "alpha"), strings.Index(output, "beta"), strings.Index(output, "delta"),
		strings.Index(output, "epsilon"), strings.Index(output, "gamma"),
	}
	if !sort.IntsAreSorted(positions) {
		t.Fatalf("stack ps --check output order = %v: %q", positions, output)
	}
	checks, _ := runner.snapshot()
	sort.Strings(checks)
	if strings.Join(checks, ",") != "alpha,beta,epsilon" {
		t.Fatalf("checked machines = %#v", checks)
	}
	for _, name := range []string{"alpha", "beta", "epsilon"} {
		machine, err := c.Store.Resolve(t.Context(), name)
		if err != nil || machine.HealthObservation == nil || machine.HealthObservation.BootID != name+"-boot" {
			t.Fatalf("persisted %s observation = %#v, %v", name, machine.HealthObservation, err)
		}
	}
}

func TestStackPSCheckQuietIsStableAndUsesBoundedConcurrency(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	names := make([]string, app.StackHealthConcurrency+4)
	observations := make(map[string]domain.ProbeObservation, len(names))
	for index := range names {
		names[index] = "node-" + string(rune('a'+index))
		observations[names[index]] = domain.ProbeObservation{Status: domain.ProbeHealthy}
	}
	configPath := writeHealthStack(t, dir, names...)
	runner := &stackHealthProbeRunner{observations: observations, delay: 20 * time.Millisecond}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Probes = runner
	c.Reconciler = nil
	for index := len(names) - 1; index >= 0; index-- {
		if err := c.Store.Add(t.Context(), healthMachine(names[index], "health-test", domain.MachineRunning, true)); err != nil {
			t.Fatal(err)
		}
	}

	if code := c.Run(t.Context(), []string{"stack", "ps", "--check", "--quiet", "-f", configPath}); code != 0 {
		t.Fatalf("quiet stack check code = %d, stderr = %q", code, stderr.String())
	}
	want := ""
	for _, name := range names {
		want += name + "\thealthy\n"
	}
	if stdout.String() != want {
		t.Fatalf("quiet stack check = %q, want %q", stdout.String(), want)
	}
	_, maxActive := runner.snapshot()
	if maxActive < 2 || maxActive > app.StackHealthConcurrency {
		t.Fatalf("maximum concurrent checks = %d, want 2..%d", maxActive, app.StackHealthConcurrency)
	}
}

func TestStackPSCheckOverallTimeout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	configPath := writeHealthStack(t, dir, "slow")
	runner := &stackHealthProbeRunner{
		observations: map[string]domain.ProbeObservation{"slow": {Status: domain.ProbeHealthy}},
		delay:        time.Minute,
	}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(filepath.Join(dir, "state"))
	c.Probes = runner
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), healthMachine("slow", "health-test", domain.MachineRunning, true)); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	if code := c.Run(t.Context(), []string{"stack", "ps", "--check", "--timeout", "20ms", "-q", "-f", configPath}); code != 1 {
		t.Fatalf("timed stack check code = %d, stderr = %q", code, stderr.String())
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("timed stack check took %s", elapsed)
	}
	if stdout.String() != "slow\tunhealthy\n" {
		t.Fatalf("timed stack check output = %q", stdout.String())
	}
}
