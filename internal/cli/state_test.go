// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/NVIDIA/vmctl/internal/vmd"
)

func TestStateListPrintsDaemonRegistryWithoutSelectingState(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := New(&stdout, &stderr)
	command.executionMode = executionClient
	command.defaultStateDirectory = func() (string, bool, error) {
		t.Fatal("state list selected a default state directory")
		return "", false, nil
	}
	command.stateList = func(context.Context) ([]vmd.RegisteredState, error) {
		return []vmd.RegisteredState{
			{ID: "aaaaaaaa-0000-4000-8000-000000000000", Name: "alpha", Directory: "/srv/vm/alpha"},
			{ID: "bbbbbbbb-0000-4000-8000-000000000000", Name: "beta", Directory: "/srv/vm/beta", Default: true},
		}, nil
	}
	if code := command.Run(t.Context(), []string{"state", "list"}); code != 0 {
		t.Fatalf("state list code = %d, stderr = %q", code, stderr.String())
	}
	want := "ID            NAME   DEFAULT  PATH\n" +
		"aaaaaaaa-000  alpha           /srv/vm/alpha\n" +
		"bbbbbbbb-000  beta   *        /srv/vm/beta\n"
	if stdout.String() != want {
		t.Fatalf("state list output = %q, want %q", stdout.String(), want)
	}
}

func TestStateDefaultSendsTargetAndPrintsSelectedPath(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := New(&stdout, &stderr)
	command.executionMode = executionClient
	command.defaultStateDirectory = func() (string, bool, error) {
		t.Fatal("state default selected the current default state directory")
		return "", false, nil
	}
	var received string
	command.stateDefault = func(_ context.Context, target string) (vmd.RegisteredState, error) {
		received = target
		return vmd.RegisteredState{Directory: "/srv/vm/lab", Default: true}, nil
	}
	if code := command.Run(t.Context(), []string{"state", "default", "lab"}); code != 0 {
		t.Fatalf("state default code = %d, stderr = %q", code, stderr.String())
	}
	if received != "lab" || stdout.String() != "/srv/vm/lab\n" {
		t.Fatalf("state default target = %q, output = %q", received, stdout.String())
	}
}

func TestStateRemoveSendsIDAndPrintsRemovedPath(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := New(&stdout, &stderr)
	command.executionMode = executionClient
	command.defaultStateDirectory = func() (string, bool, error) {
		t.Fatal("state rm selected the current default state directory")
		return "", false, nil
	}
	var received string
	command.stateRemove = func(_ context.Context, id string) (vmd.RegisteredState, error) {
		received = id
		return vmd.RegisteredState{ID: id, Directory: "/srv/vm/lab"}, nil
	}
	if code := command.Run(t.Context(), []string{"state", "rm", "abcdef01-000"}); code != 0 {
		t.Fatalf("state rm code = %d, stderr = %q", code, stderr.String())
	}
	if received != "abcdef01-000" || stdout.String() != "/srv/vm/lab\n" {
		t.Fatalf("state rm ID = %q, output = %q", received, stdout.String())
	}
}

func TestSavedStateDefaultIsFallbackBelowEnvironment(t *testing.T) {
	project := t.TempDir()
	t.Chdir(project)
	t.Setenv("VM_STATE_DIR", "")
	want := filepath.Join(t.TempDir(), "saved")
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.defaultStateDirectory = func() (string, bool, error) { return want, true, nil }
	selected, err := command.selectedStateDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if selected != want {
		t.Fatalf("selected state directory = %q, want saved default %q", selected, want)
	}

	environment := filepath.Join(t.TempDir(), "environment")
	t.Setenv("VM_STATE_DIR", environment)
	command.stateDirectoryResolved = false
	command.defaultStateDirectory = func() (string, bool, error) {
		t.Fatal("saved default inspected despite VM_STATE_DIR")
		return "", false, nil
	}
	selected, err = command.selectedStateDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if selected != environment {
		t.Fatalf("selected state directory = %q, want environment %q", selected, environment)
	}
}
