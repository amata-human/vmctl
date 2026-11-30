// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package librarybuilder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type Live struct {
	stdout io.Writer
	stderr io.Writer
	runner commandRunner
}

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
	Output(context.Context, subprocess.Spec) ([]byte, error)
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}

func (liveRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	return subprocess.Output(ctx, spec)
}

var (
	missingArtifact = regexp.MustCompile(`(?i)manifest unknown|not found|does not exist|no such manifest`)
	manifestDigest  = regexp.MustCompile(`(?m)^Digest:[[:space:]]+(sha256:[0-9a-f]{64})[[:space:]]*$`)
)

var _ Client = (*Live)(nil)

func NewLive(stdout, stderr io.Writer) *Live {
	return &Live{stdout: stdout, stderr: stderr, runner: liveRunner{}}
}

func (c *Live) Run(ctx context.Context, summary, executable string, arguments ...string) error {
	err := c.commandRunner().Run(ctx, subprocess.Spec{
		Operation: "library builder command", Executable: executable,
		Arguments: arguments, Stdout: c.stdout, Stderr: c.stderr,
	})
	if err == nil {
		return nil
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: summary,
		Fields: []diagnostic.Field{{Label: "command", Value: executable}}, Cause: err,
	}
}

func (c *Live) ResolveArtifact(ctx context.Context, reference string) (Artifact, error) {
	output, err := c.commandRunner().Output(ctx, subprocess.Spec{
		Operation: "inspect library artifact", Executable: "docker",
		Arguments: []string{"buildx", "imagetools", "inspect", reference},
	})
	if err != nil {
		var failure *subprocess.Failure
		if errors.As(err, &failure) && missingArtifact.MatchString(failure.Output) {
			return Artifact{Found: false}, nil
		}
		cause := err
		if errors.As(err, &failure) && strings.TrimSpace(failure.Output) != "" {
			cause = fmt.Errorf("%s: %w", strings.TrimSpace(failure.Output), err)
		}
		return Artifact{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "reusable-library registry artifact could not be inspected",
			Fields: []diagnostic.Field{{Label: "remote reference", Value: reference}}, Cause: cause,
		}
	}
	match := manifestDigest.FindSubmatch(output)
	if len(match) != 2 {
		return Artifact{}, &diagnostic.Error{
			Code: diagnostic.CodeCorrupt, Summary: "reusable-library registry returned an invalid manifest digest",
			Fields: []diagnostic.Field{{Label: "remote reference", Value: reference}, {Label: "observed digest", Value: "missing"}},
		}
	}
	return Artifact{Digest: string(match[1]), Found: true}, nil
}

func (c *Live) commandRunner() commandRunner {
	if c.runner == nil {
		c.runner = liveRunner{}
	}
	return c.runner
}
