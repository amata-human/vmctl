// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"os"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// ValidateImageBuilds checks the source directories and entrypoints of exactly
// the selected image tags. An empty selection checks no builds. Format 0.7
// callers use this preflight before building, because loading a deployment
// manifest no longer requires the VM build sources to be present.
func (c Config) ValidateImageBuilds(tags []string) error {
	builds := c.ImageBuilds()
	selected := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		selected[tag] = struct{}{}
	}
	for _, tag := range SortedKeys(selected) {
		build, exists := builds[tag]
		if !exists {
			return &diagnostic.Error{
				Code: diagnostic.CodeNotFound, Summary: "stack image build is not declared",
				Fields: []diagnostic.Field{{Label: "stack", Value: c.Name}, {Label: "image", Value: tag}},
				Hint:   "select an image with a declared build recipe",
			}
		}
		if err := validateBuildDirectory(tag, build.Path); err != nil {
			code := diagnostic.CodeInvalidInput
			switch {
			case errors.Is(err, os.ErrNotExist):
				code = diagnostic.CodeNotFound
			case errors.Is(err, os.ErrPermission):
				code = diagnostic.CodePermission
			default:
				var pathError *os.PathError
				if errors.As(err, &pathError) {
					code = diagnostic.CodeUnavailable
				}
			}
			return &diagnostic.Error{
				Code: code, Summary: "stack image build source is unavailable",
				Fields: []diagnostic.Field{
					{Label: "stack", Value: c.Name}, {Label: "image", Value: tag},
					{Label: "expected build directory", Value: build.Path},
					{Label: "problem", Value: err.Error()},
				},
				Hint:  "restore the build directory and Image.pkr.hcl before running 'vm stack build' or 'vm stack up --build'",
				Cause: err,
			}
		}
	}
	return nil
}

func validateImageBuildPath(stackName, machine, path string) error {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, '\x00') {
		return &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "stack image build path is invalid",
			Fields: []diagnostic.Field{
				{Label: "stack", Value: stackName}, {Label: "machine", Value: machine},
				{Label: "field", Value: "image.build.path"},
				{Label: "expected", Value: "a nonempty filesystem path without NUL bytes"},
			},
			Hint: "set image.build.path to the build directory relative to the stack file or to an absolute path",
		}
	}
	return nil
}
