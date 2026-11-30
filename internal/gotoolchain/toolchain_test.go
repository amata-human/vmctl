// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package gotoolchain

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl"
)

type entry struct {
	name     string
	typeflag byte
	mode     int64
	body     string
	link     string
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var out bytes.Buffer
	compressed := gzip.NewWriter(&out)
	writer := tar.NewWriter(compressed)
	for _, e := range entries {
		if err := writer.WriteHeader(&tar.Header{Name: e.name, Typeflag: e.typeflag, Mode: e.mode, Size: int64(len(e.body)), Linkname: e.link}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(writer.Close(), compressed.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func toolchainArchive(t *testing.T) []byte {
	return archive(t,
		entry{name: "go/", typeflag: tar.TypeDir, mode: 0755},
		entry{name: "go/bin/", typeflag: tar.TypeDir, mode: 0755},
		entry{name: "go/bin/go", typeflag: tar.TypeReg, mode: 0755, body: "#!/bin/sh\n"},
		entry{name: "go/VERSION", typeflag: tar.TypeReg, mode: 0644, body: "go" + Version + "\n"},
	)
}

type fakeDownloader struct {
	data  []byte
	err   error
	calls int
}

func (d *fakeDownloader) Download(_ context.Context, name, sha256Hex string, size int64, w io.Writer) error {
	d.calls++
	if name != archives["amd64"].Name || sha256Hex != archives["amd64"].SHA256 || size != archives["amd64"].Size {
		return errors.New("unexpected archive request")
	}
	if d.err != nil {
		return d.err
	}
	_, err := w.Write(d.data)
	return err
}

func executableVerifier(t *testing.T) func(context.Context, string) error {
	return func(_ context.Context, executable string) error {
		info, err := os.Stat(executable)
		if err != nil || info.Mode().Perm()&0111 == 0 {
			t.Errorf("unverifiable toolchain %s: %v", executable, err)
		}
		return err
	}
}

func TestInstallActivatesAndReusesVerifiedToolchain(t *testing.T) {
	root := t.TempDir()
	downloader := &fakeDownloader{data: toolchainArchive(t)}
	installer := Installer{Root: root, Architecture: "amd64", Downloader: downloader, Verify: executableVerifier(t)}
	if found, err := resolve(root); err != nil || found != "" {
		t.Fatalf("empty root resolved %q, %v", found, err)
	}
	for range 2 {
		if err := installer.Install(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if downloader.calls != 1 {
		t.Fatalf("downloads = %d, want an installed version reused", downloader.calls)
	}
	found, err := resolve(root)
	if err != nil || found != filepath.Join(root, "current", "go", "bin", "go") {
		t.Fatalf("resolved %q, %v", found, err)
	}
	if info, err := os.Stat(filepath.Join(root, Version, "go", "VERSION")); err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("unpacked file mode: %v %v", info, err)
	}
}

func TestFailedDownloadActivatesNothing(t *testing.T) {
	root := t.TempDir()
	cause := errors.New("checksum mismatch")
	installer := Installer{Root: root, Architecture: "amd64", Downloader: &fakeDownloader{err: cause}, Verify: executableVerifier(t)}
	if err := installer.Install(t.Context()); !errors.Is(err, cause) {
		t.Fatalf("error = %v", err)
	}
	if found, err := resolve(root); err != nil || found != "" {
		t.Fatalf("failed install activated %q, %v", found, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != ".install.lock" {
			t.Fatalf("failed install left %s", e.Name())
		}
	}
}

func TestExtractRejectsLinksEscapesAndForeignEntries(t *testing.T) {
	for name, bad := range map[string]entry{
		"symbolic link": {name: "go/bin/gofmt", typeflag: tar.TypeSymlink, link: "/etc/passwd"},
		"hard link":     {name: "go/bin/gofmt", typeflag: tar.TypeLink, link: "go/bin/go"},
		"escape":        {name: "go/../../escape", typeflag: tar.TypeReg, mode: 0644, body: "x"},
		"foreign":       {name: "other/file", typeflag: tar.TypeReg, mode: 0644, body: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "archive.tar.gz")
			if err := os.WriteFile(path, archive(t, entry{name: "go/", typeflag: tar.TypeDir, mode: 0755}, bad), 0600); err != nil {
				t.Fatal(err)
			}
			if err := extract(path, filepath.Join(t.TempDir(), "tree")); err == nil {
				t.Fatal("unsafe archive entry was extracted")
			}
		})
	}
}

// The managed toolchain must be able to compile the embedded SDK.
func TestVersionSatisfiesDeviceSDK(t *testing.T) {
	sdk, err := vmctl.EmbeddedDeviceSDK()
	if err != nil {
		t.Fatal(err)
	}
	required := ""
	for _, line := range strings.Split(string(sdk.Files["go.mod"]), "\n") {
		if value, ok := strings.CutPrefix(line, "go "); ok {
			required = value
		}
	}
	if !atLeast(t, Version, required) {
		t.Fatalf("managed Go %s is older than the device SDK's go %s", Version, required)
	}
	for architecture, a := range archives {
		if !strings.Contains(a.Name, "go"+Version+".linux-"+architecture+".tar.gz") || len(a.SHA256) != 64 || a.Size <= 0 {
			t.Errorf("archive for %s is not pinned to Go %s: %+v", architecture, Version, a)
		}
	}
}

func atLeast(t *testing.T, version, minimum string) bool {
	t.Helper()
	parse := func(v string) []int {
		var parts []int
		for _, field := range strings.Split(v, ".") {
			n, err := strconv.Atoi(field)
			if err != nil {
				t.Fatalf("version %q: %v", v, err)
			}
			parts = append(parts, n)
		}
		return parts
	}
	a, b := parse(version), parse(minimum)
	for i := range max(len(a), len(b)) {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}
