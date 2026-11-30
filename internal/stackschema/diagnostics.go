// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackschema

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

type validationIssue struct {
	pointer string
	problem string
}

func (d *Document) validationError(cause error) error {
	var validation *jsonschema.ValidationError
	if !errors.As(cause, &validation) {
		return d.Diagnostic("", "schema validation failed", cause)
	}
	var issues []validationIssue
	var visit func(*jsonschema.ValidationError, string)
	visit = func(current *jsonschema.ValidationError, propertyPointer string) {
		pointer := ""
		for _, component := range current.InstanceLocation {
			pointer = childPointer(pointer, component)
		}
		if name, ok := current.ErrorKind.(*kind.PropertyNames); ok {
			propertyPointer = childPointer(pointer, name.Property)
		}
		if len(current.Causes) > 0 {
			for _, child := range current.Causes {
				visit(child, propertyPointer)
			}
			return
		}
		if propertyPointer != "" {
			pointer = propertyPointer
		}
		if required, ok := current.ErrorKind.(*kind.Required); ok {
			for _, name := range required.Missing {
				issues = append(issues, validationIssue{childPointer(pointer, name), "required field is missing"})
			}
			return
		}
		if additional, ok := current.ErrorKind.(*kind.AdditionalProperties); ok {
			for _, name := range additional.Properties {
				issues = append(issues, validationIssue{childPointer(pointer, name), "field is not supported"})
			}
			return
		}
		issues = append(issues, validationIssue{pointer, safeConstraint(current.ErrorKind)})
	}
	visit(validation, "")
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].pointer != issues[j].pointer {
			return issues[i].pointer < issues[j].pointer
		}
		return issues[i].problem < issues[j].problem
	})
	if len(issues) == 0 {
		return d.Diagnostic("", "document does not satisfy the stack schema", cause)
	}
	if len(issues) == 1 {
		return d.Diagnostic(issues[0].pointer, issues[0].problem, cause)
	}
	lines := make([]string, 0, len(issues))
	for index, issue := range issues {
		if index > 0 && issue == issues[index-1] {
			continue
		}
		position := d.Location(issue.pointer)
		pointer := issue.pointer
		if pointer == "" {
			pointer = "/"
		}
		lines = append(lines, fmt.Sprintf("%s (line %d, column %d): %s", pointer, position.Line, position.Column, issue.problem))
	}
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack file is invalid",
		Fields: []diagnostic.Field{{Label: "source", Value: d.Source}, {Label: "problems", Lines: lines}},
		Cause:  cause, CauseSensitive: true}
}

// Do not render validator messages directly: some kinds include the rejected
// literal, which can be a credential in environment or arbitrary metadata.
func safeConstraint(constraint jsonschema.ErrorKind) string {
	switch value := constraint.(type) {
	case *kind.Type:
		return fmt.Sprintf("expected %s; received %s", strings.Join(value.Want, " or "), value.Got)
	case *kind.Enum:
		return fmt.Sprintf("expected one of %v", value.Want)
	case *kind.Const:
		return fmt.Sprintf("expected %v", value.Want)
	case *kind.Pattern:
		return fmt.Sprintf("must match pattern %s", value.Want)
	case *kind.Minimum:
		return fmt.Sprintf("must be at least %s", value.Want.RatString())
	case *kind.Maximum:
		return fmt.Sprintf("must be at most %s", value.Want.RatString())
	case *kind.MinItems:
		return fmt.Sprintf("expected at least %d items; received %d", value.Want, value.Got)
	case *kind.MaxItems:
		return fmt.Sprintf("expected at most %d items; received %d", value.Want, value.Got)
	case *kind.MinProperties:
		return fmt.Sprintf("expected at least %d entries; received %d", value.Want, value.Got)
	case *kind.MaxProperties:
		return fmt.Sprintf("expected at most %d entries; received %d", value.Want, value.Got)
	case *kind.MinLength:
		return fmt.Sprintf("expected at least %d characters; received %d", value.Want, value.Got)
	case *kind.MaxLength:
		return fmt.Sprintf("expected at most %d characters; received %d", value.Want, value.Got)
	case *kind.UniqueItems:
		return "items must be unique"
	case *kind.Contains:
		return "must contain an item matching the required schema"
	case *kind.Not:
		return "value matches a forbidden schema"
	case *kind.FalseSchema:
		return "field is not supported"
	default:
		keyword := strings.Join(constraint.KeywordPath(), "/")
		if keyword == "" {
			return "value does not satisfy the schema"
		}
		return "value does not satisfy the " + keyword + " constraint"
	}
}
