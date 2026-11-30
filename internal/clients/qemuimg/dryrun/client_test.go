// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/qemuimg"
)

func TestClientRecordsArtifactsAndSemanticActions(t *testing.T) {
	client := New()
	overlay := qemuimg.OverlayRequest{BackingPath: "/images/base.raw", BackingFormat: "raw", Destination: "/machines/node/disk.qcow2", Format: "qcow2"}
	if err := client.CreateOverlay(t.Context(), overlay); err != nil {
		t.Fatal(err)
	}
	convert := qemuimg.ConvertRequest{Source: overlay.Destination, Destination: "/machines/copy/disk.qcow2", Format: "qcow2"}
	if err := client.Convert(t.Context(), convert); err != nil {
		t.Fatal(err)
	}
	artifacts := client.Artifacts()
	if got := artifacts[overlay.Destination]; got.BackingPath != overlay.BackingPath || got.Format != "qcow2" {
		t.Fatalf("overlay artifact = %#v", got)
	}
	if got := artifacts[convert.Destination]; got.Source != convert.Source || got.Format != "qcow2" {
		t.Fatalf("converted artifact = %#v", got)
	}
	actions := client.Actions()
	if len(actions) != 2 || actions[0].Operation != qemuimg.OperationCreateOverlay || actions[1].Operation != qemuimg.OperationConvert {
		t.Fatalf("actions = %#v", actions)
	}
}

func TestClientInjectsFailuresBeforeAndAfterEffects(t *testing.T) {
	before := errors.New("creation rejected")
	after := errors.New("creation result ambiguous")
	client := New()
	client.AddFault(Fault{Operation: qemuimg.OperationCreateOverlay, Occurrence: 1, Point: BeforeEffect, Err: before})
	client.AddFault(Fault{Operation: qemuimg.OperationCreateOverlay, Occurrence: 2, Point: AfterEffect, Err: after})
	first := qemuimg.OverlayRequest{Destination: "/first", Format: "qcow2"}
	if err := client.CreateOverlay(t.Context(), first); !errors.Is(err, before) {
		t.Fatalf("first error = %v", err)
	}
	if _, ok := client.Artifacts()[first.Destination]; ok {
		t.Fatal("before-effect fault created an artifact")
	}
	second := qemuimg.OverlayRequest{Destination: "/second", Format: "qcow2"}
	if err := client.CreateOverlay(t.Context(), second); !errors.Is(err, after) {
		t.Fatalf("second error = %v", err)
	}
	if _, ok := client.Artifacts()[second.Destination]; !ok {
		t.Fatal("after-effect fault did not preserve the artifact")
	}
}
