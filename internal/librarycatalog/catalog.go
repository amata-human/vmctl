// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package librarycatalog owns discovery and validation for the repository's
// reusable image library. It is orchestration data, not part of the vm stack
// schema or image artifact format.
package librarycatalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"gopkg.in/yaml.v3"
)

const (
	CatalogVersion = "0.2"
	CatalogPath    = "library/catalog.yaml"
)

var (
	nameSegment       = regexp.MustCompile(`^[a-z0-9]+(?:[.-][a-z0-9]+)*$`)
	errNotRegularFile = errors.New("expected a regular file")
)

type Catalog struct {
	Version string           `yaml:"version"`
	Images  map[string]Image `yaml:"images"`
	Tests   map[string]Test  `yaml:"tests"`

	repository string
}

type Image struct {
	Source string `yaml:"source"`
	Parent string `yaml:"parent,omitempty"`
	Test   string `yaml:"test"`
}

type Test struct {
	Source   string   `yaml:"source"`
	Images   []string `yaml:"images"`
	AfterAll bool     `yaml:"after_all,omitempty"`
}

func Load(repository string) (*Catalog, error) {
	absolute, err := filepath.Abs(repository)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library repository path is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: repository}}, Cause: err}
	}
	path := filepath.Join(absolute, CatalogPath)
	data, err := os.ReadFile(path) // #nosec G304 -- reading the fixed catalog beneath the caller-selected repository is this loader's purpose
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library catalog could not be read", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: "restore library/catalog.yaml or select the correct repository directory", Cause: err}
	}
	if err := validateYAMLStructure(data); err != nil {
		return nil, catalogDecodeError(path, err, "correct the catalog YAML before building or testing library images")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var catalog Catalog
	if err := decoder.Decode(&catalog); err != nil {
		return nil, catalogDecodeError(path, err, "correct the catalog YAML before building or testing library images")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("catalog contains more than one YAML document")
		}
		return nil, catalogDecodeError(path, err, "keep exactly one YAML document in the catalog")
	}
	catalog.repository = absolute
	if err := catalog.validate(); err != nil {
		return nil, err
	}
	return &catalog, nil
}

func catalogDecodeError(path string, cause error, hint string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library catalog is invalid", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "problem", Value: cause.Error()}}, Hint: hint, Cause: cause}
}

func validateYAMLStructure(data []byte) error {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	return walkYAML(&document)
}

func walkYAML(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return fmt.Errorf("line %d: YAML aliases and anchors are not supported", node.Line)
	}
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]struct{}, len(node.Content)/2)
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index]
			if key.Value == "<<" {
				return fmt.Errorf("line %d: YAML merge keys are not supported", key.Line)
			}
			if _, exists := seen[key.Value]; exists {
				return fmt.Errorf("line %d: duplicate YAML key %q", key.Line, key.Value)
			}
			seen[key.Value] = struct{}{}
		}
	}
	for _, child := range node.Content {
		if err := walkYAML(child); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalog) validate() error {
	if c.Version != CatalogVersion {
		return catalogProblem("library catalog version is unsupported", "received version", c.Version, "use version \""+CatalogVersion+"\"")
	}
	if len(c.Images) == 0 {
		return catalogProblem("library catalog has no images", "source", filepath.Join(c.repository, CatalogPath), "declare at least one image")
	}
	if len(c.Tests) == 0 {
		return catalogProblem("library catalog has no tests", "source", filepath.Join(c.repository, CatalogPath), "declare the tests owned by catalog images")
	}
	sources := make(map[string]string)
	for _, name := range sortedKeys(c.Images) {
		if err := validateName("image", name); err != nil {
			return err
		}
		image := c.Images[name]
		if err := c.validateImage(name, image, sources); err != nil {
			return err
		}
	}
	if err := c.validateParentGraph(); err != nil {
		return err
	}
	testOwners := make(map[string]string)
	for _, name := range sortedKeys(c.Images) {
		test := c.Images[name].Test
		if test == "" {
			return catalogProblem("library image has no owned test", "image", name, "declare one focused test for every published image")
		}
		if _, exists := c.Tests[test]; !exists {
			return catalogProblem("library image references an unknown test", "image", name, "declare the test in catalog.tests")
		}
		if owner, exists := testOwners[test]; exists {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "library test has more than one image owner", Fields: []diagnostic.Field{{Label: "test", Value: test}, {Label: "first image", Value: owner}, {Label: "second image", Value: name}}, Hint: "assign each focused test to exactly one image"}
		}
		testOwners[test] = name
	}
	for _, key := range sortedKeys(c.Tests) {
		if err := validateName("test", key); err != nil {
			return err
		}
		if err := c.validateTest(key, c.Tests[key]); err != nil {
			return err
		}
		_, owned := testOwners[key]
		if !owned && !c.Tests[key].AfterAll {
			return catalogProblem("library test has no execution owner", "test", key, "assign it to one image or set after_all: true")
		}
		if owned && c.Tests[key].AfterAll {
			return catalogProblem("library test has conflicting execution owners", "test", key, "remove after_all or remove the image test reference")
		}
	}
	return nil
}

func (c *Catalog) validateImage(name string, image Image, sources map[string]string) error {
	if image.Source == "" {
		return catalogProblem("library image build directory is missing", "image", name, "set source to the image's build directory")
	}
	if image.Parent != "" {
		if err := validateName("parent image", image.Parent); err != nil {
			return err
		}
		if _, exists := c.Images[image.Parent]; !exists {
			return catalogProblem("library image parent is unknown", "parent image", image.Parent, "declare the parent image in the same catalog")
		}
	}
	directory, err := c.safeDirectory("image", name, image.Source)
	if err != nil {
		return err
	}
	if owner, exists := sources[directory]; exists {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "library build directory has more than one image owner", Fields: []diagnostic.Field{{Label: "build directory", Value: directory}, {Label: "first image", Value: owner}, {Label: "second image", Value: name}}, Hint: "assign each build recipe to one logical image"}
	}
	sources[directory] = name
	if filepath.Base(directory) != "build" {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library image source is not a build directory", Fields: []diagnostic.Field{{Label: "image", Value: name}, {Label: "source directory", Value: directory}}, Hint: "place the recipe beneath a literal build directory"}
	}
	if err := validateRegularFile(filepath.Join(directory, "Image.pkr.hcl")); err != nil {
		if errors.Is(err, errNotRegularFile) {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library image build entrypoint is not a regular file", Fields: []diagnostic.Field{{Label: "image", Value: name}, {Label: "expected path", Value: filepath.Join(directory, "Image.pkr.hcl")}}, Hint: "replace the entrypoint with a regular Image.pkr.hcl file", Cause: err}
		}
		return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library image build entrypoint was not found", Fields: []diagnostic.Field{{Label: "image", Value: name}, {Label: "expected path", Value: filepath.Join(directory, "Image.pkr.hcl")}}, Hint: "add Image.pkr.hcl or correct the catalog source", Cause: err}
	}
	return nil
}

func (c *Catalog) validateParentGraph() error {
	const (
		unseen = iota
		visiting
		done
	)
	states := make(map[string]int, len(c.Images))
	var visit func(string, []string) error
	visit = func(name string, ancestry []string) error {
		switch states[name] {
		case visiting:
			cycle := append(append([]string{}, ancestry...), name)
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "library image parent graph contains a cycle", Fields: []diagnostic.Field{{Label: "cycle", Value: strings.Join(cycle, " -> ")}}, Hint: "give every image a finite single-parent ancestry"}
		case done:
			return nil
		}
		states[name] = visiting
		if parent := c.Images[name].Parent; parent != "" {
			if err := visit(parent, append(ancestry, name)); err != nil {
				return err
			}
		}
		states[name] = done
		return nil
	}
	for _, name := range sortedKeys(c.Images) {
		if err := visit(name, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalog) validateTest(key string, test Test) error {
	directory, err := c.safeDirectory("test", key, test.Source)
	if err != nil {
		return err
	}
	for _, filename := range []string{"vm.yaml", "test.sh"} {
		path := filepath.Join(directory, filename)
		if err := validateRegularFile(path); err != nil {
			if errors.Is(err, errNotRegularFile) {
				return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library test file is not a regular file", Fields: []diagnostic.Field{{Label: "test", Value: key}, {Label: "expected path", Value: path}}, Hint: "replace the test entrypoint with a regular file", Cause: err}
			}
			return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library test file was not found", Fields: []diagnostic.Field{{Label: "test", Value: key}, {Label: "expected path", Value: path}}, Hint: "add the required test file or correct the catalog source", Cause: err}
		}
	}
	if len(test.Images) == 0 {
		return catalogProblem("library test has no images", "test", key, "list every catalog image consumed by the stack")
	}
	seen := make(map[string]struct{}, len(test.Images))
	for _, image := range test.Images {
		if _, exists := c.Images[image]; !exists {
			return catalogProblem("library test references an unknown image", "image", image, "declare the image in catalog.images")
		}
		if _, exists := seen[image]; exists {
			return catalogProblem("library test repeats an image", "image", image, "list each consumed image once")
		}
		seen[image] = struct{}{}
	}
	return nil
}

func (c *Catalog) safeDirectory(kind, name, relative string) (string, error) {
	if err := validateRelativeDirectory(relative, kind != "test"); err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library " + kind + " source path is invalid", Fields: []diagnostic.Field{{Label: kind, Value: name}, {Label: "received path", Value: relative}}, Hint: "use a clean relative directory below library", Cause: err}
	}
	libraryRoot := filepath.Join(c.repository, "library")
	path := filepath.Join(libraryRoot, filepath.FromSlash(relative))
	info, err := os.Lstat(path)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library " + kind + " source directory was not found", Fields: []diagnostic.Field{{Label: kind, Value: name}, {Label: "expected path", Value: path}}, Hint: "create the directory or correct the catalog source", Cause: err}
	}
	if err := rejectSymlinkPath(libraryRoot, path); err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library " + kind + " source path contains a symbolic link", Fields: []diagnostic.Field{{Label: kind, Value: name}, {Label: "source directory", Value: path}}, Hint: "use regular directories below the library root", Cause: err}
	}
	if !info.IsDir() {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library " + kind + " source is not a directory", Fields: []diagnostic.Field{{Label: kind, Value: name}, {Label: "expected path", Value: path}}}
	}
	resolvedRoot, err := filepath.EvalSymlinks(libraryRoot)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library root cannot be resolved", Fields: []diagnostic.Field{{Label: "expected path", Value: libraryRoot}}, Cause: err}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library source directory cannot be resolved", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	within, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return "", &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "library source directory escapes the library root", Fields: []diagnostic.Field{{Label: "source directory", Value: path}, {Label: "resolved path", Value: resolved}}, Hint: "keep library sources below the repository library directory", Cause: err}
	}
	return path, nil
}

func validateRelativeDirectory(value string, rejectReserved bool) error {
	if value == "" || filepath.IsAbs(value) || filepath.Clean(value) != filepath.FromSlash(value) {
		return errors.New("path must be clean and relative")
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "" || segment == "." || segment == ".." || (rejectReserved && (segment == "tests" || segment == "output")) {
			return fmt.Errorf("unsupported path segment %q", segment)
		}
	}
	return nil
}

func validateRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errNotRegularFile
	}
	return nil
}

func rejectSymlinkPath(root, path string) error {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	current := root
	for _, segment := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, segment)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symbolic link is not supported: %s", current)
		}
	}
	return nil
}

func validateName(kind, value string) error {
	if value == "" {
		return catalogProblem("library "+kind+" name is empty", kind, value, "use lowercase path segments separated by /")
	}
	for _, segment := range strings.Split(value, "/") {
		if !nameSegment.MatchString(segment) {
			return catalogProblem("library "+kind+" name is invalid", kind, value, "use lowercase letters and digits with single - or . separators")
		}
	}
	return nil
}

func catalogProblem(summary, label, value, hint string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: []diagnostic.Field{{Label: label, Value: value}}, Hint: hint}
}

func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (c *Catalog) Repository() string { return c.repository }

func (c *Catalog) ImageNames() []string { return sortedKeys(c.Images) }

func (c *Catalog) TestNames() []string { return sortedKeys(c.Tests) }

func (c *Catalog) Image(name string) (Image, error) {
	image, exists := c.Images[name]
	if !exists {
		return Image{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "reusable-library image is unknown", Fields: []diagnostic.Field{{Label: "requested image", Value: name}, {Label: "available images", Lines: c.ImageNames()}}, Hint: "select an image listed by 'just library-list'"}
	}
	return image, nil
}

func (c *Catalog) Test(name string) (Test, error) {
	test, exists := c.Tests[name]
	if !exists {
		return Test{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "reusable-library test is unknown", Fields: []diagnostic.Field{{Label: "requested test", Value: name}, {Label: "available tests", Lines: c.TestNames()}}, Hint: "select a test listed by 'just test-library-list'"}
	}
	return test, nil
}

func (c *Catalog) ImageSource(name string) (string, error) {
	image, err := c.Image(name)
	if err != nil {
		return "", err
	}
	if image.Source == "" {
		return "", nil
	}
	return filepath.Join(c.repository, "library", filepath.FromSlash(image.Source)), nil
}

func (c *Catalog) TestSource(name string) (string, error) {
	test, err := c.Test(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(c.repository, "library", filepath.FromSlash(test.Source)), nil
}

func (c *Catalog) LayerCount(name string) (int, error) {
	if _, err := c.Image(name); err != nil {
		return 0, err
	}
	count := 0
	for name != "" {
		count++
		name = c.Images[name].Parent
	}
	return count, nil
}

func Slug(name string) (string, error) {
	if err := validateName("image", name); err != nil {
		return "", err
	}
	return strings.ReplaceAll(name, "/", "--"), nil
}

func (c *Catalog) RootImages() []string {
	var result []string
	for _, name := range c.ImageNames() {
		if c.Images[name].Parent == "" {
			result = append(result, name)
		}
	}
	return result
}

func (c *Catalog) ChildImages() []string {
	var result []string
	for _, name := range c.ImageNames() {
		if c.Images[name].Parent != "" {
			result = append(result, name)
		}
	}
	return result
}
