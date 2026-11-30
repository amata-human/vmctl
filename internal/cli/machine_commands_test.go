// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestMachineLifecycleMultipleTargets(t *testing.T) {
	for _, tt := range []struct {
		args       []string
		wantCalls  []string
		wantOutput string
		wantCode   int
	}{
		{[]string{"stop", "one", "two"}, []string{"one", "two"}, "id-one\nid-two\n", 0},
		{[]string{"machine", "stop", "one", "missing", "two"}, []string{"one", "missing"}, "id-one\n", 1},
		{[]string{"machine", "restart", "--force", "one", "two"}, []string{"one", "two"}, "id-one\nid-two\n", 0},
	} {
		var calls []string
		transition := func(target string) (app.MachineResponse, error) {
			calls = append(calls, target)
			if target == "missing" {
				return app.MachineResponse{}, errors.New("missing VM")
			}
			return app.MachineResponse{Machine: domain.Machine{ID: "id-" + target}}, nil
		}
		var out, stderr bytes.Buffer
		command := NewWithRuntimeFactory(&out, &stderr, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
			return app.Runtime{StateDir: scope.StateDir, Machines: app.MachineService{
				Stop: func(_ context.Context, r app.MachineTargetRequest) (app.MachineResponse, error) {
					return transition(r.Target)
				},
				Restart: func(_ context.Context, r app.RestartMachineRequest) (app.MachineResponse, error) {
					if !r.Force {
						t.Fatal("lost --force")
					}
					return transition(r.Target)
				},
			}}, nil
		})
		args := append([]string{"--state-dir", t.TempDir()}, tt.args...)
		if code := command.Run(t.Context(), args); code != tt.wantCode || !slices.Equal(calls, tt.wantCalls) || out.String() != tt.wantOutput {
			t.Fatalf("%v: code %d, calls %v, stdout %q, stderr %q", args, code, calls, out.String(), stderr.String())
		}
	}
}

func TestMachineInspectSelectionAndFormat(t *testing.T) {
	var out, stderr bytes.Buffer
	c := NewWithRuntimeFactory(&out, &stderr, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: scope.StateDir, Machines: app.MachineService{Inspect: func(_ context.Context, q app.MachineTargetRequest) (app.MachineResponse, error) {
			return app.MachineResponse{Machine: domain.Machine{ID: q.Target}}, nil
		}}}, nil
	})
	args := []string{"--state-dir", t.TempDir(), "machine", "inspect", "--format", "json", "one", "two"}
	if code := c.Run(t.Context(), args); code != 0 {
		t.Fatalf("inspect code %d: %s", code, &stderr)
	}
	var machines []domain.Machine
	if err := json.Unmarshal(out.Bytes(), &machines); err != nil || len(machines) != 2 || machines[0].ID != "one" || machines[1].ID != "two" {
		t.Fatalf("multi-target inspect = %s, %v", &out, err)
	}
	out.Reset()
	if code := c.Run(t.Context(), args[:len(args)-1]); code != 0 {
		t.Fatalf("single inspect code %d: %s", code, &stderr)
	}
	var machine domain.Machine
	if err := json.Unmarshal(out.Bytes(), &machine); err != nil || machine.ID != "one" {
		t.Fatalf("single inspect = %s, %v", &out, err)
	}
}

func TestResourceListJSON(t *testing.T) {
	var out, stderr bytes.Buffer
	c := NewWithRuntimeFactory(&out, &stderr, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{StateDir: scope.StateDir,
			Volumes: app.VolumeService{List: func(context.Context, app.ListVolumesRequest) (app.ListVolumesResponse, error) {
				return app.ListVolumesResponse{}, nil
			}},
			Networks: app.NetworkService{List: func(context.Context, app.ListNetworksRequest) (app.ListNetworksResponse, error) {
				return app.ListNetworksResponse{}, nil
			}},
			Images: app.ImageService{List: func(context.Context, app.ListImagesRequest) (app.ListImagesResponse, error) {
				return app.ListImagesResponse{}, nil
			}},
		}, nil
	})
	for _, resource := range []string{"network", "image", "volume"} {
		args := []string{"--state-dir", t.TempDir(), resource, "ls", "--format", "json"}
		out.Reset()
		if code := c.Run(t.Context(), args); code != 0 || out.String() != "[]\n" {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, &out, &stderr)
		}
	}
	stderr.Reset()
	args := []string{"--state-dir", t.TempDir(), "image", "list", "--quiet", "--format", "json"}
	if code := c.Run(t.Context(), args); code != 2 || stderr.String() != "vm: quiet and JSON output cannot be combined\n  command: vm image list\n" {
		t.Fatalf("%v: code %d, stderr %q", args, code, &stderr)
	}
}
