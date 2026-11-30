// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"gopkg.in/yaml.v3"
)

// Position is the one-based YAML source location of a value or mapping key.
type Position struct {
	Line   int
	Column int
}

// Document retains JSON-compatible data and its source positions. Normalizers
// may update Value while the location index continues to refer to user input.
type Document struct {
	Value     map[string]any
	Source    string
	positions map[string]Position
}

var yamlErrorLine = regexp.MustCompile(`(?:^|\s)line ([0-9]+)`)
var yamlDecimalNumber = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// SyntaxDiagnostic reports a YAML parse failure without exposing literal values.
// Format detection uses it before a document can be assigned a stack version.
func SyntaxDiagnostic(source string, cause error) error {
	document := &Document{Source: source, positions: make(map[string]Position)}
	return document.syntaxDiagnostic(cause)
}

func (d *Document) syntaxDiagnostic(cause error) error {
	problem := "cannot parse YAML"
	if strings.Contains(cause.Error(), "unknown anchor") {
		problem = "YAML anchors and aliases are not supported"
	}
	if match := yamlErrorLine.FindStringSubmatch(cause.Error()); match != nil {
		line, err := strconv.Atoi(match[1])
		if err != nil {
			return d.Diagnostic("", problem, errors.Join(cause, err))
		}
		d.positions[""] = Position{Line: line, Column: 1}
	}
	return d.Diagnostic("", problem, cause)
}

// Location accepts an RFC 6901 pointer and falls back to the nearest present
// parent for diagnostics about a missing property.
func (d *Document) Location(pointer string) Position {
	for {
		if position, exists := d.positions[pointer]; exists {
			return position
		}
		index := strings.LastIndex(pointer, "/")
		if index < 0 {
			return Position{Line: 1, Column: 1}
		}
		pointer = pointer[:index]
	}
}

// Diagnostic creates a semantic diagnostic without rendering the underlying
// cause, which may contain literal environment or metadata values.
func (d *Document) Diagnostic(pointer, problem string, cause error) error {
	position := d.Location(pointer)
	field := pointer
	if field == "" {
		field = "/"
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "stack file is invalid",
		Fields: []diagnostic.Field{
			{Label: "source", Value: d.Source},
			{Label: "location", Value: fmt.Sprintf("line %d, column %d", position.Line, position.Column)},
			{Label: "field", Value: field},
			{Label: "problem", Value: problem},
		},
		Cause: cause, CauseSensitive: true,
	}
}

func childPointer(parent, key string) string {
	return parent + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

func decodeDocument(source string, data []byte) (*Document, error) {
	document := &Document{Source: source, positions: make(map[string]Position)}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := decoder.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, document.Diagnostic("", "expected one YAML mapping", err)
		}
		return nil, document.syntaxDiagnostic(err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		if len(extra.Content) > 0 {
			document.positions[""] = Position{extra.Content[0].Line, extra.Content[0].Column}
		}
		return nil, document.Diagnostic("", "expected one YAML document", errors.New("multiple YAML documents"))
	} else if !errors.Is(err, io.EOF) {
		return nil, document.syntaxDiagnostic(err)
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 {
		return nil, document.Diagnostic("", "expected one YAML mapping", errors.New("invalid document root"))
	}
	value, err := document.decodeNode(root.Content[0], "")
	if err != nil {
		return nil, err
	}
	mapping, ok := value.(map[string]any)
	if !ok {
		return nil, document.Diagnostic("", "expected a mapping", errors.New("stack root is not a mapping"))
	}
	document.Value = mapping
	return document, nil
}

func (d *Document) decodeNode(node *yaml.Node, pointer string) (any, error) {
	d.positions[pointer] = Position{node.Line, node.Column}
	fail := func(problem string, cause error) (any, error) {
		return nil, d.Diagnostic(pointer, problem, cause)
	}
	if node.Anchor != "" || node.Kind == yaml.AliasNode {
		return fail("YAML anchors and aliases are not supported", errors.New("anchored or aliased YAML value"))
	}
	switch node.Kind {
	case yaml.MappingNode:
		if node.Tag != "!!map" {
			return fail("custom YAML tags are not supported", errors.New("mapping has a non-JSON tag"))
		}
		result := make(map[string]any, len(node.Content)/2)
		for index := 0; index+1 < len(node.Content); index += 2 {
			key, value := node.Content[index], node.Content[index+1]
			location := childPointer(pointer, key.Value)
			d.positions[location] = Position{key.Line, key.Column}
			if key.Tag == "!!merge" {
				return nil, d.Diagnostic(location, "YAML merge keys are not supported", errors.New("YAML merge key"))
			}
			if key.Anchor != "" || key.Kind == yaml.AliasNode {
				return nil, d.Diagnostic(location, "YAML anchors and aliases are not supported", errors.New("anchored or aliased mapping key"))
			}
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return nil, d.Diagnostic(pointer, "mapping keys must be strings", errors.New("non-string mapping key"))
			}
			if _, exists := result[key.Value]; exists {
				return nil, d.Diagnostic(location, "mapping key is repeated", errors.New("duplicate YAML key"))
			}
			decoded, err := d.decodeNode(value, location)
			if err != nil {
				return nil, err
			}
			result[key.Value] = decoded
		}
		return result, nil
	case yaml.SequenceNode:
		if node.Tag != "!!seq" {
			return fail("custom YAML tags are not supported", errors.New("sequence has a non-JSON tag"))
		}
		result := make([]any, 0, len(node.Content))
		for index, item := range node.Content {
			decoded, err := d.decodeNode(item, childPointer(pointer, strconv.Itoa(index)))
			if err != nil {
				return nil, err
			}
			result = append(result, decoded)
		}
		return result, nil
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!str":
			return node.Value, nil
		case "!!null":
			return nil, nil
		case "!!bool":
			var result any
			if err := node.Decode(&result); err != nil {
				return fail("invalid YAML scalar", err)
			}
			return result, nil
		case "!!int", "!!float":
			result, err := decodeNumber(node.Tag, node.Value)
			if err != nil {
				return fail("expected a finite JSON-compatible number", err)
			}
			return result, nil
		default:
			return fail("only JSON-compatible YAML values are supported", errors.New("scalar has a non-JSON tag"))
		}
	default:
		return fail("only JSON-compatible YAML values are supported", errors.New("unsupported YAML node"))
	}
}

func decodeNumber(tag, value string) (any, error) {
	value = strings.ReplaceAll(value, "_", "")
	if integer, ok := new(big.Int).SetString(value, 0); ok {
		if integer.IsInt64() {
			return int(integer.Int64()), nil
		}
		if integer.IsUint64() {
			return integer.Uint64(), nil
		}
		return json.Number(integer.String()), nil
	}
	if tag == "!!int" {
		return nil, errors.New("invalid YAML integer")
	}
	if !yamlDecimalNumber.MatchString(value) {
		return nil, errors.New("invalid or non-finite YAML number")
	}
	// YAML permits +.5, 1., and leading zeroes; normalize their spelling while
	// retaining every decimal digit instead of rounding metadata through float64.
	value = strings.TrimPrefix(value, "+")
	negative := strings.HasPrefix(value, "-")
	unsigned := strings.TrimPrefix(value, "-")
	exponent := ""
	if index := strings.IndexAny(unsigned, "eE"); index >= 0 {
		exponent = unsigned[index:]
		unsigned = unsigned[:index]
	}
	whole, fraction, decimal := strings.Cut(unsigned, ".")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	value = whole
	if decimal {
		if fraction == "" {
			fraction = "0"
		}
		value += "." + fraction
	}
	value += exponent
	if negative {
		value = "-" + value
	}
	return json.Number(value), nil
}

// YAML serializes the current document deterministically, preserving exact
// JSON numbers and omitting YAML anchors even when maps share references.
func (d *Document) YAML() ([]byte, error) { return MarshalValue(d.Value) }

// MarshalValue is the numeric-preserving YAML encoder used for normalized
// output and typed decoding. It accepts the JSON data model returned by Parse.
func MarshalValue(value any) ([]byte, error) {
	node, err := valueNode(value)
	if err != nil {
		return nil, fmt.Errorf("encode stack YAML: %w", err)
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return nil, fmt.Errorf("encode stack YAML: %w", err)
	}
	return data, nil
}

func valueNode(value any) (*yaml.Node, error) {
	switch value := value.(type) {
	case json.Number:
		// Marshal verifies JSON number syntax without changing its precision.
		if _, err := json.Marshal(value); err != nil {
			return nil, fmt.Errorf("invalid JSON number: %w", err)
		}
		tag := "!!int"
		if strings.ContainsAny(value.String(), ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value.String()}, nil
	case map[string]any:
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child, err := valueNode(value[key])
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, child)
		}
		return node, nil
	case []any:
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range value {
			child, err := valueNode(item)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, child)
		}
		return node, nil
	default:
		node := new(yaml.Node)
		if err := node.Encode(value); err != nil {
			return nil, err
		}
		return node, nil
	}
}
