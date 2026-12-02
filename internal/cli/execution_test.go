// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	urfavecli "github.com/urfave/cli/v3"
)

func TestStackReadOnlyActionsDoNotDispatchToDaemon(t *testing.T) {
	stackFile := filepath.Join(t.TempDir(), "vm.yaml")
	if err := os.WriteFile(stackFile, []byte("name: validation-only\nvms:\n  node: {image: demo/base}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, subcommand := range []string{"validate", "config"} {
		t.Run(subcommand, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			command := New(&stdout, &stderr)
			command.executionMode = executionClient
			stateDirectory := filepath.Join(t.TempDir(), "state")
			command.daemonDispatch = func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error) {
				t.Fatal("read-only stack action dispatched to daemon")
				return 1, nil
			}
			code := command.Run(t.Context(), []string{"--state-dir", stateDirectory, "stack", subcommand, "-f", stackFile})
			if code != 0 {
				t.Fatalf("stack %s code = %d, stderr = %q", subcommand, code, stderr.String())
			}
			if _, err := os.Stat(stateDirectory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stack %s created local state: %v", subcommand, err)
			}
		})
	}
}

func TestStackStatefulActionDispatchesOriginalInvocation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := New(&stdout, &stderr)
	command.executionMode = executionClient
	stateDirectory := t.TempDir()
	arguments := []string{"--state-dir", stateDirectory, "stack", "up", "--force", "-f", "missing.yaml"}
	var receivedArguments []string
	var receivedStateDirectory string
	command.daemonDispatch = func(_ context.Context, dispatched []string, stateDir string, _ vmdconfig.VMDConfig) (int, error) {
		receivedArguments = append([]string(nil), dispatched...)
		receivedStateDirectory = stateDir
		return 0, nil
	}
	if code := command.Run(t.Context(), arguments); code != 0 {
		t.Fatalf("stack up code = %d, stderr = %q", code, stderr.String())
	}
	if !reflect.DeepEqual(receivedArguments, arguments) {
		t.Fatalf("dispatched arguments = %q, want %q", receivedArguments, arguments)
	}
	wantStateDirectory, err := filepath.Abs(stateDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if receivedStateDirectory != wantStateDirectory {
		t.Fatalf("dispatched state directory = %q, want %q", receivedStateDirectory, wantStateDirectory)
	}
}

func TestDaemonDispatchUsesProjectConfigurationSnapshot(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte(
		"state-dir: .state\n"+
			"default-registry: registry.example.com\n"+
			"reconciliation:\n  interval: 2m\n"+
			"compression:\n  level: better\n  workers: 2\n  parallel-blocks: false\n"+
			"timeouts:\n"+
			"  image-validation: 47m\n"+
			"  power-request: 11m\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	var received vmdconfig.VMDConfig
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionClient
	command.daemonDispatch = func(_ context.Context, _ []string, _ string, config vmdconfig.VMDConfig) (int, error) {
		received = config
		return 0, nil
	}
	if code := command.Run(t.Context(), []string{"ps"}); code != 0 {
		t.Fatalf("list code = %d", code)
	}
	if received.DefaultImageRegistry != "registry.example.com" || received.ImageValidationTimeout != 47*time.Minute || received.PowerRequestTimeout != 11*time.Minute {
		t.Fatalf("dispatched daemon configuration = %#v", received)
	}
	if received.Compression.Level != "better" || received.Compression.Workers != 2 || received.Compression.ParallelBlocks {
		t.Fatalf("compression settings were not dispatched: %+v", received.Compression)
	}
	if received.ReconciliationInterval != 2*time.Minute {
		t.Fatalf("reconciliation interval was not dispatched: %s", received.ReconciliationInterval)
	}
}

func TestDaemonDispatchPassesProjectMachineListColumnsAsCommandIntent(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte(
		"state-dir: .state\n"+
			"output:\n"+
			"  ps:\n"+
			"    columns: [name, status, cpus, memory]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	var received []string
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionClient
	command.daemonDispatch = func(_ context.Context, arguments []string, _ string, _ vmdconfig.VMDConfig) (int, error) {
		received = append([]string(nil), arguments...)
		return 0, nil
	}
	if code := command.Run(t.Context(), []string{"ps"}); code != 0 {
		t.Fatalf("list code = %d", code)
	}
	want := []string{"ps", "--columns", "name,status,cpus,memory"}
	if !reflect.DeepEqual(received, want) {
		t.Fatalf("dispatched arguments = %q, want %q", received, want)
	}
}

func TestDaemonDispatchDoesNotApplyProjectColumnsToExplicitMachineListOutput(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte(
		"output:\n  ps:\n    columns: [name, disk-used]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	for name, arguments := range map[string][]string{
		"columns": {"ps", "--columns", "name,status"},
		"json":    {"ps", "--format", "json"},
		"quiet":   {"ps", "--quiet"},
	} {
		t.Run(name, func(t *testing.T) {
			var received []string
			command := New(&bytes.Buffer{}, &bytes.Buffer{})
			command.executionMode = executionClient
			command.daemonDispatch = func(_ context.Context, dispatched []string, _ string, _ vmdconfig.VMDConfig) (int, error) {
				received = append([]string(nil), dispatched...)
				return 0, nil
			}
			if code := command.Run(t.Context(), arguments); code != 0 {
				t.Fatalf("list code = %d", code)
			}
			if !reflect.DeepEqual(received, arguments) {
				t.Fatalf("dispatched arguments = %q, want original %q", received, arguments)
			}
		})
	}
}

func TestDaemonDispatchLoadsConfigurationNearestExplicitStateDirectory(t *testing.T) {
	project := t.TempDir()
	stateDirectory := filepath.Join(project, ".state")
	if err := os.Mkdir(stateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte("log-level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDirectory, ".vm.cfg"), []byte("state-dir: ignored\nlog-level: debug\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	var receivedConfig vmdconfig.VMDConfig
	var receivedStateDirectory string
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionClient
	command.daemonDispatch = func(_ context.Context, _ []string, stateDirectory string, config vmdconfig.VMDConfig) (int, error) {
		receivedStateDirectory = stateDirectory
		receivedConfig = config
		return 0, nil
	}
	if code := command.Run(t.Context(), []string{"--state-dir", stateDirectory, "ps"}); code != 0 {
		t.Fatalf("list code = %d", code)
	}
	if receivedStateDirectory != stateDirectory {
		t.Fatalf("dispatched state directory = %q, want %q", receivedStateDirectory, stateDirectory)
	}
	if receivedConfig.LogLevel != logging.LevelDebug {
		t.Fatalf("dispatched log level = %q, want nearest state configuration level debug", receivedConfig.LogLevel)
	}
}

func TestLocalDaemonActionLoadsProjectTimeoutBeforeCreatingActionContext(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte(
		"state-dir: .state\n"+
			"timeouts:\n"+
			"  action: 13h\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionLocal
	action := command.ownedAction(actionPolicy{dispatch: true, allowDaemon: true}, func(ctx context.Context, _ *urfavecli.Command) error {
		if command.VMDConfig.ActionTimeout != 13*time.Hour {
			t.Fatalf("local action timeout = %s, want 13h", command.VMDConfig.ActionTimeout)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 12*time.Hour {
			t.Fatalf("local action deadline = %v, want project-configured 13h budget", deadline)
		}
		return nil
	})
	if err := action(t.Context(), &urfavecli.Command{Name: "ps"}); err != nil {
		t.Fatal(err)
	}
}

func TestStateSelectionKeepsOneProjectConfigurationSnapshot(t *testing.T) {
	project := t.TempDir()
	path := filepath.Join(project, ".vm.cfg")
	if err := os.WriteFile(path, []byte("state-dir: first\ntimeouts:\n  action: 13h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	first, err := command.selectedStateDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("state-dir: second\ntimeouts:\n  action: 14h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := command.selectedStateDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if second != first || command.VMDConfig.ActionTimeout != 13*time.Hour {
		t.Fatalf("second selection = %q with %s, want cached %q with 13h", second, command.VMDConfig.ActionTimeout, first)
	}
}

func TestShellHelpDoesNotDispatchToDaemon(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := New(&stdout, &stderr)
	command.executionMode = executionClient
	command.daemonDispatch = func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error) {
		t.Fatal("shell help dispatched to daemon")
		return 1, nil
	}
	if code := command.Run(t.Context(), []string{"shell", "--help"}); code != 0 {
		t.Fatalf("shell help code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "vm shell") {
		t.Fatalf("shell help output = %q", stdout.String())
	}
}

func TestLocalActionRejectsDaemonRequest(t *testing.T) {
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionDaemon
	executed := false
	action := command.localAction(func(context.Context, *urfavecli.Command) error {
		executed = true
		return nil
	})
	err := action(t.Context(), &urfavecli.Command{Name: "doctor"})
	if executed {
		t.Fatal("local action executed in daemon request")
	}
	var exit *commandExit
	if !errors.As(err, &exit) || exit.code != 1 || exit.cause == nil || !strings.Contains(exit.cause.Error(), "command cannot be executed by vm daemon") {
		t.Fatalf("local action error = %#v", err)
	}
}

func TestDaemonRequestExecutesDaemonActionWithoutRedispatch(t *testing.T) {
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionDaemon
	command.daemonDispatch = func(context.Context, []string, string, vmdconfig.VMDConfig) (int, error) {
		t.Fatal("daemon request redispatched daemon-owned action")
		return 1, nil
	}
	executed := false
	action := command.ownedAction(actionPolicy{dispatch: true, allowDaemon: true}, func(context.Context, *urfavecli.Command) error {
		executed = true
		return nil
	})
	if err := action(t.Context(), &urfavecli.Command{Name: "start"}); err != nil {
		t.Fatal(err)
	}
	if !executed {
		t.Fatal("daemon-owned action did not execute in request goroutine")
	}
}

func TestDaemonRequestKeepsSnapshotWithExplicitStateDirectory(t *testing.T) {
	stateDirectory := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDirectory, ".vm.cfg"), []byte("log-level: trace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionDaemon
	command.VMDConfig.LogLevel = logging.LevelDebug
	command.requestedStateDirectory = stateDirectory

	selected, err := command.selectedStateDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if selected != stateDirectory {
		t.Fatalf("selected state directory = %q, want %q", selected, stateDirectory)
	}
	if command.VMDConfig.LogLevel != logging.LevelDebug {
		t.Fatalf("request log level = %q, want immutable snapshot level debug", command.VMDConfig.LogLevel)
	}
}

func TestDaemonLocalActionAllowsDaemonHelper(t *testing.T) {
	command := New(&bytes.Buffer{}, &bytes.Buffer{})
	command.executionMode = executionDaemon
	executed := false
	action := command.daemonLocalAction(func(context.Context, *urfavecli.Command) error {
		executed = true
		return nil
	})
	if err := action(t.Context(), &urfavecli.Command{Name: "_tap-open"}); err != nil {
		t.Fatal(err)
	}
	if !executed {
		t.Fatal("daemon helper action did not execute in request goroutine")
	}
}
