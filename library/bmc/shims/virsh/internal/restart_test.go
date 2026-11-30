// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// scriptedDaemon answers each BMC power request on a fresh connection.
type scriptedDaemon struct {
	mu       sync.Mutex
	requests []powerRequest
	respond  func(powerRequest) powerResponse
}

func (d *scriptedDaemon) DialContext(context.Context, uint32, uint32) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer func() { _ = server.Close() }()
		var request powerRequest
		if err := json.NewDecoder(server).Decode(&request); err != nil {
			return
		}
		d.mu.Lock()
		d.requests = append(d.requests, request)
		d.mu.Unlock()
		_ = json.NewEncoder(server).Encode(d.respond(request))
	}()
	return client, nil
}

func (d *scriptedDaemon) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func (d *scriptedDaemon) actions() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var actions []string
	for _, request := range d.requests {
		if request.Operation == "apply" {
			actions = append(actions, request.Action)
		}
	}
	return actions
}

func operationResponse(action, status string, failure *PowerOperationFailure, recommended string) powerResponse {
	return powerResponse{Version: 2, PowerState: "on", Operation: &PowerOperation{
		ID: "graceful-1", SourceBMCMachineID: "bmc", TargetMachineID: "host",
		Action: action, Status: status, Failure: failure, RecommendedAction: recommended,
	}}
}

// sequence returns each status in turn for queries, then the last one forever.
func sequence(statuses ...powerResponse) func(powerRequest) powerResponse {
	var mu sync.Mutex
	index := 0
	return func(request powerRequest) powerResponse {
		if request.Operation == "apply" {
			return powerResponse{PowerState: "on"}
		}
		mu.Lock()
		defer mu.Unlock()
		response := statuses[index]
		if index < len(statuses)-1 {
			index++
		}
		return response
	}
}

func TestParseGracefulRestartForceAfter(t *testing.T) {
	for _, value := range []string{"", "0", " "} {
		if after, err := ParseGracefulRestartForceAfter(value); err != nil || after != 0 {
			t.Fatalf("ParseGracefulRestartForceAfter(%q) = %s, %v; want off", value, after, err)
		}
	}
	if after, err := ParseGracefulRestartForceAfter("5m"); err != nil || after != 5*time.Minute {
		t.Fatalf("ParseGracefulRestartForceAfter(5m) = %s, %v", after, err)
	}
	for _, value := range []string{"five", "-1m", "2h", "300"} {
		_, err := ParseGracefulRestartForceAfter(value)
		if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) || !strings.Contains(err.Error(), GracefulRestartForceAfterEnv) {
			t.Fatalf("ParseGracefulRestartForceAfter(%q) error = %v", value, err)
		}
	}
}

func TestGracefulRestartIsNotEscalatedByDefault(t *testing.T) {
	daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "running", nil, ""))}
	started := false
	client := Client{Dialer: daemon, Deadline: time.Second, StartEscalation: func(string, time.Duration) error {
		started = true
		return nil
	}}
	if _, err := client.Run(t.Context(), []string{"reboot", PowerTargetDomain}); err != nil {
		t.Fatal(err)
	}
	if started || daemon.count() != 1 {
		t.Fatalf("default reboot started a watcher (%t) or sent %d requests", started, daemon.count())
	}
}

func TestOptedInRebootArmsTheWatcherForTheAcceptedOperation(t *testing.T) {
	daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "accepted", nil, ""))}
	var armedID string
	var armedAfter time.Duration
	client := Client{Dialer: daemon, Deadline: time.Second, GracefulRestartForceAfter: 3 * time.Minute,
		StartEscalation: func(id string, after time.Duration) error {
			armedID, armedAfter = id, after
			return nil
		}}
	if _, err := client.Run(t.Context(), []string{"reboot", PowerTargetDomain}); err != nil {
		t.Fatal(err)
	}
	if armedID != "graceful-1" || armedAfter != 3*time.Minute {
		t.Fatalf("armed %q after %s", armedID, armedAfter)
	}
	// Only reboot arms escalation; a graceful shutdown never does.
	armedID = ""
	if _, err := client.Run(t.Context(), []string{"shutdown", PowerTargetDomain}); err != nil {
		t.Fatal(err)
	}
	if armedID != "" {
		t.Fatal("graceful shutdown armed an escalation")
	}
}

func TestOptedInRebootReportsAWatcherThatCannotStart(t *testing.T) {
	daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "accepted", nil, ""))}
	client := Client{Dialer: daemon, Deadline: time.Second, GracefulRestartForceAfter: time.Minute,
		StartEscalation: func(string, time.Duration) error { return errors.New("no fork") }}
	_, err := client.Run(t.Context(), []string{"reboot", PowerTargetDomain})
	if err == nil || !strings.Contains(err.Error(), "escalation could not be armed") {
		t.Fatalf("Run error = %v", err)
	}
}

func watcherClient(daemon *scriptedDaemon, clock *fakeClock) Client {
	return Client{Dialer: daemon, Deadline: time.Second, EscalationPollInterval: time.Millisecond, Now: clock.now}
}

type fakeClock struct {
	mu   sync.Mutex
	at   time.Time
	step time.Duration
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(c.step)
	return c.at
}

func TestWatcherForcesARestartStillWaitingAfterTheDelay(t *testing.T) {
	daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "running", nil, ""))}
	clock := &fakeClock{at: time.Unix(0, 0), step: 30 * time.Second}
	var log bytes.Buffer
	if err := watcherClient(daemon, clock).WatchGracefulRestart(t.Context(), "graceful-1", 2*time.Minute, &log); err != nil {
		t.Fatal(err)
	}
	if got := daemon.actions(); len(got) != 1 || got[0] != "ForceRestart" {
		t.Fatalf("applied actions = %v", got)
	}
	if !strings.Contains(log.String(), "escalating to ForceRestart: still running after 2m0s") {
		t.Fatalf("log = %q", log.String())
	}
}

func TestWatcherHonorsTheDaemonsGracefulTimeout(t *testing.T) {
	timedOut := operationResponse("GracefulRestart", "failed",
		&PowerOperationFailure{Code: "graceful_shutdown_timeout", Summary: "target did not shut down"}, "ForceRestart")
	daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "running", nil, ""), timedOut)}
	clock := &fakeClock{at: time.Unix(0, 0), step: time.Second}
	var log bytes.Buffer
	if err := watcherClient(daemon, clock).WatchGracefulRestart(t.Context(), "graceful-1", 30*time.Minute, &log); err != nil {
		t.Fatal(err)
	}
	if got := daemon.actions(); len(got) != 1 || got[0] != "ForceRestart" {
		t.Fatalf("applied actions = %v", got)
	}
	if !strings.Contains(log.String(), "after graceful_shutdown_timeout") {
		t.Fatalf("log = %q", log.String())
	}
}

func TestWatcherForcesAGracefulTimeoutWithoutARecommendation(t *testing.T) {
	// The daemon omits ForceRestart while the failed operation still owns the
	// target's boot intent, as it does for a guest that never shut down.
	timedOut := operationResponse("GracefulRestart", "failed",
		&PowerOperationFailure{Code: "graceful_shutdown_timeout", Summary: "target did not shut down"}, "")
	daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "running", nil, ""), timedOut)}
	clock := &fakeClock{at: time.Unix(0, 0), step: time.Second}
	var log bytes.Buffer
	if err := watcherClient(daemon, clock).WatchGracefulRestart(t.Context(), "graceful-1", 30*time.Minute, &log); err != nil {
		t.Fatal(err)
	}
	if got := daemon.actions(); len(got) != 1 || got[0] != "ForceRestart" {
		t.Fatalf("applied actions = %v", got)
	}
	if !strings.Contains(log.String(), "the guest did not shut down (graceful_shutdown_timeout)") {
		t.Fatalf("log = %q", log.String())
	}
}

func TestWatcherLeavesACompletedOrUnrelatedResultAlone(t *testing.T) {
	for _, final := range []powerResponse{
		operationResponse("GracefulRestart", "succeeded", nil, ""),
		operationResponse("GracefulRestart", "superseded", nil, ""),
		operationResponse("GracefulRestart", "failed", &PowerOperationFailure{Code: "restart_target_stopped", Summary: "stopped"}, ""),
	} {
		daemon := &scriptedDaemon{respond: sequence(operationResponse("GracefulRestart", "running", nil, ""), final)}
		clock := &fakeClock{at: time.Unix(0, 0), step: time.Second}
		var log bytes.Buffer
		if err := watcherClient(daemon, clock).WatchGracefulRestart(t.Context(), "graceful-1", time.Hour, &log); err != nil {
			t.Fatal(err)
		}
		if got := daemon.actions(); len(got) != 0 {
			t.Fatalf("%s: applied actions = %v", final.Operation.Status, got)
		}
	}
}

func TestWatcherRejectsInvalidArguments(t *testing.T) {
	client := Client{Dialer: &scriptedDaemon{}}
	for _, testCase := range []struct {
		id    string
		after time.Duration
	}{{"", time.Minute}, {"graceful-1", 0}, {"graceful-1", 2 * time.Hour}} {
		if err := client.WatchGracefulRestart(t.Context(), testCase.id, testCase.after, &bytes.Buffer{}); !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
			t.Fatalf("WatchGracefulRestart(%q, %s) error = %v", testCase.id, testCase.after, err)
		}
	}
}

func TestOnlyOneWatcherClaimsAnOperation(t *testing.T) {
	dir := t.TempDir()
	release, claimed, err := ClaimGracefulRestartWatch(dir, "graceful-1")
	if err != nil || !claimed {
		t.Fatalf("first claim = %v, %v", claimed, err)
	}
	if _, again, err := ClaimGracefulRestartWatch(dir, "graceful-1"); err != nil || again {
		t.Fatalf("duplicate claim = %v, %v; want refused", again, err)
	}
	other, otherClaimed, err := ClaimGracefulRestartWatch(dir, "graceful-2")
	if err != nil || !otherClaimed {
		t.Fatalf("claim for another operation = %v, %v", otherClaimed, err)
	}
	other()
	release()
	if next, reclaimed, err := ClaimGracefulRestartWatch(dir, "graceful-1"); err != nil || !reclaimed {
		t.Fatalf("claim after release = %v, %v", reclaimed, err)
	} else {
		next()
	}
}

func TestWatchClaimRejectsUnsafeOperationIDs(t *testing.T) {
	for _, id := range []string{"", "../escape", "a/b", "id with space"} {
		if _, _, err := ClaimGracefulRestartWatch(t.TempDir(), id); !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
			t.Fatalf("ClaimGracefulRestartWatch(%q) error = %v", id, err)
		}
	}
}
