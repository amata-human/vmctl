// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package stackschema validates stack 1.0 documents without contacting a daemon
// or resolving host resources. The schema is embedded from its authored YAML.
package stackschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	authored "github.com/NVIDIA/vmctl/schema"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const schemaBase = "https://vmctl.invalid/schema/1.0/"

var compiledSchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
	return compileSources(authored.Sources)
})

type offlineLoader struct{}

func (offlineLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("schema reference is not an embedded resource: %s", url)
}

func compileSources(sources fs.FS) (*jsonschema.Schema, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(offlineLoader{})
	compiler.UseRegexpEngine(compileRegexp)
	paths, err := fs.Glob(sources, "source/*.yaml")
	if err != nil {
		return nil, fmt.Errorf("list embedded schemas: %w", err)
	}
	for _, path := range paths {
		data, err := fs.ReadFile(sources, path)
		if err != nil {
			return nil, fmt.Errorf("read embedded schema %s: %w", path, err)
		}
		// Authoring schemas can use aliases; the stricter instance policy below
		// applies only to users' vm.yaml documents.
		var resource map[string]any
		if err := yaml.Unmarshal(data, &resource); err != nil {
			return nil, fmt.Errorf("decode embedded schema %s: %w", path, err)
		}
		encoded, err := json.Marshal(resource)
		if err != nil {
			return nil, fmt.Errorf("convert embedded schema %s: %w", path, err)
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
		if err != nil {
			return nil, fmt.Errorf("read embedded schema JSON %s: %w", path, err)
		}
		if err := compiler.AddResource(schemaBase+path[len("source/"):], value); err != nil {
			return nil, fmt.Errorf("register embedded schema %s: %w", path, err)
		}
	}
	compiled, err := compiler.Compile(schemaBase + "stack.yaml")
	if err != nil {
		return nil, fmt.Errorf("compile embedded stack schema: %w", err)
	}
	return compiled, nil
}

// Parse validates one YAML document and retains its source positions. It never
// applies defaults, resolves environment imports, or mutates the host.
func Parse(source string, data []byte) (*Document, error) {
	document, err := decodeDocument(source, data)
	if err != nil {
		return nil, err
	}
	compiled, err := compiledSchema()
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInternal,
			Summary: "cannot initialize stack schema", Cause: err}
	}
	if err := compiled.Validate(document.Value); err != nil {
		return nil, document.validationError(err)
	}
	return document, nil
}
