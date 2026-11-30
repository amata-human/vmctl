// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	builderclient "github.com/NVIDIA/vmctl/internal/clients/librarybuilder"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestBuildPlanAssignsSingleParentLayers(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeRecipe(t, library, "network/dhcp/build", "library/dhcp", "library/base")
	writeRecipe(t, library, "products/deep/build", "library/deep", "library/dhcp")
	writeRecipe(t, library, "network/nat/build", "library/nat", "library/base")

	plan, err := BuildPlan(library, 6)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, node := range plan.Nodes {
		got[node.Name] = node.Layer
	}
	want := map[string]int{"library/base": 0, "library/dhcp": 1, "library/deep": 2, "library/nat": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("layers = %#v, want %#v", got, want)
	}
	if len(plan.Layers) != 7 || !reflect.DeepEqual(plan.Layers[1].Nodes, []string{"library/dhcp", "library/nat"}) {
		t.Fatalf("plan layers = %#v", plan.Layers)
	}
}

func TestBuildPlanRequiresExplicitLatestParentReference(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	recipe := writeRecipeWithRawParent(t, library, "child/build", "library/child", "library/base")

	_, err := BuildPlan(library, 6)
	want := "library image recipe declares an invalid parent name\n" +
		"  recipe: " + recipe + "\n" +
		"  field: local.vm_from\n" +
		"  hint: use an explicit slash-separated library/<name>:latest tag with lowercase path segments"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestBuildPlanHashesOnlyEachImageDependencyClosure(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeRecipeWithInputs(t, library, "network/dhcp/build", "library/dhcp", "library/base", []string{"runtime"})
	writeRecipeWithInputs(t, library, "network/nat/build", "library/nat", "library/base", []string{"runtime"})
	writeRecipe(t, library, "products/deep/build", "library/deep", "library/dhcp")
	writeInput(t, library, "roots/base/provision.sh", "base")
	writeInput(t, library, "network/dhcp/install.sh", "dhcp")
	writeInput(t, library, "network/nat/install.sh", "nat")
	writeInput(t, library, "products/deep/install.sh", "deep")
	writeInput(t, library, "runtime/install-component.sh", "runtime")
	writeInput(t, library, "network/dhcp/tests/leases/test.sh", "test")
	writeInput(t, library, "network/dhcp/build/output/disk.qcow2", "generated")
	writeInput(t, library, "network/dhcp/build/packer-manifest.json", "generated manifest")

	before := plannedInputHashes(t, library)
	writeInput(t, library, "network/dhcp/install.sh", "changed dhcp")
	afterDHCP := plannedInputHashes(t, library)
	assertHashChanges(t, before, afterDHCP, []string{"library/dhcp", "library/deep"})

	writeInput(t, library, "network/dhcp/tests/leases/test.sh", "changed test")
	writeInput(t, library, "network/dhcp/build/output/disk.qcow2", "changed generated output")
	writeInput(t, library, "network/dhcp/build/packer-manifest.json", "changed generated manifest")
	afterExcluded := plannedInputHashes(t, library)
	assertHashChanges(t, afterDHCP, afterExcluded, nil)

	writeInput(t, library, "runtime/install-component.sh", "changed runtime")
	afterRuntime := plannedInputHashes(t, library)
	assertHashChanges(t, afterExcluded, afterRuntime, []string{"library/dhcp", "library/deep", "library/nat"})

	writeInput(t, library, "roots/base/provision.sh", "changed base")
	afterBase := plannedInputHashes(t, library)
	assertHashChanges(t, afterRuntime, afterBase, []string{"library/base", "library/deep", "library/dhcp", "library/nat"})

	writeInput(t, library, "notes.txt", "unrelated")
	afterUnrelated := plannedInputHashes(t, library)
	assertHashChanges(t, afterBase, afterUnrelated, nil)
}

func TestBuildPlanHashesDeclaredRepositoryInputs(t *testing.T) {
	repository := t.TempDir()
	library := filepath.Join(repository, "library")
	writeRecipeWithAllInputs(t, library, "agents/vmctl/build", "library/vmctl-dev", "library/base", nil, []string{"cmd/vm", "go.mod"})
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeRecipe(t, library, "network/nat/build", "library/nat", "library/base")
	writeInput(t, repository, "cmd/vm/main.go", "package main")
	writeInput(t, repository, "go.mod", "module example")

	before := plannedInputHashes(t, library)
	writeInput(t, repository, "cmd/vm/main.go", "package main\n// changed")
	after := plannedInputHashes(t, library)
	assertHashChanges(t, before, after, []string{"library/vmctl-dev"})

	plan, err := BuildPlan(library, 6)
	if err != nil {
		t.Fatal(err)
	}
	node, found := plan.Node("vmctl-dev")
	if !found || !reflect.DeepEqual(node.RepositoryInputPaths, []string{"cmd/vm", "go.mod"}) {
		t.Fatalf("repository input paths = %#v, found = %t", node.RepositoryInputPaths, found)
	}
	var foundSource bool
	for _, input := range node.Inputs {
		if input.Kind == "repository-file" && input.Path == "cmd/vm/main.go" {
			foundSource = true
		}
	}
	if !foundSource {
		t.Fatalf("repository source input missing from %#v", node.Inputs)
	}
}

func TestBuildPlanReportsFileAndParentInputHashes(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeRecipe(t, library, "child/build", "library/child", "library/base")
	input := writeInput(t, library, "child/install.sh", "install")
	if err := os.Chmod(input, 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := BuildPlan(library, 6)
	if err != nil {
		t.Fatal(err)
	}
	base, _ := plan.Node("library/base")
	child, _ := plan.Node("library/child")
	if len(child.InputHash) != 64 || len(base.InputHash) != 64 {
		t.Fatalf("input hashes = %q/%q", base.InputHash, child.InputHash)
	}
	wantParent := Input{Kind: "parent", Path: "library/base", Hash: base.InputHash}
	foundFile, foundParent := false, false
	for _, input := range child.Inputs {
		if input.Kind == "file" && input.Path == "child/install.sh" && input.Mode == "0755" && strings.HasPrefix(input.Hash, "sha256:") {
			foundFile = true
		}
		if reflect.DeepEqual(input, wantParent) {
			foundParent = true
		}
	}
	if !foundFile || !foundParent {
		t.Fatalf("child inputs = %#v", child.Inputs)
	}
}

func TestBuildPlanRejectsUnsafeDeclaredInputPath(t *testing.T) {
	library := t.TempDir()
	recipe := writeRecipeWithInputs(t, library, "base/build", "library/base", "", []string{"../outside"})
	_, err := BuildPlan(library, 6)
	want := "library image recipe declares an invalid input path\n" +
		"  recipe: " + recipe + "\n" +
		"  field: local.vm_input_paths\n" +
		"  hint: use normalized paths beneath the library directory"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestBuildPlanRejectsUnsafeDeclaredRepositoryInputPath(t *testing.T) {
	repository := t.TempDir()
	library := filepath.Join(repository, "library")
	recipe := writeRecipeWithAllInputs(t, library, "base/build", "library/base", "", nil, []string{"../outside"})

	_, err := BuildPlan(library, 6)
	want := "library image recipe declares an invalid repository input path\n" +
		"  recipe: " + recipe + "\n" +
		"  field: local.vm_repository_input_paths\n" +
		"  hint: use normalized paths beneath the repository root"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestLayerJSONOmitsEmptyNodes(t *testing.T) {
	encoded, err := json.Marshal(Layer{Layer: 6, Nodes: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(encoded), `{"layer":6}`; got != want {
		t.Fatalf("layer JSON = %s, want %s", got, want)
	}
}

func TestBuildPlanRejectsMissingParent(t *testing.T) {
	library := t.TempDir()
	recipe := writeRecipe(t, library, "network/dhcp/build", "library/dhcp", "library/base")
	_, err := BuildPlan(library, 6)
	want := "library image parent is not discoverable\n" +
		"  image: library/dhcp\n" +
		"  parent image: library/base\n" +
		"  hint: add the parent build directory or correct local.vm_from"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q (recipe %s)", err, want, recipe)
	}
}

func TestBuildPlanRejectsCycle(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "a/build", "library/a", "library/b")
	writeRecipe(t, library, "b/build", "library/b", "library/a")
	_, err := BuildPlan(library, 6)
	want := "library image parent graph contains a cycle\n" +
		"  cycle: library/a -> library/b -> library/a\n" +
		"  hint: give every image a finite single-parent ancestry"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestBuildPlanRejectsCollidingCISlugs(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "flat/build", "library/network--dhcp", "")
	writeRecipe(t, library, "nested/build", "library/network/dhcp", "")
	_, err := BuildPlan(library, 6)
	want := "library image names have the same CI slug\n" +
		"  slug: network--dhcp\n" +
		"  first image: library/network--dhcp\n" +
		"  second image: library/network/dhcp\n" +
		"  hint: rename one image so slash encoding remains unique"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestBuildPlanRejectsLayerAboveMaximum(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "zero/build", "library/zero", "")
	writeRecipe(t, library, "one/build", "library/one", "library/zero")
	writeRecipe(t, library, "two/build", "library/two", "library/one")
	_, err := BuildPlan(library, 1)
	want := "library image exceeds the supported CI layer\n" +
		"  image: library/two\n" +
		"  calculated layer: 2\n" +
		"  maximum layer: 1\n" +
		"  hint: raise the planner and fixed CI workflow limit together before adding this dependency depth"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestBuildPlanRejectsBuildWithoutRecipe(t *testing.T) {
	library := t.TempDir()
	build := filepath.Join(library, "network", "dhcp", "build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := BuildPlan(library, 6)
	want := "library build directory contains no image recipe\n" +
		"  build directory: " + build + "\n" +
		"  expected filename: Image.pkr.hcl\n" +
		"  hint: add exactly one Image.pkr.hcl beneath the build directory"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestRunMatrixEncodesLayerForCI(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeRecipe(t, library, "network/dhcp/build", "library/network/dhcp", "library/base")
	var output bytes.Buffer
	err := run(context.Background(), []string{"--library-dir", library, "matrix", "1"}, &output, rejectingRunner{})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"include":[{"image":"network/dhcp","slug":"network--dhcp","build_dir":"library/network/dhcp/build","parent_image":"base","parent_slug":"base"}]}` + "\n"
	if output.String() != want {
		t.Fatalf("matrix = %q, want %q", output.String(), want)
	}
}

func TestRunTreeIncludesBuildDirectoryHierarchy(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeRecipe(t, library, "network/dhcp/build", "library/network/dhcp", "library/base")
	writeRecipe(t, library, "platform/control-plane/build", "library/platform", "library/base")
	writeRecipe(t, library, "platform/deps/build", "library/platform-deps", "library/base")
	var output bytes.Buffer
	if err := run(t.Context(), []string{"--library-dir", library, "tree"}, &output, rejectingRunner{}); err != nil {
		t.Fatal(err)
	}
	want := "library\n" +
		"├── network\n" +
		"│   └── dhcp\n" +
		"├── platform\n" +
		"│   ├── control-plane (image: platform)\n" +
		"│   └── deps (image: platform-deps)\n" +
		"└── roots\n" +
		"    └── base\n"
	if output.String() != want {
		t.Fatalf("tree = %q, want %q", output.String(), want)
	}
}

func TestRunBuildInvokesVMFromPATHForExactNode(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	runner := &recordingRunner{}
	var output bytes.Buffer
	err := run(context.Background(), []string{"--library-dir", library, "build", "base"}, &output, runner)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"vm", "image", "build", "-t", "library/base:latest", filepath.Join(library, "roots/base/build")}
	if !reflect.DeepEqual(runner.commands[0], want) {
		t.Fatalf("command = %#v, want %#v", runner.commands[0], want)
	}
	if output.String() != "library/base:latest\n" {
		t.Fatalf("output = %q", output.String())
	}
}

func TestRunBuildRequiresUsableKVM(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	runner := &recordingRunner{kvmErr: &diagnostic.Error{
		Code:    diagnostic.CodeUnavailable,
		Summary: "library image build requires usable KVM",
		Fields:  []diagnostic.Field{{Label: "expected device", Value: "/dev/kvm"}},
		Hint:    "run the build on a host where /dev/kvm is present and readable and writable by the current user",
	}}
	var output bytes.Buffer
	err := run(context.Background(), []string{"--library-dir", library, "build", "base"}, &output, runner)
	want := "library image build requires usable KVM\n" +
		"  expected device: /dev/kvm\n" +
		"  hint: run the build on a host where /dev/kvm is present and readable and writable by the current user"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if len(runner.commands) != 0 {
		t.Fatalf("commands = %#v, want no build commands", runner.commands)
	}
}

func TestRequireUsableKVMRejectsRegularFile(t *testing.T) {
	device := filepath.Join(t.TempDir(), "kvm")
	if err := os.WriteFile(device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := requireUsableKVM(device)
	want := "library image build requires usable KVM\n" +
		"  expected device: " + device + "\n" +
		"  hint: run the build on a host where /dev/kvm is present and readable and writable by the current user"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestRunPrintsImageInputsAndCompositeHash(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "roots/base/build", "library/base", "")
	writeInput(t, library, "roots/base/provision.sh", "base")
	var output bytes.Buffer
	if err := run(t.Context(), []string{"--library-dir", library, "inputs", "base"}, &output, rejectingRunner{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"file\tsha256:", "\troots/base/provision.sh\n", "image\t", "\t\tlibrary/base\n"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("inputs missing %q:\n%s", want, output.String())
		}
	}
}

func TestRunResolveOwnsRemoteBuildDecision(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "network/dhcp/build", "library/network/dhcp", "")
	resolver := &planningRunner{artifact: builderclient.Artifact{Found: true, Digest: "sha256:" + strings.Repeat("a", 64)}}
	var output bytes.Buffer
	err := run(t.Context(), []string{
		"--library-dir", library, "resolve", "--repository", "nvcr.io/example/team", "network/dhcp",
	}, &output, resolver)
	if err != nil {
		t.Fatal(err)
	}
	nodePlan, err := BuildPlan(library, 6)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := nodePlan.Node("library/network/dhcp")
	wants := []string{
		"image=library/network/dhcp\n",
		"input_hash=" + node.InputHash + "\n",
		"remote_reference=nvcr.io/example/team/library-network--dhcp:inputs-" + node.InputHash + "\n",
		"digest=" + resolver.artifact.Digest + "\n",
		"build=false\n",
		"publish_tag=inputs-" + node.InputHash + "\n",
		"reason=remote artifact matches the image input hash\n",
	}
	for _, want := range wants {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("resolution missing %q:\n%s", want, output.String())
		}
	}
	if !reflect.DeepEqual(resolver.references, []string{"nvcr.io/example/team/library-network--dhcp:inputs-" + node.InputHash}) {
		t.Fatalf("references = %#v", resolver.references)
	}
}

func TestRunResolveBuildsMissingAndForcedArtifacts(t *testing.T) {
	library := t.TempDir()
	writeRecipe(t, library, "base/build", "library/base", "")
	plan, err := BuildPlan(library, 6)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := plan.Node("base")
	for _, test := range []struct {
		name     string
		artifact builderclient.Artifact
		args     []string
		wants    []string
	}{
		{
			name: "missing", args: []string{"--repository", "nvcr.io/example/team", "base"},
			wants: []string{"build=true\n", "digest=\n", "publish_tag=inputs-" + node.InputHash + "\n", "reason=no remote artifact matches the image input hash\n"},
		},
		{
			name: "forced", artifact: builderclient.Artifact{Found: true, Digest: "sha256:" + strings.Repeat("b", 64)},
			args:  []string{"--repository", "nvcr.io/example/team", "--force=true", "--run-id", "42", "--run-attempt", "3", "base"},
			wants: []string{"build=true\n", "publish_tag=full-42-3-" + node.InputHash + "\n", "reason=a matching remote artifact exists, but a rebuild was forced\n"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			resolver := &planningRunner{artifact: test.artifact}
			arguments := append([]string{"--library-dir", library, "resolve"}, test.args...)
			if err := run(t.Context(), arguments, &output, resolver); err != nil {
				t.Fatal(err)
			}
			for _, want := range test.wants {
				if !strings.Contains(output.String(), want) {
					t.Fatalf("resolution missing %q:\n%s", want, output.String())
				}
			}
		})
	}
}

type rejectingRunner struct{}

func (rejectingRunner) Run(context.Context, string, string, ...string) error {
	return errors.New("unexpected command")
}

type recordingRunner struct {
	commands [][]string
	kvmErr   error
}

type planningRunner struct {
	artifact   builderclient.Artifact
	err        error
	references []string
}

func (r *planningRunner) Run(context.Context, string, string, ...string) error {
	return errors.New("unexpected command")
}

func (r *planningRunner) ResolveArtifact(_ context.Context, reference string) (builderclient.Artifact, error) {
	r.references = append(r.references, reference)
	return r.artifact, r.err
}

func (r *recordingRunner) Run(_ context.Context, _ string, executable string, arguments ...string) error {
	r.commands = append(r.commands, append([]string{executable}, arguments...))
	return nil
}

func (r *recordingRunner) RequireLibraryKVM() error {
	return r.kvmErr
}

func writeRecipe(t *testing.T, library, relative, name, parent string) string {
	t.Helper()
	return writeRecipeWithInputs(t, library, relative, name, parent, nil)
}

func writeRecipeWithInputs(t *testing.T, library, relative, name, parent string, inputs []string) string {
	if parent != "" {
		parent += libraryLatestTag
	}
	return writeRecipeWithRawParentAndInputs(t, library, relative, name, parent, inputs)
}

func writeRecipeWithRawParent(t *testing.T, library, relative, name, parent string) string {
	return writeRecipeWithRawParentAndInputs(t, library, relative, name, parent, nil)
}

func writeRecipeWithRawParentAndInputs(t *testing.T, library, relative, name, parent string, inputs []string) string {
	return writeRecipeWithRawParentAndAllInputs(t, library, relative, name, parent, inputs, nil)
}

func writeRecipeWithAllInputs(t *testing.T, library, relative, name, parent string, inputs, repositoryInputs []string) string {
	if parent != "" {
		parent += libraryLatestTag
	}
	return writeRecipeWithRawParentAndAllInputs(t, library, relative, name, parent, inputs, repositoryInputs)
}

func writeRecipeWithRawParentAndAllInputs(t *testing.T, library, relative, name, parent string, inputs, repositoryInputs []string) string {
	t.Helper()
	directory := filepath.Join(library, filepath.FromSlash(relative))
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{"locals {", `  vm_name = "` + name + `"`}
	if parent != "" {
		lines = append(lines, `  vm_from = "`+parent+`"`)
	}
	if len(inputs) != 0 {
		quoted := make([]string, 0, len(inputs))
		for _, input := range inputs {
			quoted = append(quoted, `"`+input+`"`)
		}
		lines = append(lines, "  vm_input_paths = ["+strings.Join(quoted, ", ")+"]")
	}
	if len(repositoryInputs) != 0 {
		quoted := make([]string, 0, len(repositoryInputs))
		for _, input := range repositoryInputs {
			quoted = append(quoted, `"`+input+`"`)
		}
		lines = append(lines, "  vm_repository_input_paths = ["+strings.Join(quoted, ", ")+"]")
	}
	lines = append(lines, "}", "")
	path := filepath.Join(directory, recipeName)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeInput(t *testing.T, library, relative, content string) string {
	t.Helper()
	path := filepath.Join(library, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func plannedInputHashes(t *testing.T, library string) map[string]string {
	t.Helper()
	plan, err := BuildPlan(library, 6)
	if err != nil {
		t.Fatal(err)
	}
	result := make(map[string]string, len(plan.Nodes))
	for _, node := range plan.Nodes {
		result[node.Name] = node.InputHash
	}
	return result
}

func assertHashChanges(t *testing.T, before, after map[string]string, changed []string) {
	t.Helper()
	want := make(map[string]bool, len(changed))
	for _, name := range changed {
		want[name] = true
	}
	for name, previous := range before {
		if got := after[name]; (got != previous) != want[name] {
			t.Errorf("hash change for %s = %t, want %t (%s -> %s)", name, got != previous, want[name], previous, got)
		}
	}
}
