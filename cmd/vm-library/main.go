// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// vm-library is a repository-internal acceptance-catalog helper. It is built
// with the development binaries but is not part of vm's public CLI contract.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/librarycatalog"
)

type matrixEntry struct {
	Image      string `json:"image"`
	Slug       string `json:"slug"`
	Test       string `json:"test"`
	TestSlug   string `json:"test_slug"`
	Parent     string `json:"parent_image,omitempty"`
	ParentSlug string `json:"parent_slug,omitempty"`
}

type matrix struct {
	Include []matrixEntry `json:"include"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if _, writeErr := fmt.Fprintf(os.Stderr, "vm-library: %s\n", err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(2)
	}
}

func run(arguments []string, output io.Writer) error {
	flags := flag.NewFlagSet("vm-library", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	repository := flags.String("repository-dir", ".", "repository root")
	if err := flags.Parse(arguments); err != nil {
		return usageError(err)
	}
	args := flags.Args()
	if len(args) == 0 {
		return usageError(errors.New("command is required"))
	}
	catalog, err := librarycatalog.Load(*repository)
	if err != nil {
		return err
	}
	switch args[0] {
	case "validate":
		if len(args) != 1 {
			return usageError(errors.New("validate accepts no arguments"))
		}
		return writeLine(output, "Reusable-library catalog is valid.")
	case "images":
		if len(args) != 1 {
			return usageError(errors.New("images accepts no arguments"))
		}
		return writeLines(output, catalog.ImageNames())
	case "tests":
		if len(args) != 1 {
			return usageError(errors.New("tests accepts no arguments"))
		}
		return writeLines(output, catalog.TestNames())
	case "after-all-tests":
		if len(args) != 1 {
			return usageError(errors.New("after-all-tests accepts no arguments"))
		}
		var names []string
		for _, name := range catalog.TestNames() {
			if catalog.Tests[name].AfterAll {
				names = append(names, name)
			}
		}
		return writeLines(output, names)
	case "image":
		if len(args) != 3 {
			return usageError(errors.New("image requires <name> <field>"))
		}
		return printImageField(output, catalog, args[1], args[2])
	case "test":
		if len(args) != 3 {
			return usageError(errors.New("test requires <name> <field>"))
		}
		return printTestField(output, catalog, args[1], args[2])
	case "matrix":
		if len(args) != 2 {
			return usageError(errors.New("matrix requires roots, children, or a zero-based layer number"))
		}
		return printMatrix(output, catalog, args[1])
	default:
		return usageError(fmt.Errorf("unknown command %q", args[0]))
	}
}

func printImageField(output io.Writer, catalog *librarycatalog.Catalog, name, field string) error {
	image, err := catalog.Image(name)
	if err != nil {
		return err
	}
	slug, err := librarycatalog.Slug(name)
	if err != nil {
		return err
	}
	switch field {
	case "source":
		value, err := catalog.ImageSource(name)
		if err != nil {
			return err
		}
		return writeOptionalLine(output, value)
	case "parent":
		return writeOptionalLine(output, image.Parent)
	case "parent-slug":
		if image.Parent == "" {
			return nil
		}
		value, err := librarycatalog.Slug(image.Parent)
		if err != nil {
			return err
		}
		return writeLine(output, value)
	case "slug":
		return writeLine(output, slug)
	case "tag":
		return writeLine(output, "library/"+name)
	case "kind":
		return writeLine(output, "source")
	case "layers":
		layers, err := catalog.LayerCount(name)
		if err != nil {
			return err
		}
		return writeLine(output, strconv.Itoa(layers))
	case "test":
		return writeLine(output, image.Test)
	case "fingerprint-values":
		encoded, err := json.Marshal(image)
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "library image definition could not be encoded", Fields: []diagnostic.Field{{Label: "image", Value: name}}, Cause: err}
		}
		if err := writeLine(output, "image:"+string(encoded)); err != nil {
			return err
		}
		return nil
	default:
		return usageError(fmt.Errorf("unknown image field %q", field))
	}
}

func printTestField(output io.Writer, catalog *librarycatalog.Catalog, name, field string) error {
	test, err := catalog.Test(name)
	if err != nil {
		return err
	}
	switch field {
	case "source":
		value, err := catalog.TestSource(name)
		if err != nil {
			return err
		}
		return writeLine(output, value)
	case "images":
		values := make([]string, 0, len(test.Images))
		for _, image := range test.Images {
			values = append(values, "library/"+image)
		}
		return writeLines(output, values)
	case "slug":
		slug, err := librarycatalog.Slug(name)
		if err != nil {
			return err
		}
		return writeLine(output, slug)
	case "after-all":
		return writeLine(output, strconv.FormatBool(test.AfterAll))
	case "fingerprint-value":
		encoded, err := json.Marshal(test)
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "library test definition could not be encoded", Fields: []diagnostic.Field{{Label: "test", Value: name}}, Cause: err}
		}
		return writeLine(output, "test:"+string(encoded))
	default:
		return usageError(fmt.Errorf("unknown test field %q", field))
	}
}

func printMatrix(output io.Writer, catalog *librarycatalog.Catalog, generation string) error {
	var names []string
	switch generation {
	case "roots":
		names = catalog.RootImages()
	case "children":
		var err error
		names, err = matrixLayerImages(catalog, 1)
		if err != nil {
			return err
		}
	default:
		layer, err := strconv.Atoi(generation)
		if err != nil || layer < 0 || layer > 6 {
			return usageError(fmt.Errorf("unknown matrix generation %q", generation))
		}
		names, err = matrixLayerImages(catalog, layer)
		if err != nil {
			return err
		}
	}
	result := matrix{Include: make([]matrixEntry, 0, len(names))}
	for _, name := range names {
		image := catalog.Images[name]
		slug, err := librarycatalog.Slug(name)
		if err != nil {
			return err
		}
		testSlug, err := librarycatalog.Slug(image.Test)
		if err != nil {
			return err
		}
		entry := matrixEntry{Image: name, Slug: slug, Test: image.Test, TestSlug: testSlug, Parent: image.Parent}
		if image.Parent != "" {
			entry.ParentSlug, err = librarycatalog.Slug(image.Parent)
			if err != nil {
				return err
			}
		}
		result.Include = append(result.Include, entry)
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library workflow matrix could not be written", Cause: err}
	}
	return nil
}

func matrixLayerImages(catalog *librarycatalog.Catalog, layer int) ([]string, error) {
	var names []string
	for _, name := range catalog.ImageNames() {
		count, err := catalog.LayerCount(name)
		if err != nil {
			return nil, err
		}
		if count-1 == layer {
			names = append(names, name)
		}
	}
	return names, nil
}

func writeLines(output io.Writer, values []string) error {
	for _, value := range values {
		if err := writeLine(output, value); err != nil {
			return err
		}
	}
	return nil
}

func writeOptionalLine(output io.Writer, value string) error {
	if value == "" {
		return nil
	}
	return writeLine(output, value)
}

func writeLine(output io.Writer, value string) error {
	if _, err := fmt.Fprintln(output, value); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library catalog output could not be written", Cause: err}
	}
	return nil
}

func usageError(cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "vm-library command is invalid", Fields: []diagnostic.Field{{Label: "usage", Value: "vm-library [--repository-dir <path>] <validate|images|tests|after-all-tests|image|test|matrix>"}}, Cause: cause}
}
