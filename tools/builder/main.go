// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	builderclient "github.com/NVIDIA/vmctl/internal/clients/librarybuilder"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const defaultMaximumLayer = 6

type commandRunner interface {
	Run(context.Context, string, string, ...string) error
}

type libraryKVMChecker interface {
	RequireLibraryKVM() error
}

type artifactResolver interface {
	ResolveArtifact(context.Context, string) (builderclient.Artifact, error)
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, builderclient.NewLive(os.Stdout, os.Stderr)); err != nil {
		if _, writeErr := fmt.Fprintf(os.Stderr, "library-builder: %s\n", err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(2)
	}
}

func run(ctx context.Context, arguments []string, output io.Writer, runner commandRunner) error {
	flags := flag.NewFlagSet("library-builder", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	libraryDirectory := flags.String("library-dir", "library", "library root")
	maximumLayer := flags.Int("max-layer", defaultMaximumLayer, "maximum accepted layer")
	if err := flags.Parse(arguments); err != nil {
		return usageError(err)
	}
	if *maximumLayer < 0 {
		return usageError(errors.New("max-layer cannot be negative"))
	}
	args := flags.Args()
	if len(args) == 0 {
		return usageError(errors.New("command is required"))
	}
	plan, err := BuildPlan(*libraryDirectory, *maximumLayer)
	if err != nil {
		return err
	}
	switch args[0] {
	case "plan":
		if len(args) != 1 {
			return usageError(errors.New("plan accepts no arguments"))
		}
		encoder := json.NewEncoder(output)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(plan); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library build plan could not be written", Cause: err}
		}
		return nil
	case "images":
		if len(args) != 1 {
			return usageError(errors.New("images accepts no arguments"))
		}
		for _, name := range plan.Names() {
			if _, err := fmt.Fprintln(output, name); err != nil {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image name could not be written", Cause: err}
			}
		}
		return nil
	case "names":
		if len(args) != 1 {
			return usageError(errors.New("names accepts no arguments"))
		}
		for _, name := range plan.Names() {
			if _, err := fmt.Fprintln(output, strings.TrimPrefix(name, "library/")); err != nil {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image name could not be written", Cause: err}
			}
		}
		return nil
	case "tree":
		if len(args) != 1 {
			return usageError(errors.New("tree accepts no arguments"))
		}
		if err := writeLibraryTree(output, plan); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image tree could not be written", Cause: err}
		}
		return nil
	case "inputs":
		if len(args) != 2 {
			return usageError(errors.New("inputs requires an image name"))
		}
		node, found := plan.Node(args[1])
		if !found {
			return missingPlanNode(plan, args[1])
		}
		return writeInputs(output, node)
	case "node":
		if len(args) != 3 {
			return usageError(errors.New("node requires an image name and field"))
		}
		node, found := plan.Node(args[1])
		if !found {
			return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "library image is not present in the build plan", Fields: []diagnostic.Field{{Label: "requested image", Value: args[1]}, {Label: "available images", Lines: plan.Names()}}, Hint: "select an image discovered beneath a library build directory"}
		}
		var value string
		switch args[2] {
		case "name":
			value = node.Name
		case "build-directory":
			value = node.BuildDirectory
		case "parent":
			value = node.Parent
		case "layer":
			value = strconv.Itoa(node.Layer)
		case "input-hash":
			value = node.InputHash
		default:
			return usageError(fmt.Errorf("unknown node field %q", args[2]))
		}
		if value == "" {
			return nil
		}
		if _, err := fmt.Fprintln(output, value); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library node field could not be written", Cause: err}
		}
		return nil
	case "matrix":
		if len(args) != 2 {
			return usageError(errors.New("matrix requires a layer number"))
		}
		layer, err := strconv.Atoi(args[1])
		if err != nil || layer < 0 || layer > *maximumLayer {
			return usageError(fmt.Errorf("invalid layer %q", args[1]))
		}
		return writeMatrix(output, plan, layer)
	case "build":
		return runBuild(ctx, args[1:], *libraryDirectory, plan, output, runner)
	case "resolve":
		resolver, ok := runner.(artifactResolver)
		if !ok {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library registry resolution is unavailable"}
		}
		return runResolve(ctx, args[1:], plan, output, resolver)
	default:
		return usageError(fmt.Errorf("unknown command %q", args[0]))
	}
}

func runResolve(ctx context.Context, arguments []string, plan Plan, output io.Writer, resolver artifactResolver) error {
	flags := flag.NewFlagSet("resolve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	repository := flags.String("repository", "", "remote registry repository prefix")
	force := flags.Bool("force", false, "force a rebuild when the canonical artifact exists")
	runID := flags.String("run-id", "", "run identifier for a forced publication")
	runAttempt := flags.String("run-attempt", "", "run attempt for a forced publication")
	if err := flags.Parse(arguments); err != nil {
		return usageError(err)
	}
	args := flags.Args()
	if len(args) != 1 {
		return usageError(errors.New("resolve requires one image name"))
	}
	if strings.TrimSpace(*repository) == "" || *repository != strings.TrimSpace(*repository) {
		return usageError(errors.New("resolve requires a non-empty normalized repository"))
	}
	node, found := plan.Node(args[0])
	if !found {
		return missingPlanNode(plan, args[0])
	}
	canonicalTag := "inputs-" + node.InputHash
	remoteRepository := strings.TrimSuffix(*repository, "/") + "/library-" + slug(node.Name)
	reference := remoteRepository + ":" + canonicalTag
	artifact, err := resolver.ResolveArtifact(ctx, reference)
	if err != nil {
		return err
	}
	build := !artifact.Found
	publishTag := canonicalTag
	reason := "no remote artifact matches the image input hash"
	if artifact.Found {
		reason = "remote artifact matches the image input hash"
	}
	if *force && artifact.Found {
		if !runIdentifier(*runID) || !runIdentifier(*runAttempt) {
			return usageError(errors.New("forced resolution requires safe run-id and run-attempt values"))
		}
		build = true
		publishTag = "full-" + *runID + "-" + *runAttempt + "-" + node.InputHash
		reason = "a matching remote artifact exists, but a rebuild was forced"
	}
	values := [][2]string{
		{"image", node.Name},
		{"input_hash", node.InputHash},
		{"remote_reference", reference},
		{"digest", artifact.Digest},
		{"build", strconv.FormatBool(build)},
		{"publish_tag", publishTag},
		{"reason", reason},
	}
	for _, value := range values {
		if _, err := fmt.Fprintf(output, "%s=%s\n", value[0], value[1]); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image resolution could not be written", Cause: err}
		}
	}
	return nil
}

func runIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '.' || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
}

func writeInputs(output io.Writer, node Node) error {
	for _, input := range node.Inputs {
		if _, err := fmt.Fprintf(output, "%s\t%s\t%s\t%s\n", input.Kind, input.Hash, input.Mode, input.Path); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image inputs could not be written", Cause: err}
		}
	}
	if _, err := fmt.Fprintf(output, "image\t%s\t\t%s\n", node.InputHash, node.Name); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library image inputs could not be written", Cause: err}
	}
	return nil
}

func missingPlanNode(plan Plan, requested string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeNotFound, Summary: "library image is not present in the build plan",
		Fields: []diagnostic.Field{{Label: "requested image", Value: requested}, {Label: "available images", Lines: plan.Names()}},
		Hint:   "select an image discovered beneath a library build directory",
	}
}

func runBuild(ctx context.Context, arguments []string, libraryDirectory string, plan Plan, output io.Writer, runner commandRunner) error {
	if len(arguments) != 1 {
		return usageError(errors.New("build requires one image name"))
	}
	node, found := plan.Node(arguments[0])
	if !found {
		return missingPlanNode(plan, arguments[0])
	}
	if err := requireLibraryBuildKVM(runner); err != nil {
		return err
	}
	absLibrary, err := filepath.Abs(libraryDirectory)
	if err != nil {
		return filesystemFailure("library directory cannot be resolved", libraryDirectory, err)
	}
	buildDirectory := filepath.Join(absLibrary, filepath.FromSlash(node.BuildDirectory))
	ownerDirectory := filepath.Dir(buildDirectory)
	buildInputs := filepath.Join(ownerDirectory, "build-inputs.sh")
	if info, statErr := os.Stat(buildInputs); statErr == nil {
		if !info.Mode().IsRegular() {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "library image build-input hook is not a regular file", Fields: []diagnostic.Field{{Label: "expected path", Value: buildInputs}}, Hint: "replace the hook with a regular executable file"}
		}
		if err := runner.Run(ctx, "library image build inputs could not be prepared", buildInputs); err != nil {
			return err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return filesystemFailure("library image build-input hook cannot be inspected", buildInputs, statErr)
	}
	localReference := node.Name + libraryLatestTag
	if err := runner.Run(ctx, "library image build failed", "vm", "image", "build", "-t", localReference, buildDirectory); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(output, localReference); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "built library image name could not be written", Cause: err}
	}
	return nil
}

func requireLibraryBuildKVM(runner commandRunner) error {
	if checker, ok := runner.(libraryKVMChecker); ok {
		return checker.RequireLibraryKVM()
	}
	return requireUsableKVM("/dev/kvm")
}

func requireUsableKVM(device string) error {
	info, err := os.Stat(device)
	if err == nil && info.Mode()&os.ModeCharDevice != 0 {
		var file *os.File
		file, err = os.OpenFile(device, os.O_RDWR, 0) // #nosec G304 -- device is fixed to /dev/kvm at the only production call site
		if err == nil {
			if closeErr := file.Close(); closeErr == nil {
				return nil
			} else {
				err = closeErr
			}
		}
	} else if err == nil {
		err = errors.New("device is not a character device")
	}
	return &diagnostic.Error{
		Code:    diagnostic.CodeUnavailable,
		Summary: "library image build requires usable KVM",
		Fields:  []diagnostic.Field{{Label: "expected device", Value: device}},
		Hint:    "run the build on a host where /dev/kvm is present and readable and writable by the current user",
		Cause:   err,
	}
}

func writeMatrix(output io.Writer, plan Plan, requestedLayer int) error {
	type matrixNode struct {
		Image          string `json:"image"`
		Slug           string `json:"slug"`
		BuildDirectory string `json:"build_dir"`
		ParentImage    string `json:"parent_image,omitempty"`
		ParentSlug     string `json:"parent_slug,omitempty"`
	}
	type matrix struct {
		Include []matrixNode `json:"include"`
	}
	result := matrix{Include: []matrixNode{}}
	for _, node := range plan.Nodes {
		if node.Layer != requestedLayer {
			continue
		}
		entry := matrixNode{Image: strings.TrimPrefix(node.Name, "library/"), Slug: slug(node.Name), BuildDirectory: filepath.ToSlash(filepath.Join("library", node.BuildDirectory))}
		if node.Parent != "" {
			entry.ParentImage = strings.TrimPrefix(node.Parent, "library/")
			entry.ParentSlug = slug(node.Parent)
		}
		result.Include = append(result.Include, entry)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "library build matrix could not be encoded", Cause: err}
	}
	if _, err := fmt.Fprintln(output, string(encoded)); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "library build matrix could not be written", Cause: err}
	}
	return nil
}

func slug(name string) string {
	return strings.ReplaceAll(strings.TrimPrefix(name, "library/"), "/", "--")
}

type libraryTreeNode struct {
	children map[string]*libraryTreeNode
	image    string
}

func writeLibraryTree(output io.Writer, plan Plan) error {
	root := &libraryTreeNode{children: make(map[string]*libraryTreeNode)}
	for _, image := range plan.Nodes {
		directory := filepath.ToSlash(filepath.Dir(image.BuildDirectory))
		current := root
		for _, component := range strings.Split(directory, "/") {
			child := current.children[component]
			if child == nil {
				child = &libraryTreeNode{children: make(map[string]*libraryTreeNode)}
				current.children[component] = child
			}
			current = child
		}
		current.image = strings.TrimPrefix(image.Name, "library/")
	}
	if _, err := fmt.Fprintln(output, "library"); err != nil {
		return err
	}
	return writeLibraryTreeChildren(output, root, "", "")
}

func writeLibraryTreeChildren(output io.Writer, parent *libraryTreeNode, prefix, path string) error {
	names := make([]string, 0, len(parent.children))
	for name := range parent.children {
		names = append(names, name)
	}
	sort.Strings(names)
	for index, name := range names {
		last := index == len(names)-1
		connector, childPrefix := "├── ", prefix+"│   "
		if last {
			connector, childPrefix = "└── ", prefix+"    "
		}
		child := parent.children[name]
		childPath := name
		if path != "" {
			childPath = path + "/" + name
		}
		label := name
		if child.image != "" && child.image != name && child.image != childPath {
			label += " (image: " + child.image + ")"
		}
		if _, err := fmt.Fprintln(output, prefix+connector+label); err != nil {
			return err
		}
		if err := writeLibraryTreeChildren(output, child, childPrefix, childPath); err != nil {
			return err
		}
	}
	return nil
}

func usageError(cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "library builder command is invalid",
		Fields: []diagnostic.Field{{Label: "usage", Value: "library-builder [--library-dir <path>] [--max-layer <number>] plan|images|names|tree|inputs <image>|node <image> <field>|matrix <layer>|build <image>|resolve [options] <image>"}},
		Hint:   "correct the command arguments and retry", Cause: cause,
	}
}

func filesystemFailure(summary, path string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: cause}
}
