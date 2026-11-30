// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/google/go-containerregistry/pkg/name"
)

func TestStackBundleTransferCLI(t *testing.T) {
	for _, operation := range []string{"push", "pull"} {
		for _, reference := range []string{"registry.example.com/checkpoints/kube:snapshot", "localhost:5000/checkpoints/kube:snapshot"} {
			t.Run(operation+"/"+reference, func(t *testing.T) {
				dir := t.TempDir()
				bundle := filepath.Join(dir, "bundle")
				want := reference
				called := false
				hash := "sha256:" + strings.Repeat("a", 64)
				service := app.StackService{
					PushBundle: func(_ context.Context, ref name.Reference, path string, replace bool) (string, error) {
						called = ref.Name() == want && path == bundle && replace
						return hash, nil
					},
					PullBundle: func(_ context.Context, ref name.Reference, path string) (string, error) {
						called = ref.Name() == want && path == bundle
						return hash, nil
					},
				}
				var out, errout bytes.Buffer
				cli := NewWithRuntimeFactory(&out, &errout, func(context.Context, app.Scope) (app.Runtime, error) {
					return app.Runtime{StateDir: dir, Stacks: service, Close: func() error { return nil }}, nil
				})
				args := []string{"--state-dir", dir, "stack", operation, reference}
				if operation == "push" {
					args = append(args, "--bundle", bundle, "--replace")
				} else {
					args = append(args, "--output", bundle)
				}
				if code := cli.Run(t.Context(), args); code != 0 || !called {
					t.Fatalf("code=%d called=%v: %s", code, called, errout.String())
				}
				ref, err := name.ParseReference(want)
				if err != nil {
					t.Fatal(err)
				}
				if got := out.String(); got != ref.Context().Name()+"@"+hash+"\n" {
					t.Fatalf("output %q", got)
				}
			})
		}
	}
}

func TestStackBundleTransferRejectsYAMLAndPullReplace(t *testing.T) {
	for _, args := range [][]string{
		{"stack", "push", "kube:test", "--bundle", "bundle", "-f", "vm.yaml"},
		{"stack", "pull", "kube:test", "--output", "bundle", "--replace"},
		{"stack", "push", "--bundle", "bundle"},
	} {
		dir := t.TempDir()
		args = append([]string{"--state-dir", dir}, args...)
		var out, errout bytes.Buffer
		cli := NewWithRuntimeFactory(&out, &errout, func(context.Context, app.Scope) (app.Runtime, error) {
			return app.Runtime{StateDir: dir, Close: func() error { return nil }}, nil
		})
		if code := cli.Run(t.Context(), args); code == 0 {
			t.Fatalf("accepted %v", args)
		}
		if !strings.Contains(errout.String(), "stack bundle transfer arguments are invalid") {
			t.Fatalf("unexpected diagnostic: %s", errout.String())
		}
	}
}

func TestStackBundleTransferRequiresExplicitRegistry(t *testing.T) {
	for _, operation := range []string{"push", "pull"} {
		for _, reference := range []string{"kube:test", "team/kube:test"} {
			t.Run(operation+"/"+reference, func(t *testing.T) {
				dir := t.TempDir()
				var out, errout bytes.Buffer
				cli := NewWithRuntimeFactory(&out, &errout, func(context.Context, app.Scope) (app.Runtime, error) {
					return app.Runtime{StateDir: dir, Close: func() error { return nil }}, nil
				})
				flag := "--bundle"
				if operation == "pull" {
					flag = "--output"
				}
				code := cli.Run(t.Context(), []string{"--state-dir", dir, "stack", operation, flag, "bundle", reference})
				want := "vm: stack bundle reference is invalid\n  system error: registry reference must include an explicit registry host\n"
				if code != 2 || errout.String() != want || out.Len() != 0 {
					t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
				}
			})
		}
	}

}

func TestStackBundleCommandsDispatchOriginalInvocation(t *testing.T) {
	for _, operation := range []string{"push", "pull"} {
		var out, errout bytes.Buffer
		cli := New(&out, &errout)
		cli.executionMode = executionClient
		flag := "--bundle"
		if operation == "pull" {
			flag = "--output"
		}
		args := []string{"--state-dir", t.TempDir(), "stack", operation, flag, "snapshot", "registry.example.com/checkpoints/kube:test"}
		var received []string
		cli.daemonDispatch = func(_ context.Context, dispatched []string, _ string, _ vmdconfig.VMDConfig) (int, error) {
			received = append([]string(nil), dispatched...)
			return 0, nil
		}
		if code := cli.Run(t.Context(), args); code != 0 || !reflect.DeepEqual(args, received) {
			t.Fatalf("dispatch code %d: %q, %s", code, received, errout.String())
		}
	}
}
