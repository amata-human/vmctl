// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestBuildIDChangesWithAST2600Patch(t *testing.T) {
	original := ast2600I2CPatch
	t.Cleanup(func() { ast2600I2CPatch = original })
	before := (Builder{}).BuildID()
	ast2600I2CPatch += "\nchanged patch contents\n"
	if (Builder{}).BuildID() == before {
		t.Fatal("changing the AST2600 patch reused the native runtime build ID")
	}
}

func TestQEMUVersionMatchesPinnedRecipes(t *testing.T) {
	for name, script := range map[string]string{"prepare.sh": prepareScript, "build.sh": buildScript} {
		if !strings.Contains(script, "qemu-"+QEMUVersion+".tar.xz") && !strings.Contains(script, "== "+QEMUVersion+" ]]") {
			t.Errorf("%s does not pin QEMU %s", name, QEMUVersion)
		}
	}
}

func TestBuildUsesEmbeddedSourcesAndCleansUpOnFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		cause := errors.New("compiler failed")
		destination := t.TempDir()
		var sourceDir string
		builder := Builder{Run: func(_ context.Context, spec subprocess.Spec) error {
			if spec.Executable != "bash" || len(spec.Arguments) != 6 || spec.Arguments[1] != "/managed/prefix" || !reflect.DeepEqual(spec.Environment, []string{"DESTDIR=" + destination, "TMPDIR=" + filepath.Dir(spec.Arguments[0])}) {
				t.Fatalf("build invocation = %#v", spec)
			}
			sourceDir = filepath.Dir(spec.Arguments[0])
			for _, name := range []string{"prepare.sh", "build.sh", "vmctl-pci.c", "ast2600-i2c.patch"} {
				if data, err := os.ReadFile(filepath.Join(sourceDir, name)); err != nil || len(data) == 0 {
					t.Fatalf("embedded %s = %d bytes, %v", name, len(data), err)
				}
			}
			if fail {
				return cause
			}
			return nil
		}}
		err := builder.Build(t.Context(), "/managed/prefix", destination)
		if fail {
			want := "native QEMU could not be built\n  stage: compile and install frontend\n  system error: compiler failed"
			if !errors.Is(err, cause) || !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("error = %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(sourceDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("source directory remains: %v", err)
		}
	}
}

func TestVerifyBothGuestArchitecturesWithoutStartingGuests(t *testing.T) {
	var binaries []string
	builder := Builder{Output: func(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing deadline")
		}
		if reflect.DeepEqual(spec.Arguments, []string{"-machine", "none", "-device", "vmctl-i2c-target,help"}) {
			return []byte("vmctl-i2c-target options: library config"), nil
		}
		if reflect.DeepEqual(spec.Arguments, []string{"-machine", "none", "-device", "vmctl-usb-endpoint,help"}) {
			return []byte("vmctl-usb-endpoint options: library config socket"), nil
		}
		if !reflect.DeepEqual(spec.Arguments, []string{"-machine", "none", "-device", "vmctl-pci,help"}) {
			t.Fatalf("probe = %#v", spec)
		}
		binaries = append(binaries, spec.Executable)
		return []byte("vmctl-pci options: library config bar0-size"), nil
	}}
	if err := builder.Verify(t.Context(), "/runtime"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(binaries, []string{"/runtime/bin/qemu-system-x86_64", "/runtime/bin/qemu-system-aarch64"}) {
		t.Fatalf("binaries = %v", binaries)
	}
}

func TestVerifyRejectsMissingFrontendAndPreservesProbeFailure(t *testing.T) {
	builder := Builder{Output: func(context.Context, subprocess.Spec) ([]byte, error) { return []byte("stock QEMU"), nil }}
	err := builder.Verify(t.Context(), "/runtime")
	want := "native QEMU frontend is unavailable\n  executable: /runtime/bin/qemu-system-x86_64\n  hint: rerun 'sudo vm host setup --apply --native-devices'"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v", err)
	}
	builder.Output = func(context.Context, subprocess.Spec) ([]byte, error) { return nil, context.DeadlineExceeded }
	err = builder.Verify(t.Context(), "/runtime")
	if !errors.Is(err, context.DeadlineExceeded) || !diagnostic.IsCode(err, diagnostic.CodeTimeout) {
		t.Fatalf("timeout = %v", err)
	}
}

func TestBuildKeepsCompilerTemporaryFilesOnInstallationFilesystem(t *testing.T) {
	destination := t.TempDir()
	// A host may have a full or unavailable /tmp even when its installation
	// filesystem has room for the source tree, objects, and linked binaries.
	t.Setenv("TMPDIR", filepath.Join(destination, "unavailable-tmp"))
	var work string
	builder := Builder{Run: func(_ context.Context, spec subprocess.Spec) error {
		work = filepath.Dir(spec.Arguments[0])
		if filepath.Dir(work) != destination {
			t.Fatalf("build directory %q is outside installation staging %q", work, destination)
		}
		if !reflect.DeepEqual(spec.Environment, []string{"DESTDIR=" + destination, "TMPDIR=" + work}) {
			t.Fatalf("compiler temporary directory is not on the staging filesystem: %v", spec.Environment)
		}
		return nil
	}}
	if err := builder.Build(t.Context(), "/managed/prefix", destination); err != nil {
		t.Fatal(err)
	}
	if work == "" {
		t.Fatal("build was not invoked")
	}
	if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("build directory remains after completion: %v", err)
	}
}

func TestBuildPassesConfiguredDownloadURLs(t *testing.T) {
	source, wheel := "https://mirror.example/qemu.tar.xz", "file:///cache/qmp.whl"
	called := false
	builder := Builder{SourceURL: source, QMPWheelURL: wheel, SourceSHA256: strings.Repeat("a", 64), QMPSHA256: strings.Repeat("b", 64), Run: func(_ context.Context, spec subprocess.Spec) error {
		called = true
		if !reflect.DeepEqual(spec.Arguments[1:], []string{"/prefix", source, wheel, strings.Repeat("a", 64), strings.Repeat("b", 64)}) {
			t.Fatalf("download arguments = %v", spec.Arguments)
		}
		return nil
	}}
	if err := builder.Build(t.Context(), "/prefix", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("build was not invoked")
	}
}

func TestConfiguredHashesChangeBuildIdentity(t *testing.T) {
	if (Builder{SourceURL: "https://mirror.example/source"}).BuildID() != BuildID() {
		t.Fatal("mirror changed build identity")
	}
	a := Builder{SourceSHA256: strings.Repeat("a", 64)}
	b := Builder{QMPSHA256: strings.Repeat("b", 64)}
	if a.BuildID() == BuildID() || b.BuildID() == BuildID() || a.BuildID() == b.BuildID() {
		t.Fatal("custom artifacts reused build identity")
	}
	a.SourceSHA256 = strings.ToUpper(a.SourceSHA256)
	if a.BuildID() != (Builder{SourceSHA256: strings.Repeat("a", 64)}).BuildID() {
		t.Fatal("digest case changed identity")
	}
}

func TestManifestVersionIsCheckedForBothEmulators(t *testing.T) {
	calls := 0
	b := Builder{Output: func(_ context.Context, spec subprocess.Spec) ([]byte, error) {
		calls++
		return []byte("QEMU emulator version 11.1.0\n"), nil
	}}
	if err := b.VerifyVersion(t.Context(), "/runtime", "11.1.0"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("version checks = %d", calls)
	}
	err := b.VerifyVersion(t.Context(), "/runtime", "10.2.4")
	want := "QEMU runtime version does not match its manifest\n  executable: /runtime/bin/qemu-system-x86_64\n  expected version: 10.2.4\n  received version output: QEMU emulator version 11.1.0"
	if err == nil || err.Error() != want {
		t.Fatalf("version mismatch: %v", err)
	}
}

func TestVerifyI2CFrontendRepairDiagnostic(t *testing.T) {
	for _, output := range []string{"stock QEMU", "vmctl-i2c-target options: library", "config library"} {
		t.Run(output, func(t *testing.T) {
			builder := Builder{Output: func(_ context.Context, spec subprocess.Spec) ([]byte, error) {
				switch spec.Arguments[len(spec.Arguments)-1] {
				case "vmctl-pci,help":
					return []byte("vmctl-pci options: library config bar0-size"), nil
				case "vmctl-usb-endpoint,help":
					return []byte("vmctl-usb-endpoint options: socket"), nil
				default:
					return []byte(output), nil
				}
			}}
			err := builder.Verify(t.Context(), "/runtime")
			want := "native I2C frontend is unavailable\n  executable: /runtime/bin/qemu-system-x86_64\n  hint: rerun 'sudo vm host setup --apply --native-devices'"
			if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != want {
				t.Fatalf("error = %v; want %s", err, want)
			}
		})
	}
}
