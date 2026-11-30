// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package librarycatalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const validFixtureCatalog = `version: "0.2"
images:
  base:
    source: roots/base/build
    test: roots/base/boots
  network/child:
    source: network/child/build
    parent: base
    test: network/child/services
tests:
  roots/base/boots:
    source: roots/base/tests/boots
    images: [base]
  network/child/services:
    source: network/child/tests/services
    images: [base, network/child]
`

func TestLoadValidatesNestedCatalog(t *testing.T) {
	repository := catalogFixture(t, validFixtureCatalog)
	catalog, err := Load(repository)
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(catalog.ImageNames(), ","); names != "base,network/child" {
		t.Fatalf("image names = %q", names)
	}
	if count, err := catalog.LayerCount("network/child"); err != nil || count != 2 {
		t.Fatalf("layer count = %d, %v", count, err)
	}
	if slug, err := Slug("network/child"); err != nil || slug != "network--child" {
		t.Fatalf("slug = %q, %v", slug, err)
	}
	if source, err := catalog.TestSource("network/child/services"); err != nil || source != filepath.Join(repository, "library", "network/child/tests/services") {
		t.Fatalf("test source = %q, %v", source, err)
	}
}

func TestLoadRejectsDuplicateYAMLKey(t *testing.T) {
	repository := catalogFixture(t, strings.Replace(validFixtureCatalog, "version: \"0.2\"", "version: \"0.2\"\nversion: \"0.2\"", 1))
	_, err := Load(repository)
	want := "library catalog is invalid\n" +
		"  source: " + filepath.Join(repository, CatalogPath) + "\n" +
		"  problem: line 2: duplicate YAML key \"version\"\n" +
		"  hint: correct the catalog YAML before building or testing library images"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("error code = %v", err)
	}
}

func TestLoadRejectsParentCycle(t *testing.T) {
	document := strings.Replace(validFixtureCatalog, "source: roots/base/build\n    test:", "source: roots/base/build\n    parent: network/child\n    test:", 1)
	repository := catalogFixture(t, document)
	_, err := Load(repository)
	want := "library image parent graph contains a cycle\n" +
		"  cycle: base -> network/child -> base\n" +
		"  hint: give every image a finite single-parent ancestry"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestLoadRejectsImageSourceOutsideBuildDirectory(t *testing.T) {
	document := strings.Replace(validFixtureCatalog, "source: network/child/build", "source: network/child", 1)
	repository := catalogFixture(t, document)
	_, err := Load(repository)
	want := "library image source is not a build directory\n" +
		"  image: network/child\n" +
		"  source directory: " + filepath.Join(repository, "library/network/child") + "\n" +
		"  hint: place the recipe beneath a literal build directory"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestLoadRejectsSymbolicLinkBuildEntrypoint(t *testing.T) {
	repository := catalogFixture(t, validFixtureCatalog)
	entrypoint := filepath.Join(repository, "library", "network", "child", "build", "Image.pkr.hcl")
	if err := os.Remove(entrypoint); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../../../roots/base/build/Image.pkr.hcl", entrypoint); err != nil {
		t.Fatal(err)
	}
	_, err := Load(repository)
	want := "library image build entrypoint is not a regular file\n" +
		"  image: network/child\n" +
		"  expected path: " + entrypoint + "\n" +
		"  hint: replace the entrypoint with a regular Image.pkr.hcl file"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func catalogFixture(t *testing.T, document string) string {
	t.Helper()
	repository := t.TempDir()
	files := map[string]string{
		"library/catalog.yaml":                         document,
		"library/roots/base/build/Image.pkr.hcl":       "# fixture\n",
		"library/roots/base/tests/boots/vm.yaml":       "version: fixture\n",
		"library/roots/base/tests/boots/test.sh":       "#!/bin/sh\n",
		"library/network/child/build/Image.pkr.hcl":    "# fixture\n",
		"library/network/child/tests/services/vm.yaml": "version: fixture\n",
		"library/network/child/tests/services/test.sh": "#!/bin/sh\n",
	}
	for relative, content := range files {
		path := filepath.Join(repository, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repository
}
