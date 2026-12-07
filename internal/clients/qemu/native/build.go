// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package native builds and inspects the vmctl QEMU frontend.
package native

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

//go:embed prepare.sh
var prepareScript string

//go:embed build.sh
var buildScript string

//go:embed vmctl-pci.c
var frontend string

//go:embed ast2600-i2c.patch
var ast2600I2CPatch string

// QEMUVersion is the upstream release that prepare.sh and build.sh pin.
const QEMUVersion = "11.1.0"

// BuildID changes whenever the pinned source, frontend, recipe, or host ISA changes.
func BuildID() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("runtime-manifest-v1\x00"+runtime.GOARCH+"\x00"+prepareScript+"\x00"+buildScript+"\x00"+frontend+"\x00"+ast2600I2CPatch)))
}

type Builder struct {
	SourceSHA256, QMPSHA256 string
	SourceURL, QMPWheelURL  string
	Stdout, Stderr          io.Writer
	Run                     func(context.Context, subprocess.Spec) error
	Output                  func(context.Context, subprocess.Spec) ([]byte, error)
}

// Build installs under destination+prefix via DESTDIR, keeping the final prefix
// in QEMU's compiled resource paths. The caller owns publication and cleanup.
func (b Builder) Build(ctx context.Context, prefix, destination string) (returnErr error) {
	// QEMU source and object files can exceed a RAM-backed /tmp. Keep all
	// build scratch space on the installation filesystem, including compiler
	// temporaries created by the embedded scripts. The caller owns staging.
	directory, err := os.MkdirTemp(destination, "vm-native-qemu-source-")
	if err != nil {
		return failure("native QEMU build files could not be prepared", "create temporary directory", err)
	}
	defer func() {
		if err := os.RemoveAll(directory); err != nil {
			returnErr = errors.Join(returnErr, failure("native QEMU build files could not be removed", "remove temporary directory", err))
		}
	}()
	for _, file := range []struct{ name, data string }{{"prepare.sh", prepareScript}, {"build.sh", buildScript}, {"vmctl-pci.c", frontend}, {"ast2600-i2c.patch", ast2600I2CPatch}} {
		if err := os.WriteFile(filepath.Join(directory, file.name), []byte(file.data), 0600); err != nil {
			return failure("native QEMU build files could not be prepared", file.name, err)
		}
	}
	run := b.Run
	if run == nil {
		run = subprocess.Run
	}
	if err := run(ctx, subprocess.Spec{
		Operation: "build native QEMU", Executable: "bash", Arguments: []string{filepath.Join(directory, "prepare.sh"), prefix, b.SourceURL, b.QMPWheelURL, b.SourceSHA256, b.QMPSHA256},
		Environment: []string{"DESTDIR=" + destination, "TMPDIR=" + directory}, Stdout: b.Stdout, Stderr: b.Stderr,
	}); err != nil {
		return failure("native QEMU could not be built", "compile and install frontend", err)
	}
	return nil
}

// Verify queries device properties without creating a VM or loading a device library.
func (b Builder) Verify(ctx context.Context, prefix string) error {
	output := b.Output
	if output == nil {
		output = subprocess.Output
	}
	for _, isa := range []string{"x86_64", "aarch64"} {
		executable := filepath.Join(prefix, "bin", "qemu-system-"+isa)
		probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		data, err := output(probeCtx, subprocess.Spec{Operation: "inspect native QEMU frontend", Executable: executable, Arguments: []string{"-machine", "none", "-device", "vmctl-pci,help"}, CaptureOutput: true})
		cancel()
		if err != nil {
			return failure("native QEMU frontend could not be inspected", executable, err)
		}
		text := string(data)
		if !strings.Contains(text, "vmctl-pci options:") || !strings.Contains(text, "library") || !strings.Contains(text, "config") || !strings.Contains(text, "bar0-size") {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native QEMU frontend is unavailable", Fields: []diagnostic.Field{{Label: "executable", Value: executable}}, Hint: "rerun 'sudo vm host setup --apply --native-devices'"}
		}
		probeCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		data, err = output(probeCtx, subprocess.Spec{Operation: "inspect native USB frontend", Executable: executable, Arguments: []string{"-machine", "none", "-device", "vmctl-usb-endpoint,help"}, CaptureOutput: true})
		cancel()
		if err != nil {
			return failure("native USB frontend could not be inspected", executable, err)
		}
		if !strings.Contains(string(data), "vmctl-usb-endpoint options:") || !strings.Contains(string(data), "socket") {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native USB frontend is unavailable", Fields: []diagnostic.Field{{Label: "executable", Value: executable}}, Hint: "rerun 'sudo vm host setup --apply --native-devices'"}
		}
		probeCtx, cancel = context.WithTimeout(ctx, 30*time.Second)
		data, err = output(probeCtx, subprocess.Spec{Operation: "inspect native I2C frontend", Executable: executable, Arguments: []string{"-machine", "none", "-device", "vmctl-i2c-target,help"}, CaptureOutput: true})
		cancel()
		if err != nil {
			return failure("native I2C frontend could not be inspected", executable, err)
		}
		if !strings.Contains(string(data), "vmctl-i2c-target options:") || !strings.Contains(string(data), "config") {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native I2C frontend is unavailable", Fields: []diagnostic.Field{{Label: "executable", Value: executable}}, Hint: "rerun 'sudo vm host setup --apply --native-devices'"}
		}
	}
	return nil
}

func failure(summary, stage string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "stage", Value: stage}}, Cause: cause}
}

// BuildID includes custom artifact contents while keeping mirrors cache-neutral.
func (b Builder) BuildID() string {
	source, wheel := strings.ToLower(b.SourceSHA256), strings.ToLower(b.QMPSHA256)
	if source == "" {
		source = "6ee1d1a61f68212476b27108c26da5f449dc09b626d42f8279ba0dc2e08fa858"
	}
	if wheel == "" {
		wheel = "5d7c5af0e9de427696e3bf72e333965c3a697929f77f6b7ddc30c989fc7b539b"
	}
	if source == "6ee1d1a61f68212476b27108c26da5f449dc09b626d42f8279ba0dc2e08fa858" && wheel == "5d7c5af0e9de427696e3bf72e333965c3a697929f77f6b7ddc30c989fc7b539b" {
		return BuildID()
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(BuildID()+"\x00"+source+"\x00"+wheel)))
}

// VerifyVersion checks both guest emulators against the artifact's declared
// version before the directory becomes active.
func (b Builder) VerifyVersion(ctx context.Context, prefix, version string) error {
	output := b.Output
	if output == nil {
		output = subprocess.Output
	}
	for _, isa := range []string{"x86_64", "aarch64"} {
		executable := filepath.Join(prefix, "bin", "qemu-system-"+isa)
		data, err := output(ctx, subprocess.Spec{Operation: "inspect QEMU runtime version", Executable: executable, Arguments: []string{"--version"}})
		if err != nil {
			return failure("QEMU runtime version cannot be inspected", executable, err)
		}
		line, _, _ := strings.Cut(string(data), "\n")
		fields := strings.Fields(line)
		if len(fields) < 4 || strings.Join(fields[:3], " ") != "QEMU emulator version" || fields[3] != version {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "QEMU runtime version does not match its manifest", Fields: []diagnostic.Field{{Label: "executable", Value: executable}, {Label: "expected version", Value: version}, {Label: "received version output", Value: line}}}
		}
	}
	return nil
}
