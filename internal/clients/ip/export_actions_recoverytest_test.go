// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package ip

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/action"
)

type actionRecorder struct {
	descriptions []string
	failAfter    string
	err          error
}

func (r *actionRecorder) Before(_ context.Context, description string) error {
	r.descriptions = append(r.descriptions, description)
	return nil
}

func (r *actionRecorder) After(_ context.Context, description string, _ action.Outcome) error {
	if description == r.failAfter {
		return r.err
	}
	return nil
}

func TestLivePublishExportEmitsActionsAtIndividualEffects(t *testing.T) {
	runner := &recordingCommandRunner{}
	client := &Live{
		runner: runner,
		enter: func(_ context.Context, _ int) (int, func() error, error) {
			return 5252, func() error { return nil }, nil
		},
	}
	recorder := &actionRecorder{}
	ctx := action.WithController(t.Context(), recorder)
	export := Export{
		HostInterface: "vmxhost", NetworkInterface: "vmxpeer",
		HostMAC: "02:00:00:00:00:01", Bridge: "vmbtest",
		Alias: "vm-export:test", MTU: 1500,
	}
	if err := client.PublishExport(ctx, 4242, export); err != nil {
		t.Fatal(err)
	}
	want := []string{
		DescribeExportCreateVeth,
		DescribeExportEnterNamespace,
		DescribeExportIdentifyHost,
		DescribeExportMovePeer,
		DescribeExportIdentifyPeer,
		DescribeExportAttachPeer,
		DescribeExportEnableHost,
		DescribeExportLeaveNamespace,
	}
	got := recorder.descriptions
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("action descriptions = %#v, want %#v", got, want)
	}
}

func TestLivePublishExportRollsBackAfterCreateAcknowledgementIsLost(t *testing.T) {
	runner := &recordingCommandRunner{}
	client := &Live{runner: runner}
	injected := errors.New("create acknowledgement lost")
	recorder := &actionRecorder{failAfter: DescribeExportCreateVeth, err: injected}
	export := Export{
		HostInterface: "vmxhost", NetworkInterface: "vmxpeer",
		HostMAC: "02:00:00:00:00:01", MTU: 1500,
	}
	err := client.PublishExport(action.WithController(t.Context(), recorder), 4242, export)
	if !errors.Is(err, injected) {
		t.Fatalf("PublishExport() error = %v", err)
	}
	if len(runner.specs) != 2 {
		t.Fatalf("commands = %#v", runner.specs)
	}
	if runner.specs[0].Operation != "create network export" ||
		runner.specs[1].Operation != "rollback network export" ||
		strings.Join(runner.specs[1].Arguments, " ") != "link delete vmxhost" {
		t.Fatalf("commands = %#v", runner.specs)
	}
	wantActions := []string{DescribeExportCreateVeth, DescribeExportRollback}
	gotActions := recorder.descriptions
	if !reflect.DeepEqual(gotActions, wantActions) {
		t.Fatalf("actions = %#v, want %#v", gotActions, wantActions)
	}
}
