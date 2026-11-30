// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/packer"
)

func TestClientRecordsBuildAndArtifact(t *testing.T) {
	artifact := packer.Artifact{DiskPath: "/output/disk.qcow2"}
	client := New(artifact)
	request := packer.BuildRequest{Directory: "/build", Variables: map[string]string{"release": "stable"}}
	got, err := client.Build(t.Context(), request)
	if err != nil || got != artifact {
		t.Fatalf("Build = %#v, %v", got, err)
	}
	actions := client.Actions()
	if len(actions) != 1 || actions[0].Operation != packer.OperationBuild || actions[0].Request.Directory != "/build" || actions[0].Request.Variables["release"] != "stable" {
		t.Fatalf("actions = %#v", actions)
	}
	if client.Artifacts()["/build"] != artifact {
		t.Fatalf("artifacts = %#v", client.Artifacts())
	}
}

func TestClientInspectsConfiguredRecipeWithoutRecordingMutation(t *testing.T) {
	client := New(packer.Artifact{})
	client.SetRecipe("/build", packer.Recipe{Parent: "library/base"})
	recipe, err := client.Inspect(t.Context(), packer.InspectRequest{Directory: "/build"})
	if err != nil || recipe.Parent != "library/base" {
		t.Fatalf("Inspect = %#v, %v", recipe, err)
	}
	if actions := client.Actions(); len(actions) != 0 {
		t.Fatalf("read-only inspection recorded mutation actions: %#v", actions)
	}
}

func TestClientInjectsFailuresBeforeAndAfterEffects(t *testing.T) {
	before := errors.New("build rejected")
	after := errors.New("build result ambiguous")
	client := New(packer.Artifact{DiskPath: "/output/disk.qcow2"})
	client.AddFault(Fault{Occurrence: 1, Point: BeforeEffect, Err: before})
	client.AddFault(Fault{Occurrence: 2, Point: AfterEffect, Err: after})
	if _, err := client.Build(t.Context(), packer.BuildRequest{Directory: "/first"}); !errors.Is(err, before) {
		t.Fatalf("first error = %v", err)
	}
	if _, ok := client.Artifacts()["/first"]; ok {
		t.Fatal("before-effect fault recorded an artifact")
	}
	if _, err := client.Build(t.Context(), packer.BuildRequest{Directory: "/second"}); !errors.Is(err, after) {
		t.Fatalf("second error = %v", err)
	}
	if _, ok := client.Artifacts()["/second"]; !ok {
		t.Fatal("after-effect fault did not preserve the artifact")
	}
}
