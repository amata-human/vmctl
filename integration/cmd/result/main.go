// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	resultmodel "github.com/NVIDIA/vmctl/integration/result"
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: vm-integration-result <record|summary> [options]")
		return 2
	}
	var err error
	switch args[0] {
	case "record":
		err = record(args[1:], stderr)
	case "summary":
		err = summary(args[1:], stderr)
	default:
		fmt.Fprintf(stderr, "unknown result command: %s\n", args[0])
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "vm-integration-result: %v\n", err)
		return 1
	}
	return 0
}

func record(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("record", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var output string
	var input resultmodel.RecordInput
	flags.StringVar(&output, "output", "", "result output path")
	flags.StringVar(&input.RunID, "run-id", "", "integration run ID")
	flags.StringVar(&input.SourceRevision, "source-revision", "", "source revision")
	flags.StringVar(&input.VMVersionFile, "vm-version-file", "", "vm version JSON path")
	flags.StringVar(&input.BaseName, "base", "", "execution base name")
	flags.StringVar(&input.BaseReference, "base-reference", "", "execution base source reference")
	flags.StringVar(&input.ImageIdentity, "image-identity", "", "execution base image identity")
	flags.StringVar(&input.Test, "test", "", "test name")
	flags.StringVar(&input.Topology, "topology", "", "test topology")
	flags.StringVar(&input.Acceleration, "acceleration", "", "acceleration mode")
	flags.StringVar(&input.StartedAt, "started-at", "", "RFC3339 start time")
	flags.StringVar(&input.FinishedAt, "finished-at", "", "RFC3339 finish time")
	flags.StringVar(&input.Result, "result", "", "passed or failed")
	flags.StringVar(&input.FailedPhase, "failed-phase", "", "failed phase")
	flags.StringVar(&input.CleanupResult, "cleanup-result", "", "cleanup result")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if output == "" || flags.NArg() != 0 {
		return fmt.Errorf("record requires --output and no positional arguments")
	}
	record, err := resultmodel.BuildRecord(input)
	if err != nil {
		return err
	}
	return resultmodel.WriteRecord(output, record)
}

func summary(args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("summary", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var output, directory, bases, tests string
	var input resultmodel.SummaryInput
	flags.StringVar(&output, "output", "", "summary output path")
	flags.StringVar(&directory, "results-directory", "", "per-cell result directory")
	flags.StringVar(&input.RunID, "run-id", "", "integration run ID")
	flags.StringVar(&input.SourceRevision, "source-revision", "", "source revision")
	flags.StringVar(&input.VMVersionFile, "vm-version-file", "", "vm version JSON path")
	flags.StringVar(&bases, "bases", "", "space-separated selected bases")
	flags.StringVar(&tests, "tests", "", "space-separated selected tests")
	flags.StringVar(&input.StartedAt, "started-at", "", "RFC3339 start time")
	flags.StringVar(&input.FinishedAt, "finished-at", "", "RFC3339 finish time")
	flags.StringVar(&input.Result, "result", "", "passed or failed")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if output == "" || directory == "" || flags.NArg() != 0 {
		return fmt.Errorf("summary requires --output, --results-directory, and no positional arguments")
	}
	input.SelectedBases = strings.Fields(bases)
	input.SelectedTests = strings.Fields(tests)
	summary, err := resultmodel.BuildSummary(directory, input)
	if err != nil {
		return err
	}
	return resultmodel.WriteSummary(output, summary)
}
