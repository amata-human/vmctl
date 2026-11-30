// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func writePublishingStack(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "publish.yaml")
	const config = `version: "0.7"
name: publishing
vms:
  controller:
    image:
      tag: registry.example.com/team/controller:v1
      build:
        path: ./absent-build-context
  worker:
    image: registry.example.com/team/worker:v1
`
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStackImageTransferCLIForwardsSelectionAndReportsPartialResults(t *testing.T) {
	for _, operation := range []string{"push", "pull"} {
		for _, partial := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/partial=%t", operation, partial), func(t *testing.T) {
				path := writePublishingStack(t)
				var receivedConfig vmstack.Config
				var receivedTargets []string
				var receivedReplace bool
				var receivedOperation string
				response := app.StackImageTransferResponse{
					Transferred: []app.StackImageTransfer{{Reference: "registry.example.com/team/controller:v1", Image: domain.Image{Hash: "sha256:image"}, Metadata: ociregistry.Metadata{ManifestDigest: "sha256:manifest"}}},
					Skipped:     []app.StackImageSkip{{Machine: "worker", Image: "local/worker", Reason: "image is local-only"}},
				}
				var transferErr error
				if partial {
					transferErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack image transfer failed", Fields: []diagnostic.Field{{Label: "image", Value: "registry.example.com/team/failed:v1"}}}
				}
				factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
					return app.Runtime{
						StateDir: scope.StateDir,
						Stacks: app.StackService{
							Push: func(_ context.Context, request app.StackPushRequest) (app.StackImageTransferResponse, error) {
								receivedOperation = "push"
								receivedConfig, receivedTargets, receivedReplace = request.Config, request.Targets, request.Replace
								return response, transferErr
							},
							Pull: func(_ context.Context, request app.StackPullRequest) (app.StackImageTransferResponse, error) {
								receivedOperation = "pull"
								receivedConfig, receivedTargets, receivedReplace = request.Config, request.Targets, request.Replace
								return response, transferErr
							},
						},
						Close: func() error { return nil },
					}, nil
				}
				var stdout, stderr bytes.Buffer
				command := NewWithRuntimeFactory(&stdout, &stderr, factory)
				code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", operation, "-f", path, "--replace", "controller", "worker"})
				wantCode := 0
				if partial {
					wantCode = 1
				}
				if code != wantCode {
					t.Fatalf("exit = %d, want %d; stderr = %s", code, wantCode, &stderr)
				}
				if receivedOperation != operation || receivedConfig.Source != path || receivedConfig.Version != "0.7" || !receivedReplace || !reflect.DeepEqual(receivedTargets, []string{"controller", "worker"}) {
					t.Fatalf("received %s config=%#v targets=%q replace=%t", receivedOperation, receivedConfig, receivedTargets, receivedReplace)
				}
				verb, identity := "pulled", "sha256:image"
				if operation == "push" {
					verb, identity = "pushed", "sha256:manifest"
				}
				wantOutput := verb + "\tregistry.example.com/team/controller:v1\t" + identity + "\nskipped\tworker\tlocal/worker\timage is local-only\n"
				if stdout.String() != wantOutput {
					t.Fatalf("stdout = %q, want %q", stdout.String(), wantOutput)
				}
				wantError := ""
				if partial {
					wantError = "vm: stack image transfer failed\n  image: registry.example.com/team/failed:v1\n"
				}
				if stderr.String() != wantError {
					t.Fatalf("stderr = %q, want %q", stderr.String(), wantError)
				}
			})
		}
	}
}

func TestStackUpCLIForwardsPullPolicy(t *testing.T) {
	for _, policy := range []string{"", "missing", "never"} {
		t.Run("policy="+policy, func(t *testing.T) {
			var received app.StackUpRequest
			applied := false
			factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{
					PrepareUp: func(_ context.Context, request app.StackUpRequest) (app.StackUpPlan, error) {
						received = request
						return app.StackUpPlan{}, nil
					},
					Up: func(context.Context, app.ApplyStackUpRequest) (app.StackResponse, error) {
						applied = true
						return app.StackResponse{}, nil
					},
				}, Close: func() error { return nil }}, nil
			}
			var stdout, stderr bytes.Buffer
			command := NewWithRuntimeFactory(&stdout, &stderr, factory)
			args := []string{"--state-dir", t.TempDir(), "stack", "up", "-f", writePublishingStack(t), "--build", "--force"}
			if policy != "" {
				args = append(args, "--pull", policy)
			}
			if code := command.Run(t.Context(), args); code != 0 {
				t.Fatalf("exit = %d, stderr = %s", code, &stderr)
			}
			if received.PullPolicy != policy || !received.RebuildImages || !received.ForceRestart || !applied {
				t.Fatalf("request = %#v, applied = %t", received, applied)
			}
		})
	}
}

func TestStackUpCLIRejectsInvalidPullPolicyBeforeLoadingManifest(t *testing.T) {
	for _, policy := range []string{"always", "", "MISSING"} {
		t.Run("policy="+policy, func(t *testing.T) {
			factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Close: func() error { return nil }}, nil
			}
			var stdout, stderr bytes.Buffer
			command := NewWithRuntimeFactory(&stdout, &stderr, factory)
			if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", "up", "-f", "missing.yaml", "--pull", policy}); code != 2 {
				t.Fatalf("exit = %d, stderr = %s", code, &stderr)
			}
			want := fmt.Sprintf("vm: stack image pull policy is invalid\n  command: vm stack up\n  received policy: %q\n  supported policies: missing, never\n", policy)
			if stderr.String() != want || stdout.Len() != 0 {
				t.Fatalf("stdout/stderr = %q/%q, want error %q", stdout.String(), stderr.String(), want)
			}
		})
	}
}

func TestStackPublishingCommandsDispatchOriginalInvocation(t *testing.T) {
	for _, operation := range []string{"push", "pull"} {
		t.Run(operation, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			command := New(&stdout, &stderr)
			command.executionMode = executionClient
			args := []string{"--state-dir", t.TempDir(), "stack", operation, "--replace", "-f", "missing.yaml", "controller"}
			var received []string
			command.daemonDispatch = func(_ context.Context, dispatched []string, _ string, _ vmdconfig.VMDConfig) (int, error) {
				received = append([]string(nil), dispatched...)
				return 0, nil
			}
			if code := command.Run(t.Context(), args); code != 0 || !reflect.DeepEqual(received, args) {
				t.Fatalf("exit = %d, received = %q, stderr = %s", code, received, &stderr)
			}
		})
	}
}

func TestDaemonStackPublishingUsesClientManifestDirectory(t *testing.T) {
	path := writePublishingStack(t)
	for _, operation := range []string{"push", "pull"} {
		t.Run(operation, func(t *testing.T) {
			var source string
			factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{
					Push: func(_ context.Context, request app.StackPushRequest) (app.StackImageTransferResponse, error) {
						source = request.Config.Source
						return app.StackImageTransferResponse{}, nil
					},
					Pull: func(_ context.Context, request app.StackPullRequest) (app.StackImageTransferResponse, error) {
						source = request.Config.Source
						return app.StackImageTransferResponse{}, nil
					},
				}, Close: func() error { return nil }}, nil
			}
			var stdout, stderr bytes.Buffer
			code, err := RunDaemonCommand(t.Context(), factory, vmd.CommandInvocation{
				Arguments: []string{"stack", operation, "-f", filepath.Base(path)}, Directory: filepath.Dir(path),
				StateDir: t.TempDir(), Configuration: vmdconfig.Default(), Stdin: bytes.NewReader(nil), Stdout: &stdout, Stderr: &stderr,
			})
			if err != nil || code != 0 || source != path {
				t.Fatalf("exit/error = %d/%v, source = %q, stderr = %s", code, err, source, &stderr)
			}
		})
	}
}

func TestStackPublishingCompletion(t *testing.T) {
	path := writePublishingStack(t)
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"stack", "pu"}, "pull\npush\n"},
		{[]string{"stack", "up", "--pull", ""}, "missing\nnever\n"},
		{[]string{"stack", "up", "--pull=n"}, "--pull=never\n"},
		{[]string{"stack", "push", "-f", path, "c"}, "controller\n"},
		{[]string{"stack", "pull", "-f", path, "--replace", "controller", ""}, "worker\n"},
		{[]string{"stack", "-f", path, "push", "w"}, "worker\n"},
		{[]string{"stack", "pull", "-f=" + path, "w"}, "worker\n"},
		{[]string{"stack", "pull", "-f", ""}, ""},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			command := New(&stdout, &stderr)
			command.workingDirectory = filepath.Dir(path)
			if code := command.complete(t.Context(), test.args); code != 0 || stdout.String() != test.want || stderr.Len() != 0 {
				t.Fatalf("exit = %d, stdout/stderr = %q/%q; want %q", code, stdout.String(), stderr.String(), test.want)
			}
		})
	}
}

func TestStackPackageTransferOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := NewWithRuntimeFactory(&stdout, &stderr, nil)
	command.printStackImageTransfers("pulled", app.StackImageTransferResponse{Packages: []app.StackPackageTransfer{
		{Kind: "device", Reference: "registry.example/nic:v1", Digest: "sha256:device", Architecture: "amd64"},
		{Kind: "firmware", Reference: "registry.example/uefi:v1", Digest: "sha256:firmware", Architecture: "aarch64"},
	}})
	want := "pulled\tdevice\tregistry.example/nic:v1\tsha256:device\tamd64\npulled\tfirmware\tregistry.example/uefi:v1\tsha256:firmware\taarch64\n"
	if stdout.String() != want {
		t.Fatalf("output=%q", stdout.String())
	}
}
