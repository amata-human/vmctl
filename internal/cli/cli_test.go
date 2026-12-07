// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/buildinfo"
	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	sshdry "github.com/NVIDIA/vmctl/internal/clients/ssh/dryrun"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
	"github.com/NVIDIA/vmctl/internal/state"
	urfavecli "github.com/urfave/cli/v3"
)

func closeTestStore(t *testing.T, store *state.Store) {
	t.Helper()
	if err := store.Close(); err != nil {
		t.Error(err)
	}
}

func TestNetworkAnchorStopsWhenContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan int, 1)
	go func() { result <- networkAnchor(ctx, []string{"network-id"}) }()

	select {
	case code := <-result:
		t.Fatalf("network anchor returned %d before cancellation", code)
	case <-time.After(10 * time.Millisecond):
	}

	cancel()
	select {
	case code := <-result:
		if code != 0 {
			t.Fatalf("network anchor exit code = %d, want 0", code)
		}
	case <-time.After(time.Second):
		t.Fatal("network anchor did not stop after cancellation")
	}
}

type fakeImageBuilder struct{ image domain.Image }

func (b fakeImageBuilder) Build(context.Context, string, map[string]string, *domain.Image, domain.ImageRecipe) (domain.Image, error) {
	if _, err := os.Stat(b.image.DiskPath); errors.Is(err, os.ErrNotExist) {
		file, createErr := os.CreateTemp("", "vm-test-image-")
		if createErr != nil {
			return domain.Image{}, createErr
		}
		if _, writeErr := file.WriteString("test image"); writeErr != nil {
			return domain.Image{}, errors.Join(writeErr, file.Close())
		}
		if closeErr := file.Close(); closeErr != nil {
			return domain.Image{}, closeErr
		}
		b.image.DiskPath = file.Name()
	}
	return b.image, nil
}

type countingImageBuilder struct {
	image       domain.Image
	count       int
	parentHash  string
	directories []string
	variables   []map[string]string
}

func (b *countingImageBuilder) Build(ctx context.Context, directory string, variables map[string]string, parent *domain.Image, recipe domain.ImageRecipe) (domain.Image, error) {
	b.count++
	b.directories = append(b.directories, directory)
	copiedVariables := make(map[string]string, len(variables))
	for name, value := range variables {
		copiedVariables[name] = value
	}
	b.variables = append(b.variables, copiedVariables)
	image, err := fakeImageBuilder{image: b.image}.Build(ctx, "", nil, nil, recipe)
	if err != nil {
		return domain.Image{}, err
	}
	if parent != nil {
		b.parentHash = parent.Hash
		image.ParentHash = parent.Hash
	}
	return image, nil
}

type fakeDiskCloner struct{ path string }

func (d fakeDiskCloner) Clone(context.Context, domain.Image, string) (string, error) {
	return d.path, nil
}
func (d fakeDiskCloner) Copy(context.Context, string, string) (string, error) {
	return d.path, nil
}

type recordingDiskCloner struct {
	path         string
	images       []domain.Image
	destinations []string
}

func (d *recordingDiskCloner) Clone(_ context.Context, image domain.Image, destination string) (string, error) {
	d.images = append(d.images, image)
	d.destinations = append(d.destinations, destination)
	return d.path, nil
}

func (*recordingDiskCloner) Copy(context.Context, string, string) (string, error) {
	return "", errors.New("unexpected disk copy")
}

type fakeVMBackend struct {
	started         bool
	startedMachines []domain.Machine
	killed          []string
	published       []domain.PortPublication
	unpublished     []domain.PortPublication
}

// This fake never launches external processes beyond its saved runtime records.
func (*fakeVMBackend) DiscoverRuntimes(context.Context, domain.Machine) ([]backend.RuntimeDiscovery, error) {
	return nil, nil
}

func (b *fakeVMBackend) Start(_ context.Context, machine domain.Machine, _ domain.NetworkAttachment, _ backend.StartOptions) (*domain.Runtime, error) {
	b.started = true
	b.startedMachines = append(b.startedMachines, machine)
	return &domain.Runtime{QMPPath: "/qmp"}, nil
}
func (*fakeVMBackend) Stop(context.Context, domain.Machine) error { return nil }
func (b *fakeVMBackend) Kill(_ context.Context, machine domain.Machine) error {
	b.killed = append(b.killed, machine.ID)
	return nil
}
func (*fakeVMBackend) Freeze(context.Context, domain.Machine) error   { return nil }
func (*fakeVMBackend) Unfreeze(context.Context, domain.Machine) error { return nil }
func (b *fakeVMBackend) Publish(_ context.Context, _ domain.Machine, publication domain.PortPublication) error {
	b.published = append(b.published, publication)
	return nil
}
func (b *fakeVMBackend) Unpublish(_ context.Context, _ domain.Machine, publication domain.PortPublication) error {
	b.unpublished = append(b.unpublished, publication)
	return nil
}

type fakeReadyWaiter struct {
	waited   bool
	machines []domain.Machine
}

func (w *fakeReadyWaiter) Wait(_ context.Context, machine domain.Machine) error {
	w.waited = true
	w.machines = append(w.machines, machine)
	return nil
}

type fakeProbeRunner struct {
	observation   domain.ProbeObservation
	err           error
	checks, waits int
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func (r *fakeProbeRunner) Check(_ context.Context, machine domain.Machine, kind string) (domain.ProbeObservation, error) {
	r.checks++
	result := r.observation
	result.Kind = kind
	if machine.Runtime != nil {
		result.BootID = machine.Runtime.BootID
	}
	result.ObservedAt = time.Now().UTC()
	return result, r.err
}
func (r *fakeProbeRunner) Wait(ctx context.Context, machine domain.Machine, kind string) (domain.ProbeObservation, error) {
	r.waits++
	return r.Check(ctx, machine, kind)
}

func TestRunPropagatesCanceledContext(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if code := c.Run(ctx, []string{"--state-dir", t.TempDir(), "ps"}); code != 1 {
		t.Fatalf("Run() code = %d, want 1; stderr = %q", code, stderr.String())
	}
	if got, want := stderr.String(), "vm: operation was canceled\n  command: vm ps\n  system error: context canceled\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestSuccessfulCommandFailsWhenStandardOutputCannotBeWritten(t *testing.T) {
	writeErr := errors.New("closed output")
	var stderr bytes.Buffer
	c := newTestCLI(failingWriter{err: writeErr}, &stderr)

	if code := c.Run(t.Context(), []string{"--state-dir", t.TempDir(), "version"}); code != 1 {
		t.Fatalf("Run() code = %d, want 1", code)
	}
	want := "vm: command output could not be written\n  stream: standard output\n  system error: closed output\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestEveryVisibleCommandHelpFailsWhenOutputCannotBeWritten(t *testing.T) {
	var paths [][]string
	var walk func([]string, []*urfavecli.Command)
	walk = func(parent []string, commands []*urfavecli.Command) {
		for _, command := range commands {
			if command.Hidden {
				continue
			}
			path := append(append([]string(nil), parent...), command.Name)
			paths = append(paths, path)
			walk(path, command.Commands)
		}
	}
	walk(nil, newTestCLI(io.Discard, io.Discard).harness().Commands)
	paths = append(paths, nil)

	for _, path := range paths {
		name := "root"
		if len(path) != 0 {
			name = strings.Join(path, " ")
		}
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			cause := errors.New("closed output")
			c := newTestCLI(failingWriter{err: cause}, &stderr)
			args := []string{"--state-dir", t.TempDir()}
			args = append(args, path...)
			args = append(args, "--help")
			if code := c.Run(t.Context(), args); code != 1 {
				t.Fatalf("Run(%q) code = %d, want 1", path, code)
			}
			if got := stderr.String(); !strings.Contains(got, "vm: command output could not be written\n  stream: standard output\n") {
				t.Fatalf("stderr = %q", got)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := newTestCLI(&stdout, &stderr).Run(t.Context(), []string{"help"})
	if code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "vm manages local virtual machines") {
		t.Fatalf("help output missing synopsis: %q", stdout.String())
	}
	if !strings.Contains(stdout.String(), "--state-dir <path>") {
		t.Fatalf("help output missing state override: %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

func TestDockerAlignedCommandTree(t *testing.T) {
	root := newTestCLI(io.Discard, io.Discard).harness()
	names := make(map[string]bool)
	for _, command := range root.Commands {
		for _, name := range command.Names() {
			names[name] = true
		}
	}
	for _, name := range []string{"ps", "rm", "pause", "unpause", "cp", "tag", "pull", "push", "login", "logout", "rmi"} {
		if !names[name] {
			t.Errorf("root command %q is missing", name)
		}
	}
	for _, name := range []string{"list", "ls", "destroy", "freeze", "unfreeze"} {
		if names[name] {
			t.Errorf("removed root command %q is still registered", name)
		}
	}

	image := commandAtPath(root, []string{"image"})
	if image == nil {
		t.Fatal("image command is missing")
	}
	if commandAtPath(image, []string{"rm"}) == nil {
		t.Error("image rm command is missing")
	}
	if commandAtPath(image, []string{"tag"}) == nil {
		t.Error("image tag command is missing")
	}
	if commandAtPath(image, []string{"delete"}) != nil {
		t.Error("removed image delete command is still registered")
	}
	machine := commandAtPath(root, []string{"machine"})
	if machine == nil {
		t.Fatal("machine command is missing")
	}
	for _, name := range []string{"create", "run", "ls", "list", "inspect", "start", "stop", "restart", "pause", "unpause", "kill", "rm", "clone", "health", "logs", "cp", "shell", "console", "detach-config-drive"} {
		if commandAtPath(machine, []string{name}) == nil {
			t.Errorf("machine %s command is missing", name)
		}
	}
}

func TestImageShortcutDiagnosticsUseInvokedPath(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{name: "pull shortcut", args: []string{"pull"}, want: "command: vm pull"},
		{name: "grouped pull", args: []string{"image", "pull"}, want: "command: vm image pull"},
		{name: "push shortcut", args: []string{"push"}, want: "command: vm push"},
		{name: "grouped push", args: []string{"image", "push"}, want: "command: vm image push"},
		{name: "tag shortcut", args: []string{"tag"}, want: "command: vm tag"},
		{name: "grouped tag", args: []string{"image", "tag"}, want: "command: vm image tag"},
		{name: "login shortcut", args: []string{"login"}, want: "command: vm login"},
		{name: "grouped login", args: []string{"image", "login"}, want: "command: vm image login"},
		{name: "logout shortcut", args: []string{"logout"}, want: "command: vm logout"},
		{name: "grouped logout", args: []string{"image", "logout"}, want: "command: vm image logout"},
		{name: "rmi shortcut", args: []string{"rmi"}, want: "command: vm rmi"},
		{name: "grouped rm", args: []string{"image", "rm"}, want: "command: vm image rm"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := newTestCLI(&stdout, &stderr).Run(t.Context(), test.args); code != 2 {
				t.Fatalf("code = %d, want 2; stderr = %q", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("stderr missing %q: %q", test.want, stderr.String())
			}
		})
	}
}

func TestRemovedDockerSupersededSpellingsFail(t *testing.T) {
	for _, test := range []struct {
		args []string
		want string
	}{
		{args: []string{"list"}, want: "unknown command"},
		{args: []string{"ls"}, want: "unknown command"},
		{args: []string{"destroy", "node"}, want: "unknown command"},
		{args: []string{"freeze", "node"}, want: "unknown command"},
		{args: []string{"unfreeze", "node"}, want: "unknown command"},
		{args: []string{"machine", "unrecognized"}, want: "unknown machine command"},
		{args: []string{"image", "delete", "base"}, want: "unknown image command"},
	} {
		var stdout, stderr bytes.Buffer
		if code := newTestCLI(&stdout, &stderr).Run(t.Context(), test.args); code != 2 {
			t.Errorf("Run(%q) code = %d, want 2", test.args, code)
		}
		if !strings.Contains(stderr.String(), test.want) {
			t.Errorf("Run(%q) stderr = %q, want %q", test.args, stderr.String(), test.want)
		}
	}
}

func TestEveryListCommandHasLSAlias(t *testing.T) {
	root := newTestCLI(io.Discard, io.Discard).harness()
	found := 0
	var visit func([]string, *urfavecli.Command)
	visit = func(path []string, command *urfavecli.Command) {
		for _, child := range command.Commands {
			childPath := append(append([]string(nil), path...), child.Name)
			if child.Name == "list" {
				found++
				if !child.HasName("ls") {
					t.Errorf("%s does not have alias ls", strings.Join(childPath, " "))
				}
			}
			visit(childPath, child)
		}
	}
	visit([]string{"vm"}, root)
	if found == 0 {
		t.Fatal("command tree has no list commands")
	}
}

func TestDefaultQEMURuntimeDirUsesXDGRuntimeDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)
	if got, want := defaultQEMURuntimeDir(), filepath.Join(base, "vm"); got != want {
		t.Fatalf("QEMU runtime directory = %q, want %q", got, want)
	}

	t.Setenv("XDG_RUNTIME_DIR", "")
	if got := defaultQEMURuntimeDir(); got != "" {
		t.Fatalf("QEMU runtime directory without XDG_RUNTIME_DIR = %q, want no fallback", got)
	}
}

func TestNewDefersApplicationRuntimeUntilEffectivePathIsResolved(t *testing.T) {
	var stdout, stderr bytes.Buffer
	called := false
	var received app.Scope
	factory := func(_ context.Context, scope app.Scope) (app.Runtime, error) {
		called = true
		received = scope
		return app.Runtime{
			StateDir: scope.StateDir,
			Machines: app.MachineService{List: func(context.Context, app.ListMachinesRequest) (app.ListMachinesResponse, error) {
				return app.ListMachinesResponse{}, nil
			}},
			Close: func() error { return nil },
		}, nil
	}
	c := NewWithRuntimeFactory(&stdout, &stderr, factory)
	if called {
		t.Fatal("New opened the application runtime before command options were parsed")
	}
	dir := filepath.Join(t.TempDir(), "selected-state")
	if code := c.Run(t.Context(), []string{"--state-dir", dir, "ps"}); code != 0 {
		t.Fatalf("ps code = %d, stderr = %q", code, stderr.String())
	}
	if !called || received.StateDir != dir {
		t.Fatalf("runtime called = %t, scope state dir = %q, want %q", called, received.StateDir, dir)
	}
}

func TestHarnessDispatchesVersionOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	dirty := false
	c.BuildInfo = buildinfo.Info{Version: "1.0.0", Revision: "abc123", BuildTime: "2026-08-22T12:00:00Z", Dirty: &dirty}
	if code := c.Run(t.Context(), []string{"version"}); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm 1.0.0\nrevision: abc123\nbuild time: 2026-08-22T12:00:00Z\ndirty: false\nstack formats: 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 1.0\nstate schema: 73\nimage artifacts: vm.image/v1, vm.image/v2\nimage registries: vm.image/v1, vm.image/registry/v2, vm.image/registry/v3\nimage identities: 2, 3, 4, 5\nnetwork pair tokens: vmp2o, vmp2r\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

func TestHarnessPrintsVersionAsJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	dirty := true
	c.BuildInfo = buildinfo.Info{Version: "1.0.0", Revision: "abc123", BuildTime: "2026-08-22T12:00:00Z", Dirty: &dirty}

	if code := c.Run(t.Context(), []string{"version", "--format", "json"}); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	want := "{\"version\":\"1.0.0\",\"revision\":\"abc123\",\"buildTime\":\"2026-08-22T12:00:00Z\",\"dirty\":true,\"formats\":{\"stack\":[\"0.1\",\"0.2\",\"0.3\",\"0.4\",\"0.5\",\"0.6\",\"0.7\",\"1.0\"],\"stateSchema\":73,\"imageArtifact\":[\"vm.image/v1\",\"vm.image/v2\"],\"imageRegistry\":[\"vm.image/v1\",\"vm.image/registry/v2\",\"vm.image/registry/v3\"],\"imageIdentity\":[2,3,4,5],\"networkPairToken\":[\"vmp2o\",\"vmp2r\"]}}\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

func TestHarnessGlobalVersionFlagPrintsBuildIdentity(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	dirty := false
	c.BuildInfo = buildinfo.Info{Version: "1.0.0", Revision: "abc123", BuildTime: "2026-08-22T12:00:00Z", Dirty: &dirty}

	if code := c.Run(t.Context(), []string{"--version"}); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm 1.0.0\nrevision: abc123\nbuild time: 2026-08-22T12:00:00Z\ndirty: false\nstack formats: 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 1.0\nstate schema: 73\nimage artifacts: vm.image/v1, vm.image/v2\nimage registries: vm.image/v1, vm.image/registry/v2, vm.image/registry/v3\nimage identities: 2, 3, 4, 5\nnetwork pair tokens: vmp2o, vmp2r\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", stderr.String())
	}
}

func TestHarnessRejectsUnknownVersionFormat(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := newTestCLI(&stdout, &stderr).Run(t.Context(), []string{"version", "--format", "yaml"})
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "version output format is invalid") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestAcceleratorOptionIsOnlyExposedByStart(t *testing.T) {
	var paths []string
	var walk func([]string, []*urfavecli.Command)
	walk = func(parent []string, commands []*urfavecli.Command) {
		for _, command := range commands {
			path := append(append([]string(nil), parent...), command.Name)
			for _, flag := range command.Flags {
				for _, name := range flag.Names() {
					if name == "accelerator" {
						paths = append(paths, strings.Join(path, " "))
					}
				}
			}
			walk(path, command.Commands)
		}
	}
	walk(nil, newTestCLI(io.Discard, io.Discard).harness().Commands)
	sort.Strings(paths)
	if strings.Join(paths, ", ") != "machine start, start" {
		t.Fatalf("commands with --accelerator = %v, want [machine start, start]", paths)
	}
}

func TestHarnessGeneratesNestedCommandHelp(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "run", args: []string{"run", "--help"}, want: []string{"vm run", "--ready-timeout", "--network"}},
		{name: "network create", args: []string{"network", "create", "--help"}, want: []string{"vm network create", "--mtu"}},
		{name: "network link create", args: []string{"network", "link", "create", "--help"}, want: []string{"vm network link create", "--interface", "--format"}},
		{name: "stack list", args: []string{"stack", "list", "--help"}, want: []string{"vm stack list"}},
		{name: "stack push", args: []string{"stack", "push", "--help"}, want: []string{"vm stack push [options] [vm... | reference]", "--bundle", "--replace"}},
		{name: "stack pull", args: []string{"stack", "pull", "--help"}, want: []string{"vm stack pull [options] [vm... | reference]", "--output", "--replace"}},
		{name: "stack up", args: []string{"stack", "up", "--help"}, want: []string{"vm stack up", "--pull", "missing or never"}},
		{name: "stack down", args: []string{"stack", "down", "--help"}, want: []string{"vm stack down [options] [stack]", "--remove-orphans"}},
		{name: "stack rm", args: []string{"stack", "rm", "--help"}, want: []string{"vm stack rm [options] <stack>", "--force"}},
		{name: "shell", args: []string{"shell", "--help"}, want: []string{"vm shell <machine> [-- <command> [args...]]"}},
		{name: "cp", args: []string{"cp", "--help"}, want: []string{"vm cp <source> <destination>"}},
		{name: "logs", args: []string{"logs", "--help"}, want: []string{"vm logs", "--follow"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := newTestCLI(&stdout, &stderr).Run(t.Context(), test.args); code != 0 {
				t.Fatalf("code = %d, stderr = %q", code, stderr.String())
			}
			for _, want := range test.want {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("help output missing %q: %q", want, stdout.String())
				}
			}
			if stderr.Len() != 0 {
				t.Fatalf("unexpected stderr: %q", stderr.String())
			}
		})
	}
}

func TestHarnessAcceptsGlobalOptionAfterCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := filepath.Join(t.TempDir(), ".state")
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil

	if code := c.Run(t.Context(), []string{"create", "--name", "node", "--state-dir", dir}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	if c.Store.Dir() != dir {
		t.Fatalf("store dir = %q, want %q", c.Store.Dir(), dir)
	}
	if _, err := state.MustNew(dir).Resolve(t.Context(), "node"); err != nil {
		t.Fatalf("resolve node from overridden state: %v", err)
	}
}

func TestHarnessDispatchesCommandOnce(t *testing.T) {
	var stdout, stderr bytes.Buffer
	builder := &countingImageBuilder{image: domain.Image{
		Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
	}}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Builder = builder
	c.Reconciler = nil

	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("build code = %d, stderr = %q", code, stderr.String())
	}
	if builder.count != 1 {
		t.Fatalf("build count = %d, want 1", builder.count)
	}
}

func TestHarnessBuildFromPassesSelectedParent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	builder := &countingImageBuilder{image: domain.Image{Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024}}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Builder = builder
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("base build code = %d, stderr = %q", code, stderr.String())
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"build", "-t", "demo/app", "--from", "demo/base", "."}); code != 0 {
		t.Fatalf("child build code = %d, stderr = %q", code, stderr.String())
	}
	base, err := c.Store.ResolveImage(t.Context(), "demo/base")
	if err != nil {
		t.Fatal(err)
	}
	if builder.count != 2 || builder.parentHash != base.Hash {
		t.Fatalf("builder count / parent = %d / %q, want %q", builder.count, builder.parentHash, base.Hash)
	}
}

func TestEmptyStateDirOptionIsStructured(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := newTestCLI(&stdout, &stderr).Run(t.Context(), []string{"--state-dir=", "--help"}); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	want := "vm: state directory path is required\n" +
		"  option: --state-dir\n" +
		"  expected: a non-empty path after '--state-dir='\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestShellRunsInlineCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ssh := sshdry.New()
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.ShellSSH = ssh
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "node",
		State: domain.MachineRunning, VsockCID: 42, SSHUser: "ubuntu",
	}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"shell", "node", "--", "cat", "/proc/1/status"}); code != 0 {
		t.Fatalf("shell code = %d, stderr = %q", code, stderr.String())
	}
	actions := ssh.Actions()
	if len(actions) != 1 || actions[0].Operation != toolssh.OperationOpen {
		t.Fatalf("SSH actions = %#v", actions)
	}
	if got := actions[0].Request.Command; len(got) != 2 || got[0] != "cat" || got[1] != "/proc/1/status" {
		t.Fatalf("remote command = %#v", got)
	}

	stderr.Reset()
	if code := c.Run(t.Context(), []string{"shell", "node", "cat", "/proc/1/status"}); code != 2 {
		t.Fatalf("shell without separator code = %d, want 2", code)
	}
	if len(ssh.Actions()) != 1 {
		t.Fatal("shell without separator invoked SSH")
	}
	if !strings.Contains(stderr.String(), "vm shell <machine> [-- <command> [args...]]") {
		t.Fatalf("shell usage = %q", stderr.String())
	}
}

func TestShellReturnsRemoteCommandExitCode(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ssh := sshdry.New()
	ssh.AddOutcome(sshdry.Outcome{Operation: toolssh.OperationOpen, Result: toolssh.Result{ExitCode: 23}})
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.ShellSSH = ssh
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "node",
		State: domain.MachineRunning, VsockCID: 42, SSHUser: "ubuntu",
	}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"shell", "node", "--", "false"}); code != 23 {
		t.Fatalf("shell code = %d, want 23", code)
	}
}

func TestStateDirOverride(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := filepath.Join(t.TempDir(), ".state")
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil

	if code := c.Run(t.Context(), []string{"--state-dir", dir, "create", "--name", "node"}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	if c.Store.Dir() != dir {
		t.Fatalf("store dir = %q, want %q", c.Store.Dir(), dir)
	}
	if _, err := state.MustNew(dir).Resolve(t.Context(), "node"); err != nil {
		t.Fatalf("resolve node from overridden state: %v", err)
	}
}

func TestStateDirOverrideRequiresPath(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := newTestCLI(&stdout, &stderr).Run(t.Context(), []string{"--state-dir"}); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	want := "vm: state directory path is required\n" +
		"  option: --state-dir\n" +
		"  expected: a path after '--state-dir'\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestCommandIsRequired(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := newTestCLI(&stdout, &stderr).Run(t.Context(), nil); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	want := "vm: command required\n" +
		"  usage: vm [--state-dir <path>] <command> [options]\n" +
		"  hint: run 'vm help' to see available commands\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestRelativeStateDirIsCanonicalized(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", ".state", "create", "--name", "node"}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	want := filepath.Join(root, ".state")
	if c.Store.Dir() != want {
		t.Fatalf("store dir = %q, want %q", c.Store.Dir(), want)
	}
}

func TestProjectConfigStateDir(t *testing.T) {
	project := t.TempDir()
	child := filepath.Join(project, "services", "api")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte("state-dir: .state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)

	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"create", "--name", "project-node"}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	want := filepath.Join(project, ".state")
	if c.Store.Dir() != want {
		t.Fatalf("store dir = %q, want %q", c.Store.Dir(), want)
	}
	if _, err := state.MustNew(want).Resolve(t.Context(), "project-node"); err != nil {
		t.Fatalf("resolve node from project state: %v", err)
	}
}

func TestStateDirFlagOverridesProjectConfig(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, ".vm.cfg"), []byte("state-dir: config-state\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	override := filepath.Join(project, "flag-state")

	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", override, "create", "--name", "flag-node"}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	if c.Store.Dir() != override {
		t.Fatalf("store dir = %q, want flag override %q", c.Store.Dir(), override)
	}
	if _, err := os.Stat(filepath.Join(project, "config-state")); !os.IsNotExist(err) {
		t.Fatalf("config state directory unexpectedly used: %v", err)
	}
}

func TestMachineCatalogCommands(t *testing.T) {
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())

	if code := c.Run(t.Context(), []string{"create", "--name", "node", "--cpus", "4"}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	id := strings.TrimSpace(stdout.String())
	if len(id) != 36 {
		t.Fatalf("create ID = %q", id)
	}
	machineDir := filepath.Join(c.Store.Dir(), "machines", id)
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machineDir, "disk.qcow2"), []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	if code := c.Run(t.Context(), []string{"clone", id[:8], "--name", "copy"}); code != 0 {
		t.Fatalf("clone code = %d, stderr = %q", code, stderr.String())
	}

	stdout.Reset()
	if code := c.Run(t.Context(), []string{"ps", "-a"}); code != 0 {
		t.Fatalf("ps -a code = %d, stderr = %q", code, stderr.String())
	}
	if output := stdout.String(); !strings.Contains(output, "node") || !strings.Contains(output, "copy") {
		t.Fatalf("ps -a output missing machines: %q", output)
	}

	stdout.Reset()
	if code := c.Run(t.Context(), []string{"rm", "copy"}); code != 0 {
		t.Fatalf("rm code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"rm", "node"}); code != 0 {
		t.Fatalf("rm source code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := os.Stat(machineDir); !os.IsNotExist(err) {
		t.Fatalf("machine directory still exists: %v", err)
	}
}

func TestCreateAndRunGenerateUniqueMachineNames(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	defer closeTestStore(t, c.Store)
	c.Backend = &fakeVMBackend{}
	c.Disk = fakeDiskCloner{path: filepath.Join(t.TempDir(), "disk.qcow2")}
	c.Network, c.Reconciler = nil, nil
	image := publishMachineSpecImage(t, c.Store, "test/node", false)

	names := make(map[string]bool)
	for _, tt := range []struct {
		args  []string
		state domain.MachineState
	}{
		{[]string{"create"}, domain.MachineStopped},
		{[]string{"run", image.Tag}, domain.MachineRunning},
	} {
		stdout.Reset()
		if code := c.Run(t.Context(), tt.args); code != 0 {
			t.Fatalf("%v = %d, stderr = %q", tt.args, code, stderr.String())
		}
		id := strings.TrimSpace(stdout.String())
		machine, err := c.Store.Resolve(t.Context(), id)
		if err != nil {
			t.Fatalf("resolve output of %v: %v", tt.args, err)
		}
		if machine.ID != id || machine.State != tt.state {
			t.Fatalf("%v returned %q for machine %q in state %q, want %q", tt.args, id, machine.ID, machine.State, tt.state)
		}
		if machine.Name == "" || machine.Name == id || names[machine.Name] {
			t.Fatalf("%v assigned invalid or duplicate name %q", tt.args, machine.Name)
		}
		names[machine.Name] = true
		byName, err := c.Store.Resolve(t.Context(), machine.Name)
		if err != nil || byName.ID != id {
			t.Fatalf("resolve generated name %q = %q, %v; want %q", machine.Name, byName.ID, err, id)
		}
	}
}

func TestMachineListDisplaysCreatedTimeAndRuntimeStatus(t *testing.T) {
	now := time.Date(2026, time.September, 2, 20, 45, 0, 0, time.UTC)
	createdAt := time.Date(2026, time.September, 1, 15, 30, 0, 0, time.UTC)
	startedAt := now.Add(-2*time.Hour - 15*time.Minute - 42*time.Second)
	service := app.NewMachineService(app.MachineServiceConfig{
		ListResolved: func(context.Context) ([]domain.Machine, error) {
			return []domain.Machine{
				{ID: "aaaaaaaa-0000-4000-8000-000000000000", Name: "running", Image: "ubuntu", State: domain.MachineRunning, Runtime: &domain.Runtime{StartedAt: startedAt}, CreatedAt: createdAt},
				{ID: "bbbbbbbb-0000-4000-8000-000000000000", Name: "frozen", Image: "ubuntu", State: domain.MachineFrozen, Runtime: &domain.Runtime{StartedAt: startedAt}, CreatedAt: createdAt},
				{ID: "cccccccc-0000-4000-8000-000000000000", Name: "stopped", Image: "ubuntu", State: domain.MachineStopped, CreatedAt: createdAt},
			}, nil
		},
	})
	c, stdout, stderr := machineListTestCommand(t, service.List)
	c.Now = func() time.Time { return now }
	for _, all := range []bool{false, true} {
		stdout.Reset()
		args := []string{"--state-dir", t.TempDir(), "ps"}
		if all {
			args = append(args, "--all")
		}
		if code := c.Run(t.Context(), args); code != 0 {
			t.Fatalf("%v code = %d, stderr = %q", args, code, stderr.String())
		}
		output := stdout.String()
		header, _, _ := strings.Cut(output, "\n")
		legacy, status := strings.Index(header, "STATUS"), strings.Index(header, "RECONCILED")
		if legacy < 0 || status < legacy {
			t.Fatalf("%v missing legacy status before reconcile fields: %s", args, header)
		}
		for _, want := range []string{"CREATED", "DESIRED", "LAST KNOWN", "RECONCILED", "never", "2026-09-01T15:30:00Z", "running", "frozen"} {
			if !strings.Contains(output, want) {
				t.Fatalf("%v output missing %q:\n%s", args, want, output)
			}
		}
		if strings.Contains(output, "stopped") != all {
			t.Fatalf("%v should show stopped = %t, got:\n%s", args, all, output)
		}
	}
}

func TestCreateFromRegisteredImageClonesWritableDisk(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	image := domain.Image{
		ID: "11111111-1111-4111-8111-111111111111", Tag: "ubuntu",
		DiskPath: "/images/ubuntu.qcow2", Format: "qcow2", Arch: "x86_64",
		CPUs: 2, MemoryMiB: 2048, BootOnceNetwork: true,
	}
	if err := c.Store.AddImage(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	cloner := &recordingDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Disk = cloner

	if code := c.Run(t.Context(), []string{"create", "--name", "node", "--image", image.Tag}); code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.Image != image.Tag || machine.DiskPath != cloner.path || !machine.BootOnceNetwork {
		t.Fatalf("created machine did not retain cloned image state: %#v", machine)
	}
	if len(cloner.images) != 1 || cloner.images[0].ID != image.ID {
		t.Fatalf("cloned images = %#v, want registered image %q", cloner.images, image.ID)
	}
	wantDestination := filepath.Join(c.Store.Dir(), "machines", machine.ID)
	if len(cloner.destinations) != 1 || cloner.destinations[0] != wantDestination {
		t.Fatalf("clone destinations = %#v, want %q", cloner.destinations, wantDestination)
	}
}

func TestQuietPSFeedsMultiMachineRM(t *testing.T) {
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	for _, name := range []string{"one", "two", "three"} {
		if code := c.Run(t.Context(), []string{"create", "--name", name}); code != 0 {
			t.Fatalf("create %s code = %d, stderr = %q", name, code, stderr.String())
		}
	}

	stdout.Reset()
	if code := c.Run(t.Context(), []string{"ps", "-q"}); code != 0 {
		t.Fatalf("ps -q code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("ps -q returned stopped machines: %q", stdout.String())
	}
	if code := c.Run(t.Context(), []string{"ps", "-a", "-q"}); code != 0 {
		t.Fatalf("ps -a -q code = %d, stderr = %q", code, stderr.String())
	}
	ids := strings.Fields(stdout.String())
	if len(ids) != 3 {
		t.Fatalf("ps -a -q returned %d IDs, want 3: %q", len(ids), stdout.String())
	}
	for _, id := range ids {
		if len(id) != 36 {
			t.Fatalf("ps -a -q returned non-canonical ID %q", id)
		}
	}

	stdout.Reset()
	rmArgs := append([]string{"rm"}, ids...)
	if code := c.Run(t.Context(), rmArgs); code != 0 {
		t.Fatalf("rm $(vm ps -a -q) code = %d, stderr = %q", code, stderr.String())
	}
	machines, err := c.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(machines) != 0 {
		t.Fatalf("machines remain after rm: %#v", machines)
	}
}

func TestForceRMKillsRunningAndFrozenMachines(t *testing.T) {
	var stdout, stderr bytes.Buffer
	backend := &fakeVMBackend{}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Backend = backend
	c.Network = nil
	c.Reconciler = nil
	for _, machine := range []domain.Machine{
		{ID: "aa000000-0000-4000-8000-000000000000", Name: "running", State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/running"}},
		{ID: "bb000000-0000-4000-8000-000000000000", Name: "frozen", State: domain.MachineFrozen, Runtime: &domain.Runtime{QMPPath: "/frozen"}},
		{ID: "cc000000-0000-4000-8000-000000000000", Name: "stopped", State: domain.MachineStopped},
	} {
		if err := c.Store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run(t.Context(), []string{"rm", "-f", "running", "frozen", "stopped"}); code != 0 {
		t.Fatalf("rm -f code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := strings.Join(backend.killed, ","), "aa000000-0000-4000-8000-000000000000,bb000000-0000-4000-8000-000000000000"; got != want {
		t.Fatalf("killed IDs = %q, want %q", got, want)
	}
	machines, err := c.Store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(machines) != 0 {
		t.Fatalf("machines remain after rm -f: %#v", machines)
	}
}

func TestKillForceStopsMachineWithoutDestroyingIt(t *testing.T) {
	var stdout, stderr bytes.Buffer
	backend := &fakeVMBackend{}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Backend = backend
	c.Network = nil
	c.Reconciler = nil
	machine := domain.Machine{
		ID:                "aa000000-0000-4000-8000-000000000000",
		Name:              "node",
		Image:             "base",
		DiskPath:          "/disks/node.qcow2",
		State:             domain.MachineRunning,
		Runtime:           &domain.Runtime{QMPPath: "/qmp"},
		HealthObservation: &domain.ProbeObservation{Status: domain.ProbeHealthy},
	}
	if err := c.Store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"kill", "node"}); code != 0 {
		t.Fatalf("kill code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := stdout.String(), machine.ID+"\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := strings.Join(backend.killed, ","), machine.ID; got != want {
		t.Fatalf("killed IDs = %q, want %q", got, want)
	}

	updated, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != domain.MachineStopped || updated.Runtime != nil {
		t.Fatalf("machine after kill = %#v", updated)
	}
	if updated.Image != machine.Image || updated.DiskPath != machine.DiskPath {
		t.Fatalf("kill changed persistent machine data: %#v", updated)
	}
	if updated.HealthObservation != nil {
		t.Fatalf("health observation survived kill: %#v", updated.HealthObservation)
	}
}

func TestPauseAndUnpauseUseFreezeLifecycle(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Backend = &fakeVMBackend{}
	c.Network = nil
	c.Reconciler = nil
	machine := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "node",
		State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/qmp"},
	}
	if err := c.Store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"pause", "node"}); code != 0 {
		t.Fatalf("pause code = %d, stderr = %q", code, stderr.String())
	}
	paused, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if paused.State != domain.MachineFrozen {
		t.Fatalf("state after pause = %q, want %q", paused.State, domain.MachineFrozen)
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"unpause", "node"}); code != 0 {
		t.Fatalf("unpause code = %d, stderr = %q", code, stderr.String())
	}
	unpaused, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if unpaused.State != domain.MachineRunning {
		t.Fatalf("state after unpause = %q, want %q", unpaused.State, domain.MachineRunning)
	}
}

func TestRMWithoutForceRefusesRunningMachine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	backend := &fakeVMBackend{}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Backend = backend
	c.Network = nil
	c.Reconciler = nil
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "id", Name: "running", State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/qmp"}}); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"rm", "running"}); code != 1 {
		t.Fatalf("rm code = %d, want 1", code)
	}
	if len(backend.killed) != 0 {
		t.Fatalf("rm without -f killed machine: %#v", backend.killed)
	}
}

func TestPublishListUnpublishAndForceRM(t *testing.T) {
	var stdout, stderr bytes.Buffer
	vmBackend := &fakeVMBackend{}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Backend = vmBackend
	c.Network = nil
	c.Reconciler = nil
	machine := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "web", AllowEgress: true,
		State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/qmp"},
	}
	if err := c.Store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"publish", "8888:web:80"}); code != 0 {
		t.Fatalf("publish code = %d, stderr = %q", code, stderr.String())
	}
	stored, err := c.Store.Resolve(t.Context(), "web")
	if err != nil || len(stored.Publications) != 1 || stored.Publications[0].ListenAddress != "127.0.0.1" {
		t.Fatalf("stored publication = %#v, %v", stored.Publications, err)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"publish", "ls", "web"}); code != 0 || !strings.Contains(stdout.String(), "127.0.0.1:8888") {
		t.Fatalf("publish list code/output = %d %q", code, stdout.String())
	}
	if code := c.Run(t.Context(), []string{"publish", "127.0.0.2:8888:web:53/udp"}); code != 0 {
		t.Fatalf("publish UDP = %d: %s", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"publish", "ls", "--format", "json", "web"}); code != 0 {
		t.Fatalf("publish ls --format json = %d: %s", code, stderr.String())
	}
	var entries []publicationView
	decoder := json.NewDecoder(&stdout)
	decoder.DisallowUnknownFields()
	want := domain.PortPublication{ListenAddress: "127.0.0.2", HostPort: 8888, GuestPort: 53, Protocol: "udp"}
	if err := decoder.Decode(&entries); err != nil || len(entries) != 2 || entries[1].PortPublication != want || entries[1].Machine != "web" || entries[1].MachineID != machine.ID {
		t.Fatalf("publication JSON = %+v, %v", entries, err)
	}
	if code := c.Run(t.Context(), []string{"unpublish", "127.0.0.2:8888/udp"}); code != 0 {
		t.Fatalf("unpublish UDP = %d: %s", code, stderr.String())
	}
	stored, err = c.Store.Resolve(t.Context(), "web")
	if err != nil || len(stored.Publications) != 1 || stored.Publications[0].Protocol != "tcp" {
		t.Fatalf("unpublish removed the wrong endpoint: %+v, %v", stored.Publications, err)
	}
	if code := c.Run(t.Context(), []string{"rm", "web"}); code != 1 || !strings.Contains(stderr.String(), "published ports") {
		t.Fatalf("ordinary rm code/stderr = %d %q", code, stderr.String())
	}
	if code := c.Run(t.Context(), []string{"rm", "-f", "web"}); code != 0 {
		t.Fatalf("rm -f code = %d, stderr = %q", code, stderr.String())
	}
	if len(vmBackend.published) != 2 || len(vmBackend.unpublished) != 2 || len(vmBackend.killed) != 1 {
		t.Fatalf("backend calls = publish %#v unpublish %#v kill %#v", vmBackend.published, vmBackend.unpublished, vmBackend.killed)
	}
}

func TestAmbiguousTargetListsMatches(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "aa000000-0000-4000-8000-000000000000", Name: "one", State: domain.MachineStopped},
		{ID: "ab000000-0000-4000-8000-000000000000", Name: "two", State: domain.MachineStopped},
	} {
		if err := c.Store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run(t.Context(), []string{"rm", "a"}); code != 2 {
		t.Fatalf("rm code = %d, want 2", code)
	}
	for _, want := range []string{"aa000000", "one", "ab000000", "two"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("ambiguous error missing %q: %q", want, stderr.String())
		}
	}
}

func TestNetworkCatalogCommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())

	if code := c.Run(t.Context(), []string{"network", "create", "--mtu", "9000", "cluster"}); code != 0 {
		t.Fatalf("network create code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"network", "ls"}); code != 0 {
		t.Fatalf("network list code = %d, stderr = %q", code, stderr.String())
	}
	for _, want := range []string{"default", "1500", "cluster", "9000"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("network list missing %q: %q", want, stdout.String())
		}
	}
}

func TestRunWaitReadyRequiresResolvedProbeBeforeLaunch(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Builder = fakeImageBuilder{image: domain.Image{DiskPath: "/images/base.qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}}
	backend := &fakeVMBackend{}
	c.Backend, c.Network, c.Reconciler = backend, nil, nil
	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("build = %d: %s", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"run", "--name", "node", "--wait-ready", "demo/base"}); code != 2 {
		t.Fatalf("run = %d, stderr = %q", code, stderr.String())
	}
	if backend.started {
		t.Fatal("backend started without a readiness probe")
	}
}

func TestRunValidatesMachineBeforePreparingDisk(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Builder = fakeImageBuilder{image: domain.Image{DiskPath: "/images/base.qcow2", Format: "qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}}
	cloner := &recordingDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Disk = cloner
	c.Backend = &fakeVMBackend{}
	c.Network, c.Reconciler = nil, nil
	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("build = %d: %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"run", "--name", "node", "--mac", "default:not-a-mac", "demo/base"}); code != 2 {
		t.Fatalf("run = %d, stderr = %q", code, stderr.String())
	}
	if len(cloner.images) != 0 {
		t.Fatalf("invalid run prepared %d disks, want none", len(cloner.images))
	}
	if machines, err := c.Store.List(t.Context()); err != nil || len(machines) != 0 {
		t.Fatalf("invalid run machines = %#v, err = %v", machines, err)
	}
}

func TestRunCopiesProbeRegistrationAndHealthCachesObservation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	health := &domain.ProbeSpec{Provider: "http", Transport: "vsock", Port: 8080, Path: "/healthz", Method: "GET", SuccessStatuses: []int{200}, Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1}
	ready := &domain.ProbeSpec{Provider: "ssh", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1}
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Builder = fakeImageBuilder{image: domain.Image{DiskPath: "/images/base.qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512, Probes: &domain.ProbeRegistration{Version: 1, Readiness: ready, Health: health}}}
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	backend := &fakeVMBackend{}
	c.Backend, c.Network, c.Reconciler = backend, nil, nil
	probes := &fakeProbeRunner{observation: domain.ProbeObservation{Status: domain.ProbeHealthy, Detail: "HTTP 200"}}
	c.Probes = probes
	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("build = %d: %s", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"run", "--name", "node", "--wait-ready", "demo/base"}); code != 0 {
		t.Fatalf("run = %d: %s", code, stderr.String())
	}
	if got, want := stderr.String(), "Waiting for vm node to be ready...\n"; got != want {
		t.Fatalf("run progress = %q, want %q", got, want)
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"health", "-q", "node"}); code != 0 {
		t.Fatalf("health = %d: %s", code, stderr.String())
	}
	if stdout.String() != "node\thealthy\n" {
		t.Fatalf("quiet health = %q", stdout.String())
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.Probes == nil || machine.Probes.Health.Port != 8080 || machine.HealthObservation == nil {
		t.Fatalf("machine = %#v", machine)
	}
	if probes.waits != 1 || probes.checks != 2 {
		t.Fatalf("runner waits/checks = %d/%d", probes.waits, probes.checks)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"inspect", "node"}); code != 0 || !strings.Contains(stdout.String(), `"health_observation"`) {
		t.Fatalf("inspect = %d, %q", code, stdout.String())
	}
}

func TestHealthWaitReportsProgress(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	c.Probes = &fakeProbeRunner{observation: domain.ProbeObservation{Status: domain.ProbeHealthy}}
	machine := domain.Machine{
		ID: "node-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{BootID: "boot"},
		Probes:  &domain.ProbeRegistration{Health: &domain.ProbeSpec{Provider: "fake"}},
	}
	if err := c.Store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"health", "--wait", "node"}); code != 0 {
		t.Fatalf("health code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := stderr.String(), "Waiting for vm node to be healthy...\n"; got != want {
		t.Fatalf("health progress = %q, want %q", got, want)
	}
}

func TestHealthRendersProbeErrorAndPersistsObservation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	probeErr := &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine health could not be checked",
		Fields: []diagnostic.Field{
			{Label: "machine", Value: "node"},
			{Label: "check", Value: "SSH"},
			{Label: "reason", Value: "OpenSSH client is unavailable"},
		},
		Hint: "install an OpenSSH client and retry",
	}
	c.Probes = &fakeProbeRunner{
		observation: domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "SSH client could not be started"},
		err:         probeErr,
	}
	machine := domain.Machine{
		ID: "node-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{BootID: "boot"},
		Probes:  &domain.ProbeRegistration{Health: &domain.ProbeSpec{Provider: "ssh"}},
	}
	if err := c.Store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"health", "node"}); code != 1 {
		t.Fatalf("health code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	want := "vm: machine health could not be checked\n" +
		"  machine: node\n" +
		"  check: SSH\n" +
		"  reason: OpenSSH client is unavailable\n" +
		"  hint: install an OpenSSH client and retry\n"
	if stderr.String() != want {
		t.Fatalf("health stderr = %q, want %q", stderr.String(), want)
	}
	if stdout.String() != "" {
		t.Fatalf("health stdout = %q, want no summary after terminal probe error", stdout.String())
	}
	saved, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if saved.HealthObservation == nil || saved.HealthObservation.Status != domain.ProbeUnavailable || saved.HealthObservation.Detail != "SSH client could not be started" || saved.HealthObservation.BootID != "boot" {
		t.Fatalf("saved health observation = %#v", saved.HealthObservation)
	}
}

func TestHealthDistinguishesStoppedAndUnknown(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	for _, machine := range []domain.Machine{
		{ID: "stopped", Name: "stopped", State: domain.MachineStopped},
		{ID: "unknown", Name: "unknown", State: domain.MachineRunning, Runtime: &domain.Runtime{}},
	} {
		if err := c.Store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run(t.Context(), []string{"health", "-q", "stopped", "unknown"}); code != 1 {
		t.Fatalf("health = %d", code)
	}
	if output := stdout.String(); !strings.Contains(output, "stopped\tstopped") || !strings.Contains(output, "unknown\tunknown") {
		t.Fatalf("output = %q", output)
	}
}

func TestRunAcceptsDeterministicMAC(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Builder = fakeImageBuilder{image: domain.Image{DiskPath: "/images/base.qcow2", Format: "qcow2", Arch: "x86_64", CPUs: 1, MemoryMiB: 512}}
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Backend = &fakeVMBackend{}
	c.Network = nil
	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("build code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"run", "--name", "node", "--mac", "default:02-00-00-00-00-21", "demo/base"}); code != 0 {
		t.Fatalf("run code = %d, stderr = %q", code, stderr.String())
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if len(machine.NICs) != 1 || machine.NICs[0].MAC != "02:00:00:00:00:21" {
		t.Fatalf("NICs = %#v, want normalized override", machine.NICs)
	}
}

func TestCreateRejectsInvalidOrDuplicateMAC(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	if code := c.Run(t.Context(), []string{"create", "--name", "bad", "--mac", "default:not-a-mac"}); code != 2 {
		t.Fatalf("invalid MAC code = %d, want 2", code)
	}
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"create", "--name", "one", "--mac", "default:02:00:00:00:00:21"}); code != 0 {
		t.Fatalf("first create code = %d, stderr = %q", code, stderr.String())
	}
	if code := c.Run(t.Context(), []string{"create", "--name", "two", "--mac", "default:02:00:00:00:00:21"}); code != 1 {
		t.Fatalf("duplicate MAC code = %d, want 1", code)
	}
}

func TestCreatePersistsOrderedNICsWithOptionalMACs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	for _, network := range []domain.Network{
		{ID: "admin-id", Name: "admin", Bridge: "vmbadmin", MTU: 1500},
		{ID: "data-id", Name: "data", Bridge: "vmbdata", MTU: 1400},
	} {
		if err := c.Store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	code := c.Run(t.Context(), []string{
		"create", "--name", "node",
		"--ip", "data:10.81.0.11/24",
		"--network", "admin",
		"--mac", "admin:02-00-00-00-80-11",
		"--network", "data",
	})

	if code != 0 {
		t.Fatalf("create code = %d, stderr = %q", code, stderr.String())
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if len(machine.NICs) != 2 || machine.NICs[0].NetworkName != "admin" || machine.NICs[1].NetworkName != "data" {
		t.Fatalf("ordered NICs = %#v", machine.NICs)
	}
	if machine.NICs[0].MAC != "02:00:00:00:80:11" || machine.NICs[1].IP != "10.81.0.11/24" {
		t.Fatalf("configured NIC values = %#v", machine.NICs)
	}
	if want := vmnetwork.MACForAttachment(machine.ID, "data-id"); machine.NICs[1].MAC != want {
		t.Fatalf("derived MAC = %q, want %q", machine.NICs[1].MAC, want)
	}
}

func TestCreateRejectsUnqualifiedNICIntent(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	for _, network := range []domain.Network{{ID: "one-id", Name: "one"}, {ID: "two-id", Name: "two"}} {
		if err := c.Store.AddNetwork(t.Context(), network); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"create", "--name", "one-nic", "--network", "one", "--ip", "10.0.0.2/24"},
		{"create", "--name", "two-nic", "--network", "one", "--network", "two", "--ip", "10.0.0.2/24"},
	} {
		stderr.Reset()
		if code := c.Run(t.Context(), args); code != 2 {
			t.Fatalf("create %v code = %d, want 2", args, code)
		}
		if !strings.Contains(stderr.String(), "IP address does not identify a network") {
			t.Fatalf("create %v stderr = %q", args, stderr.String())
		}
	}
}

func TestAttachmentValueRejectsEmptyQualifiedValue(t *testing.T) {
	_, _, err := attachmentValue("data:", []string{"data"}, map[string]int{"data": 0}, "IP")
	if err == nil {
		t.Fatal("attachmentValue() error = nil")
	}
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("attachmentValue() code = %v, want %v", err, diagnostic.CodeInvalidInput)
	}
	want := "IP value is required\n  network: data\n  received value: data:\n  hint: provide a value after 'data:'"
	if err.Error() != want {
		t.Fatalf("attachmentValue() error = %q, want %q", err, want)
	}
}

func TestCompletionReturnsMatchingUUIDs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "aa000000-0000-4000-8000-000000000000", Name: "one", State: domain.MachineStopped},
		{ID: "ab000000-0000-4000-8000-000000000000", Name: "two", State: domain.MachineStopped},
		{ID: "bb000000-0000-4000-8000-000000000000", Name: "three", State: domain.MachineStopped},
	} {
		if err := c.Store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run(t.Context(), []string{"__complete", "kill", "a"}); code != 0 {
		t.Fatalf("completion code = %d", code)
	}
	output := stdout.String()
	if !strings.Contains(output, "aa000000") || !strings.Contains(output, "ab000000") || strings.Contains(output, "bb000000") {
		t.Fatalf("unexpected completions: %q", output)
	}
}

func TestCompletionFollowsDockerAlignedMachineAndImageCommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	t.Cleanup(func() { closeTestStore(t, c.Store) })
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "aa000000-0000-4000-8000-000000000000", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	image := domain.Image{
		ID: "bb000000-0000-4000-8000-000000000000", Hash: "sha256:" + strings.Repeat("b", 64),
		Tag: "base", CreatedAt: time.Now().UTC(),
	}
	if err := c.Store.AddImage(t.Context(), image); err != nil {
		t.Fatal(err)
	}

	for _, command := range []string{"pause", "unpause", "rm", "restart"} {
		stdout.Reset()
		if code := c.complete(t.Context(), []string{command, "aa"}); code != 0 {
			t.Fatalf("%s completion code = %d, stderr = %q", command, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "aa000000") {
			t.Fatalf("%s completion = %q, want machine ID", command, stdout.String())
		}
	}
	for _, command := range []string{"rmi", "push", "tag"} {
		stdout.Reset()
		if code := c.complete(t.Context(), []string{command, "ba"}); code != 0 {
			t.Fatalf("%s completion code = %d, stderr = %q", command, code, stderr.String())
		}
		if stdout.String() != "base\n" {
			t.Fatalf("%s completion = %q, want base", command, stdout.String())
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"image", "inspect", "ba"}, "base\n"},
		{[]string{"images", "inspect", "sha256:b"}, image.Hash + "\n"},
		{[]string{"image", "inspect", "--remote", "ba"}, ""},
	} {
		stdout.Reset()
		if code := c.complete(t.Context(), tc.args); code != 0 || stdout.String() != tc.want {
			t.Fatalf("complete(%q) = %d, %q, want %q", tc.args, code, stdout.String(), tc.want)
		}
	}
}

func TestCompletionCommandNamesFollowVisibleCommandTree(t *testing.T) {
	root := newTestCLI(io.Discard, io.Discard).harness()
	var check func([]string, *urfavecli.Command)
	check = func(path []string, command *urfavecli.Command) {
		var names []string
		for _, child := range command.Commands {
			if !child.Hidden {
				names = append(names, child.Names()...)
			}
		}
		if len(names) != 0 {
			name := "root"
			if len(path) != 0 {
				name = strings.Join(path, " ")
			}
			t.Run(name, func(t *testing.T) {
				sort.Strings(names)
				var stdout, stderr bytes.Buffer
				c := newTestCLI(&stdout, &stderr)
				c.application.Completion.Networks = func(context.Context, app.CompletionRequest) (app.NetworkCompletions, error) {
					return app.NetworkCompletions{}, nil
				}
				args := append(append([]string(nil), path...), "")
				if code := c.complete(t.Context(), args); code != 0 {
					t.Fatalf("complete(%q) code = %d, stderr = %q", args, code, stderr.String())
				}
				want := strings.Join(names, "\n") + "\n"
				if got := stdout.String(); got != want {
					t.Fatalf("complete(%q) = %q, want %q", args, got, want)
				}
			})
		}
		for _, child := range command.Commands {
			if child.Hidden {
				continue
			}
			childPath := append(append([]string(nil), path...), child.Name)
			check(childPath, child)
		}
	}
	check(nil, root)
}

func TestCompletionFollowsListAliases(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	t.Cleanup(func() { closeTestStore(t, c.Store) })
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "web-id", Name: "web", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if code := c.complete(t.Context(), []string{"publish", "ls", "w"}); code != 0 {
		t.Fatalf("completion code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := stdout.String(), "web\n"; got != want {
		t.Fatalf("completion = %q, want %q", got, want)
	}
}

func TestShellCompletionOffersCommandSeparatorAfterMachine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	if code := c.Run(t.Context(), []string{"__complete", "shell", "node", ""}); code != 0 {
		t.Fatalf("completion code = %d, stderr = %q", code, stderr.String())
	}
	if got, want := stdout.String(), "--\n"; got != want {
		t.Fatalf("completion = %q, want %q", got, want)
	}
}

func TestCompletionIncludesNetworkExportCommandsAndNames(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	t.Cleanup(func() { closeTestStore(t, c.Store) })
	c.Reconciler = nil
	if err := c.Store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "provisioning"}); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"__complete", "network", "e"}); code != 0 || !strings.Contains(stdout.String(), "export") {
		t.Fatalf("network command completion = %d, %q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"__complete", "network", "export", "pro"}); code != 0 || stdout.String() != "provisioning\n" {
		t.Fatalf("network name completion = %d, %q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"__complete", "publish", ""}); code != 0 || stdout.String() != "list\nls\nprovisioning\n" {
		t.Fatalf("empty publish completion = %d, %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	for _, command := range []string{"publish", "unpublish"} {
		stdout.Reset()
		if code := c.Run(t.Context(), []string{"__complete", command, "pro"}); code != 0 || stdout.String() != "provisioning\n" {
			t.Fatalf("%s network completion = %d, %q", command, code, stdout.String())
		}
	}
}

func TestCompletionIncludesNetworkLinkCommandsAndNames(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "provisioning"}); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"__complete", "network", "l"}); code != 0 || !strings.Contains(stdout.String(), "link") {
		t.Fatalf("network link completion = %d, %q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"__complete", "network", "link", "r"}); code != 0 || !strings.Contains(stdout.String(), "reconcile") || !strings.Contains(stdout.String(), "remove") {
		t.Fatalf("network link command completion = %d, %q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"__complete", "network", "link", "create", "pro"}); code != 0 || stdout.String() != "provisioning\n" {
		t.Fatalf("network link target completion = %d, %q", code, stdout.String())
	}
}

func TestCompletionIncludesDynamicNetworkAttachmentTargets(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Reconciler = nil
	if err := c.Store.AddNetwork(t.Context(), domain.Network{ID: "network-id", Name: "dataplane"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"__complete", "network", "attach", "data"}); code != 0 || stdout.String() != "dataplane\n" {
		t.Fatalf("attach network completion = %d, %q", code, stdout.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"__complete", "network", "detach", "dataplane", "no"}); code != 0 || stdout.String() != "node\n" {
		t.Fatalf("detach machine completion = %d, %q", code, stdout.String())
	}
}

func TestCompletionScripts(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		var stdout, stderr bytes.Buffer
		if code := newTestCLI(&stdout, &stderr).Run(t.Context(), []string{"completion", shell}); code != 0 || !strings.Contains(stdout.String(), "__complete") {
			t.Fatalf("completion %s = %d, %q, %q", shell, code, stdout.String(), stderr.String())
		}
	}
}

func TestCompletionScriptsPassCurrentPublishArgument(t *testing.T) {
	// Print a candidate only when the generated adapter passes the current word,
	// including the empty word immediately after "vm publish ".
	bin := t.TempDir()
	const stub = `#!/bin/sh
if [ "$#" = 3 ] && [ "$1" = __complete ] && [ "$2" = publish ] && [ "$3" = "$VM_TEST_PREFIX" ]; then
  printf 'provisioning\n'
fi
`
	if err := os.WriteFile(filepath.Join(bin, "vm"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, shell := range []struct{ name, setup, invoke string }{
		{"bash", "", `COMP_WORDS=(vm publish "$VM_TEST_PREFIX"); COMP_CWORD=2; __vm_complete; printf '%s\n' "${COMPREPLY[@]}"`},
		{"zsh", "compdef() { :; }\ncompadd() { shift; print -rl -- \"$@\"; }\n", `words=(vm publish "$VM_TEST_PREFIX"); CURRENT=3; PREFIX=$VM_TEST_PREFIX; __vm_complete`},
		{"fish", "", `complete -C "vm publish $VM_TEST_PREFIX"`},
	} {
		t.Run(shell.name, func(t *testing.T) {
			path, err := exec.LookPath(shell.name)
			if errors.Is(err, exec.ErrNotFound) {
				t.Skipf("%s is unavailable", shell.name)
			}
			if err != nil {
				t.Fatal(err)
			}
			var script, stderr bytes.Buffer
			if code := newTestCLI(&script, &stderr).Run(t.Context(), []string{"completion", shell.name}); code != 0 {
				t.Fatalf("generate completion: code %d, stderr %q", code, &stderr)
			}
			for _, prefix := range []string{"", "pro"} {
				cmd := exec.CommandContext(t.Context(), path, "-c", shell.setup+script.String()+shell.invoke)
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + bin, "VM_TEST_PREFIX=" + prefix}
				output, err := cmd.CombinedOutput()
				if err != nil || string(output) != "provisioning\n" {
					t.Fatalf("complete publish %q: output %q, error %v", prefix, output, err)
				}
			}
		})
	}
}

func TestUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := newTestCLI(&stdout, &stderr).Run(t.Context(), []string{"wat"})
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	want := "vm: unknown command \"wat\"\n" +
		"  requested command: wat\n" +
		"  hint: run 'vm help' to see available commands\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestProbeCleanupWarningHasStableOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	providerErr := &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "SSH readiness connection could not be closed",
		Cause: errors.New("close deadline expired"),
	}
	if err := c.probeWarning(providerErr); err != nil {
		t.Fatal(err)
	}
	want := "warning: probe cleanup failed; retrying\n" +
		"  SSH readiness connection could not be closed\n" +
		"    system error: close deadline expired\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

func TestUnsupportedOptionIsStructured(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	reconciled := false
	c.Reconciler = runtimeReconcilerFunc(func(context.Context) error {
		reconciled = true
		return nil
	})
	code := c.Run(t.Context(), []string{"run", "--memroy", "2048"})
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	want := "vm: option is not supported\n" +
		"  command: vm run\n" +
		"  received option: --memroy\n" +
		"  hint: run 'vm help' for command usage\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if reconciled {
		t.Fatal("invalid command options reconciled runtime state")
	}
}

func TestMachineCreationUsageErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"create empty name", []string{"create", "--name="},
			"vm: machine name is empty\n  command: vm create\n  option: --name\n  hint: provide a name or omit '--name' to generate one\n"},
		{"run blank name", []string{"run", "--name", " ", "base"},
			"vm: machine name is empty\n  command: vm run\n  option: --name\n  hint: provide a name or omit '--name' to generate one\n"},
		{"run missing image", []string{"run"},
			"vm: image is required\n  command: vm run\n  usage: vm run [options] <image>\n  expected: one image argument\n"},
		{"create unexpected argument", []string{"create", "base"},
			"vm: command does not accept these arguments\n  command: vm create\n  unexpected arguments: base\n  usage: vm create [--name <name>] [--image <image>]\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Store = state.MustNew(t.TempDir())
			defer closeTestStore(t, c.Store)
			if code := c.Run(t.Context(), tt.args); code != 2 || stderr.String() != tt.want {
				t.Fatalf("Run() = %d, %q; want 2, %q", code, stderr.String(), tt.want)
			}
		})
	}
}

func TestInvalidDurationOptionIsStructured(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	code := c.Run(t.Context(), []string{"health", "--timeout", "soon", "node"})
	if code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	want := "vm: option value is invalid\n" +
		"  command: vm health\n" +
		"  option: --timeout\n" +
		"  received value: soon\n" +
		"  expected: a duration such as '30s' or '2m'\n" +
		"  hint: run 'vm help' for command usage\n"
	if stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
}

// A failed durable operation in one stack must not become an image command's
// preflight work, error, or warning.
func TestImageListIgnoresBrokenStackRecovery(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	directory := t.TempDir()
	store := state.MustNew(directory)
	machine := domain.Machine{ID: "broken-node", Name: "node", Stack: "broken-stack", State: domain.MachineStopped,
		BootIntent: &domain.BootIntent{ID: "interrupted-boot", Lifetime: domain.BootOnce,
			Option: domain.BootOption{Source: domain.BootDisk}, Obstruction: "saved boot source is unavailable"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	// Prove the fixture really fails recovery, rather than injecting an unused callback.
	err := lifecycle.NewMachineService(store, nil, c.Backend, nil).RecoverAll(t.Context())
	if err == nil || !strings.Contains(err.Error(), "saved boot source is unavailable") {
		t.Fatalf("expected broken stack recovery, got %v", err)
	}
	closeTestStore(t, store)
	if code := c.Run(t.Context(), []string{"--state-dir", directory, "image", "list"}); code != 0 {
		t.Fatalf("image list exit = %d, stderr = %q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unrelated maintenance output: %q", stderr.String())
	}

	// Acting on the obstructed machine itself must still fail, once, before start.
	stdout.Reset()
	stderr.Reset()
	c = newTestCLI(&stdout, &stderr)
	if code := c.Run(t.Context(), []string{"--state-dir", directory, "start", machine.Name}); code != 1 {
		t.Fatalf("start exit = %d, stderr = %q", code, stderr.String())
	}
	want := "vm: accepted boot is obstructed\n  machine: node\n  reason: saved boot source is unavailable\n"
	if stderr.String() != want {
		t.Fatalf("target recovery diagnostic = %q, want %q", stderr.String(), want)
	}
	store = state.MustNew(directory)
	defer closeTestStore(t, store)
	saved, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent == nil || saved.BootIntent.ID != machine.BootIntent.ID {
		t.Fatalf("image request changed unrelated recovery intent: %#v", saved.BootIntent)
	}
}
