// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/zclconf/go-cty/cty"
)

const (
	recipeName       = "Image.pkr.hcl"
	libraryLatestTag = ":latest"
)

var libraryImageName = regexp.MustCompile(`^library/[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?(?:/[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?)*$`)

type Node struct {
	Name                 string   `json:"name"`
	BuildDirectory       string   `json:"build_directory"`
	Recipe               string   `json:"recipe"`
	Parent               string   `json:"parent,omitempty"`
	Layer                int      `json:"layer"`
	InputPaths           []string `json:"input_paths,omitempty"`
	RepositoryInputPaths []string `json:"repository_input_paths,omitempty"`
	Inputs               []Input  `json:"inputs"`
	InputHash            string   `json:"input_hash"`
}

type Input = buildinput.Input

type Layer struct {
	Layer int      `json:"layer"`
	Nodes []string `json:"nodes,omitempty"`
}

type Plan struct {
	SchemaVersion int     `json:"schema_version"`
	MaximumLayer  int     `json:"maximum_layer"`
	Nodes         []Node  `json:"nodes"`
	Layers        []Layer `json:"layers"`
}

func (p Plan) Node(name string) (Node, bool) {
	if !strings.HasPrefix(name, "library/") {
		name = "library/" + name
	}
	for _, node := range p.Nodes {
		if node.Name == name {
			return node, true
		}
	}
	return Node{}, false
}

func (p Plan) Names() []string {
	names := make([]string, 0, len(p.Nodes))
	for _, node := range p.Nodes {
		names = append(names, node.Name)
	}
	return names
}

func BuildPlan(libraryDirectory string, maximumLayer int) (Plan, error) {
	absolute, err := filepath.Abs(libraryDirectory)
	if err != nil {
		return Plan{}, filesystemFailure("library directory cannot be resolved", libraryDirectory, err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return Plan{}, filesystemFailure("library directory cannot be inspected", absolute, err)
	}
	if !info.IsDir() {
		return Plan{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library path is not a directory", Fields: []diagnostic.Field{{Label: "expected path", Value: absolute}}, Hint: "select the repository library directory"}
	}
	buildDirectories, err := discoverBuildDirectories(absolute)
	if err != nil {
		return Plan{}, err
	}
	if len(buildDirectories) == 0 {
		return Plan{}, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library contains no image build directories", Fields: []diagnostic.Field{{Label: "library directory", Value: absolute}}, Hint: "add a build directory containing one Image.pkr.hcl recipe"}
	}
	nodes := make([]Node, 0, len(buildDirectories))
	byName := make(map[string]int, len(buildDirectories))
	bySlug := make(map[string]string, len(buildDirectories))
	for _, buildDirectory := range buildDirectories {
		recipe, err := findRecipe(buildDirectory)
		if err != nil {
			return Plan{}, err
		}
		metadata, err := inspectRecipe(recipe)
		if err != nil {
			return Plan{}, err
		}
		if previous, exists := byName[metadata.Name]; exists {
			return Plan{}, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "library image name is declared by more than one build",
				Fields: []diagnostic.Field{{Label: "image", Value: metadata.Name}, {Label: "first build directory", Value: filepath.Join(absolute, filepath.FromSlash(nodes[previous].BuildDirectory))}, {Label: "second build directory", Value: buildDirectory}},
				Hint:   "give every library image one unique local.vm_name",
			}
		}
		encoded := slug(metadata.Name)
		if previous, exists := bySlug[encoded]; exists {
			return Plan{}, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "library image names have the same CI slug",
				Fields: []diagnostic.Field{{Label: "slug", Value: encoded}, {Label: "first image", Value: previous}, {Label: "second image", Value: metadata.Name}},
				Hint:   "rename one image so slash encoding remains unique",
			}
		}
		relativeBuild, err := filepath.Rel(absolute, buildDirectory)
		if err != nil {
			return Plan{}, filesystemFailure("library build directory cannot be made relative", buildDirectory, err)
		}
		relativeRecipe, err := filepath.Rel(absolute, recipe)
		if err != nil {
			return Plan{}, filesystemFailure("library image recipe cannot be made relative", recipe, err)
		}
		byName[metadata.Name] = len(nodes)
		bySlug[encoded] = metadata.Name
		nodes = append(nodes, Node{
			Name: metadata.Name, BuildDirectory: filepath.ToSlash(relativeBuild),
			Recipe: filepath.ToSlash(relativeRecipe), Parent: metadata.Parent,
			InputPaths: metadata.InputPaths, RepositoryInputPaths: metadata.RepositoryInputPaths,
			Inputs: []Input{},
		})
	}
	for _, node := range nodes {
		if node.Parent == "" {
			continue
		}
		if node.Parent == node.Name {
			return Plan{}, graphProblem("library image cannot be its own parent", node.Name, node.Parent, "select a different local.vm_from image")
		}
		if _, exists := byName[node.Parent]; !exists {
			return Plan{}, graphProblem("library image parent is not discoverable", node.Name, node.Parent, "add the parent build directory or correct local.vm_from")
		}
	}
	states := make(map[string]uint8, len(nodes))
	layers := make(map[string]int, len(nodes))
	var visit func(string, []string) (int, error)
	visit = func(name string, ancestry []string) (int, error) {
		switch states[name] {
		case 2:
			return layers[name], nil
		case 1:
			start := 0
			for index, ancestor := range ancestry {
				if ancestor == name {
					start = index
					break
				}
			}
			cycle := append(append([]string{}, ancestry[start:]...), name)
			return 0, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "library image parent graph contains a cycle", Fields: []diagnostic.Field{{Label: "cycle", Value: strings.Join(cycle, " -> ")}}, Hint: "give every image a finite single-parent ancestry"}
		}
		states[name] = 1
		node := nodes[byName[name]]
		layer := 0
		if node.Parent != "" {
			parentLayer, err := visit(node.Parent, append(ancestry, name))
			if err != nil {
				return 0, err
			}
			layer = parentLayer + 1
		}
		if layer > maximumLayer {
			return 0, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "library image exceeds the supported CI layer",
				Fields: []diagnostic.Field{{Label: "image", Value: name}, {Label: "calculated layer", Value: fmt.Sprint(layer)}, {Label: "maximum layer", Value: fmt.Sprint(maximumLayer)}},
				Hint:   "raise the planner and fixed CI workflow limit together before adding this dependency depth",
			}
		}
		states[name] = 2
		layers[name] = layer
		return layer, nil
	}
	for index := range nodes {
		layer, err := visit(nodes[index].Name, nil)
		if err != nil {
			return Plan{}, err
		}
		nodes[index].Layer = layer
	}
	if err := calculateInputHashes(absolute, nodes, byName); err != nil {
		return Plan{}, err
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	grouped := make([]Layer, maximumLayer+1)
	for layer := range grouped {
		grouped[layer] = Layer{Layer: layer, Nodes: []string{}}
	}
	for _, node := range nodes {
		grouped[node.Layer].Nodes = append(grouped[node.Layer].Nodes, node.Name)
	}
	return Plan{SchemaVersion: 1, MaximumLayer: maximumLayer, Nodes: nodes, Layers: grouped}, nil
}

func discoverBuildDirectories(libraryDirectory string) ([]string, error) {
	var directories []string
	err := filepath.WalkDir(libraryDirectory, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library discovery does not permit symbolic links", Fields: []diagnostic.Field{{Label: "received path", Value: path}}, Hint: "replace the symbolic link with repository-owned files"}
		}
		if entry.IsDir() && entry.Name() == "build" {
			directories = append(directories, path)
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		var structured *diagnostic.Error
		if errors.As(err, &structured) {
			return nil, err
		}
		return nil, filesystemFailure("library directory tree cannot be discovered", libraryDirectory, err)
	}
	sort.Strings(directories)
	return directories, nil
}

func findRecipe(buildDirectory string) (string, error) {
	var recipes []string
	err := filepath.WalkDir(buildDirectory, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library build discovery does not permit symbolic links", Fields: []diagnostic.Field{{Label: "received path", Value: path}}, Hint: "replace the symbolic link with repository-owned files"}
		}
		if !entry.IsDir() && entry.Name() == recipeName {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library image recipe is not a regular file", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: "replace the recipe with a regular Image.pkr.hcl file"}
			}
			recipes = append(recipes, path)
		}
		return nil
	})
	if err != nil {
		var structured *diagnostic.Error
		if errors.As(err, &structured) {
			return "", err
		}
		return "", filesystemFailure("library build directory cannot be inspected", buildDirectory, err)
	}
	switch len(recipes) {
	case 0:
		return "", &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library build directory contains no image recipe", Fields: []diagnostic.Field{{Label: "build directory", Value: buildDirectory}, {Label: "expected filename", Value: recipeName}}, Hint: "add exactly one Image.pkr.hcl beneath the build directory"}
	case 1:
		return recipes[0], nil
	default:
		return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "library build directory contains multiple image recipes", Fields: []diagnostic.Field{{Label: "build directory", Value: buildDirectory}, {Label: "recipes", Lines: recipes}}, Hint: "keep exactly one Image.pkr.hcl beneath each build directory"}
	}
}

type recipeMetadata struct {
	Name                 string
	Parent               string
	InputPaths           []string
	RepositoryInputPaths []string
}

func inspectRecipe(path string) (recipeMetadata, error) {
	parser := hclparse.NewParser()
	file, parseDiagnostics := parser.ParseHCLFile(path)
	if parseDiagnostics.HasErrors() {
		return recipeMetadata{}, recipeProblem("library image recipe is invalid HCL", path, parseDiagnostics)
	}
	content, _, contentDiagnostics := file.Body.PartialContent(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "locals"}}})
	if contentDiagnostics.HasErrors() {
		return recipeMetadata{}, recipeProblem("library image recipe locals cannot be inspected", path, contentDiagnostics)
	}
	values := map[string]string{}
	var inputPaths []string
	inputPathsFound := false
	var repositoryInputPaths []string
	repositoryInputPathsFound := false
	for _, block := range content.Blocks {
		attributes, attributesDiagnostics := block.Body.JustAttributes()
		if attributesDiagnostics.HasErrors() {
			return recipeMetadata{}, recipeProblem("library image recipe locals cannot be inspected", path, attributesDiagnostics)
		}
		for _, name := range []string{"vm_name", "vm_from"} {
			attribute, exists := attributes[name]
			if !exists {
				continue
			}
			if _, duplicate := values[name]; duplicate {
				return recipeMetadata{}, recipeFieldProblem("library image recipe metadata is repeated", path, "local."+name, "declare the metadata field exactly once")
			}
			value, valueDiagnostics := attribute.Expr.Value(nil)
			if valueDiagnostics.HasErrors() || !value.IsKnown() || value.IsNull() || value.Type() != cty.String {
				return recipeMetadata{}, recipeFieldProblem("library image recipe metadata must be a literal string", path, "local."+name, "assign a non-empty quoted image name")
			}
			values[name] = value.AsString()
		}
		attribute, exists := attributes["vm_input_paths"]
		if exists {
			if inputPathsFound {
				return recipeMetadata{}, recipeFieldProblem("library image recipe metadata is repeated", path, "local.vm_input_paths", "declare the metadata field exactly once")
			}
			inputPathsFound = true
			value, valueDiagnostics := attribute.Expr.Value(nil)
			if valueDiagnostics.HasErrors() || !value.IsKnown() || value.IsNull() || !value.CanIterateElements() {
				return recipeMetadata{}, recipeFieldProblem("library image recipe input paths must be a literal sequence", path, "local.vm_input_paths", "assign a list of normalized library-relative paths")
			}
			seen := map[string]struct{}{}
			iterator := value.ElementIterator()
			for iterator.Next() {
				_, element := iterator.Element()
				if !element.IsKnown() || element.IsNull() || element.Type() != cty.String {
					return recipeMetadata{}, recipeFieldProblem("library image recipe input paths must contain literal strings", path, "local.vm_input_paths", "assign a list of normalized library-relative paths")
				}
				raw := element.AsString()
				normalized := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
				if raw == "" || filepath.IsAbs(raw) || normalized == "." || normalized == ".." || strings.HasPrefix(normalized, "../") || raw != normalized {
					return recipeMetadata{}, recipeFieldProblem("library image recipe declares an invalid input path", path, "local.vm_input_paths", "use normalized paths beneath the library directory")
				}
				if _, duplicate := seen[normalized]; duplicate {
					return recipeMetadata{}, recipeFieldProblem("library image recipe input path is repeated", path, "local.vm_input_paths", "list each library-relative input path once")
				}
				seen[normalized] = struct{}{}
				inputPaths = append(inputPaths, normalized)
			}
		}
		attribute, exists = attributes["vm_repository_input_paths"]
		if !exists {
			continue
		}
		if repositoryInputPathsFound {
			return recipeMetadata{}, recipeFieldProblem("library image recipe metadata is repeated", path, "local.vm_repository_input_paths", "declare the metadata field exactly once")
		}
		repositoryInputPathsFound = true
		repositoryValue, repositoryValueDiagnostics := attribute.Expr.Value(nil)
		if repositoryValueDiagnostics.HasErrors() || !repositoryValue.IsKnown() || repositoryValue.IsNull() || !repositoryValue.CanIterateElements() {
			return recipeMetadata{}, recipeFieldProblem("library image recipe repository input paths must be a literal sequence", path, "local.vm_repository_input_paths", "assign a list of normalized repository-relative paths")
		}
		repositorySeen := map[string]struct{}{}
		repositoryIterator := repositoryValue.ElementIterator()
		for repositoryIterator.Next() {
			_, element := repositoryIterator.Element()
			if !element.IsKnown() || element.IsNull() || element.Type() != cty.String {
				return recipeMetadata{}, recipeFieldProblem("library image recipe repository input paths must contain literal strings", path, "local.vm_repository_input_paths", "assign a list of normalized repository-relative paths")
			}
			raw := element.AsString()
			normalized := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
			if raw == "" || filepath.IsAbs(raw) || normalized == "." || normalized == ".." || strings.HasPrefix(normalized, "../") || raw != normalized {
				return recipeMetadata{}, recipeFieldProblem("library image recipe declares an invalid repository input path", path, "local.vm_repository_input_paths", "use normalized paths beneath the repository root")
			}
			if _, duplicate := repositorySeen[normalized]; duplicate {
				return recipeMetadata{}, recipeFieldProblem("library image recipe repository input path is repeated", path, "local.vm_repository_input_paths", "list each repository-relative input path once")
			}
			repositorySeen[normalized] = struct{}{}
			repositoryInputPaths = append(repositoryInputPaths, normalized)
		}
	}
	name := values["vm_name"]
	if name == "" {
		return recipeMetadata{}, recipeFieldProblem("library image recipe does not declare its image name", path, "local.vm_name", "add local.vm_name with the full library/<name> tag")
	}
	if !libraryImageName.MatchString(name) {
		return recipeMetadata{}, recipeFieldProblem("library image recipe declares an invalid image name", path, "local.vm_name", "use a slash-separated library/<name> tag with lowercase path segments")
	}
	parent := values["vm_from"]
	if parent != "" {
		if !strings.HasSuffix(parent, libraryLatestTag) {
			return recipeMetadata{}, recipeFieldProblem("library image recipe declares an invalid parent name", path, "local.vm_from", "use an explicit slash-separated library/<name>:latest tag with lowercase path segments")
		}
		parent = strings.TrimSuffix(parent, libraryLatestTag)
		if !libraryImageName.MatchString(parent) {
			return recipeMetadata{}, recipeFieldProblem("library image recipe declares an invalid parent name", path, "local.vm_from", "use an explicit slash-separated library/<name>:latest tag with lowercase path segments")
		}
	}
	sort.Strings(inputPaths)
	sort.Strings(repositoryInputPaths)
	return recipeMetadata{Name: name, Parent: parent, InputPaths: inputPaths, RepositoryInputPaths: repositoryInputPaths}, nil
}

func recipeProblem(summary, path string, diagnostics hcl.Diagnostics) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: []diagnostic.Field{{Label: "recipe", Value: path}, {Label: "problem", Value: diagnostics.Error()}}, Hint: "correct the Packer recipe before planning library builds"}
}

func recipeFieldProblem(summary, path, field, hint string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: []diagnostic.Field{{Label: "recipe", Value: path}, {Label: "field", Value: field}}, Hint: hint}
}

func graphProblem(summary, image, parent, hint string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: []diagnostic.Field{{Label: "image", Value: image}, {Label: "parent image", Value: parent}}, Hint: hint}
}
