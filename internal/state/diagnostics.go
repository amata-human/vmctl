// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"errors"
	"fmt"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

func resourceLookupError(resource, target, idKind, listCommand string, err error) error {
	if err == nil {
		return nil
	}
	requestedLabel := "requested " + resource
	if errors.Is(err, identifier.ErrNotFound) {
		return &diagnostic.Error{
			Code: diagnostic.CodeNotFound, Summary: resource + " not found",
			Fields: []diagnostic.Field{{Label: requestedLabel, Value: target}},
			Hint:   fmt.Sprintf("run 'vm %s' to see available %ss", listCommand, resource),
			Cause:  err,
		}
	}
	var ambiguous *identifier.AmbiguousError
	if errors.As(err, &ambiguous) {
		lines := make([]string, 0, len(ambiguous.Matches))
		for _, match := range ambiguous.Matches {
			id := strings.TrimPrefix(match.ID, "sha256:")
			if len(id) > 12 {
				id = id[:12]
			}
			lines = append(lines, fmt.Sprintf("%s  %s", id, match.Name))
		}
		return &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: resource + " reference is ambiguous",
			Fields: []diagnostic.Field{{Label: requestedLabel, Value: target}, {Label: "matches", Lines: lines}},
			Hint:   fmt.Sprintf("use the exact %s name or a longer %s prefix", resource, idKind),
			Cause:  err,
		}
	}
	return err
}

func shortReference(value string) string {
	value = strings.TrimPrefix(value, "sha256:")
	if len(value) > 12 {
		return value[:12]
	}
	return value
}
