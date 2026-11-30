// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package buildinfo

import (
	"strings"
	"testing"
)

func TestDevelopmentVersionIsPrerelease(t *testing.T) {
	if developmentVersion != "1.0.0-dev" {
		t.Fatalf("developmentVersion = %q, want %q", developmentVersion, "1.0.0-dev")
	}
	if !strings.Contains(developmentVersion, "-") {
		t.Fatalf("developmentVersion = %q, want a semantic-version prerelease", developmentVersion)
	}
}

func TestCurrentNormalizesLinkedBuildMetadata(t *testing.T) {
	previousVersion, previousRevision := Version, Revision
	previousBuildTime, previousDirty := BuildTime, Dirty
	t.Cleanup(func() {
		Version, Revision = previousVersion, previousRevision
		BuildTime, Dirty = previousBuildTime, previousDirty
	})

	Version, Revision = " 1.0.0-rc.1 ", " abc123 "
	BuildTime, Dirty = " 2026-08-22T12:00:00Z ", "FALSE"
	got := Current()
	if got.Version != "1.0.0-rc.1" || got.Revision != "abc123" || got.BuildTime != "2026-08-22T12:00:00Z" {
		t.Fatalf("Current() = %#v", got)
	}
	if got.Dirty == nil || *got.Dirty {
		t.Fatalf("Current().Dirty = %#v, want false", got.Dirty)
	}
}

func TestCurrentKeepsUnknownDirtyState(t *testing.T) {
	previousVersion, previousRevision := Version, Revision
	previousBuildTime, previousDirty := BuildTime, Dirty
	t.Cleanup(func() {
		Version, Revision = previousVersion, previousRevision
		BuildTime, Dirty = previousBuildTime, previousDirty
	})

	Version, Revision, BuildTime, Dirty = "", "", "", "not-recorded"
	got := Current()
	if got.Version != "unknown" || got.Revision != "unknown" || got.BuildTime != "unknown" {
		t.Fatalf("Current() = %#v", got)
	}
	if got.Dirty != nil {
		t.Fatalf("Current().Dirty = %#v, want nil", got.Dirty)
	}
}
