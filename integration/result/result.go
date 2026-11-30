// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package result

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	RecordSchema  = "vm.integration.result/v1"
	SummarySchema = "vm.integration.run/v1"
)

type Base struct {
	Name          string `json:"name"`
	Reference     string `json:"reference"`
	ImageIdentity string `json:"imageIdentity"`
}

type Record struct {
	Schema         string          `json:"schema"`
	RunID          string          `json:"runId"`
	SourceRevision string          `json:"sourceRevision"`
	VM             json.RawMessage `json:"vm"`
	Base           Base            `json:"base"`
	Test           string          `json:"test"`
	Topology       string          `json:"topology"`
	Acceleration   string          `json:"acceleration"`
	StartedAt      time.Time       `json:"startedAt"`
	FinishedAt     time.Time       `json:"finishedAt"`
	Result         string          `json:"result"`
	FailedPhase    string          `json:"failedPhase,omitempty"`
	CleanupResult  string          `json:"cleanupResult"`
}

type Summary struct {
	Schema         string          `json:"schema"`
	RunID          string          `json:"runId"`
	SourceRevision string          `json:"sourceRevision"`
	VM             json.RawMessage `json:"vm"`
	SelectedBases  []string        `json:"selectedBases"`
	SelectedTests  []string        `json:"selectedTests"`
	StartedAt      time.Time       `json:"startedAt"`
	FinishedAt     time.Time       `json:"finishedAt"`
	Result         string          `json:"result"`
	Records        []Record        `json:"records"`
}

type RecordInput struct {
	RunID, SourceRevision, VMVersionFile   string
	BaseName, BaseReference, ImageIdentity string
	Test, Topology, Acceleration           string
	StartedAt, FinishedAt                  string
	Result, FailedPhase, CleanupResult     string
}

type SummaryInput struct {
	RunID, SourceRevision, VMVersionFile string
	SelectedBases, SelectedTests         []string
	StartedAt, FinishedAt, Result        string
}

func BuildRecord(input RecordInput) (Record, error) {
	if err := requireValues(map[string]string{
		"run ID": input.RunID, "source revision": input.SourceRevision,
		"base name": input.BaseName, "base reference": input.BaseReference,
		"image identity": input.ImageIdentity, "test": input.Test,
		"topology": input.Topology, "acceleration": input.Acceleration,
		"cleanup result": input.CleanupResult,
	}); err != nil {
		return Record{}, err
	}
	if input.Result != "passed" && input.Result != "failed" {
		return Record{}, fmt.Errorf("result must be passed or failed")
	}
	if input.Result == "passed" && input.FailedPhase != "" {
		return Record{}, fmt.Errorf("a passed result cannot have a failed phase")
	}
	if input.Result == "failed" && input.FailedPhase == "" {
		return Record{}, fmt.Errorf("a failed result must identify its failed phase")
	}
	switch input.CleanupResult {
	case "passed", "failed", "retained", "not-run":
	default:
		return Record{}, fmt.Errorf("cleanup result must be passed, failed, retained, or not-run")
	}
	startedAt, finishedAt, err := parseInterval(input.StartedAt, input.FinishedAt)
	if err != nil {
		return Record{}, err
	}
	version, err := readVersion(input.VMVersionFile)
	if err != nil {
		return Record{}, err
	}
	return Record{
		Schema: RecordSchema, RunID: input.RunID, SourceRevision: input.SourceRevision, VM: version,
		Base: Base{Name: input.BaseName, Reference: input.BaseReference, ImageIdentity: input.ImageIdentity},
		Test: input.Test, Topology: input.Topology, Acceleration: input.Acceleration,
		StartedAt: startedAt, FinishedAt: finishedAt, Result: input.Result,
		FailedPhase: input.FailedPhase, CleanupResult: input.CleanupResult,
	}, nil
}

func WriteRecord(path string, record Record) error {
	if record.Schema != RecordSchema {
		return fmt.Errorf("record schema must be %q", RecordSchema)
	}
	return writeJSON(path, record)
}

func BuildSummary(resultsDirectory string, input SummaryInput) (Summary, error) {
	if err := requireValues(map[string]string{
		"run ID": input.RunID, "source revision": input.SourceRevision,
	}); err != nil {
		return Summary{}, err
	}
	if input.Result != "passed" && input.Result != "failed" {
		return Summary{}, fmt.Errorf("result must be passed or failed")
	}
	startedAt, finishedAt, err := parseInterval(input.StartedAt, input.FinishedAt)
	if err != nil {
		return Summary{}, err
	}
	version, err := readVersion(input.VMVersionFile)
	if err != nil {
		return Summary{}, err
	}
	records, err := readRecords(resultsDirectory, input.RunID)
	if err != nil {
		return Summary{}, err
	}
	if input.Result == "passed" {
		for _, record := range records {
			if record.Result != "passed" {
				return Summary{}, fmt.Errorf("passed run contains failed result for %s/%s", record.Base.Name, record.Test)
			}
		}
	}
	return Summary{
		Schema: SummarySchema, RunID: input.RunID, SourceRevision: input.SourceRevision, VM: version,
		SelectedBases: append([]string(nil), input.SelectedBases...),
		SelectedTests: append([]string(nil), input.SelectedTests...),
		StartedAt:     startedAt, FinishedAt: finishedAt, Result: input.Result, Records: records,
	}, nil
}

func WriteSummary(path string, summary Summary) error {
	if summary.Schema != SummarySchema {
		return fmt.Errorf("summary schema must be %q", SummarySchema)
	}
	return writeJSON(path, summary)
}

func readRecords(directory, runID string) ([]Record, error) {
	paths, err := filepath.Glob(filepath.Join(directory, "*.json"))
	if err != nil {
		return nil, fmt.Errorf("find result records: %w", err)
	}
	sort.Strings(paths)
	records := make([]Record, 0, len(paths))
	for _, path := range paths {
		if filepath.Base(path) == "manifest.json" {
			continue
		}
		file, openErr := os.Open(path) // #nosec G304 -- path comes from a glob constrained to the selected result directory
		if openErr != nil {
			return nil, fmt.Errorf("open result record %s: %w", path, openErr)
		}
		decoder := json.NewDecoder(io.LimitReader(file, 1<<20))
		decoder.DisallowUnknownFields()
		var record Record
		decodeErr := decoder.Decode(&record)
		if decodeErr == nil {
			var trailing any
			if trailingErr := decoder.Decode(&trailing); trailingErr != io.EOF {
				decodeErr = fmt.Errorf("unexpected content after result document")
			}
		}
		closeErr := file.Close()
		if decodeErr != nil || closeErr != nil {
			return nil, fmt.Errorf("read result record %s: %w", path, errors.Join(decodeErr, closeErr))
		}
		if record.Schema != RecordSchema || record.RunID != runID {
			return nil, fmt.Errorf("result record %s does not belong to run %q", path, runID)
		}
		records = append(records, record)
	}
	return records, nil
}

func readVersion(path string) (json.RawMessage, error) {
	content, err := os.ReadFile(path) // #nosec G304 -- path is the explicit version document produced by the acceptance run
	if err != nil {
		return nil, fmt.Errorf("read vm version document: %w", err)
	}
	content = bytes.TrimSpace(content)
	if len(content) == 0 || content[0] != '{' || !json.Valid(content) {
		return nil, fmt.Errorf("vm version document is not a JSON object")
	}
	return append(json.RawMessage(nil), content...), nil
}

func parseInterval(started, finished string) (time.Time, time.Time, error) {
	startedAt, err := time.Parse(time.RFC3339, started)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse start time: %w", err)
	}
	finishedAt, err := time.Parse(time.RFC3339, finished)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse finish time: %w", err)
	}
	if finishedAt.Before(startedAt) {
		return time.Time{}, time.Time{}, fmt.Errorf("finish time precedes start time")
	}
	return startedAt.UTC(), finishedAt.UTC(), nil
}

func requireValues(values map[string]string) error {
	for name, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	return nil
}

func writeJSON(path string, value any) (returnErr error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create result directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".result-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary result: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() {
		if returnErr != nil {
			removeErr := os.Remove(temporaryPath)
			if errors.Is(removeErr, os.ErrNotExist) {
				removeErr = nil
			}
			returnErr = errors.Join(returnErr, removeErr)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return errors.Join(fmt.Errorf("secure temporary result: %w", err), temporary.Close())
	}
	encoder := json.NewEncoder(temporary)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return errors.Join(fmt.Errorf("encode result: %w", err), temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync result: %w", err), temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close result: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish result: %w", err)
	}
	directoryFile, err := os.Open(directory) // #nosec G304 -- directory is the selected acceptance result directory being durably synchronized
	if err != nil {
		return fmt.Errorf("open result directory: %w", err)
	}
	return errors.Join(directoryFile.Sync(), directoryFile.Close())
}
