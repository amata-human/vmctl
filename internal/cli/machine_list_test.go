// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestMachineListSelectedDiskColumnsRequestFreshObservation(t *testing.T) {
	machine := listedTestMachine()
	var received app.ListMachinesRequest
	command, stdout, stderr := machineListTestCommand(t, func(_ context.Context, request app.ListMachinesRequest) (app.ListMachinesResponse, error) {
		received = request
		return app.ListMachinesResponse{Machines: []domain.Machine{machine}}, nil
	})
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "ps", "--columns", "name,disk-used,disk-capacity"}); code != 0 {
		t.Fatalf("ps code = %d, stderr = %q", code, stderr.String())
	}
	if !received.ObserveDisks {
		t.Fatal("selected disk columns did not request disk observation")
	}
	for _, want := range []string{"NAME", "DISK USED", "DISK CAPACITY", "node", "3 GiB", "220 GiB"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("ps output missing %q:\n%s", want, stdout.String())
		}
	}
	for _, unwanted := range []string{"IMAGE", "CPUS", "MEMORY"} {
		if strings.Contains(stdout.String(), unwanted) {
			t.Fatalf("ps output unexpectedly contains %q:\n%s", unwanted, stdout.String())
		}
	}
}

func TestMachineListJSONIsCompleteAndIndependentOfColumns(t *testing.T) {
	machine := listedTestMachine()
	machine.DiskPath = "/disks/node.qcow2"
	stopped := domain.Machine{ID: "stopped-id", State: domain.MachineStopped, DiskPath: "/disks/stopped.qcow2"}
	var observedIDs []string
	service := app.NewMachineService(app.MachineServiceConfig{
		ListResolved: func(context.Context) ([]domain.Machine, error) {
			return []domain.Machine{machine, stopped}, nil
		},
		ObserveDisk: func(_ context.Context, observed domain.Machine) (domain.MachineDisk, error) {
			observedIDs = append(observedIDs, observed.ID)
			return *machine.Disk, nil
		},
	})
	for _, all := range []bool{false, true} {
		command, stdout, stderr := machineListTestCommand(t, service.List)
		args := []string{"--state-dir", t.TempDir(), "ps", "--format", "json"}
		wantIDs := []string{machine.ID}
		if all {
			args = append(args, "-a")
			wantIDs = append(wantIDs, stopped.ID)
		}
		observedIDs = nil
		if code := command.Run(t.Context(), args); code != 0 {
			t.Fatalf("%v code = %d, stderr = %q", args, code, stderr.String())
		}
		if !slices.Equal(observedIDs, wantIDs) {
			t.Fatalf("%v observed disks for %v, want %v", args, observedIDs, wantIDs)
		}
		var output machineListJSON
		if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, listed := range output.Machines {
			ids = append(ids, listed.ID)
			if listed.Disk == nil || *listed.Disk != *machine.Disk {
				t.Fatalf("%v returned unexpected disk for %q: %+v", args, listed.ID, listed.Disk)
			}
		}
		if !slices.Equal(ids, wantIDs) {
			t.Fatalf("%v returned %v, want %v", args, ids, wantIDs)
		}
	}
}

func TestMachineListUsesProjectColumnsAndCommandOverride(t *testing.T) {
	stateDirectory := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDirectory, ".vm.cfg"), []byte(
		"output:\n  ps:\n    columns: [name, disk-used]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	machine := listedTestMachine()
	requests := make([]app.ListMachinesRequest, 0, 2)
	command, stdout, stderr := machineListTestCommand(t, func(_ context.Context, request app.ListMachinesRequest) (app.ListMachinesResponse, error) {
		requests = append(requests, request)
		return app.ListMachinesResponse{Machines: []domain.Machine{machine}}, nil
	})

	if code := command.Run(t.Context(), []string{"--state-dir", stateDirectory, "ps"}); code != 0 {
		t.Fatalf("configured ps code = %d, stderr = %q", code, stderr.String())
	}
	if !requests[0].ObserveDisks || !strings.Contains(stdout.String(), "DISK USED") || strings.Contains(stdout.String(), "STATUS") {
		t.Fatalf("configured ps request/output = %#v/%q", requests[0], stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := command.Run(t.Context(), []string{"--state-dir", stateDirectory, "ps", "--columns", "name,status"}); code != 0 {
		t.Fatalf("overridden ps code = %d, stderr = %q", code, stderr.String())
	}
	if requests[1].ObserveDisks || !strings.Contains(stdout.String(), "STATUS") || strings.Contains(stdout.String(), "DISK USED") {
		t.Fatalf("overridden ps request/output = %#v/%q", requests[1], stdout.String())
	}
}

func TestMachineListRejectsInvalidOutputOptions(t *testing.T) {
	tests := map[string]struct {
		args []string
		want string
	}{
		"unexpected argument": {
			args: []string{"ps", "node", "extra"},
			want: "vm: command does not accept these arguments\n  command: vm ps\n  unexpected arguments: node extra\n  usage: vm ps [machine] [-a] [-q] [--columns <columns>] [--format text|json]\n",
		},
		"format": {
			args: []string{"ps", "--format", "yaml"},
			want: "vm: machine list output format is invalid\n  command: vm ps\n  received format: yaml\n  expected: text or json\n",
		},
		"columns": {
			args: []string{"ps", "--columns", "name,size"},
			want: "vm: machine list columns are invalid\n  command: vm ps\n  received columns: name,size\n  problem: column \"size\" is not supported\n  supported columns: id,name,image,created,status,desired,state,reconciled,health,cpus,memory,disk-used,disk-capacity,networks,ips,qemu,qemu-build,machine-type\n  hint: provide a comma-separated list of unique supported columns\n",
		},
		"duplicate": {
			args: []string{"ps", "--columns", "name,name"},
			want: "vm: machine list columns are invalid\n  command: vm ps\n  received columns: name,name\n  problem: column \"name\" is duplicated\n  supported columns: id,name,image,created,status,desired,state,reconciled,health,cpus,memory,disk-used,disk-capacity,networks,ips,qemu,qemu-build,machine-type\n  hint: provide a comma-separated list of unique supported columns\n",
		},
		"quiet columns": {
			args: []string{"ps", "--quiet", "--columns", "name"},
			want: "vm: machine list options are incompatible\n  command: vm ps\n  first option: --quiet\n  incompatible option: --columns\n  hint: remove one of the incompatible options and retry\n",
		},
		"json columns": {
			args: []string{"ps", "--format", "json", "--columns", "name"},
			want: "vm: machine list options are incompatible\n  command: vm ps\n  first option: --format json\n  incompatible option: --columns\n  hint: remove one of the incompatible options and retry\n",
		},
	}
	for name, testCase := range tests {
		t.Run(name, func(t *testing.T) {
			command, _, stderr := machineListTestCommand(t, func(context.Context, app.ListMachinesRequest) (app.ListMachinesResponse, error) {
				t.Fatal("invalid options reached machine service")
				return app.ListMachinesResponse{}, nil
			})
			args := append([]string{"--state-dir", t.TempDir()}, testCase.args...)
			if code := command.Run(t.Context(), args); code != 2 {
				t.Fatalf("ps code = %d, want 2", code)
			}
			if got := stderr.String(); got != testCase.want {
				t.Fatalf("stderr = %q, want %q", got, testCase.want)
			}
		})
	}
}

func listedTestMachine() domain.Machine {
	return domain.Machine{
		ID: "aaaaaaaa-0000-4000-8000-000000000000", Name: "node", Image: "demo/base",
		CPUs: 8, MemoryMiB: 16384, State: domain.MachineRunning,
		Disk:      &domain.MachineDisk{AllocatedSizeBytes: 3 << 30, VirtualSizeBytes: 220 << 30},
		CreatedAt: time.Date(2026, time.September, 3, 12, 0, 0, 0, time.UTC),
	}
}

func machineListTestCommand(t *testing.T, list app.ListMachines) (*CLI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{
			StateDir: scope.StateDir,
			Machines: app.MachineService{List: list},
			Close:    func() error { return nil },
		}, nil
	})
	return command, &stdout, &stderr
}

func TestNamedMachineListShowsLastCompletedObservationDuringBoot(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 10, 0, 0, time.UTC)
	at := now.Add(-12 * time.Second)
	service := app.NewMachineService(app.MachineServiceConfig{ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
		if target != "target" {
			t.Fatalf("unexpected target %q", target)
		}
		return domain.Machine{Name: target, State: domain.MachineRunning, LastObservedState: domain.MachineStopped, DesiredState: domain.MachineRunning, LastReconciledAt: &at}, nil
	}})
	cmd, stdout, stderr := machineListTestCommand(t, service.List)
	cmd.Now = func() time.Time { return now }
	if code := cmd.Run(t.Context(), []string{"ps", "--columns", "name,desired,state,reconciled", "target"}); code != 0 {
		t.Fatalf("ps exit %d: %s", code, stderr)
	}
	if got := strings.Join(strings.Fields(stdout.String()), " "); got != "NAME DESIRED LAST KNOWN RECONCILED target running stopped 12s ago" {
		t.Fatal(got)
	}
}

func TestMachineListJSONCanSkipDiskObservation(t *testing.T) {
	command, _, stderr := machineListTestCommand(t, func(_ context.Context, req app.ListMachinesRequest) (app.ListMachinesResponse, error) {
		if req.ObserveDisks {
			t.Fatal("requested disk probes with --no-disk")
		}
		return app.ListMachinesResponse{}, nil
	})
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "ps", "--format", "json", "--no-disk"}); code != 0 {
		t.Fatalf("ps: %d, %s", code, stderr)
	}
}

func TestNamedMachineListShowsFailedReconcileCount(t *testing.T) {
	service := app.NewMachineService(app.MachineServiceConfig{
		ResolveMachine: func(ctx context.Context, target string) (domain.Machine, error) {
			return domain.Machine{ID: "target-id", Name: target}, nil
		},
		MachineRetryCounts: func() map[string]int { return map[string]int{"target-id": 3} },
	})
	cmd, out, errs := machineListTestCommand(t, service.List)
	if code := cmd.Run(t.Context(), []string{"ps", "--columns", "name,reconciled", "target"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(out.String(), "never (retrying, failures=3)") {
		t.Fatalf("missing retry count: %s", out)
	}
}
