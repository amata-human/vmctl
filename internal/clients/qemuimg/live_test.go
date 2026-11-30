// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemuimg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingRunner struct {
	specs  []subprocess.Spec
	err    error
	stdout string
}

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	if r.err == nil && spec.Stdout != nil {
		if _, err := spec.Stdout.Write([]byte(r.stdout)); err != nil {
			return err
		}
	}
	return r.err
}

func TestLiveBuildsOverlayCommand(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	request := OverlayRequest{BackingPath: "/images/base.raw", BackingFormat: "raw", Destination: "/machines/node/disk.qcow2", Format: "qcow2"}
	if err := client.CreateOverlay(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	want := subprocess.Spec{Operation: "qemu-img create", Executable: "qemu-img", Arguments: []string{
		"create", "-f", "qcow2", "-F", "raw", "-b", "/images/base.raw", "/machines/node/disk.qcow2",
	}}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0], want) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, want)
	}
}

func TestLiveBuildsConvertCommand(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	request := ConvertRequest{Source: "/machines/source.qcow2", Destination: "/machines/copy/disk.qcow2", Format: "qcow2"}
	if err := client.Convert(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	want := subprocess.Spec{Operation: "qemu-img convert", Executable: "qemu-img", Arguments: []string{
		"convert", "-O", "qcow2", "/machines/source.qcow2", "/machines/copy/disk.qcow2",
	}}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0], want) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, want)
	}
}

func TestLiveBuildsSparseConvertCommand(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	request := ConvertRequest{Source: "/images/child.qcow2", Destination: "/exports/flattened.qcow2", Format: "qcow2", Sparse: true}
	if err := client.Convert(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	want := subprocess.Spec{Operation: "qemu-img convert", Executable: "qemu-img", Arguments: []string{
		"convert", "-S", "4k", "-O", "qcow2", "/images/child.qcow2", "/exports/flattened.qcow2",
	}}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0], want) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, want)
	}
}

func TestLiveInspectsQcowMetadata(t *testing.T) {
	runner := &recordingRunner{stdout: `{"filename":"/images/child.qcow2","format":"qcow2","virtual-size":12884901888,"actual-size":1048576,"backing-filename":"../base/disk.qcow2","full-backing-filename":"/images/base/disk.qcow2"}`}
	client := &Live{runner: runner}
	info, err := client.Inspect(t.Context(), "/images/child.qcow2")
	if err != nil {
		t.Fatal(err)
	}
	want := Info{Path: "/images/child.qcow2", Format: "qcow2", VirtualSizeBytes: 12 << 30, ActualSizeBytes: 1 << 20, BackingFilename: "../base/disk.qcow2", FullBackingFilename: "/images/base/disk.qcow2"}
	if !reflect.DeepEqual(info, want) {
		t.Fatalf("info = %#v, want %#v", info, want)
	}
	wantSpec := subprocess.Spec{Operation: "qemu-img info", Executable: "qemu-img", Arguments: []string{"info", "--output=json", "/images/child.qcow2"}, Stdout: runner.specs[0].Stdout}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0], wantSpec) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, wantSpec)
	}
}

func TestLiveInspectsActiveQcowMetadataWithoutTakingExclusiveAccess(t *testing.T) {
	runner := &recordingRunner{stdout: `{"filename":"/machines/node/disk.qcow2","format":"qcow2","virtual-size":236223201280,"actual-size":3221225472}`}
	client := &Live{runner: runner}
	info, err := client.InspectShared(t.Context(), "/machines/node/disk.qcow2")
	if err != nil {
		t.Fatal(err)
	}
	if info.VirtualSizeBytes != 220<<30 || info.ActualSizeBytes != 3<<30 {
		t.Fatalf("info = %#v, want 220 GiB virtual and 3 GiB allocated", info)
	}
	wantSpec := subprocess.Spec{Operation: "qemu-img info", Executable: "qemu-img", Arguments: []string{"info", "--output=json", "--force-share", "/machines/node/disk.qcow2"}, Stdout: runner.specs[0].Stdout}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0], wantSpec) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, wantSpec)
	}
}

func TestLiveBuildsUnsafeRebaseCommand(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	request := RebaseRequest{Path: "/images/child/disk.qcow2", Format: "qcow2", BackingPath: "../base/disk.qcow2", BackingFormat: "qcow2", Unsafe: true}
	if err := client.Rebase(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	want := subprocess.Spec{Operation: "qemu-img rebase", Executable: "qemu-img", Arguments: []string{"rebase", "-u", "-f", "qcow2", "-F", "qcow2", "-b", "../base/disk.qcow2", "/images/child/disk.qcow2"}}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0], want) {
		t.Fatalf("specs = %#v, want %#v", runner.specs, want)
	}
}

func TestLiveClassifiesMissingExecutableAndPreservesDebugArtifact(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(subprocess.DebugDirectoryEnvironment, directory)
	t.Setenv("PATH", t.TempDir())
	err := NewLive().CreateOverlay(t.Context(), OverlayRequest{
		BackingPath: "/images/base.qcow2", BackingFormat: "qcow2",
		Destination: filepath.Join(t.TempDir(), "disk.qcow2"), Format: "qcow2",
	})
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("error = %v, want ErrNotInstalled", err)
	}
	var failure *subprocess.Failure
	if !errors.As(err, &failure) || failure.LogPath == "" {
		t.Fatalf("error = %v, failure = %#v", err, failure)
	}
	if _, err := os.Stat(failure.LogPath); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(failure.LogPath, "qemu-img-create") {
		t.Fatalf("debug log = %q", failure.LogPath)
	}
}

func TestLiveComparesGuestVisibleContents(t *testing.T) {
	runner := &recordingRunner{}
	client := &Live{runner: runner}
	if err := client.Compare(t.Context(), "/old.qcow2", "/overlay.qcow2"); err != nil {
		t.Fatal(err)
	}
	want := []string{"compare", "-f", "qcow2", "-F", "qcow2", "/old.qcow2", "/overlay.qcow2"}
	if len(runner.specs) != 1 || !reflect.DeepEqual(runner.specs[0].Arguments, want) {
		t.Fatalf("got %#v", runner.specs)
	}
	runner.err = errors.New("different content")
	if err := client.Compare(t.Context(), "/old.qcow2", "/overlay.qcow2"); !errors.Is(err, runner.err) {
		t.Fatalf("comparison failure lost: %v", err)
	}
}
