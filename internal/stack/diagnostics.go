// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

var yamlLocationPattern = regexp.MustCompile(`(?m)^\s*(?:yaml:\s*)?line ([0-9]+)(?:, column ([0-9]+))?:\s*(.+)$`)
var unsupportedFieldPattern = regexp.MustCompile(`^field ([^ ]+) not found in type .+$`)

func stackPathError(path string, cause error) error {
	return &diagnostic.Error{
		Code:    diagnostic.CodeInvalidInput,
		Summary: "cannot resolve stack file path",
		Fields:  []diagnostic.Field{{Label: "provided path", Value: path}},
		Cause:   cause,
	}
}

func stackFileAccessError(path string, cause error) error {
	switch {
	case errors.Is(cause, fs.ErrNotExist):
		return &diagnostic.Error{
			Code:    diagnostic.CodeNotFound,
			Summary: "stack file not found",
			Fields:  []diagnostic.Field{{Label: "expected path", Value: path}},
			Hint:    "use '-f <path>' to select a stack file",
			Cause:   cause,
		}
	case errors.Is(cause, fs.ErrPermission):
		return &diagnostic.Error{
			Code:    diagnostic.CodePermission,
			Summary: "cannot read stack file",
			Fields: []diagnostic.Field{
				{Label: "expected path", Value: path},
				{Label: "reason", Value: "permission denied"},
			},
			Hint:  "grant read access or select another file",
			Cause: cause,
		}
	default:
		return &diagnostic.Error{
			Code:    diagnostic.CodeUnavailable,
			Summary: "cannot read stack file",
			Fields:  []diagnostic.Field{{Label: "expected path", Value: path}},
			Cause:   cause,
		}
	}
}

func stackFileTypeError(path string, info os.FileInfo) error {
	found := "non-regular file"
	if info.IsDir() {
		found = "directory"
	}
	return &diagnostic.Error{
		Code:    diagnostic.CodeInvalidInput,
		Summary: "expected a stack file",
		Fields: []diagnostic.Field{
			{Label: "expected path", Value: path},
			{Label: "found", Value: found},
		},
	}
}

func invalidStackFileError(path string, cause error) error {
	problem := strings.TrimSpace(cause.Error())
	fields := []diagnostic.Field{{Label: "source", Value: path}}
	if match := yamlLocationPattern.FindStringSubmatch(problem); match != nil {
		location := "line " + match[1]
		if match[2] != "" {
			location += ", column " + match[2]
		}
		fields = append(fields, diagnostic.Field{Label: "location", Value: location})
		problem = strings.TrimSpace(match[3])
	}
	if match := unsupportedFieldPattern.FindStringSubmatch(problem); match != nil {
		problem = fmt.Sprintf("field %q is not supported", strings.Trim(match[1], `"'`))
	}
	fields = append(fields, diagnostic.Field{Label: "problem", Value: problem})
	return &diagnostic.Error{
		Code:    diagnostic.CodeInvalidInput,
		Summary: "stack file is invalid",
		Fields:  fields,
		Cause:   cause,
	}
}
