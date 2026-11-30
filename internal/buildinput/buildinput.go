// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package buildinput calculates portable, deterministic image-build inputs.
package buildinput

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/contextio"
)

const Schema = "vm.image.build-input/v1"

type Input struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
	Mode string `json:"mode,omitempty"`
	Hash string `json:"hash"`
}

type Argument struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// Manifest is the canonical JSON payload from which an image build cache key
// is derived. Argument values are represented only by digests so credentials
// and other sensitive build values are never attached to an image.
type Manifest struct {
	Schema           string     `json:"schema"`
	Inputs           []Input    `json:"inputs"`
	Arguments        []Argument `json:"arguments,omitempty"`
	ParentOutputHash string     `json:"parentOutputHash,omitempty"`
	// AdditionalHash identifies an input supplied by vmctl rather than the
	// build directory. Image builds leave it empty, so their keys are unchanged.
	AdditionalHash string `json:"additionalHash,omitempty"`
}

type Metadata struct {
	Hash     string   `json:"hash"`
	Manifest Manifest `json:"manifest"`
}

// Source describes one file or directory tree. Input paths are recorded
// relative to Root, while Path selects the subtree to collect. Directory and
// file exclusions match entry base names anywhere beneath Path.
type Source struct {
	Kind               string
	Root               string
	Path               string
	ExcludeDirectories []string
	ExcludeFiles       []string
}

type Request struct {
	Sources          []Source
	Arguments        map[string]string
	ParentOutputHash string
	AdditionalHash   string
}

func Calculate(ctx context.Context, request Request) (Metadata, error) {
	inputs := make(map[string]Input)
	for _, source := range request.Sources {
		if err := collect(ctx, source, inputs); err != nil {
			return Metadata{}, err
		}
	}
	ordered := make([]Input, 0, len(inputs))
	for _, input := range inputs {
		ordered = append(ordered, input)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Kind == ordered[j].Kind {
			return ordered[i].Path < ordered[j].Path
		}
		return ordered[i].Kind < ordered[j].Kind
	})
	arguments := make([]Argument, 0, len(request.Arguments))
	for name, value := range request.Arguments {
		digest := sha256.Sum256([]byte(value))
		arguments = append(arguments, Argument{Name: name, Hash: digestString(digest[:])})
	}
	sort.Slice(arguments, func(i, j int) bool { return arguments[i].Name < arguments[j].Name })
	return New(Manifest{
		Schema: Schema, Inputs: ordered, Arguments: arguments,
		ParentOutputHash: request.ParentOutputHash, AdditionalHash: request.AdditionalHash,
	})
}

// New validates a canonical manifest and calculates its cache key.
func New(manifest Manifest) (Metadata, error) {
	if err := ValidateManifest(manifest); err != nil {
		return Metadata{}, err
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return Metadata{}, fmt.Errorf("encode image build inputs: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return Metadata{Hash: digestString(digest[:]), Manifest: manifest}, nil
}

func Validate(metadata Metadata) error {
	calculated, err := New(metadata.Manifest)
	if err != nil {
		return err
	}
	if metadata.Hash != calculated.Hash {
		return fmt.Errorf("image build input hash is %q; expected %q", metadata.Hash, calculated.Hash)
	}
	return nil
}

func ValidateManifest(manifest Manifest) error {
	if manifest.Schema != Schema {
		return fmt.Errorf("unsupported image build input schema %q", manifest.Schema)
	}
	previous := ""
	for _, input := range manifest.Inputs {
		key := input.Kind + "\x00" + input.Path
		if input.Kind == "" || input.Path == "" || input.Path != filepath.ToSlash(filepath.Clean(filepath.FromSlash(input.Path))) || strings.HasPrefix(input.Path, "../") || filepath.IsAbs(filepath.FromSlash(input.Path)) {
			return fmt.Errorf("image build input contains an invalid path")
		}
		if previous != "" && key <= previous {
			return fmt.Errorf("image build inputs are not uniquely sorted")
		}
		if len(input.Mode) != 4 || !validOctal(input.Mode) || !validDigest(input.Hash) {
			return fmt.Errorf("image build input %q contains invalid metadata", input.Path)
		}
		previous = key
	}
	previous = ""
	for _, argument := range manifest.Arguments {
		if argument.Name == "" || argument.Name <= previous || !validDigest(argument.Hash) {
			return fmt.Errorf("image build arguments are not valid and uniquely sorted")
		}
		previous = argument.Name
	}
	if manifest.ParentOutputHash != "" && !validDigest(manifest.ParentOutputHash) {
		return fmt.Errorf("image build parent output hash is invalid")
	}
	if manifest.AdditionalHash != "" && !validDigest(manifest.AdditionalHash) {
		return fmt.Errorf("build additional input hash is invalid")
	}
	return nil
}

func collect(ctx context.Context, source Source, inputs map[string]Input) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if source.Kind == "" {
		return errors.New("image build input kind is empty")
	}
	root, err := filepath.Abs(source.Root)
	if err != nil {
		return fmt.Errorf("resolve image build input root: %w", err)
	}
	requested, err := filepath.Abs(source.Path)
	if err != nil {
		return fmt.Errorf("resolve image build input path: %w", err)
	}
	if !within(root, requested) {
		return fmt.Errorf("image build input %q is outside root %q", requested, root)
	}
	excluded := make(map[string]struct{}, len(source.ExcludeDirectories))
	for _, name := range source.ExcludeDirectories {
		if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
			return fmt.Errorf("image build input exclusion %q is invalid", name)
		}
		excluded[name] = struct{}{}
	}
	excludedFiles := make(map[string]struct{}, len(source.ExcludeFiles))
	for _, name := range source.ExcludeFiles {
		if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
			return fmt.Errorf("image build input file exclusion %q is invalid", name)
		}
		excludedFiles[name] = struct{}{}
	}
	return filepath.WalkDir(requested, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path != requested && entry.IsDir() {
			if _, skip := excluded[entry.Name()]; skip {
				return filepath.SkipDir
			}
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("image build input %q is a symbolic link", path)
		}
		if entry.IsDir() {
			return nil
		}
		if _, skip := excludedFiles[entry.Name()]; skip {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("image build input %q is not a regular file", path)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		digest, err := hashFile(ctx, path)
		if err != nil {
			return err
		}
		input := Input{Kind: source.Kind, Path: filepath.ToSlash(relative), Mode: fmt.Sprintf("%04o", info.Mode().Perm()), Hash: digest}
		key := input.Kind + "\x00" + input.Path
		if existing, found := inputs[key]; found && existing != input {
			return fmt.Errorf("image build input %q resolves to conflicting files", input.Path)
		}
		inputs[key] = input
		return nil
	})
}

func hashFile(ctx context.Context, path string) (_ string, returnErr error) {
	file, err := os.Open(path) // #nosec G304 -- caller-selected build input is constrained beneath its declared root
	if err != nil {
		return "", err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	hasher := sha256.New()
	if _, err := contextio.Copy(ctx, hasher, file); err != nil {
		return "", err
	}
	return digestString(hasher.Sum(nil)), nil
}

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func digestString(value []byte) string { return "sha256:" + hex.EncodeToString(value) }

func validDigest(value string) bool {
	if len(value) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}

func validOctal(value string) bool {
	for _, character := range value {
		if character < '0' || character > '7' {
			return false
		}
	}
	return true
}
