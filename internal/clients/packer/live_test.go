// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package packer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type recordingRunner struct {
	specs  []subprocess.Spec
	errAt  int
	err    error
	output string
}

type commandRunnerFunc func(context.Context, subprocess.Spec) error

func (f commandRunnerFunc) Run(ctx context.Context, spec subprocess.Spec) error { return f(ctx, spec) }

func (r *recordingRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	if r.errAt == len(r.specs) {
		return r.err
	}
	if r.output != "" && spec.Stdout != nil {
		_, _ = io.WriteString(spec.Stdout, r.output)
	}
	return nil
}

func TestLiveInspectsRecipeParent(t *testing.T) {
	directory := t.TempDir()
	var stderr bytes.Buffer
	runner := &recordingRunner{output: `1000,,ui,say,Packer Inspect: HCL2 mode\n\n> local-variables:\n\n  local.vm_from: "library/ubuntu-26.04-amd64"\n  local.vm_format: "raw"\n  local.vm_arch: "aarch64"\n  local.vm_cpu_model: "max"\n  local.vm_cpus: "4"\n  local.vm_memory_mib: "4096"\n  local.vm_boot_once: "network"\n  local.vm_ssh_user: "ubuntu"\n  local.vm_probes: "{\"version\":1}"` + "\n"}
	recipe, err := (&Live{stderr: &stderr, runner: runner}).Inspect(t.Context(), InspectRequest{Directory: directory, Variables: map[string]string{"arch": "aarch64"}})
	if err != nil {
		t.Fatal(err)
	}
	if recipe.Parent != "library/ubuntu-26.04-amd64" || recipe.Format != "raw" || recipe.Architecture != "aarch64" || recipe.CPUModel != "max" || recipe.CPUs != 4 || recipe.MemoryMiB != 4096 || !recipe.BootOnceNetwork || recipe.SSHUser != "ubuntu" || !recipe.HasProbes || recipe.ProbeRegistration != `{"version":1}` {
		t.Fatalf("recipe = %#v", recipe)
	}
	if len(runner.specs) != 1 {
		t.Fatalf("specs = %#v", runner.specs)
	}
	spec := runner.specs[0]
	if spec.Operation != "packer inspect" || spec.Executable != "packer" || !reflect.DeepEqual(spec.Arguments, []string{"inspect", "-machine-readable", Entrypoint}) || !reflect.DeepEqual(spec.Environment, []string{"PKR_VAR_arch=aarch64"}) || spec.Directory != directory || spec.Stderr != &stderr {
		t.Fatalf("spec = %#v", spec)
	}
}

func TestInspectionTreatsMissingParentAsScratchRecipe(t *testing.T) {
	recipe, err := parseInspection("1000,,ui,say,Packer Inspect: HCL2 mode\n")
	if err != nil || recipe.Parent != "" || recipe.Format != "qcow2" || recipe.Architecture != "x86_64" || recipe.CPUs != 2 || recipe.MemoryMiB != 2048 {
		t.Fatalf("recipe = %#v, %v", recipe, err)
	}
}

func TestInspectionRejectsUnrecognizedMachineOutput(t *testing.T) {
	_, err := parseInspection("1000,,future,record\n")
	var recipe *RecipeError
	if !errors.As(err, &recipe) || recipe.Problem != RecipeMalformedOutput {
		t.Fatalf("error = %v", err)
	}
}

func TestInspectionRejectsNonliteralOrRepeatedParent(t *testing.T) {
	for name, output := range map[string]string{
		"nonliteral": "1000,,ui,say,local.vm_from: local.other\n",
		"empty":      "1000,,ui,say,local.vm_from: \"\"\n",
		"whitespace": "1000,,ui,say,local.vm_from: \" library/base \"\n",
		"repeated":   `1000,,ui,say,local.vm_from: "base/one"\nlocal.vm_from: "base/two"` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseInspection(output)
			var recipe *RecipeError
			if !errors.As(err, &recipe) || recipe.Problem != RecipeInvalidParent {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestInspectionRejectsInvalidRuntimeMetadata(t *testing.T) {
	for name, output := range map[string]string{
		"nonliteral":       "1000,,ui,say,local.vm_arch: var.arch\n",
		"empty arch":       "1000,,ui,say,local.vm_arch: \"\"\n",
		"nonpositive CPUs": `1000,,ui,say,local.vm_cpus: "0"` + "\n",
		"empty CPUs":       `1000,,ui,say,local.vm_cpus: ""` + "\n",
		"invalid boot":     `1000,,ui,say,local.vm_boot_once: "always"` + "\n",
		"repeated":         `1000,,ui,say,local.vm_arch: "x86_64"\nlocal.vm_arch: "aarch64"` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseInspection(output)
			var recipe *RecipeError
			if !errors.As(err, &recipe) || recipe.Problem != RecipeInvalidMetadata {
				t.Fatalf("error = %v, recipe = %#v", err, recipe)
			}
		})
	}
}

func TestLiveClassifiesInspectStage(t *testing.T) {
	cause := errors.New("template rejected")
	_, err := (&Live{runner: &recordingRunner{errAt: 1, err: cause}}).Inspect(t.Context(), InspectRequest{Directory: t.TempDir()})
	var command *CommandError
	if !errors.As(err, &command) || command.Stage != StageInspect || !errors.Is(err, cause) {
		t.Fatalf("error = %v, command = %#v", err, command)
	}
}

func TestLiveBuildsExactCommandsAndEnvironment(t *testing.T) {
	directory := t.TempDir()
	var stdout, stderr bytes.Buffer
	runner := &recordingRunner{output: "1000,qemu.test,artifact,0,file,0,output/disk.qcow2\n1000,qemu.test,artifact,0,end\n"}
	client := &Live{stdout: &stdout, stderr: &stderr, runner: runner}
	artifact, err := client.Build(t.Context(), BuildRequest{Directory: directory, Variables: map[string]string{"z": "last", "a": "first"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.specs) != 2 {
		t.Fatalf("specs = %#v", runner.specs)
	}
	if spec := runner.specs[0]; spec.Operation != "packer init" || !reflect.DeepEqual(spec.Arguments, []string{"init", Entrypoint}) || spec.Stdout != &stdout {
		t.Fatalf("init spec = %#v", spec)
	}
	if spec := runner.specs[1]; spec.Operation != "packer build" || !reflect.DeepEqual(spec.Arguments, []string{"build", "-machine-readable", "-force", Entrypoint}) {
		t.Fatalf("build spec = %#v", spec)
	}
	for _, spec := range runner.specs {
		if spec.Executable != "packer" || spec.Directory != directory || !reflect.DeepEqual(spec.Environment, []string{"PKR_VAR_a=first", "PKR_VAR_z=last"}) || spec.Stderr != &stderr {
			t.Fatalf("spec = %#v", spec)
		}
	}
	if artifact.DiskPath != filepath.Join(directory, "output/disk.qcow2") {
		t.Fatalf("artifact = %#v", artifact)
	}
}

func TestMachineReadableOutputStreamsUIAndSelectsOneArtifactFile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	output := newMachineReadableOutput(&stdout, &stderr)
	_, _ = io.WriteString(output, "1000,qemu.test,ui,say,building%!(PACKER_COMMA) now\\nnext\n")
	_, _ = io.WriteString(output, "1001,qemu.test,ui,error,warning\n1002,qemu.test,artifact,0,file,0,output/disk.qcow2\n1003,qemu.test,artifact,0,end\n")
	artifact, err := output.Artifact("/build")
	if err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "building, now\nnext\n" || stderr.String() != "warning\n" || artifact.DiskPath != "/build/output/disk.qcow2" {
		t.Fatalf("stdout/stderr/artifact = %q / %q / %#v", stdout.String(), stderr.String(), artifact)
	}
}

func TestMachineReadableOutputSelectsFinalFileArtifactFromPostProcessorChain(t *testing.T) {
	var stdout bytes.Buffer
	output := newMachineReadableOutput(&stdout, io.Discard)
	_, _ = io.WriteString(output, "1000,file.workload,artifact,0,builder-id,packer.file\n")
	_, _ = io.WriteString(output, "1000,file.workload,artifact,0,files-count,1\n1000,file.workload,artifact,0,file,0,output/seed\n1000,file.workload,artifact,0,end\n")
	_, _ = io.WriteString(output, "1000,file.workload,artifact,1,files-count,1\n1000,file.workload,artifact,1,file,0,output/seed\n1000,file.workload,artifact,1,end\n")
	_, _ = io.WriteString(output, "1000,file.workload,artifact,2,builder-id,packer.post-processor.artifice\n")
	_, _ = io.WriteString(output, "1000,file.workload,artifact,2,files-count,1\n1000,file.workload,artifact,2,file,0,output/workload.qcow2\n1000,file.workload,artifact,2,end\n")
	artifact, err := output.Artifact("/build")
	if err != nil {
		t.Fatal(err)
	}
	if artifact.DiskPath != "/build/output/workload.qcow2" {
		t.Fatalf("artifact = %#v", artifact)
	}
}

func TestMachineReadableOutputClassifiesArtifactFailures(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		problem ArtifactProblem
	}{
		{name: "missing", problem: ArtifactNotFound},
		{name: "malformed", output: "1000,qemu.test,artifact,0,file\n", problem: ArtifactMalformedOutput},
		{name: "multiple artifacts", output: "1000,qemu.a,artifact,0,file,0,a.qcow2\n1000,qemu.a,artifact,0,end\n1000,qemu.b,artifact,0,file,0,b.qcow2\n1000,qemu.b,artifact,0,end\n", problem: ArtifactMultiple},
		{name: "multiple files", output: "1000,qemu.test,artifact,0,file,0,a.qcow2\n1000,qemu.test,artifact,0,file,1,b.qcow2\n1000,qemu.test,artifact,0,end\n", problem: ArtifactMultipleFiles},
		{name: "wrong file count", output: "1000,qemu.test,artifact,0,files-count,2\n1000,qemu.test,artifact,0,file,0,a.qcow2\n1000,qemu.test,artifact,0,end\n", problem: ArtifactMalformedOutput},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := newMachineReadableOutput(io.Discard, io.Discard)
			_, _ = io.WriteString(output, test.output)
			_, err := output.Artifact("/build")
			var artifact *ArtifactError
			if !errors.As(err, &artifact) || artifact.Problem != test.problem {
				t.Fatalf("error = %v, artifact = %#v", err, artifact)
			}
		})
	}
}

func TestLiveClassifiesBuildStage(t *testing.T) {
	cause := errors.New("template rejected")
	runner := &recordingRunner{errAt: 2, err: cause}
	_, err := (&Live{runner: runner}).Build(t.Context(), BuildRequest{Directory: t.TempDir()})
	var command *CommandError
	if !errors.As(err, &command) || command.Stage != StageBuild || !errors.Is(err, cause) {
		t.Fatalf("error = %v, command = %#v", err, command)
	}
}

func TestLiveFailedInspectionStreamsMachineReadableDiagnostics(t *testing.T) {
	cause := errors.New("exit status 1")
	var stdout, stderr bytes.Buffer
	runner := commandRunnerFunc(func(_ context.Context, spec subprocess.Spec) error {
		if _, err := io.WriteString(spec.Stderr, "nested stderr\n"); err != nil {
			return err
		}
		if _, err := io.WriteString(spec.Stdout, "1000,,ui,error,recipe rejected\\nmissing source"); err != nil {
			return err
		}
		return cause
	})
	_, err := (&Live{stdout: &stdout, stderr: &stderr, runner: runner}).Inspect(t.Context(), InspectRequest{Directory: t.TempDir()})
	var command *CommandError
	if !errors.Is(err, cause) || !errors.As(err, &command) || command.Stage != StageInspect || !reflect.DeepEqual(command.Arguments, []string{"inspect", "-machine-readable", Entrypoint}) {
		t.Fatalf("inspection failure = %v, command = %#v", err, command)
	}
	if stdout.Len() != 0 || stderr.String() != "nested stderr\nrecipe rejected\nmissing source\n" {
		t.Fatalf("stdout/stderr = %q / %q", stdout.String(), stderr.String())
	}
}

func TestLiveFailedBuildFlushesFinalDiagnostic(t *testing.T) {
	cause := errors.New("exit status 1")
	var stdout, stderr bytes.Buffer
	runner := commandRunnerFunc(func(_ context.Context, spec subprocess.Spec) error {
		if spec.Operation == "packer init" {
			return nil
		}
		if _, err := io.WriteString(spec.Stdout, "1000,qemu.test,ui,say,provisioning\n1001,qemu.test,ui,error,guest command failed"); err != nil {
			return err
		}
		return cause
	})
	_, err := (&Live{stdout: &stdout, stderr: &stderr, runner: runner}).Build(t.Context(), BuildRequest{Directory: t.TempDir()})
	var command *CommandError
	if !errors.Is(err, cause) || !errors.As(err, &command) || command.Stage != StageBuild || !reflect.DeepEqual(command.Arguments, []string{"build", "-machine-readable", "-force", Entrypoint}) {
		t.Fatalf("build failure = %v, command = %#v", err, command)
	}
	if stdout.String() != "provisioning\n" || stderr.String() != "guest command failed\n" {
		t.Fatalf("stdout/stderr = %q / %q", stdout.String(), stderr.String())
	}
}

type failingOutput struct{ err error }

func (w failingOutput) Write([]byte) (int, error) { return 0, w.err }

func TestLiveFailedBuildPreservesDiagnosticWriteFailure(t *testing.T) {
	commandFailure := errors.New("exit status 1")
	outputFailure := errors.New("client disconnected")
	runner := commandRunnerFunc(func(_ context.Context, spec subprocess.Spec) error {
		if spec.Operation == "packer init" {
			return nil
		}
		if _, err := io.WriteString(spec.Stdout, "1000,qemu.test,ui,error,guest command failed"); err != nil {
			return err
		}
		return commandFailure
	})
	_, err := (&Live{stdout: io.Discard, stderr: failingOutput{err: outputFailure}, runner: runner}).Build(t.Context(), BuildRequest{Directory: t.TempDir()})
	if !errors.Is(err, commandFailure) || !errors.Is(err, outputFailure) {
		t.Fatalf("build failure = %v, want original command and output failures", err)
	}
}

func TestLiveFailedInspectionPreservesDiagnosticWriteFailure(t *testing.T) {
	commandFailure := errors.New("exit status 1")
	outputFailure := errors.New("client disconnected")
	runner := commandRunnerFunc(func(_ context.Context, spec subprocess.Spec) error {
		if _, err := io.WriteString(spec.Stdout, "1000,,ui,error,recipe rejected\n"); err != nil {
			return err
		}
		return commandFailure
	})
	_, err := (&Live{stderr: failingOutput{err: outputFailure}, runner: runner}).Inspect(t.Context(), InspectRequest{Directory: t.TempDir()})
	if !errors.Is(err, commandFailure) || !errors.Is(err, outputFailure) {
		t.Fatalf("inspection failure = %v, want original command and output failures", err)
	}
}

func TestLiveFailedBuildCapturesOutputWithoutDebugOptIn(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = init ]; then exit 0; fi\nprintf '1000,qemu.test,ui,error,guest command failed\\n'\nprintf 'nested stderr\\n' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "packer"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv(subprocess.DebugDirectoryEnvironment, "")
	_, err := NewLive(io.Discard, io.Discard).Build(t.Context(), BuildRequest{Directory: t.TempDir()})
	var failure *subprocess.Failure
	if !errors.As(err, &failure) || failure.LogPath != "" || !strings.Contains(failure.Output, "guest command failed") || !strings.Contains(failure.Output, "nested stderr") {
		t.Fatalf("build failure = %v, subprocess = %#v", err, failure)
	}
}

func TestLiveClassifiesMissingExecutableAndPreservesDebugArtifact(t *testing.T) {
	directory := t.TempDir()
	debugDirectory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(subprocess.DebugDirectoryEnvironment, debugDirectory)
	t.Setenv("PATH", t.TempDir())
	_, err := NewLive(nil, nil).Build(t.Context(), BuildRequest{Directory: directory})
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("error = %v, want ErrNotInstalled", err)
	}
	var failure *subprocess.Failure
	if !errors.As(err, &failure) || failure.LogPath == "" {
		t.Fatalf("error = %v, failure = %#v", err, failure)
	}
	data, readErr := os.ReadFile(failure.LogPath)
	if readErr != nil || !strings.Contains(string(data), "operation: packer init") || strings.Contains(string(data), "PKR_VAR_") {
		t.Fatalf("debug log = %q, %v", data, readErr)
	}
}
