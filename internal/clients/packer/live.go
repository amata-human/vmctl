// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package packer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/commandlog"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}

type Live struct {
	stdout io.Writer
	stderr io.Writer
	runner commandRunner
}

var _ Client = (*Live)(nil)

func NewLive(stdout, stderr io.Writer) *Live {
	return &Live{stdout: stdout, stderr: stderr, runner: liveRunner{}}
}

func (c *Live) Inspect(ctx context.Context, request InspectRequest) (Recipe, error) {
	var output bytes.Buffer
	stderr := c.stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	arguments := []string{"inspect", "-machine-readable", Entrypoint}
	commandlog.SetFailurePhase(ctx, "packer "+string(StageInspect))
	err := c.commandRunner().Run(ctx, subprocess.Spec{
		Operation: "packer inspect", Executable: "packer",
		Arguments: arguments,
		Directory: request.Directory, Environment: packerEnvironment(request.Variables),
		Stdout: &output, Stderr: stderr, CaptureOutput: true,
	})
	if err != nil {
		return Recipe{}, commandError(StageInspect, arguments, errors.Join(err, writeInspectionFailure(output.Bytes(), stderr)))
	}
	return parseInspection(output.String())
}

func (c *Live) Build(ctx context.Context, request BuildRequest) (Artifact, error) {
	environment := packerEnvironment(request.Variables)
	if err := c.run(ctx, request.Directory, environment, nil, StageInitialize, "init", Entrypoint); err != nil {
		return Artifact{}, err
	}
	output := newMachineReadableOutput(c.stdout, c.stderr)
	if err := c.run(ctx, request.Directory, environment, output, StageBuild, "build", "-machine-readable", "-force", Entrypoint); err != nil {
		return Artifact{}, errors.Join(err, output.flush())
	}
	return output.Artifact(request.Directory)
}

func (c *Live) run(ctx context.Context, directory string, environment []string, stdout io.Writer, stage Stage, arguments ...string) error {
	commandlog.SetFailurePhase(ctx, "packer "+string(stage))
	stderr := c.stderr
	if stdout == nil {
		stdout = c.stdout
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	description := "build VM image with Packer"
	if stage == StageInitialize {
		description = "initialize Packer build"
	}
	err := action.Do(ctx, description, func() error {
		return c.commandRunner().Run(ctx, subprocess.Spec{
			Operation: "packer " + arguments[0], Executable: "packer", Arguments: arguments,
			Directory: directory, Environment: environment, Stdout: stdout, Stderr: stderr, CaptureOutput: true,
		})
	})
	if err == nil {
		return nil
	}
	return commandError(stage, arguments, err)
}

func commandError(stage Stage, arguments []string, err error) error {
	return &CommandError{Stage: stage, Executable: "packer", Arguments: append([]string(nil), arguments...), Missing: errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist), Cause: err}
}

func writeInspectionFailure(data []byte, stderr io.Writer) error {
	output := newMachineReadableOutput(stderr, stderr)
	if _, err := output.Write(data); err != nil {
		return err
	}
	return output.flush()
}

func (c *Live) commandRunner() commandRunner {
	if c.runner == nil {
		c.runner = liveRunner{}
	}
	return c.runner
}

func packerEnvironment(variables map[string]string) []string {
	keys := make([]string, 0, len(variables))
	for key := range variables {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, "PKR_VAR_"+key+"="+variables[key])
	}
	return result
}

func parseInspection(output string) (Recipe, error) {
	values := map[string]string{}
	observedUI := false
	for _, record := range strings.Split(output, "\n") {
		payload, ok := inspectionPayload(record)
		if !ok {
			continue
		}
		observedUI = true
		for _, line := range strings.Split(payload, "\n") {
			name, value, ok := strings.Cut(strings.TrimSpace(line), ":")
			if !ok {
				continue
			}
			name = strings.TrimSpace(name)
			field, recognized := recipeLocal(name)
			if !recognized {
				continue
			}
			if _, found := values[field]; found {
				return Recipe{}, recipeValueError(field, errors.New("field appeared more than once"))
			}
			decoded, err := strconv.Unquote(strings.TrimSpace(value))
			if err != nil {
				return Recipe{}, recipeValueError(field, err)
			}
			values[field] = decoded
		}
	}
	if !observedUI {
		return Recipe{}, &RecipeError{Problem: RecipeMalformedOutput, Cause: errors.New("packer inspect returned no recognized UI records")}
	}
	parent, hasParent := values["vm_from"]
	if parent != strings.TrimSpace(parent) || (hasParent && parent == "") {
		return Recipe{}, recipeValueError("vm_from", errors.New("value must be a non-empty trimmed string"))
	}
	format, err := nonEmptyRecipeValue(values, "vm_format", "qcow2")
	if err != nil {
		return Recipe{}, err
	}
	architecture, err := nonEmptyRecipeValue(values, "vm_arch", "x86_64")
	if err != nil {
		return Recipe{}, err
	}
	cpus, err := positiveRecipeInteger(values, 2, "vm_cpus")
	if err != nil {
		return Recipe{}, err
	}
	memoryMiB, err := positiveRecipeInteger(values, 2048, "vm_memory_mib")
	if err != nil {
		return Recipe{}, err
	}
	bootOnce := values["vm_boot_once"]
	if bootOnce != "" && bootOnce != "network" {
		return Recipe{}, recipeValueError("vm_boot_once", errors.New("value must be \"network\" or empty"))
	}
	_, hasProbes := values["vm_probes"]
	return Recipe{
		Parent: parent, Format: format, Architecture: architecture,
		CPUModel: values["vm_cpu_model"], CPUs: cpus, MemoryMiB: memoryMiB,
		BootOnceNetwork: bootOnce == "network", SSHUser: values["vm_ssh_user"],
		ProbeRegistration: values["vm_probes"], HasProbes: hasProbes,
	}, nil
}

func recipeLocal(name string) (string, bool) {
	field := strings.TrimPrefix(name, "local.")
	switch field {
	case "vm_from", "vm_format", "vm_arch", "vm_cpu_model", "vm_cpus", "vm_memory_mib", "vm_boot_once", "vm_ssh_user", "vm_probes":
		return field, true
	default:
		return "", false
	}
}

func recipeValueError(field string, cause error) error {
	problem := RecipeInvalidMetadata
	if field == "vm_from" {
		problem = RecipeInvalidParent
	}
	return &RecipeError{Problem: problem, Field: "local." + field, Cause: cause}
}

func positiveRecipeInteger(values map[string]string, fallback int, field string) (int, error) {
	raw, found := values[field]
	if !found {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return 0, recipeValueError(field, errors.New("value must be a positive integer"))
	}
	return value, nil
}

func nonEmptyRecipeValue(values map[string]string, field, fallback string) (string, error) {
	value, found := values[field]
	if !found {
		return fallback, nil
	}
	if value == "" || value != strings.TrimSpace(value) {
		return "", recipeValueError(field, errors.New("value must be a non-empty trimmed string"))
	}
	return value, nil
}

func inspectionPayload(record string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(record), ",", 5)
	if len(parts) != 5 || parts[2] != "ui" || (parts[3] != "say" && parts[3] != "message") {
		return "", false
	}
	payload := strings.NewReplacer("%!(PACKER_COMMA)", ",", `\n`, "\n", `\r`, "\r").Replace(parts[4])
	return payload, true
}

type machineArtifact struct {
	target        string
	index         int
	files         map[string]string
	expectedFiles *int
	complete      bool
}

type machineReadableOutput struct {
	stdout    io.Writer
	stderr    io.Writer
	pending   []byte
	artifacts map[string]*machineArtifact
	parseErr  error
	writeErr  error
}

func newMachineReadableOutput(stdout, stderr io.Writer) *machineReadableOutput {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	return &machineReadableOutput{stdout: stdout, stderr: stderr, artifacts: map[string]*machineArtifact{}}
}

func (o *machineReadableOutput) Write(data []byte) (int, error) {
	written := len(data)
	o.pending = append(o.pending, data...)
	for {
		index := bytes.IndexByte(o.pending, '\n')
		if index < 0 {
			break
		}
		o.consume(string(o.pending[:index]))
		o.pending = o.pending[index+1:]
	}
	return written, o.writeErr
}

func (o *machineReadableOutput) flush() error {
	if len(o.pending) != 0 {
		o.consume(string(o.pending))
		o.pending = nil
	}
	return o.writeErr
}

func (o *machineReadableOutput) Artifact(directory string) (Artifact, error) {
	if err := o.flush(); err != nil {
		return Artifact{}, err
	}
	if o.parseErr != nil {
		return Artifact{}, &ArtifactError{Problem: ArtifactMalformedOutput, Cause: o.parseErr}
	}
	finalByTarget := map[string]*machineArtifact{}
	for _, artifact := range o.artifacts {
		if !artifact.complete {
			return Artifact{}, &ArtifactError{Problem: ArtifactMalformedOutput, Cause: errors.New("packer artifact record did not end")}
		}
		if artifact.expectedFiles != nil && *artifact.expectedFiles != len(artifact.files) {
			return Artifact{}, &ArtifactError{Problem: ArtifactMalformedOutput, Cause: errors.New("packer artifact file count does not match its records")}
		}
		if len(artifact.files) == 0 {
			continue
		}
		if current := finalByTarget[artifact.target]; current == nil || artifact.index > current.index {
			finalByTarget[artifact.target] = artifact
		}
	}
	if len(finalByTarget) == 0 {
		return Artifact{}, &ArtifactError{Problem: ArtifactNotFound}
	}
	if len(finalByTarget) != 1 {
		return Artifact{}, &ArtifactError{Problem: ArtifactMultiple}
	}
	var selected *machineArtifact
	for _, selected = range finalByTarget {
	}
	if len(selected.files) != 1 {
		return Artifact{}, &ArtifactError{Problem: ArtifactMultipleFiles}
	}
	var path string
	for _, path = range selected.files {
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(directory, filepath.FromSlash(path))
	}
	return Artifact{DiskPath: filepath.Clean(path)}, nil
}

func (o *machineReadableOutput) consume(line string) {
	parts := strings.SplitN(strings.TrimSpace(line), ",", 7)
	if len(parts) < 3 {
		return
	}
	switch parts[2] {
	case "ui":
		if len(parts) < 5 {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer UI record has too few fields"))
			return
		}
		destination := o.stdout
		if parts[3] == "error" {
			destination = o.stderr
		}
		payload := decodeMachineReadableValue(parts[4])
		if !strings.HasSuffix(payload, "\n") {
			payload += "\n"
		}
		if _, err := io.WriteString(destination, payload); err != nil {
			o.writeErr = errors.Join(o.writeErr, err)
		}
	case "artifact":
		o.consumeArtifact(parts)
	}
}

func (o *machineReadableOutput) consumeArtifact(parts []string) {
	if len(parts) < 5 || parts[1] == "" || parts[3] == "" {
		o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact record has too few fields"))
		return
	}
	index, err := strconv.Atoi(parts[3])
	if err != nil || index < 0 {
		o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact index is invalid"))
		return
	}
	key := parts[1] + "\x00" + parts[3]
	artifact := o.artifacts[key]
	if artifact == nil {
		artifact = &machineArtifact{target: parts[1], index: index, files: map[string]string{}}
		o.artifacts[key] = artifact
	}
	switch parts[4] {
	case "files-count":
		if len(parts) != 6 || artifact.expectedFiles != nil {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact file count record is invalid"))
			return
		}
		count, err := strconv.Atoi(parts[5])
		if err != nil || count < 0 {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact file count is invalid"))
			return
		}
		artifact.expectedFiles = &count
	case "file":
		if len(parts) != 7 || parts[5] == "" || parts[6] == "" {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact file record is invalid"))
			return
		}
		if fileIndex, err := strconv.Atoi(parts[5]); err != nil || fileIndex < 0 {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact file index is invalid"))
			return
		}
		path := decodeMachineReadableValue(parts[6])
		if previous, exists := artifact.files[parts[5]]; exists && previous != path {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact file record is repeated"))
			return
		}
		artifact.files[parts[5]] = path
	case "end":
		if len(parts) != 5 || artifact.complete {
			o.parseErr = errors.Join(o.parseErr, errors.New("packer artifact end record is repeated"))
			return
		}
		artifact.complete = true
	}
}

func decodeMachineReadableValue(value string) string {
	return strings.NewReplacer("%!(PACKER_COMMA)", ",", `\n`, "\n", `\r`, "\r").Replace(value)
}
