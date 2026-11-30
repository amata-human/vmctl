// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"errors"
	"testing"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
)

func TestClientRecordsSessionsAndOutcomes(t *testing.T) {
	client := New()
	client.AddOutcome(Outcome{Operation: toolssh.OperationRun, Result: toolssh.Result{ExitCode: 7, Stderr: "failed"}})
	open := toolssh.SessionRequest{MachineID: "node", User: "vm"}
	if err := client.Open(t.Context(), open); err != nil {
		t.Fatal(err)
	}
	run := toolssh.SessionRequest{MachineID: "node", User: "vm", Command: []string{"false"}}
	result, err := client.Run(t.Context(), run)
	if err != nil || result.ExitCode != 7 {
		t.Fatalf("Run = %#v, %v", result, err)
	}
	actions := client.Actions()
	if len(actions) != 2 || actions[0].Operation != toolssh.OperationOpen || actions[1].Operation != toolssh.OperationRun || actions[1].Request.Command[0] != "false" {
		t.Fatalf("actions = %#v", actions)
	}
	if len(client.Sessions()) != 2 {
		t.Fatalf("sessions = %#v", client.Sessions())
	}
}

func TestClientInjectsFailuresBeforeAndAfterEffects(t *testing.T) {
	before := errors.New("session rejected")
	after := errors.New("session result ambiguous")
	client := New()
	client.AddFault(Fault{Operation: toolssh.OperationOpen, Occurrence: 1, Point: BeforeEffect, Err: before})
	client.AddFault(Fault{Operation: toolssh.OperationOpen, Occurrence: 2, Point: AfterEffect, Err: after})
	if err := client.Open(t.Context(), toolssh.SessionRequest{MachineID: "first"}); !errors.Is(err, before) {
		t.Fatalf("first error = %v", err)
	}
	if len(client.Sessions()) != 0 {
		t.Fatal("before-effect fault recorded a session")
	}
	if err := client.Open(t.Context(), toolssh.SessionRequest{MachineID: "second"}); !errors.Is(err, after) {
		t.Fatalf("second error = %v", err)
	}
	if len(client.Sessions()) != 1 || client.Sessions()[0].Request.MachineID != "second" {
		t.Fatalf("sessions = %#v", client.Sessions())
	}
}

func TestClientReturnsInteractiveExitCode(t *testing.T) {
	client := New()
	client.AddOutcome(Outcome{Operation: toolssh.OperationOpen, Result: toolssh.Result{ExitCode: 31}})
	err := client.Open(t.Context(), toolssh.SessionRequest{})
	var exit *toolssh.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 31 {
		t.Fatalf("error = %v, exit = %#v", err, exit)
	}
}
