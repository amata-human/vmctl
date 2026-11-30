// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
)

func TestImageExportCLIForwardsFlattenIntent(t *testing.T) {
	stateDir := t.TempDir()
	var received app.ExportImageRequest
	factory := app.RuntimeFactory(func(_ context.Context, _ app.Scope) (app.Runtime, error) {
		return app.Runtime{
			StateDir: stateDir,
			Images: app.ImageService{Export: func(_ context.Context, request app.ExportImageRequest) (app.ExportImageResponse, error) {
				received = request
				return app.ExportImageResponse{Image: domain.Image{Hash: "sha256:flattened"}}, nil
			}},
			Close: func() error { return nil },
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	artifact := filepath.Join(t.TempDir(), "flattened.vmi")
	if code := command.Run(t.Context(), []string{"--state-dir", stateDir, "image", "export", "demo/layered", "--flatten", "--output", artifact}); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if received.Target != "demo/layered" || received.Destination != artifact || !received.Flatten || received.Output == nil {
		t.Fatalf("export request = %#v", received)
	}
	if stdout.String() != "sha256:flattened\n" || stderr.Len() != 0 {
		t.Fatalf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
	}
}

func TestInjectedRuntimeFactoryReceivesScopeAndMachineIntent(t *testing.T) {
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	var receivedScope app.Scope
	var receivedRequest app.CreateMachineRequest
	closed := false
	factory := app.RuntimeFactory(func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		receivedScope = scope
		return app.Runtime{
			StateDir: store.Dir(),
			Machines: app.MachineService{Create: func(_ context.Context, request app.CreateMachineRequest) (app.CreateMachineResponse, error) {
				receivedRequest = request
				return app.CreateMachineResponse{Machine: domain.Machine{ID: "created-id", Name: request.Name}}, nil
			}},
			Close: func() error {
				closed = true
				return store.Close()
			},
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	code := command.Run(t.Context(), []string{
		"--state-dir", stateDir, "create", "--name", "node", "--network", "data",
		"--ip", "data:10.81.0.11/24", "--mac", "data:02-00-00-00-80-11",
	})
	if code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	wantDir, err := filepath.Abs(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if receivedScope.StateDir != wantDir || receivedScope.WorkingDir != workingDir {
		t.Fatalf("scope = %#v, want state %q and working directory %q", receivedScope, wantDir, workingDir)
	}
	wantIPs := []app.MachineNetworkValue{{Network: "data", Value: "10.81.0.11/24"}}
	wantMACs := []app.MachineNetworkValue{{Network: "data", Value: "02-00-00-00-80-11"}}
	if receivedRequest.Name != "node" || !reflect.DeepEqual(receivedRequest.Networks, []string{"data"}) ||
		!reflect.DeepEqual(receivedRequest.NetworkIPs, wantIPs) || !reflect.DeepEqual(receivedRequest.NetworkMACs, wantMACs) {
		t.Fatalf("request = %#v", receivedRequest)
	}
	if stdout.String() != "created-id\n" || !closed {
		t.Fatalf("stdout = %q, closed = %t", stdout.String(), closed)
	}
}

func TestInjectedRuntimeRoutesMachineScopedNetworkReconciliation(t *testing.T) {
	stateDir := t.TempDir()
	var target string
	factory := app.RuntimeFactory(func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		return app.Runtime{
			StateDir: scope.StateDir,
			Networks: app.NewNetworkService(app.NetworkServiceConfig{
				ReconcileMachine: func(_ context.Context, received string) (domain.Machine, error) {
					target = received
					return domain.Machine{
						Name:    "node",
						NICs:    []domain.MachineNIC{{AttachmentID: "data-id", NetworkName: "data"}},
						Runtime: &domain.Runtime{NICs: []domain.RuntimeNIC{{AttachmentID: "data-id", NetworkID: "data-id", Phase: domain.RuntimeNICAttached}}},
					}, nil
				},
			}),
			Close: func() error { return nil },
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	if code := command.Run(t.Context(), []string{"--state-dir", stateDir, "network", "reconcile", "--machine", "node"}); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if target != "node" || stdout.String() != "node\tdata\tattached\n" {
		t.Fatalf("target/output = %q, %q", target, stdout.String())
	}
}

func TestInjectedRuntimeMachineRunReceivesTypedIntent(t *testing.T) {
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	var received app.RunMachineRequest
	factory := app.RuntimeFactory(func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		if scope.Emit == nil {
			t.Fatal("runtime scope has no presentation event sink")
		}
		return app.Runtime{
			StateDir: store.Dir(),
			Machines: app.MachineService{Run: func(_ context.Context, request app.RunMachineRequest) (app.MachineResponse, error) {
				received = request
				return app.MachineResponse{Machine: domain.Machine{ID: "running-id", Name: request.Name}}, nil
			}},
			Close: store.Close,
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	code := command.Run(t.Context(), []string{
		"--state-dir", stateDir, "run", "--name", "node", "--network", "data",
		"--allow-egress", "--publish", "8080:80", "-p", "[::1]:8053:53/udp", "--wait-ready", "--ready-timeout", "45s", "demo/base",
	})
	if code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if received.Name != "node" || received.Image != "demo/base" || !received.WaitReady || received.ReadinessTimeout != 45*time.Second {
		t.Fatalf("request = %#v", received)
	}
	wantPublications := []domain.PortPublication{
		{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"},
		{ListenAddress: "::1", HostPort: 8053, GuestPort: 53, Protocol: "udp"},
	}
	if !reflect.DeepEqual(received.Networks, []string{"data"}) || !reflect.DeepEqual(received.Publications, wantPublications) {
		t.Fatalf("request = %#v", received)
	}
	if stdout.String() != "running-id\n" || stderr.Len() != 0 {
		t.Fatalf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
	}
}

func TestInjectedRuntimeStackStopReceivesTypedIntent(t *testing.T) {
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	stackPath := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(stackPath, []byte("name: demo\nvms:\n  node: {image: demo/base}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var receivedConfig vmstack.Config
	var receivedTargets []string
	factory := app.RuntimeFactory(func(context.Context, app.Scope) (app.Runtime, error) {
		return app.Runtime{
			StateDir: store.Dir(),
			Stacks: app.StackService{Stop: func(_ context.Context, config vmstack.Config, targets []string) (app.StackResponse, error) {
				receivedConfig = config
				receivedTargets = append([]string(nil), targets...)
				return app.StackResponse{Result: vmstack.Result{ResourceIDs: []string{"stopped-id"}}}, nil
			}},
			Close: store.Close,
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	code := command.Run(t.Context(), []string{"--state-dir", stateDir, "stack", "stop", "-f", stackPath, "node"})
	if code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if receivedConfig.Name != "demo" || !reflect.DeepEqual(receivedTargets, []string{"node"}) {
		t.Fatalf("stack stop = %#v, %#v", receivedConfig, receivedTargets)
	}
	if stdout.String() != "stopped-id\n" || stderr.Len() != 0 {
		t.Fatalf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
	}
}

func TestInjectedProcessRuntimeReceivesScopeAndHostInspection(t *testing.T) {
	var receivedScope app.Scope
	closed := false
	factory := app.RuntimeFactory(func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		receivedScope = scope
		return app.Runtime{
			Host: app.HostService{Inspect: func(context.Context, app.InspectHostRequest) (app.InspectHostResponse, error) {
				return app.InspectHostResponse{Ready: true, Checks: []app.HostCheck{{
					Name: "linux", Required: true, OK: true, Detail: "host operating system is linux",
				}}}, nil
			}},
			Close: func() error { closed = true; return nil },
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	if code := command.Run(t.Context(), []string{"doctor"}); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if !receivedScope.ProcessOnly || receivedScope.StateDir != "" || receivedScope.WorkingDir != workingDir {
		t.Fatalf("scope = %#v", receivedScope)
	}
	if receivedScope.Stdout == nil || receivedScope.Stderr == nil || receivedScope.Emit == nil {
		t.Fatalf("scope I/O = %#v", receivedScope)
	}
	if command.applicationOpen || !closed {
		t.Fatalf("application open = %t, closed = %t", command.applicationOpen, closed)
	}
	if stdout.String() != "linux      ok       required host operating system is linux\n" || stderr.Len() != 0 {
		t.Fatalf("stdout/stderr = %q/%q", stdout.String(), stderr.String())
	}
}

func TestInjectedProcessRuntimeReceivesDaemonSetupIntent(t *testing.T) {
	called := false
	result := vmd.UninstallResult{UnitPath: "/config/vm-daemon.service", Removed: true}
	factory := app.RuntimeFactory(func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		if !scope.ProcessOnly {
			t.Fatalf("scope = %#v", scope)
		}
		return app.Runtime{
			Daemon: app.DaemonService{Uninstall: func(context.Context, app.UninstallDaemonRequest) (app.UninstallDaemonResponse, error) {
				called = true
				return app.UninstallDaemonResponse{Result: result}, nil
			}},
		}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	if code := command.Run(t.Context(), []string{"setup", "--uninstall"}); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if !called || stdout.String() != result.String() || stderr.Len() != 0 {
		t.Fatalf("called/output = %t, %q/%q", called, stdout.String(), stderr.String())
	}
}

func TestStatelessCommandDoesNotOpenRuntime(t *testing.T) {
	opened := false
	factory := app.RuntimeFactory(func(context.Context, app.Scope) (app.Runtime, error) {
		opened = true
		return app.Runtime{}, nil
	})
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, factory)
	if code := command.Run(t.Context(), []string{"help"}); code != 0 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if opened {
		t.Fatal("stateless help opened the application runtime")
	}
}

func TestProcessCommandHelpDoesNotOpenRuntime(t *testing.T) {
	for _, arguments := range [][]string{{"doctor", "--help"}, {"host", "--help"}, {"setup", "--help"}, {"daemon", "--help"}} {
		t.Run(strings.Join(arguments, "_"), func(t *testing.T) {
			opened := false
			factory := app.RuntimeFactory(func(context.Context, app.Scope) (app.Runtime, error) {
				opened = true
				return app.Runtime{}, nil
			})
			var stdout, stderr bytes.Buffer
			command := NewWithRuntimeFactory(&stdout, &stderr, factory)
			if code := command.Run(t.Context(), arguments); code != 0 {
				t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
			}
			if opened {
				t.Fatal("help opened the application runtime")
			}
		})
	}
}

func TestNilRuntimeFactoryRejectsStatefulCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, nil)
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "create", "--name", "node"}); code != 1 {
		t.Fatalf("Run() code = %d, stderr = %q", code, stderr.String())
	}
	if got := stderr.String(); got != "vm: application runtime is unavailable\n" {
		t.Fatalf("stderr = %q", got)
	}
	if strings.TrimSpace(stdout.String()) != "" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestHostProcessLoadsQEMURuntimeConfiguration(t *testing.T) {
	for _, kind := range []string{"preinstalled", "prebuilt", "source"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			digest := strings.Repeat("a", 64)
			configuration := "qemu_runtime_path: /opt/vmctl/qemu/runtime\nqemu_runtime_build_id: " + digest + "\n"
			if kind == "prebuilt" {
				configuration = "native-qemu:\n  prebuilt-url: https://mirror.example/runtime.tar.gz\n  prebuilt-sha256: " + digest + "\n"
			}
			if kind == "source" {
				configuration = "native-qemu:\n  source-url: https://mirror.example/source.tar.xz\n  source-sha256: " + digest + "\n"
			}
			if err := os.WriteFile(filepath.Join(root, ".vm.cfg"), []byte(configuration), 0600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			called := false
			command := NewWithRuntimeFactory(&stdout, &stderr, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				if !scope.ProcessOnly || scope.StateDir != "" {
					t.Fatalf("host command opened state: %#v", scope)
				}
				switch kind {
				case "preinstalled":
					if scope.VMDConfig.QEMURuntimePath != "/opt/vmctl/qemu/runtime" || scope.VMDConfig.QEMURuntimeBuildID != digest {
						t.Fatalf("lost runtime selection: %#v", scope.VMDConfig)
					}
				case "prebuilt":
					if scope.VMDConfig.QEMUPrebuiltURL != "https://mirror.example/runtime.tar.gz" || scope.VMDConfig.QEMUPrebuiltSHA256 != digest {
						t.Fatalf("lost archive selection: %#v", scope.VMDConfig)
					}
				case "source":
					if scope.VMDConfig.NativeQEMUSourceURL != "https://mirror.example/source.tar.xz" || scope.VMDConfig.NativeQEMUSourceSHA256 != digest {
						t.Fatalf("lost source selection: %#v", scope.VMDConfig)
					}
				}
				return app.Runtime{Host: app.HostService{BuildQEMU: func(context.Context, string) (string, error) { called = true; return "/built/runtime", nil }}}, nil
			})
			if code := command.Run(t.Context(), []string{"host", "qemu-build", "/output"}); code != 0 || !called || stdout.String() != "/built/runtime\n" || stderr.Len() != 0 {
				t.Fatalf("build-only output: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
		})
	}
}
