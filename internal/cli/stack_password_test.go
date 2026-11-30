// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/invocation"
)

func TestSnapshotPasswordEnvironment(t *testing.T) {
	t.Setenv(snapshotPasswordVariable, "env-secret")
	var stdout, stderr bytes.Buffer
	called := false
	command := NewWithRuntimeFactory(&stdout, &stderr, func(ctx context.Context, scope app.Scope) (app.Runtime, error) {
		for _, entry := range scope.Environment {
			if strings.HasPrefix(entry, snapshotPasswordVariable+"=") {
				t.Fatal("password leaked into runtime environment")
			}
		}
		if _, ok := invocation.LookupEnv(ctx, snapshotPasswordVariable); ok {
			t.Fatal("password leaked into child environment")
		}
		return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{FreezeProtected: func(_ context.Context, name, path, password string) error {
			called = true
			if name != "cluster" || password != "env-secret" {
				return errors.New("incorrect protected request")
			}
			return nil
		}}, Close: func() error { return nil }}, nil
	})
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", "snapshot", "cluster", "--output", filepath.Join(t.TempDir(), "bundle")}); code != 0 || !called {
		t.Fatalf("code %d called %v: %s", code, called, stderr.String())
	}
	called = false
	if code := command.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", "snapshot", "cluster", "--output", filepath.Join(t.TempDir(), "second")}); code != 0 || !called {
		t.Fatalf("second invocation lost protection: %d %s", code, stderr.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), "env-secret") {
		t.Fatal("password leaked into output")
	}
}

func TestSnapshotDefaultPrompt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []string
		want    string
	}{
		{"confirmed", []string{"prompt-secret", "prompt-secret"}, ""},
		{"mismatch", []string{"one", "two"}, "snapshot passwords do not match"},
		{"empty", []string{""}, "snapshot password must not be empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No password supplied: prompt by default.
			var out, errout bytes.Buffer
			called := false
			c := NewWithRuntimeFactory(&out, &errout, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{FreezeProtected: func(_ context.Context, _, _, password string) error {
					called = true
					if password != "prompt-secret" {
						return errors.New("wrong password source")
					}
					return nil
				}}, Close: func() error { return nil }}, nil
			})
			c.environment = []string{"PATH=/bin"}
			index := 0
			c.readSnapshotPassword = func() ([]byte, error) {
				if index >= len(tc.answers) {
					return nil, errors.New("unexpected prompt")
				}
				v := []byte(tc.answers[index])
				index++
				return v, nil
			}
			code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", "snapshot", "cluster", "--output", filepath.Join(t.TempDir(), "bundle")})
			if tc.want == "" {
				if code != 0 || !called {
					t.Fatalf("code %d: %s", code, errout.String())
				}
			} else {
				if code == 0 || called || !strings.Contains(errout.String(), tc.want) {
					t.Fatalf("code %d called %v: %s", code, called, errout.String())
				}
			}
			if strings.Contains(out.String()+errout.String(), "prompt-secret") {
				t.Fatal("password echoed")
			}
		})
	}
}

func TestSnapshotPasswordNoninteractiveAndEmpty(t *testing.T) {
	var out, errout bytes.Buffer
	c := New(&out, &errout)
	c.Stdin = strings.NewReader("must-not-read-plaintext-from-pipe")
	if _, err := c.snapshotPassword(false); err == nil || err.Error() != "snapshot password prompt requires a terminal\n  hint: set VM_STACK_SNAPSHOT_PASSWORD for noninteractive use" {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
	c.snapshotPasswordSet = true
	if _, err := c.snapshotPassword(false); err == nil || !strings.HasPrefix(err.Error(), "snapshot password must not be empty") {
		t.Fatalf("accepted empty environment password: %v", err)
	}
}

func TestSnapshotDaemonPasswordIsRequestScoped(t *testing.T) {
	t.Setenv(snapshotPasswordVariable, "daemon-secret-must-not-be-used")
	c := New(&bytes.Buffer{}, &bytes.Buffer{})
	c.executionMode = executionDaemon
	c.captureSnapshotPassword(t.Context())
	if c.snapshotPasswordSet {
		t.Fatal("used daemon environment")
	}
	c.environment = []string{"PATH=/bin", snapshotPasswordVariable + "=request-secret"}
	ctx := c.captureSnapshotPassword(t.Context())
	if c.snapshotPasswordEnv != "request-secret" {
		t.Fatal("missing request password")
	}
	if _, ok := invocation.LookupEnv(ctx, snapshotPasswordVariable); ok {
		t.Fatal("request password forwarded to children")
	}
}

func TestSnapshotRestoreDetectsProtection(t *testing.T) {
	for _, prompt := range []bool{false, true} {
		t.Run(map[bool]string{false: "environment", true: "automatic prompt"}[prompt], func(t *testing.T) {
			var out, errout bytes.Buffer
			dir := t.TempDir()
			metadata := `{"version":1,"protection":{"format":"tar+zstd+age-v1","payload":{"path":"snapshot.tar.zst.age","size":1,"sha256":"` + strings.Repeat("a", 64) + `"}}}`
			if err := os.WriteFile(filepath.Join(dir, "bundle.json"), []byte(metadata), 0600); err != nil {
				t.Fatal(err)
			}
			called := false
			c := NewWithRuntimeFactory(&out, &errout, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{RestoreProtected: func(_ context.Context, path, password string) error {
					called = true
					if path != dir || password != "restore-secret" {
						return errors.New("incorrect restore request")
					}
					return nil
				}}, Close: func() error { return nil }}, nil
			})
			// Supply request-scoped environment to avoid depending on the test host.
			c.environment = []string{"PATH=/bin"}
			if !prompt {
				c.environment = append(c.environment, snapshotPasswordVariable+"=restore-secret")
			}
			prompts := 0
			c.readSnapshotPassword = func() ([]byte, error) { prompts++; return []byte("restore-secret"), nil }
			if code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", "restore", dir}); code != 0 || !called {
				t.Fatalf("code %d called %v: %s", code, called, errout.String())
			}
			if (prompt && prompts != 1) || (!prompt && prompts != 0) {
				t.Fatalf("unexpected prompt count: %d", prompts)
			}
		})
	}
}

func TestSnapshotProtectionIsDefault(t *testing.T) {
	for _, operation := range []string{"snapshot", "freeze"} {
		for _, interactive := range []bool{true, false} {
			t.Run(operation+map[bool]string{true: "/prompt", false: "/noninteractive"}[interactive], func(t *testing.T) {
				var out, errout bytes.Buffer
				protectedCalls, plainCalls, prompts := 0, 0, 0
				c := NewWithRuntimeFactory(&out, &errout, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
					return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{
						Freeze: func(context.Context, string, string) error { plainCalls++; return nil },
						FreezeProtected: func(_ context.Context, _, _, password string) error {
							protectedCalls++
							if password != "default-secret" {
								return errors.New("incorrect password")
							}
							return nil
						},
					}, Close: func() error { return nil }}, nil
				})
				c.environment = []string{"PATH=/bin"}
				c.Stdin = strings.NewReader("must-not-use-piped-password")
				if interactive {
					c.readSnapshotPassword = func() ([]byte, error) { prompts++; return []byte("default-secret"), nil }
				}
				code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", operation, "cluster", "--output", filepath.Join(t.TempDir(), "bundle")})
				if plainCalls != 0 {
					t.Fatal("fell back to plaintext capture")
				}
				if interactive {
					if code != 0 || protectedCalls != 1 || prompts != 2 {
						t.Fatalf("code=%d protected=%d prompts=%d: %s", code, protectedCalls, prompts, errout.String())
					}
				} else {
					if code == 0 || protectedCalls != 0 || !strings.Contains(errout.String(), "snapshot password prompt requires a terminal\n  hint: set VM_STACK_SNAPSHOT_PASSWORD for noninteractive use") {
						t.Fatalf("code=%d protected=%d: %s", code, protectedCalls, errout.String())
					}
				}
				if strings.Contains(out.String()+errout.String(), "default-secret") {
					t.Fatal("password leaked")
				}
			})
		}
	}
}

func TestSnapshotInsecureSkipsPassword(t *testing.T) {
	for _, operation := range []string{"snapshot", "freeze"} {
		for _, environment := range [][]string{{"PATH=/bin"}, {snapshotPasswordVariable + "=ignored"}, {snapshotPasswordVariable + "="}} {
			var out, errout bytes.Buffer
			plain, protected := 0, 0
			c := NewWithRuntimeFactory(&out, &errout, func(_ context.Context, scope app.Scope) (app.Runtime, error) {
				return app.Runtime{StateDir: scope.StateDir, Stacks: app.StackService{
					Freeze:          func(context.Context, string, string) error { plain++; return nil },
					FreezeProtected: func(context.Context, string, string, string) error { protected++; return nil },
				}, Close: func() error { return nil }}, nil
			})
			c.environment = environment
			c.Stdin = strings.NewReader("")
			c.readSnapshotPassword = func() ([]byte, error) { t.Fatal("insecure capture prompted"); return nil, nil }
			code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "stack", operation, "cluster", "--output", filepath.Join(t.TempDir(), "bundle"), "--insecure"})
			if code != 0 || plain != 1 || protected != 0 {
				t.Fatalf("%s: code=%d plain=%d protected=%d: %s", operation, code, plain, protected, errout.String())
			}
		}
	}
}
