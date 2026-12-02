// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicepackage

import (
	"bytes"
	"context"
	"debug/elf"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/clients/qemu/native"
	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/deviceartifact/devicetest"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func buildFixture(t *testing.T, compiler Compiler) *Service {
	t.Helper()
	store, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return &Service{Store: store, Platform: HostPlatform(), Compiler: compiler}
}

func TestBuildInstallsPackageWithoutRegistryAndTracksContent(t *testing.T) {
	compiler := devicetest.NewCompiler()
	s := buildFixture(t, compiler)
	ref, err := ociregistry.ParseReference("localhost/simple:dev", true)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Build(t.Context(), BuildRequest{Source: devicetest.Module(t), Reference: ref})
	if err != nil {
		t.Fatal(err)
	}
	m := first.Metadata
	if !deviceartifact.ValidDigest(first.Digest) || first.Reference != ref.Name() || m.Version != DevelopmentVersion || m.Libc.MinimumVersion != deviceartifact.BaselineGlibc ||
		!slices.Equal(m.Runtime.QEMU, []string{native.QEMUVersion}) || !reflect.DeepEqual(m.Device, compiler.Descriptor) || m.Platform != HostPlatform() {
		t.Fatalf("entry=%+v", first)
	}
	if data, err := os.ReadFile(first.LibraryPath); err != nil || deviceartifact.Digest(data) != m.Library.Digest {
		t.Fatalf("library %s: %v", first.LibraryPath, err)
	}
	resolved, err := s.Resolve(t.Context(), ref.Name())
	if err != nil || resolved.Digest != first.Digest {
		t.Fatalf("resolved=%+v err=%v", resolved, err)
	}
	again, err := s.Build(t.Context(), BuildRequest{Source: devicetest.Module(t)})
	if err != nil || again.Digest != first.Digest || again.Reference != "" {
		t.Fatalf("identical rebuild=%+v err=%v, want digest %s", again, err, first.Digest)
	}
	compiler.Revision = 1
	changed, err := s.Build(t.Context(), BuildRequest{Source: devicetest.Module(t), Reference: ref, Version: "1.2.3"})
	if err != nil || changed.Digest == first.Digest || changed.Metadata.Version != "1.2.3" {
		t.Fatalf("changed rebuild=%+v err=%v", changed, err)
	}
	if resolved, err := s.Resolve(t.Context(), ref.Name()); err != nil || resolved.Digest != changed.Digest {
		t.Fatalf("tag did not move: %+v %v", resolved, err)
	}
	if previous, err := s.Resolve(t.Context(), first.Digest); err != nil || previous.Digest != first.Digest {
		t.Fatalf("previous build must remain addressable by digest: %+v %v", previous, err)
	}
}

func TestBuildReusesPackageForUnchangedInputs(t *testing.T) {
	compiler := devicetest.NewCompiler()
	s := buildFixture(t, compiler)
	source := devicetest.Module(t)
	first, err := s.Build(t.Context(), BuildRequest{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := ociregistry.ParseReference("localhost/simple:dev", true)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := s.Build(t.Context(), BuildRequest{Source: source, Reference: ref})
	if err != nil || cached.Digest != first.Digest || cached.Reference != ref.Name() || compiler.Builds != 1 {
		t.Fatalf("cached=%+v err=%v builds=%d", cached, err, compiler.Builds)
	}
	if resolved, err := s.Resolve(t.Context(), ref.Name()); err != nil || resolved.Digest != first.Digest {
		t.Fatalf("cache hit did not tag the package: %+v %v", resolved, err)
	}
	if _, err := s.Build(t.Context(), BuildRequest{Source: source, Version: "1.0.0"}); err != nil || compiler.Builds != 2 {
		t.Fatalf("a changed version must rebuild: builds=%d err=%v", compiler.Builds, err)
	}
	compiler.Revision = 1
	changed, err := s.Build(t.Context(), BuildRequest{Source: source})
	if err != nil || changed.Digest == first.Digest || compiler.Builds != 3 {
		t.Fatalf("changed=%+v err=%v builds=%d", changed, err, compiler.Builds)
	}
	compiler.Revision = 0
	if again, err := s.Build(t.Context(), BuildRequest{Source: source}); err != nil || again.Digest != first.Digest || compiler.Builds != 3 {
		t.Fatalf("restored inputs must reuse the earlier package: %+v err=%v builds=%d", again, err, compiler.Builds)
	}
	if err := os.RemoveAll(filepath.Dir(first.LibraryPath)); err != nil {
		t.Fatal(err)
	}
	if rebuilt, err := s.Build(t.Context(), BuildRequest{Source: source}); err != nil || rebuilt.Digest != first.Digest || compiler.Builds != 4 {
		t.Fatalf("a missing cached package must be rebuilt: %+v err=%v builds=%d", rebuilt, err, compiler.Builds)
	}
}

// Builds compile a private copy of the module, so an edit made while
// compiling is not attributed to the package being built.
func TestBuildDoesNotCacheEditsMadeDuringCompile(t *testing.T) {
	compiler := devicetest.NewCompiler()
	s := buildFixture(t, compiler)
	source := devicetest.Module(t)
	model := filepath.Join(source, "model.go")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(model, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("package main // before\n")
	compiler.DuringBuild = func() { write("package main // during\n") }
	if _, err := s.Build(t.Context(), BuildRequest{Source: source}); err != nil {
		t.Fatal(err)
	}
	compiler.DuringBuild = nil
	if _, err := s.Build(t.Context(), BuildRequest{Source: source}); err != nil || compiler.Builds != 2 {
		t.Fatalf("an edit made while compiling was treated as built: builds=%d err=%v", compiler.Builds, err)
	}
	write("package main // before\n")
	if _, err := s.Build(t.Context(), BuildRequest{Source: source}); err != nil || compiler.Builds != 2 {
		t.Fatalf("the source actually compiled first was not cached: builds=%d err=%v", compiler.Builds, err)
	}
}

// The whole device module is the build directory for change detection, like
// an image build directory; the embedded SDK is an additional input.
func TestInputHashCoversTheDeviceModule(t *testing.T) {
	s := buildFixture(t, devicetest.NewCompiler())
	root := devicetest.Module(t)
	source := filepath.Join(root, "cmd", "device")
	for name, data := range map[string]string{"cmd/device/main.go": "package main\n", "model/model.go": "package model\n", ".git/HEAD": "ref: main\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	found, err := moduleRoot(source)
	if err != nil || found != root {
		t.Fatalf("module root=%q err=%v want %q", found, err, root)
	}
	sdk := "sha256:" + strings.Repeat("a", 64)
	hash := func(sdk string) string {
		t.Helper()
		key, err := s.inputHash(t.Context(), source, root, DevelopmentVersion, sdk)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	original := hash(sdk)
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: other\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if hash(sdk) != original {
		t.Fatal("VCS metadata changed the hash")
	}
	if hash("sha256:"+strings.Repeat("b", 64)) == original {
		t.Fatal("a different SDK did not change the hash")
	}
	for _, name := range []string{"model/model.go", "README.md", "go.mod"} {
		before := hash(sdk)
		if err := os.WriteFile(filepath.Join(root, name), []byte("// changed "+name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if hash(sdk) == before {
			t.Errorf("changing %s outside the main package did not change the hash", name)
		}
	}
}

func TestBuildKeysEachMainPackageInAModule(t *testing.T) {
	sources := devicetest.Sources{}
	s := buildFixture(t, sources)
	root := devicetest.Module(t)
	left, right := filepath.Join(root, "left"), filepath.Join(root, "right")
	for _, dir := range []string{left, right} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		sources.Register(t, dir, devicetest.NewCompiler())
	}
	sources[right].Descriptor.Name = "other"
	first, err := s.Build(t.Context(), BuildRequest{Source: left})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Build(t.Context(), BuildRequest{Source: right})
	if err != nil || second.Digest == first.Digest || second.Metadata.Name != "other" || sources[right].Builds != 1 {
		t.Fatalf("second main package reused the first: %+v err=%v", second.Metadata.Device, err)
	}
}

func TestModuleRootRejectsMissingAndVmctlModules(t *testing.T) {
	loose := t.TempDir()
	if _, err := moduleRoot(loose); err == nil || !strings.Contains(err.Error(), "device build source is not in a Go module") {
		t.Fatalf("module-less source: %v", err)
	}
	inside := filepath.Join(t.TempDir(), "device")
	if err := os.MkdirAll(inside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(inside), "go.mod"), []byte("module github.com/NVIDIA/vmctl\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := moduleRoot(inside); err == nil || !strings.Contains(err.Error(), "device must be its own Go module") {
		t.Fatalf("vmctl module source: %v", err)
	}
}

func TestBuildRejectsGeneratedInterfaceBeforeCompiling(t *testing.T) {
	compiler := devicetest.NewCompiler("../bad")
	s := buildFixture(t, compiler)
	source := devicetest.Module(t)
	_, err := s.Build(t.Context(), BuildRequest{Source: source})
	want := "native device declares an invalid interface\n  source directory: " + source + "\n  hint: fix the device's setup declarations"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v\nwant %s", err, want)
	}
	if compiler.Builds != 0 {
		t.Fatalf("compiled %d times after an invalid interface", compiler.Builds)
	}
	if entries, err := s.List(t.Context()); err != nil || len(entries) != 0 {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
}

func TestBuildRejectsMissingSource(t *testing.T) {
	s := buildFixture(t, devicetest.NewCompiler())
	source := filepath.Join(t.TempDir(), "missing")
	_, err := s.Build(t.Context(), BuildRequest{Source: source})
	want := "device build source is not a directory\n  expected path: " + source + "\n  hint: select the device's Go main package directory"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v\nwant %s", err, want)
	}
}

// A real toolchain build must be reproducible: stacks rely on an unchanged
// source producing the same digest so that its guests are not restarted.
func TestBuildRealDeviceIsReproducibleAndDescribedBySetup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("native devices require Linux")
	}
	source, err := filepath.Abs(filepath.Join("testdata", "device"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := &countingCompiler{}
	s := buildFixture(t, compiler)
	first, err := s.Build(t.Context(), BuildRequest{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Build(t.Context(), BuildRequest{Source: source})
	if err != nil || second.Digest != first.Digest || compiler.builds != 1 {
		t.Fatalf("unchanged source was not reused: %+v err=%v builds=%d", second, err, compiler.builds)
	}
	// Bypass the input cache to check that the compiled output is reproducible.
	uncached := buildFixture(t, compiler)
	third, err := uncached.Build(t.Context(), BuildRequest{Source: source})
	if err != nil || compiler.builds != 2 {
		t.Fatalf("fresh cache did not compile: err=%v builds=%d", err, compiler.builds)
	}
	if first.Digest != third.Digest {
		t.Fatalf("rebuild changed digest: %s != %s", first.Digest, third.Digest)
	}
	d := first.Metadata.Device
	left, right := d.Ports["left"], d.Ports["right"]
	if d.Name != "fixture" || len(d.Ports) != 2 || left.PCI != (device.PCIIdentity{VendorID: 0x1234, DeviceID: 0x11f0, ClassID: 0x0880}) || left.NoINTx || !right.NoINTx || !slices.Equal(left.BARs, []uint64{4096}) {
		t.Fatalf("descriptor=%+v", d)
	}
	library, err := os.ReadFile(first.LibraryPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := newestGlibcImport(t, library); first.Metadata.Libc.MinimumVersion != want {
		t.Fatalf("minimum glibc=%q want %q", first.Metadata.Libc.MinimumVersion, want)
	}
}

// newestGlibcImport independently reads the versioned glibc symbol imports.
func newestGlibcImport(t *testing.T, library []byte) string {
	t.Helper()
	f, err := elf.NewFile(bytes.NewReader(library))
	if err != nil {
		t.Fatal(err)
	}
	symbols, err := f.ImportedSymbols()
	if err != nil {
		t.Fatal(err)
	}
	newest := []int{2, 17}
	for _, symbol := range symbols {
		version, ok := strings.CutPrefix(symbol.Version, "GLIBC_")
		if !ok {
			continue
		}
		var parts []int
		for _, part := range strings.Split(version, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				t.Fatalf("symbol %s version %q: %v", symbol.Name, symbol.Version, err)
			}
			parts = append(parts, n)
		}
		if slices.Compare(parts, newest) > 0 {
			newest = parts
		}
	}
	text := make([]string, len(newest))
	for i, n := range newest {
		text[i] = strconv.Itoa(n)
	}
	return strings.Join(text, ".")
}

// countingCompiler uses the real toolchain and counts compilations.
type countingCompiler struct {
	godevice.Compiler
	builds int
}

func (c *countingCompiler) Build(ctx context.Context, module godevice.Module, output string) error {
	c.builds++
	return c.Compiler.Build(ctx, module, output)
}

func TestBuildRejectsUSBDescriptorWithoutEndpointABI(t *testing.T) {
	compiler := devicetest.NewCompiler("usb")
	compiler.Descriptor.Ports["usb"] = device.PCIInterface{USBEndpoint: true}
	service := buildFixture(t, compiler)
	_, err := service.Build(t.Context(), BuildRequest{Source: devicetest.Module(t)})
	if err == nil || !strings.Contains(err.Error(), "lacks USB endpoint ABI 1") {
		t.Fatalf("unexpected build result: %v", err)
	}
}
