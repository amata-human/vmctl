// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackschema

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// The source schema is also consumed by the Python documentation validator.
// Preserve its Unicode whitespace semantics rather than Go's ASCII-only \s.
const unicodeWhitespace = `\x{0009}-\x{000d}\x{001c}-\x{0020}\x{0085}\p{Z}`

type schemaRegexp struct {
	source        string
	compiled      *regexp.Regexp
	positiveDigit bool
}

func (r *schemaRegexp) String() string { return r.source }

func (r *schemaRegexp) MatchString(value string) bool {
	if r.positiveDigit {
		prefix := value
		if newline := strings.IndexByte(prefix, '\n'); newline >= 0 {
			prefix = prefix[:newline]
		}
		if !strings.ContainsAny(prefix, "123456789") {
			return false
		}
	}
	return r.compiled.MatchString(value)
}

// compileRegexp supports the assertions authored in this schema without a
// backtracking matcher. RE2 has no fallible matching operation or timeout to
// discard through JSON Schema's boolean-only regex interface. Unsupported
// assertions fail compilation; changing the schema cannot silently weaken them.
func compileRegexp(source string) (jsonschema.Regexp, error) {
	pattern := source
	positive := strings.HasPrefix(pattern, `^(?=.*[1-9])`)
	if positive {
		pattern = "^" + strings.TrimPrefix(pattern, `^(?=.*[1-9])`)
	}
	if strings.HasSuffix(pattern, `(?![\s\S])`) {
		pattern = strings.TrimSuffix(pattern, `(?![\s\S])`) + `\z`
	}
	if strings.Contains(pattern, "(?=") || strings.Contains(pattern, "(?!") || strings.Contains(pattern, "(?<") {
		return nil, fmt.Errorf("unsupported assertion in schema pattern %q", source)
	}
	pattern = strings.ReplaceAll(pattern, `\u0000`, `\x{0000}`)
	pattern = strings.ReplaceAll(pattern, `\S`, `[^`+unicodeWhitespace+`]`)
	pattern = strings.ReplaceAll(pattern, `\s`, `[`+unicodeWhitespace+`]`)
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("compile schema pattern %q: %w", source, err)
	}
	return &schemaRegexp{source: source, compiled: compiled, positiveDigit: positive}, nil
}
