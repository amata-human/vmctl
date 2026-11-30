// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package acceptance

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestGoSourcesDoNotContainMergeConflictMarkers(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".state", "vendor":
				return filepath.SkipDir
			}
			if filepath.Clean(path) == filepath.Join(root, "build") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		scanner := bufio.NewScanner(file)
		for line := 1; scanner.Scan(); line++ {
			text := strings.TrimSuffix(scanner.Text(), "\r")
			if strings.HasPrefix(text, "<<<<<<< ") || strings.HasPrefix(text, "||||||| ") ||
				text == "=======" || strings.HasPrefix(text, ">>>>>>> ") {
				t.Errorf("%s:%d contains a merge conflict marker", path, line)
			}
		}
		scanErr := scanner.Err()
		closeErr := file.Close()
		if scanErr != nil {
			return scanErr
		}
		return closeErr
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestThirdPartyProcessBoundariesDoNotExpand(t *testing.T) {
	root := filepath.Join("..", "..")
	// These are the known process-boundary violations being migrated into
	// internal/clients. Keep this list explicit so a new shell-out cannot enter an
	// application package unnoticed, and remove entries as each vertical slice
	// is extracted.
	legacy := map[string]map[string]bool{
		"internal/subprocess/run.go": {"os/exec": true},
	}
	// Shared launch policy is the only adapter-independent caller of subprocess.
	infrastructure := map[string]map[string]bool{
		"internal/launch/launch.go": {"github.com/NVIDIA/vmctl/internal/subprocess": true},
	}
	guarded := map[string]bool{"github.com/NVIDIA/vmctl/internal/subprocess": true, "github.com/NVIDIA/vmctl/internal/launch": true}
	seen := make(map[string]map[string]bool)
	var violations []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Examples and guest-image build payloads own their external-command
			// adapters. Keep those payloads self-contained rather than forcing
			// them to depend on core vmctl clients.
			relative, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if ownsIndependentProcessAdapters(relative) {
				return filepath.SkipDir
			}
			switch entry.Name() {
			case ".git", ".state", "vendor":
				return filepath.SkipDir
			}
			if filepath.Clean(path) == filepath.Join(root, "build") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, nil, 0)
		if err != nil {
			return err
		}
		execAlias := ""
		for _, spec := range file.Imports {
			value, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if value == "os/exec" {
				execAlias = "exec"
				if spec.Name != nil {
					execAlias = spec.Name.Name
				}
				if seen[relative] == nil {
					seen[relative] = make(map[string]bool)
				}
				seen[relative][value] = true
				continue
			}
			if !guarded[value] {
				continue
			}
			if seen[relative] == nil {
				seen[relative] = make(map[string]bool)
			}
			seen[relative][value] = true
			if strings.HasPrefix(relative, "internal/clients/") || legacy[relative][value] || infrastructure[relative][value] {
				continue
			}
			position := set.Position(spec.Pos())
			violations = append(violations, filepath.ToSlash(position.Filename)+":"+strconv.Itoa(position.Line)+" imports "+value+" outside internal/clients")
		}
		if execAlias != "" && !strings.HasPrefix(relative, "internal/clients/") && !legacy[relative]["os/exec"] && !infrastructure[relative]["os/exec"] {
			if execAlias == "." {
				violations = append(violations, relative+" dot-imports os/exec outside internal/clients")
				return nil
			}
			ast.Inspect(file, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok || (selector.Sel.Name != "Command" && selector.Sel.Name != "CommandContext") {
					return true
				}
				identifier, ok := selector.X.(*ast.Ident)
				if !ok || identifier.Name != execAlias {
					return true
				}
				position := set.Position(selector.Pos())
				violations = append(violations, filepath.ToSlash(position.Filename)+":"+strconv.Itoa(position.Line)+" constructs an os/exec command outside internal/clients")
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, imports := range legacy {
		for name := range imports {
			if seen[path][name] {
				continue
			}
			violations = append(violations, path+" no longer imports "+name+"; remove its legacy boundary exception")
		}
	}
	for path, imports := range infrastructure {
		for name := range imports {
			if seen[path][name] {
				continue
			}
			violations = append(violations, path+" no longer imports "+name+"; remove its shared process infrastructure exception")
		}
	}
	sort.Strings(violations)
	for _, violation := range violations {
		t.Error(violation)
	}
}

// ownsIndependentProcessAdapters identifies directory boundaries, not individual
// command exemptions. Library tooling outside image build contexts remains checked.
func ownsIndependentProcessAdapters(relative string) bool {
	relative = filepath.ToSlash(filepath.Clean(relative))
	return relative == "examples" ||
		(strings.HasPrefix(relative, "library/") && filepath.Base(relative) == "build")
}

func TestIndependentProcessAdapterScope(t *testing.T) {
	for _, tc := range []struct {
		path        string
		independent bool
	}{
		{"examples", true},
		{"library", false},
		{"library/tools", false},
		{"internal/build", false},
		{"internal/clients", false},
		{"cmd/vm", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if got := ownsIndependentProcessAdapters(filepath.FromSlash(tc.path)); got != tc.independent {
				t.Fatalf("independent process adapters for %q = %v, want %v", tc.path, got, tc.independent)
			}
		})
	}
}
