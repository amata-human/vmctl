// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package packer isolates Packer execution and machine-readable output behind
// a semantic interface. Callers request an image build; only this package
// knows Packer commands, environment variables, and output records.
package packer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	Entrypoint = "Image.pkr.hcl"
)

type Client interface {
	Inspect(context.Context, InspectRequest) (Recipe, error)
	Build(context.Context, BuildRequest) (Artifact, error)
}

type InspectRequest struct {
	Directory string
	Variables map[string]string
}

// Recipe is image metadata owned by Image.pkr.hcl rather than by a caller.
type Recipe struct {
	Parent            string
	Format            string
	Architecture      string
	CPUModel          string
	CPUs              int
	MemoryMiB         int
	BootOnceNetwork   bool
	SSHUser           string
	ProbeRegistration string
	HasProbes         bool
}

type BuildRequest struct {
	Directory string
	Variables map[string]string
}

type Artifact struct {
	DiskPath string
}

type Operation string

const OperationBuild Operation = "packer.build"

type Stage string

const (
	StageInspect    Stage = "inspect"
	StageInitialize Stage = "initialize"
	StageBuild      Stage = "build"
)

type RecipeProblem string

const (
	RecipeMalformedOutput RecipeProblem = "malformed-inspect-output"
	RecipeInvalidParent   RecipeProblem = "invalid-parent"
	RecipeInvalidMetadata RecipeProblem = "invalid-metadata"
)

type RecipeError struct {
	Problem RecipeProblem
	Field   string
	Cause   error
}

func (e *RecipeError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("Packer recipe %s (%s)", e.Problem, e.Field)
	}
	return fmt.Sprintf("Packer recipe %s", e.Problem)
}

func (e *RecipeError) Unwrap() error { return e.Cause }

var ErrNotInstalled = errors.New("packer is not installed")

type CommandError struct {
	Stage      Stage
	Executable string
	Arguments  []string
	Missing    bool
	Cause      error
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("%s with %s: %v", e.Stage, e.Executable, e.Cause)
}

func (e *CommandError) Unwrap() error { return e.Cause }

func (e *CommandError) Is(target error) bool {
	return target == ErrNotInstalled && e.Missing || errors.Is(e.Cause, target)
}

type ArtifactProblem string

const (
	ArtifactMalformedOutput ArtifactProblem = "malformed-output"
	ArtifactNotFound        ArtifactProblem = "not-found"
	ArtifactMultiple        ArtifactProblem = "multiple-artifacts"
	ArtifactMultipleFiles   ArtifactProblem = "multiple-files"
)

type ArtifactError struct {
	Problem ArtifactProblem
	Cause   error
}

func (e *ArtifactError) Error() string {
	return fmt.Sprintf("Packer artifact output %s", e.Problem)
}

func (e *ArtifactError) Unwrap() error { return e.Cause }

type Action struct {
	Sequence  int
	Operation Operation
	Request   BuildRequest
	At        time.Time
}
