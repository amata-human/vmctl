// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/buildinput"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func calculateInputHashes(libraryDirectory string, nodes []Node, byName map[string]int) error {
	states := make(map[string]uint8, len(nodes))
	var calculate func(string) error
	calculate = func(name string) error {
		index := byName[name]
		switch states[name] {
		case 2:
			return nil
		case 1:
			return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "library image input graph contains an unexpected cycle", Fields: []diagnostic.Field{{Label: "image", Value: name}}}
		}
		states[name] = 1
		node := &nodes[index]
		var plannerArguments map[string]string
		if node.Parent != "" {
			if err := calculate(node.Parent); err != nil {
				return err
			}
			plannerArguments = map[string]string{
				"vm_library_parent_input_hash": "sha256:" + nodes[byName[node.Parent]].InputHash,
			}
		}
		metadata, err := buildinput.Calculate(context.Background(), buildinput.Request{
			Sources:   imageInputSources(libraryDirectory, *node),
			Arguments: plannerArguments,
		})
		if err != nil {
			return imageInputFailure(node.Name, err)
		}
		node.Inputs = append([]Input(nil), metadata.Manifest.Inputs...)
		if node.Parent != "" {
			node.Inputs = append(node.Inputs, Input{Kind: "parent", Path: node.Parent, Hash: nodes[byName[node.Parent]].InputHash})
		}
		node.InputHash = strings.TrimPrefix(metadata.Hash, "sha256:")
		states[name] = 2
		return nil
	}
	for _, node := range nodes {
		if err := calculate(node.Name); err != nil {
			return err
		}
	}
	return nil
}

func imageInputSources(libraryDirectory string, node Node) []buildinput.Source {
	buildDirectory := filepath.Join(libraryDirectory, filepath.FromSlash(node.BuildDirectory))
	sources := []buildinput.Source{{
		Kind: "file", Root: libraryDirectory, Path: filepath.Dir(buildDirectory),
		ExcludeDirectories: []string{"tests", "output"}, ExcludeFiles: []string{"packer-manifest.json"},
	}}
	for _, relative := range node.InputPaths {
		sources = append(sources, buildinput.Source{
			Kind: "file", Root: libraryDirectory,
			Path: filepath.Join(libraryDirectory, filepath.FromSlash(relative)),
		})
	}
	repositoryDirectory := filepath.Dir(filepath.Clean(libraryDirectory))
	for _, relative := range node.RepositoryInputPaths {
		sources = append(sources, buildinput.Source{
			Kind: "repository-file", Root: repositoryDirectory,
			Path: filepath.Join(repositoryDirectory, filepath.FromSlash(relative)),
		})
	}
	return sources
}

func imageInputFailure(image string, cause error) error {
	var structured *diagnostic.Error
	if errors.As(cause, &structured) {
		if len(structured.Fields) == 0 || structured.Fields[0].Label != "image" {
			structured.Fields = append([]diagnostic.Field{{Label: "image", Value: image}}, structured.Fields...)
		}
		return structured
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image inputs cannot be hashed", Fields: []diagnostic.Field{{Label: "image", Value: image}}, Cause: cause}
}
