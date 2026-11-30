// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/qemu"
)

func TestClientMaintainsRuntimeAndPortState(t *testing.T) {
	client := New(t.TempDir())
	runtime, err := client.Start(t.Context(), qemu.StartRequest{ID: "machine", Name: "node"})
	if err != nil {
		t.Fatal(err)
	}
	target := qemu.Target{ID: "machine", Name: "node", Runtime: runtime}
	forward := qemu.PortForward{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}
	if err := client.PublishPort(t.Context(), target, forward); err != nil {
		t.Fatal(err)
	}
	if err := client.Pause(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	observation, err := client.Observe(t.Context(), target)
	if err != nil || observation.State != qemu.RuntimePaused {
		t.Fatalf("paused observation = %#v, %v", observation, err)
	}
	if err := client.Resume(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	if err := client.UnpublishPort(t.Context(), target, forward); err != nil {
		t.Fatal(err)
	}
	if err := client.Stop(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	observation, err = client.Observe(t.Context(), target)
	if err != nil || observation.State != qemu.RuntimeStopped {
		t.Fatalf("stopped observation = %#v, %v", observation, err)
	}
	actions := client.Actions()
	want := []qemu.Operation{qemu.OperationStart, qemu.OperationPublishPort, qemu.OperationPause, qemu.OperationObserve, qemu.OperationResume, qemu.OperationUnpublishPort, qemu.OperationStop, qemu.OperationObserve}
	if len(actions) != len(want) {
		t.Fatalf("actions = %#v", actions)
	}
	for index := range want {
		if actions[index].Sequence != index+1 || actions[index].Operation != want[index] {
			t.Fatalf("action %d = %#v, want %s", index, actions[index], want[index])
		}
	}
}

func TestScriptedClientConsumesResponsesInMethodOrder(t *testing.T) {
	base := New(t.TempDir())
	runtime, err := base.Start(t.Context(), qemu.StartRequest{ID: "machine", Name: "node"})
	if err != nil {
		t.Fatal(err)
	}
	target := qemu.Target{ID: "machine", Name: "node", Runtime: runtime}
	firstStop := errors.New("first canned stop response")
	var responses []string
	client := NewScripted(base, ResponseScript{
		Stop: []StopResponse{
			func(context.Context, qemu.Target, func(context.Context, qemu.Target) error) error {
				responses = append(responses, "first stop")
				return firstStop
			},
			func(ctx context.Context, target qemu.Target, next func(context.Context, qemu.Target) error) error {
				responses = append(responses, "second stop")
				return next(ctx, target)
			},
		},
		RuntimeState: []RuntimeStateResponse{
			func(context.Context, qemu.Target, func(context.Context, qemu.Target) (qemu.RuntimeState, error)) (qemu.RuntimeState, error) {
				responses = append(responses, "canned runtime state")
				return qemu.RuntimePaused, nil
			},
		},
	})

	if err := client.Stop(t.Context(), target); !errors.Is(err, firstStop) {
		t.Fatalf("first Stop() error = %v, want canned response", err)
	}
	if state := base.Machines()[target.ID].State; state != qemu.RuntimeRunning {
		t.Fatalf("runtime state after non-delegating response = %s, want running", state)
	}
	if err := client.Stop(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	state, err := client.RuntimeState(t.Context(), target)
	if err != nil || state != qemu.RuntimePaused {
		t.Fatalf("RuntimeState() = %s, %v, want canned paused response", state, err)
	}
	state, err = client.RuntimeState(t.Context(), target)
	if err != nil || state != qemu.RuntimeStopped {
		t.Fatalf("delegated RuntimeState() = %s, %v, want stopped", state, err)
	}
	if err := client.VerifyResponsesConsumed(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"first stop", "second stop", "canned runtime state"}; !reflect.DeepEqual(responses, want) {
		t.Fatalf("responses = %#v, want %#v", responses, want)
	}
}

func TestScriptedClientReportsUnconsumedResponses(t *testing.T) {
	client := NewScripted(New(t.TempDir()), ResponseScript{
		Stop: []StopResponse{func(context.Context, qemu.Target, func(context.Context, qemu.Target) error) error {
			return nil
		}},
	})
	want := "scripted QEMU responses remain: Stop=1 RuntimeState=0"
	if err := client.VerifyResponsesConsumed(); err == nil || err.Error() != want {
		t.Fatalf("VerifyResponsesConsumed() error = %q, want %q", err, want)
	}
}

func TestScriptedClientReturnsCannedResults(t *testing.T) {
	stopErr := errors.New("canned stop failure")
	stateErr := errors.New("canned observation warning")
	client := NewScripted(New(t.TempDir()), ResponseScript{
		Stop:         []StopResponse{StopReturns(stopErr)},
		RuntimeState: []RuntimeStateResponse{RuntimeStateReturns(qemu.RuntimePaused, stateErr)},
	})
	target := qemu.Target{ID: "machine", Name: "node"}
	if err := client.Stop(t.Context(), target); !errors.Is(err, stopErr) {
		t.Fatalf("Stop() error = %v, want canned failure", err)
	}
	state, err := client.RuntimeState(t.Context(), target)
	if state != qemu.RuntimePaused || !errors.Is(err, stateErr) {
		t.Fatalf("RuntimeState() = %s, %v, want canned paused result and warning", state, err)
	}
	if err := client.VerifyResponsesConsumed(); err != nil {
		t.Fatal(err)
	}
}

func TestClientInjectsFailuresBeforeAndAfterEffects(t *testing.T) {
	before := errors.New("launch rejected")
	after := errors.New("launcher result was ambiguous")
	client := New(t.TempDir())
	client.AddFault(Fault{Operation: qemu.OperationStart, Occurrence: 1, Point: BeforeEffect, Err: before})
	client.AddFault(Fault{Operation: qemu.OperationStart, Occurrence: 2, Point: AfterEffect, Err: after})
	if _, err := client.Start(t.Context(), qemu.StartRequest{ID: "first"}); !errors.Is(err, before) {
		t.Fatalf("first start error = %v", err)
	}
	if _, ok := client.Machines()["first"]; ok {
		t.Fatal("before-effect failure created a runtime")
	}
	if _, err := client.Start(t.Context(), qemu.StartRequest{ID: "second"}); !errors.Is(err, after) {
		t.Fatalf("second start error = %v", err)
	}
	if machine, ok := client.Machines()["second"]; !ok || machine.State != qemu.RuntimeRunning {
		t.Fatalf("after-effect runtime = %#v, %v", machine, ok)
	}
}

func TestClientInjectsObservationFailure(t *testing.T) {
	cause := errors.New("runtime observation unavailable")
	client := New(t.TempDir())
	client.AddFault(Fault{Operation: qemu.OperationObserve, Occurrence: 1, Err: cause})
	if _, err := client.Observe(t.Context(), qemu.Target{ID: "machine"}); !errors.Is(err, cause) {
		t.Fatalf("observation error = %v", err)
	}
}

func TestClientMutationsConvergeWhenDesiredRuntimeStateAlreadyExists(t *testing.T) {
	client := New(t.TempDir())
	runtime, err := client.Start(t.Context(), qemu.StartRequest{ID: "machine", Name: "node"})
	if err != nil {
		t.Fatal(err)
	}
	target := qemu.Target{ID: "machine", Name: "node", Runtime: runtime}
	forward := qemu.PortForward{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}
	for _, operation := range []func() error{
		func() error { return client.Pause(t.Context(), target) },
		func() error { return client.Pause(t.Context(), target) },
		func() error { return client.Resume(t.Context(), target) },
		func() error { return client.Resume(t.Context(), target) },
		func() error { return client.PublishPort(t.Context(), target, forward) },
		func() error { return client.PublishPort(t.Context(), target, forward) },
		func() error { return client.UnpublishPort(t.Context(), target, forward) },
		func() error { return client.UnpublishPort(t.Context(), target, forward) },
		func() error { return client.Stop(t.Context(), target) },
		func() error { return client.Stop(t.Context(), target) },
	} {
		if err := operation(); err != nil {
			t.Fatal(err)
		}
	}
}
