// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
	qemuimgdry "github.com/NVIDIA/vmctl/internal/clients/qemuimg/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/google/go-containerregistry/pkg/registry"
)

type deadlineReadyWaiter struct {
	deadline time.Time
	observed time.Time
	ok       bool
}

type argumentImageBuilder struct {
	image     domain.Image
	variables map[string]string
	calls     int
}

func (b *argumentImageBuilder) Build(ctx context.Context, _ string, variables map[string]string, parent *domain.Image, recipe domain.ImageRecipe) (domain.Image, error) {
	b.calls++
	b.variables = make(map[string]string, len(variables))
	for name, value := range variables {
		b.variables[name] = value
	}
	return fakeImageBuilder{image: b.image}.Build(ctx, "", nil, parent, recipe)
}

func TestNestedImageBuildPassesRepeatableArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	builder := &argumentImageBuilder{image: domain.Image{DiskPath: "/images/base.qcow2", Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024}}
	c.Builder = builder
	buildDirectory := t.TempDir()
	arguments := []string{"image", "build", "-t", "demo/base", "--arg", "RELEASE=stable=one", "--arg", "EMPTY=", buildDirectory}
	if code := c.Run(t.Context(), arguments); code != 0 {
		t.Fatalf("image build code = %d, stderr = %q", code, stderr.String())
	}
	if builder.calls != 1 || builder.variables["RELEASE"] != "stable=one" || builder.variables["EMPTY"] != "" || builder.variables["vm_ssh_authorized_key"] == "" {
		t.Fatalf("builder calls / variables = %d / %#v", builder.calls, builder.variables)
	}
	if code := c.Run(t.Context(), arguments); code != 0 || builder.calls != 1 {
		t.Fatalf("cached image build code/calls = %d/%d, stderr = %q", code, builder.calls, stderr.String())
	}
	arguments = append(arguments[:len(arguments)-1], "--no-cache", buildDirectory)
	if code := c.Run(t.Context(), arguments); code != 0 || builder.calls != 2 {
		t.Fatalf("no-cache image build code/calls = %d/%d, stderr = %q", code, builder.calls, stderr.String())
	}
}

func TestImageBuildRejectsRepeatedArgumentWithoutRevealingValue(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	builder := &argumentImageBuilder{image: domain.Image{Format: "qcow2", Arch: "x86_64"}}
	c.Builder = builder
	if code := c.Run(t.Context(), []string{"image", "build", "-t", "demo/base", "--arg", "TOKEN=first-secret", "--arg", "TOKEN=second-secret", "."}); code == 0 {
		t.Fatalf("image build unexpectedly succeeded")
	}
	if builder.calls != 0 || !strings.Contains(stderr.String(), "image build argument is repeated") || strings.Contains(stderr.String(), "first-secret") || strings.Contains(stderr.String(), "second-secret") {
		t.Fatalf("builder calls / stderr = %d / %q", builder.calls, stderr.String())
	}
}

func (w *deadlineReadyWaiter) Wait(ctx context.Context, _ domain.Machine) error {
	w.observed = time.Now()
	w.deadline, w.ok = ctx.Deadline()
	return nil
}

func TestImageCommandAliases(t *testing.T) {
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	if err := store.AddImage(t.Context(), domain.Image{
		ID: "aa000000-0000-4000-8000-000000000000", Tag: "demo/base",
		CreatedAt: time.Date(2026, time.August, 21, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"image"}, {"images"}, {"image", "list"}, {"images", "list"}, {"image", "ls"}, {"images", "ls"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Reconciler = nil
			if code := c.Run(t.Context(), append([]string{"--state-dir", stateDir}, args...)); code != 0 {
				t.Fatalf("Run(%q) code = %d, stderr = %q", args, code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "demo/base") {
				t.Fatalf("Run(%q) output = %q, want image listing", args, stdout.String())
			}
		})
	}
}

func TestImageTagShortcutAndGroupedCommandMoveLocalTag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	first := domain.Image{
		ID: "first-source", Tag: "demo/first", Hash: "sha256:" + strings.Repeat("a", 64),
		DiskPath: "/images/first.qcow2", Format: "qcow2", CreatedAt: time.Unix(1, 0).UTC(),
	}
	second := domain.Image{
		ID: "second-source", Tag: "demo/second", Hash: "sha256:" + strings.Repeat("b", 64),
		DiskPath: "/images/second.qcow2", Format: "qcow2", CreatedAt: time.Unix(2, 0).UTC(),
	}
	for _, image := range []domain.Image{first, second} {
		if err := c.Store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}

	if code := c.Run(t.Context(), []string{"tag", first.Tag, "demo/stable"}); code != 0 {
		t.Fatalf("tag code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != first.Hash+"\n" {
		t.Fatalf("tag output = %q, want %q", stdout.String(), first.Hash+"\n")
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"image", "tag", second.Hash, "demo/stable"}); code != 0 {
		t.Fatalf("image tag code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != second.Hash+"\n" {
		t.Fatalf("image tag output = %q, want %q", stdout.String(), second.Hash+"\n")
	}
	resolved, err := c.Store.ResolveImage(t.Context(), "demo/stable")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Hash != second.Hash || resolved.Version != 2 {
		t.Fatalf("resolved moved tag = %#v", resolved)
	}
}

func TestImageLayersListsRootToTop(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	rootPath := filepath.Join(t.TempDir(), "root.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(rootPath, []byte("root"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("child"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := c.Store.PublishImage(t.Context(), domain.Image{
		ID: "root-version", Tag: "demo/root", DiskPath: rootPath, Format: "qcow2",
		Arch: "x86_64", VirtualSizeBytes: 16 << 30, CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := c.Store.PublishImage(t.Context(), domain.Image{
		ID: "child-version", Tag: "demo/child", DiskPath: childPath, Format: "qcow2",
		Arch: "x86_64", ParentHash: root.Hash, VirtualSizeBytes: 100 << 30,
		CreatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"image", "layers", child.Tag}); code != 0 {
		t.Fatalf("image layers code = %d, stderr = %q", code, stderr.String())
	}
	if want := root.Hash + "\n" + child.Hash + "\n"; stdout.String() != want {
		t.Fatalf("image layers output = %q, want %q", stdout.String(), want)
	}
}

func TestBuildImagesAndRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	builder := &argumentImageBuilder{image: domain.Image{DiskPath: "/images/base.qcow2", Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024}}
	c.Builder = builder
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	backend := &fakeVMBackend{}
	c.Backend = backend
	c.Network = nil
	ready := &fakeReadyWaiter{}
	c.Ready = ready

	if code := c.Run(t.Context(), []string{"build", "-t", "demo/base", "."}); code != 0 {
		t.Fatalf("build code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"image"}); code != 0 || !strings.Contains(stdout.String(), "demo/base") {
		t.Fatalf("images code/output = %d, %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"run", "--name", "node", "--wait-ready", "demo/base"}); code != 0 {
		t.Fatalf("run code = %d, stderr = %q", code, stderr.String())
	}
	if !backend.started {
		t.Fatal("run did not start backend")
	}
	if !ready.waited {
		t.Fatal("run --wait-ready did not wait for guest readiness")
	}
	machine, err := c.Store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.State != domain.MachineRunning || machine.DiskPath != "/machines/node/disk.qcow2" || len(machine.NICs) != 1 || machine.NICs[0].NetworkName != "default" {
		t.Fatalf("unexpected machine: %#v", machine)
	}
	key, err := c.Store.DefaultKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if machine.Env[guestenv.SSHAuthorizedKeyEnvironment] != strings.TrimSpace(string(publicKey)) || machine.ConfigDrivePath == "" {
		t.Fatalf("managed SSH environment/config drive = %#v/%q", machine.Env, machine.ConfigDrivePath)
	}
	if builder.variables["vm_ssh_authorized_key"] != machine.Env[guestenv.SSHAuthorizedKeyEnvironment] {
		t.Fatalf("build key = %q, machine key = %q", builder.variables["vm_ssh_authorized_key"], machine.Env[guestenv.SSHAuthorizedKeyEnvironment])
	}
}

func TestRunReadinessTimeoutStartsAfterMachineCreation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	c.Disk = fakeDiskCloner{path: "/machines/node/disk.qcow2"}
	c.Backend, c.Network, c.Reconciler = &fakeVMBackend{}, nil, nil
	ready := &deadlineReadyWaiter{}
	c.Ready = ready
	artifact := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(artifact, []byte("test image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.AddImage(t.Context(), domain.Image{
		ID: "11111111-1111-4111-8111-111111111111", Tag: "demo/base", DiskPath: artifact,
		Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
	}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"run", "--name", "node", "--wait-ready", "--ready-timeout", "30m", "demo/base"}); code != 0 {
		t.Fatalf("run code = %d, stderr = %q", code, stderr.String())
	}
	if !ready.ok {
		t.Fatal("readiness context has no deadline")
	}
	if remaining := ready.deadline.Sub(ready.observed); remaining < 29*time.Minute || remaining > 30*time.Minute {
		t.Fatalf("readiness deadline = %s after readiness began, want an independent 30m window", remaining)
	}
}

func TestRunRejectsNonPositiveReadinessTimeoutBeforeMutation(t *testing.T) {
	for _, value := range []string{"0s", "-1s"} {
		t.Run(value, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Store = state.MustNew(t.TempDir())
			cloner := &recordingDiskCloner{path: "/machines/node/disk.qcow2"}
			backend := &fakeVMBackend{}
			c.Disk = cloner
			c.Backend, c.Network, c.Reconciler = backend, nil, nil
			c.Ready = &fakeReadyWaiter{}
			if err := c.Store.AddImage(t.Context(), domain.Image{
				ID: "11111111-1111-4111-8111-111111111111", Tag: "demo/base", DiskPath: "/images/base.qcow2",
				Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 1024,
			}); err != nil {
				t.Fatal(err)
			}

			if code := c.Run(t.Context(), []string{"run", "--name", "node", "--wait-ready", "--ready-timeout=" + value, "demo/base"}); code != 2 {
				t.Fatalf("run code = %d, stderr = %q", code, stderr.String())
			}
			want := "vm: readiness timeout must be positive\n" +
				"  option: --ready-timeout\n" +
				"  received value: " + value + "\n" +
				"  expected: a duration greater than zero\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
			if backend.started || len(cloner.images) != 0 {
				t.Fatalf("invalid timeout mutated runtime: backend started = %t, cloned disks = %d", backend.started, len(cloner.images))
			}
			if machines, err := c.Store.List(t.Context()); err != nil || len(machines) != 0 {
				t.Fatalf("invalid timeout machines = %#v, err = %v", machines, err)
			}
		})
	}
}

func TestImageRegistryLoginAndLogoutKeepSecretOutOfOutput(t *testing.T) {
	configDirectory := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configDirectory)
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := server.Listener.Addr().String()
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	c.Stdin = strings.NewReader("sensitive-token\n")
	if code := c.Run(t.Context(), []string{"login", host, "--username", "alice", "--password-stdin"}); code != 0 {
		t.Fatalf("login code = %d, stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), "sensitive-token") {
		t.Fatal("registry secret appeared in command output")
	}
	credentialPath := filepath.Join(configDirectory, "vm", "registry-auth.json")
	info, err := os.Stat(credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credential file mode = %o", info.Mode().Perm())
	}
	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"logout", host}); code != 0 {
		t.Fatalf("logout code = %d, stderr = %q", code, stderr.String())
	}
	data, err := os.ReadFile(credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("sensitive-token")) {
		t.Fatal("logout left the registry secret in the credential file")
	}
}

func TestImageRegistryDiagnosticsAreExact(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing push source", []string{"push"}, "vm: source image is required\n  command: vm push\n  usage: vm push <name|hash> [destination] [--replace]\n"},
		{"extra push arguments", []string{"image", "push", "name", "remote", "extra", "another"}, "vm: command does not accept these arguments\n  command: vm image push\n  unexpected arguments: extra another\n  usage: vm image push <name|hash> [destination] [--replace]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Reconciler = nil
			if code := c.Run(t.Context(), tc.args); code != 2 || stderr.String() != tc.want {
				t.Fatalf("code = %d, stderr = %q, want usage error %q", code, stderr.String(), tc.want)
			}
		})
	}

	t.Run("preserves parser cause", func(t *testing.T) {
		cause := errors.New("invalid registry reference")
		if err := ociregistry.InvalidReferenceError("vm image push", "bad", cause); !errors.Is(err, cause) {
			t.Fatalf("InvalidReferenceError() = %v, want wrapped parser cause", err)
		}
	})

	t.Run("invalid reference", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		c := newTestCLI(&stdout, &stderr)
		c.Reconciler = nil
		if code := c.Run(t.Context(), []string{"image", "push", "base", "team/image:v1"}); code != 2 {
			t.Fatalf("code = %d", code)
		}
		want := "vm: registry reference is invalid\n" +
			"  command: vm image push\n" +
			"  received reference: team/image:v1\n" +
			"  problem: registry reference must include an explicit registry host\n" +
			"  system error: registry reference must include an explicit registry host\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})

	t.Run("inferred push destination needs a registry", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		c := newTestCLI(&stdout, &stderr)
		c.Reconciler = nil
		code := c.Run(t.Context(), []string{"push", "team/image:v1"})
		want := "vm: source image tag cannot be used as a push destination\n" +
			"  command: vm push\n  source image: team/image:v1\n" +
			"  problem: registry reference must include an explicit registry host\n" +
			"  hint: provide a destination as the second argument, such as registry.example.com/team/image:tag\n"
		if code != 2 || stderr.String() != want || stdout.Len() != 0 {
			t.Fatalf("code = %d, stdout = %q, stderr = %q; want usage error %q", code, stdout.String(), stderr.String(), want)
		}
	})

	t.Run("multiline secret", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		var stdout, stderr bytes.Buffer
		c := newTestCLI(&stdout, &stderr)
		c.Reconciler = nil
		c.Stdin = strings.NewReader("first\nsecond\n")
		if code := c.Run(t.Context(), []string{"image", "login", "registry.example.com", "--username", "alice", "--password-stdin"}); code != 2 {
			t.Fatalf("code = %d", code)
		}
		want := "vm: registry secret could not be read\n" +
			"  registry: registry.example.com\n" +
			"  hint: provide one non-empty token or password through standard input\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
	})
}

func TestImagePushUsesLocalTagAsDestination(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewServer(registry.New())
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	for _, tc := range []struct {
		command         []string
		tag             string
		defaultRegistry string
		destination     string
	}{
		{[]string{"push"}, host + "/team/worker:v1", "", host + "/team/worker:v1"},
		{[]string{"image", "push"}, "team/worker", host, host + "/team/worker:latest"},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := newImageFixtureCLI(&stdout, &stderr, "qcow2")
			c.Reconciler = nil
			c.VMDConfig.DefaultImageRegistry = tc.defaultRegistry
			c.Store = state.MustNew(t.TempDir())
			defer closeTestStore(t, c.Store)
			publishMachineSpecImage(t, c.Store, tc.tag, false)
			if code := c.Run(t.Context(), append(tc.command, tc.tag)); code != 0 {
				t.Fatalf("push code = %d, stderr = %q", code, stderr.String())
			}
			wantProgress := "Exporting " + tc.tag + " for " + tc.destination + "\nPushing " + tc.destination + "\n"
			if stderr.String() != wantProgress || !strings.HasPrefix(stdout.String(), "sha256:") {
				t.Fatalf("progress = %q, want %q; manifest digest = %q", stderr.String(), wantProgress, stdout.String())
			}
		})
	}
}

func TestImagePushPullRoundTripThroughRegistry(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewServer(registry.New())
	defer server.Close()
	registryHost := strings.TrimPrefix(server.URL, "http://")
	rawReference := "team/ubuntu-vm"
	reference := registryHost + "/team/ubuntu-vm:latest"

	sourceDirectory, destinationDirectory := t.TempDir(), t.TempDir()
	disk := filepath.Join(t.TempDir(), "worker.qcow2")
	if err := os.WriteFile(disk, bytes.Repeat([]byte("ubuntu worker disk\x00"), 128), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceStore := state.MustNew(sourceDirectory)
	buildMetadata, err := buildinput.New(buildinput.Manifest{
		Schema: buildinput.Schema,
		Inputs: []buildinput.Input{{Kind: "file", Path: "Image.pkr.hcl", Mode: "0600", Hash: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "registry-source", Tag: "ubuntu/worker", DiskPath: disk,
		Format: "qcow2", Arch: "x86_64", CPUs: 2, MemoryMiB: 2048,
		SSHUser: "vm", CreatedAt: time.Now().UTC(), BuildInput: &buildMetadata,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.Close(); err != nil {
		t.Fatal(err)
	}

	var pushOut, pushErr bytes.Buffer
	pusher := newImageFixtureCLI(&pushOut, &pushErr, "qcow2")
	pusher.Reconciler = nil
	pusher.VMDConfig.DefaultImageRegistry = registryHost
	if code := pusher.Run(t.Context(), []string{"--state-dir", sourceDirectory, "push", want.Tag, rawReference}); code != 0 {
		t.Fatalf("push code = %d, stderr = %q", code, pushErr.String())
	}
	if !strings.HasPrefix(strings.TrimSpace(pushOut.String()), "sha256:") {
		t.Fatalf("push output = %q", pushOut.String())
	}
	wantPushProgress := "Exporting " + want.Tag + " for " + reference + "\nPushing " + reference + "\n"
	if pushErr.String() != wantPushProgress {
		t.Fatalf("push progress = %q, want %q", pushErr.String(), wantPushProgress)
	}

	var inspectOut, inspectErr bytes.Buffer
	inspector := newImageFixtureCLI(&inspectOut, &inspectErr, "qcow2")
	inspector.Reconciler = nil
	inspector.VMDConfig.DefaultImageRegistry = registryHost
	if code := inspector.Run(t.Context(), []string{"image", "inspect", reference}); code != 0 {
		t.Fatalf("inspect code = %d, stderr = %q", code, inspectErr.String())
	}
	var inspected ociregistry.Metadata
	if err := json.Unmarshal(inspectOut.Bytes(), &inspected); err != nil {
		t.Fatal(err)
	}
	if inspected.VMHash != want.Hash || inspected.BuildInput == nil || inspected.BuildInput.Hash != buildMetadata.Hash {
		t.Fatalf("inspected metadata = %#v", inspected)
	}

	var pullOut, pullErr bytes.Buffer
	puller := newImageFixtureCLI(&pullOut, &pullErr, "qcow2")
	puller.Reconciler = nil
	puller.VMDConfig.DefaultImageRegistry = registryHost
	if code := puller.Run(t.Context(), []string{"--state-dir", destinationDirectory, "pull", rawReference, "--tag", "copied/worker"}); code != 0 {
		t.Fatalf("pull code = %d, stderr = %q", code, pullErr.String())
	}
	if strings.TrimSpace(pullOut.String()) != want.Hash {
		t.Fatalf("pull output = %q, want %q", pullOut.String(), want.Hash)
	}
	wantPullProgress := "Pulling " + reference + "\n"
	if pullErr.String() != wantPullProgress {
		t.Fatalf("pull progress = %q, want %q", pullErr.String(), wantPullProgress)
	}
	destinationStore := state.MustNew(destinationDirectory)
	got, err := destinationStore.ResolveImage(t.Context(), "copied/worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.Hash != want.Hash || got.Arch != want.Arch || got.CPUs != want.CPUs || got.MemoryMiB != want.MemoryMiB {
		t.Fatalf("pulled image = %#v, want identity %#v", got, want)
	}
}

func TestImageInspectReturnsLocalCatalogMetadata(t *testing.T) {
	server := httptest.NewServer(registry.New())
	defer server.Close()
	tag := strings.TrimPrefix(server.URL, "http://") + "/team/base:v1"
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	c.Store = state.MustNew(t.TempDir())
	defer closeTestStore(t, c.Store)
	want := publishMachineSpecImage(t, c.Store, tag, false)
	for _, target := range []string{tag, want.Hash, strings.TrimPrefix(want.Hash, "sha256:")[:12]} {
		stdout.Reset()
		if code := c.Run(t.Context(), []string{"image", "inspect", target}); code != 0 {
			t.Fatalf("inspect %q = %d, stderr = %q", target, code, stderr.String())
		}
		var got domain.Image
		if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Hash != want.Hash || got.Tag != want.Tag || got.ID != want.ID || !got.Current ||
			got.DiskPath != want.DiskPath || got.Format != want.Format || got.Arch != want.Arch || got.MemoryMiB != want.MemoryMiB {
			t.Fatalf("inspect %q returned unexpected local metadata: %#v", target, got)
		}
	}
}

func TestImageInspectDiagnostics(t *testing.T) {
	const usage = "vm image inspect [--remote] <name|hash|reference>"
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "vm: image is required\n  command: vm image inspect\n  usage: " + usage + "\n"},
		{[]string{"one", "two"}, 2, "vm: command does not accept these arguments\n  command: vm image inspect\n  unexpected arguments: two\n  usage: " + usage + "\n"},
		{[]string{"missing"}, 1, "vm: image not found\n  requested image: missing\n  hint: run 'vm image list' to see available images\n"},
		{[]string{"--remote", "missing"}, 2, "vm: registry reference is invalid\n  command: vm image inspect\n  received reference: missing\n  problem: registry reference must include an explicit registry host\n  system error: registry reference must include an explicit registry host\n"},
	} {
		var stdout, stderr bytes.Buffer
		c := newTestCLI(&stdout, &stderr)
		c.Reconciler = nil
		c.Store = state.MustNew(t.TempDir())
		code := c.Run(t.Context(), append([]string{"image", "inspect"}, tc.args...))
		closeTestStore(t, c.Store)
		if code != tc.code || stderr.String() != tc.want {
			t.Errorf("inspect %v returned %d, %q; want %d, %q", tc.args, code, stderr.String(), tc.code, tc.want)
		}
	}
}

func TestImageCatalogListRemoveAndPrune(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	now := time.Now()
	artifactDir := t.TempDir()
	images := []domain.Image{
		{ID: "aa000000-0000-4000-8000-000000000000", Tag: "used", DiskPath: filepath.Join(artifactDir, "used.qcow2"), CreatedAt: now},
		{ID: "bb000000-0000-4000-8000-000000000000", Tag: "unused", DiskPath: filepath.Join(artifactDir, "unused.qcow2"), CreatedAt: now.Add(time.Second)},
		{ID: "cc000000-0000-4000-8000-000000000000", Tag: "delete-me", DiskPath: filepath.Join(artifactDir, "delete.qcow2"), CreatedAt: now.Add(2 * time.Second)},
	}
	for _, image := range images {
		if err := os.WriteFile(image.DiskPath, []byte(image.Tag), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := c.Store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", Image: "used", State: domain.MachineStopped, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"image", "list", "-q"}); code != 0 {
		t.Fatalf("image list -q code = %d, stderr = %q", code, stderr.String())
	}
	ids := strings.Fields(stdout.String())
	if len(ids) != 3 {
		t.Fatalf("image list -q returned %d IDs: %q", len(ids), stdout.String())
	}
	for _, id := range ids {
		if len(id) != 71 {
			t.Fatalf("image list -q returned non-canonical hash %q", id)
		}
	}

	stdout.Reset()
	deleteImage, err := c.Store.ResolveImage(t.Context(), images[2].Tag)
	if err != nil {
		t.Fatal(err)
	}
	if code := c.Run(t.Context(), []string{"image", "rm", images[2].Tag}); code != 0 {
		t.Fatalf("image rm code = %d, stderr = %q", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != deleteImage.Hash {
		t.Fatalf("image rm output = %q, want %q", got, deleteImage.Hash)
	}
	if _, err := os.Stat(images[2].DiskPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted image artifact stat error = %v, want not exist", err)
	}

	stdout.Reset()
	if code := c.Run(t.Context(), []string{"image", "prune"}); code != 0 {
		t.Fatalf("images prune code = %d, stderr = %q", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "" {
		t.Fatalf("images prune output = %q, want empty", got)
	}
	if _, err := os.Stat(images[1].DiskPath); err != nil {
		t.Fatalf("current unused image artifact was removed: %v", err)
	}
	if _, err := os.Stat(images[0].DiskPath); err != nil {
		t.Fatalf("used image artifact was removed: %v", err)
	}
	remaining, err := c.Store.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 {
		t.Fatalf("remaining images = %#v, want used and unused", remaining)
	}
}

func TestFormatImageSize(t *testing.T) {
	tests := []struct {
		name  string
		image domain.Image
		want  string
	}{
		{name: "unknown legacy size", image: domain.Image{SizeBytes: 4096}, want: "-"},
		{name: "known empty artifact", image: domain.Image{Managed: true}, want: "0 B"},
		{name: "bytes", image: domain.Image{Managed: true, SizeBytes: 1023}, want: "1023 B"},
		{name: "whole kibibyte", image: domain.Image{Managed: true, SizeBytes: 1024}, want: "1 KiB"},
		{name: "fractional kibibyte", image: domain.Image{Managed: true, SizeBytes: 1536}, want: "1.5 KiB"},
		{name: "mebibytes", image: domain.Image{Managed: true, SizeBytes: 3 * 1024 * 1024}, want: "3 MiB"},
		{name: "gibibytes", image: domain.Image{Managed: true, SizeBytes: 21 * (1 << 30) / 8}, want: "2.6 GiB"},
		{name: "largest size", image: domain.Image{Managed: true, SizeBytes: (1 << 63) - 1}, want: "8 EiB"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatImageSize(test.image); got != test.want {
				t.Fatalf("formatImageSize(%#v) = %q, want %q", test.image, got, test.want)
			}
		})
	}
}

func TestImageListDisplaysArtifactSizes(t *testing.T) {
	stateDir := t.TempDir()
	store := state.MustNew(stateDir)
	createdAt := time.Date(2026, time.August, 21, 12, 0, 0, 0, time.UTC)
	images := []domain.Image{
		{ID: "aa000000-0000-4000-8000-000000000000", Hash: "sha256:" + strings.Repeat("a", 64), Tag: "empty", Managed: true, CreatedAt: createdAt},
		{ID: "bb000000-0000-4000-8000-000000000000", Hash: "sha256:" + strings.Repeat("b", 64), Tag: "legacy", CreatedAt: createdAt.Add(time.Second)},
		{ID: "cc000000-0000-4000-8000-000000000000", Hash: "sha256:" + strings.Repeat("c", 64), Tag: "worker", Managed: true, SizeBytes: 1536, CreatedAt: createdAt.Add(2 * time.Second)},
		{ID: "dd000000-0000-4000-8000-000000000000", Hash: "sha256:" + strings.Repeat("d", 64), Tag: "worker", Managed: true, SizeBytes: 21 * (1 << 30) / 8, CreatedAt: createdAt.Add(3 * time.Second)},
	}
	for _, image := range images {
		if err := store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", stateDir, "images", "list"}); code != 0 {
		t.Fatalf("images list code = %d, stderr = %q", code, stderr.String())
	}
	const want = "HASH          NAME    VERSION  SIZE     CREATED               CURRENT\n" +
		"aaaaaaaaaaaa  empty   1        0 B      2026-08-21T12:00:00Z  yes\n" +
		"bbbbbbbbbbbb  legacy  1        -        2026-08-21T12:00:01Z  yes\n" +
		"cccccccccccc  worker  1        1.5 KiB  2026-08-21T12:00:02Z  \n" +
		"dddddddddddd  worker  2        2.6 GiB  2026-08-21T12:00:03Z  yes\n"
	if stdout.String() != want {
		t.Fatalf("images list output = %q, want %q", stdout.String(), want)
	}

	stdout.Reset()
	stderr.Reset()
	c = newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", stateDir, "images", "list", "--quiet"}); code != 0 {
		t.Fatalf("images list --quiet code = %d, stderr = %q", code, stderr.String())
	}
	const quietWant = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n" +
		"sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n" +
		"sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc\n" +
		"sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd\n"
	if stdout.String() != quietWant {
		t.Fatalf("images list --quiet output = %q, want %q", stdout.String(), quietWant)
	}
}

func TestImageRMRetainsSharedArtifactUntilLastRegistration(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	artifact := filepath.Join(t.TempDir(), "shared.qcow2")
	if err := os.WriteFile(artifact, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, image := range []domain.Image{
		{ID: "aa000000-0000-4000-8000-000000000000", Tag: "one", DiskPath: artifact},
		{ID: "bb000000-0000-4000-8000-000000000000", Tag: "two", DiskPath: artifact},
	} {
		if err := c.Store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run(t.Context(), []string{"rmi", "one"}); code != 0 {
		t.Fatalf("rm first shared image code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("shared artifact removed with a registration remaining: %v", err)
	}
	stdout.Reset()
	if code := c.Run(t.Context(), []string{"image", "rm", "two"}); code != 0 {
		t.Fatalf("rm last shared image code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := os.Stat(artifact); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shared artifact stat error = %v, want not exist", err)
	}
}

func TestImageQuietListFeedsBulkRM(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	for index, image := range []domain.Image{
		{ID: "aa000000-0000-4000-8000-000000000000", Tag: "one"},
		{ID: "bb000000-0000-4000-8000-000000000000", Tag: "two"},
	} {
		image.CreatedAt = time.Now().Add(time.Duration(index) * time.Second)
		if err := c.Store.AddImage(t.Context(), image); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.Run(t.Context(), []string{"image", "list", "-q"}); code != 0 {
		t.Fatalf("images list -q code = %d, stderr = %q", code, stderr.String())
	}
	rmArgs := append([]string{"image", "rm"}, strings.Fields(stdout.String())...)
	stdout.Reset()
	if code := c.Run(t.Context(), rmArgs); code != 0 {
		t.Fatalf("image rm $(vm image list -q) code = %d, stderr = %q", code, stderr.String())
	}
	remaining, err := c.Store.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 0 {
		t.Fatalf("images remain after bulk rm: %#v", remaining)
	}
}

func TestImageRMRefusesDependentsAndForceRemovesMachinesAndOverlays(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Store = state.MustNew(t.TempDir())
	defer closeTestStore(t, c.Store)
	c.Reconciler = nil
	c.Network = nil
	backend := &fakeVMBackend{}
	c.Backend = backend
	artifact := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(artifact, []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.AddImage(t.Context(), domain.Image{
		ID: "44444444-4444-4444-8444-444444444444", Tag: "base",
		DiskPath: artifact, Format: "qcow2", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	machineID := "55555555-5555-4555-8555-555555555555"
	machineDir := filepath.Join(c.Store.Dir(), "machines", machineID)
	if err := os.MkdirAll(machineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(machineDir, "disk.qcow2"), []byte("overlay"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Store.Add(t.Context(), domain.Machine{
		ID: machineID, Name: "node", Image: "base", DiskPath: filepath.Join(machineDir, "disk.qcow2"),
		State: domain.MachineRunning, Runtime: &domain.Runtime{QMPPath: "/qmp"}, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	if code := c.Run(t.Context(), []string{"image", "rm", "base"}); code != 1 {
		t.Fatalf("non-force rm code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := c.Store.Resolve(t.Context(), "node"); err != nil {
		t.Fatalf("non-force delete removed machine: %v", err)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("non-force delete removed artifact: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := c.Run(t.Context(), []string{"rmi", "-f", "base"}); code != 0 {
		t.Fatalf("force rm code = %d, stderr = %q", code, stderr.String())
	}
	if len(backend.killed) != 1 || backend.killed[0] != machineID {
		t.Fatalf("force delete killed = %#v", backend.killed)
	}
	if _, err := c.Store.Resolve(t.Context(), "node"); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("force delete machine resolve error = %v", err)
	}
	if _, err := os.Stat(machineDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("force delete machine storage stat error = %v", err)
	}
	if _, err := os.Stat(artifact); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("force delete artifact stat error = %v", err)
	}
	if images, err := c.Store.ListImages(t.Context()); err != nil || len(images) != 0 {
		t.Fatalf("force delete images = %#v, %v", images, err)
	}
}

func TestImageExportImportRoundTripAndIdempotency(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	sourceDir, destinationDir := t.TempDir(), t.TempDir()
	disk := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(disk, []byte("portable image"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceStore := state.MustNew(sourceDir)
	sourceImage, err := sourceStore.PublishImage(t.Context(), domain.Image{
		ID: "source-version", Tag: "demo/base", DiskPath: disk, Format: "qcow2",
		Arch: "x86_64", CPUs: 2, MemoryMiB: 1024, CreatedAt: time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.Close(); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "base.vmi")
	var exportOut, exportErr bytes.Buffer
	exporter := newImageFixtureCLI(&exportOut, &exportErr, "qcow2")
	exporter.Reconciler = nil
	if code := exporter.Run(t.Context(), []string{"--state-dir", sourceDir, "image", "export", "demo/base", "--output", artifact}); code != 0 {
		t.Fatalf("export code = %d, stderr = %q", code, exportErr.String())
	}
	if strings.TrimSpace(exportOut.String()) != sourceImage.Hash {
		t.Fatalf("export output = %q", exportOut.String())
	}
	var importOut, importErr bytes.Buffer
	importer := newImageFixtureCLI(&importOut, &importErr, "qcow2")
	importer.Reconciler = nil
	if code := importer.Run(t.Context(), []string{"--state-dir", destinationDir, "image", "import", artifact, "--tag", "copied/base"}); code != 0 {
		t.Fatalf("import code = %d, stderr = %q", code, importErr.String())
	}
	destinationStore := state.MustNew(destinationDir)
	images, err := destinationStore.ListImages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[0].Tag != "copied/base" || images[0].Version != 1 || images[0].Hash != sourceImage.Hash {
		t.Fatalf("imported images = %#v", images)
	}
	if !images[0].CreatedAt.After(sourceImage.CreatedAt) {
		t.Fatalf("import timestamp %s did not remain local after source timestamp %s", images[0].CreatedAt, sourceImage.CreatedAt)
	}
	if err := destinationStore.Close(); err != nil {
		t.Fatal(err)
	}
	importOut.Reset()
	importErr.Reset()
	importer = newImageFixtureCLI(&importOut, &importErr, "qcow2")
	importer.Reconciler = nil
	if code := importer.Run(t.Context(), []string{"--state-dir", destinationDir, "image", "import", artifact, "--tag", "copied/base"}); code != 0 {
		t.Fatalf("idempotent import code = %d, stderr = %q", code, importErr.String())
	}
	destinationStore = state.MustNew(destinationDir)
	images, err = destinationStore.ListImages(t.Context())
	if err != nil || len(images) != 1 {
		t.Fatalf("idempotent import created versions: %#v, %v", images, err)
	}
}

func TestImageImportRequiresReplaceForExistingName(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	sourceDir, destinationDir := t.TempDir(), t.TempDir()
	makeImage := func(storeDir, id, name, contents string) domain.Image {
		t.Helper()
		disk := filepath.Join(t.TempDir(), "disk.raw")
		if err := os.WriteFile(disk, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		store := state.MustNew(storeDir)
		image, err := store.PublishImage(t.Context(), domain.Image{ID: id, Tag: name, DiskPath: disk, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		return image
	}
	wanted := makeImage(sourceDir, "wanted", "base", "wanted")
	_ = makeImage(destinationDir, "existing", "base", "existing")
	artifact := filepath.Join(t.TempDir(), "wanted.vmi")
	var stdout, stderr bytes.Buffer
	c := newImageFixtureCLI(&stdout, &stderr, "raw")
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", sourceDir, "image", "export", "base", "--output", artifact}); code != 0 {
		t.Fatalf("export failed: %s", stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	c = newImageFixtureCLI(&stdout, &stderr, "raw")
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", destinationDir, "image", "import", artifact}); code == 0 {
		t.Fatal("import moved existing name without --replace")
	}
	if !strings.Contains(stderr.String(), "--replace") {
		t.Fatalf("collision diagnostic = %q", stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	c = newImageFixtureCLI(&stdout, &stderr, "raw")
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", destinationDir, "image", "import", artifact, "--replace"}); code != 0 {
		t.Fatalf("replace import failed: %s", stderr.String())
	}
	store := state.MustNew(destinationDir)
	images, err := store.ListImages(t.Context())
	if err != nil || len(images) != 2 || images[1].Version != 2 || images[1].Hash != wanted.Hash || !images[1].Current {
		t.Fatalf("replacement versions = %#v, %v", images, err)
	}
}

func TestImageExportImportStreamsContainNoStatusBytes(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	sourceDir, destinationDir := t.TempDir(), t.TempDir()
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("streamed image"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(sourceDir)
	want, err := store.PublishImage(t.Context(), domain.Image{ID: "stream-source", Tag: "stream/base", DiskPath: disk, Format: "raw", Arch: "x86_64", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var stream, stderr bytes.Buffer
	exporter := newImageFixtureCLI(&stream, &stderr, "raw")
	exporter.Reconciler = nil
	if code := exporter.Run(t.Context(), []string{"--state-dir", sourceDir, "image", "export", "stream/base", "--output", "-"}); code != 0 {
		t.Fatalf("stream export failed: %s", stderr.String())
	}
	var stdout bytes.Buffer
	importer := newImageFixtureCLI(&stdout, &stderr, "raw")
	importer.Stdin = bytes.NewReader(stream.Bytes())
	importer.Reconciler = nil
	if code := importer.Run(t.Context(), []string{"--state-dir", destinationDir, "image", "import", "-"}); code != 0 {
		t.Fatalf("stream import failed: %s", stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != want.Hash {
		t.Fatalf("stream import output = %q", stdout.String())
	}
}

// These payloads exercise CLI transfer semantics, not QEMU image parsing.
// The empty PATH in the callers ensures the fixture never needs a host tool.
type imageFixtureInspector struct {
	*qemuimgdry.Client
	format string
}

func (i imageFixtureInspector) Inspect(context.Context, string) (qemuimg.Info, error) {
	return qemuimg.Info{Format: i.format}, nil
}
func newImageFixtureCLI(stdout, stderr io.Writer, format string) *testCLI {
	c := newTestCLI(stdout, stderr)
	c.ImageDisks = imageFixtureInspector{Client: qemuimgdry.New(), format: format}
	return c
}
