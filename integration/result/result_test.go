// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package result

import (
	"os"
	"path/filepath"
	"testing"
)

func writeVersion(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "version.json")
	if err := os.WriteFile(path, []byte(`{"version":"1.0.0","revision":"abc","dirty":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRecordAndSummaryRoundTrip(t *testing.T) {
	directory := t.TempDir()
	version := writeVersion(t)
	record, err := BuildRecord(RecordInput{
		RunID: "run-1", SourceRevision: "abc", VMVersionFile: version,
		BaseName: "ubuntu-24.04", BaseReference: "nvcr.io/team/base:immutable",
		ImageIdentity: "sha256:image", Test: "simple-pxe", Topology: "nested-l2",
		Acceleration: "nested-kvm", StartedAt: "2026-08-22T12:00:00Z",
		FinishedAt: "2026-08-22T12:01:00Z", Result: "passed", CleanupResult: "passed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(filepath.Join(directory, "ubuntu-24.04--simple-pxe.json"), record); err != nil {
		t.Fatal(err)
	}
	summary, err := BuildSummary(directory, SummaryInput{
		RunID: "run-1", SourceRevision: "abc", VMVersionFile: version,
		SelectedBases: []string{"ubuntu-24.04"}, SelectedTests: []string{"simple-pxe"},
		StartedAt: "2026-08-22T12:00:00Z", FinishedAt: "2026-08-22T12:02:00Z", Result: "passed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Records) != 1 || summary.Records[0].Base.ImageIdentity != "sha256:image" {
		t.Fatalf("summary records = %#v", summary.Records)
	}
	path := filepath.Join(directory, "manifest.json")
	if err := WriteSummary(path, summary); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("manifest mode = %o, want 600", info.Mode().Perm())
	}
}

func TestBuildRecordRejectsFailedResultWithoutPhase(t *testing.T) {
	_, err := BuildRecord(RecordInput{
		RunID: "run-1", SourceRevision: "abc", VMVersionFile: writeVersion(t),
		BaseName: "base", BaseReference: "reference", ImageIdentity: "identity",
		Test: "test", Topology: "nested-l2", Acceleration: "nested-kvm",
		StartedAt: "2026-08-22T12:00:00Z", FinishedAt: "2026-08-22T12:01:00Z",
		Result: "failed", CleanupResult: "passed",
	})
	if err == nil {
		t.Fatal("BuildRecord() accepted a failed result without a phase")
	}
}

func TestPassedSummaryRejectsFailedRecord(t *testing.T) {
	directory := t.TempDir()
	version := writeVersion(t)
	record, err := BuildRecord(RecordInput{
		RunID: "run-1", SourceRevision: "abc", VMVersionFile: version,
		BaseName: "base", BaseReference: "reference", ImageIdentity: "identity",
		Test: "test", Topology: "nested-l2", Acceleration: "nested-kvm",
		StartedAt: "2026-08-22T12:00:00Z", FinishedAt: "2026-08-22T12:01:00Z",
		Result: "failed", FailedPhase: "validate", CleanupResult: "passed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(filepath.Join(directory, "record.json"), record); err != nil {
		t.Fatal(err)
	}
	_, err = BuildSummary(directory, SummaryInput{
		RunID: "run-1", SourceRevision: "abc", VMVersionFile: version,
		StartedAt: "2026-08-22T12:00:00Z", FinishedAt: "2026-08-22T12:02:00Z", Result: "passed",
	})
	if err == nil {
		t.Fatal("BuildSummary() accepted a failed record in a passed run")
	}
}
