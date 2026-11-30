// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"testing"
)

func TestCaptureQMPCompletionAndFailure(t *testing.T) {
	for _, failure := range []string{"", "disk full"} {
		t.Run("failure="+failure, func(t *testing.T) {
			var commands []string
			jobID := ""
			done := make(chan error, 8)
			m := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) {
				client, server := net.Pipe()
				go func() {
					var runErr error
					defer func() { done <- errors.Join(runErr, server.Close()) }()
					encoder, decoder := json.NewEncoder(server), json.NewDecoder(server)
					if err := encoder.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
						runErr = err
						return
					}
					for i := 0; i < 2; i++ {
						var request struct {
							Execute   string         `json:"execute"`
							Arguments map[string]any `json:"arguments"`
						}
						if err := decoder.Decode(&request); err != nil {
							runErr = err
							return
						}
						var result any = map[string]any{}
						if request.Execute != "qmp_capabilities" {
							commands = append(commands, request.Execute)
							switch request.Execute {
							case "query-block":
								result = []any{map[string]any{"device": "root", "inserted": map[string]any{"image": map[string]any{"filename": "/root.qcow2", "full-backing-filename": "/parent.qcow2"}}}}
							case "drive-backup":
								jobID = request.Arguments["job-id"].(string)
								if request.Arguments["sync"] != "top" || request.Arguments["auto-dismiss"] != false || request.Arguments["target"] != "/capture.qcow2" {
									runErr = errors.New("invalid backup request")
									return
								}
							case "query-jobs":
								result = []captureJob{{ID: jobID, Status: "concluded", Error: failure}}
							case "job-dismiss":
								if request.Arguments["id"] != jobID {
									runErr = errors.New("wrong job dismissed")
									return
								}
							default:
								runErr = errors.New("unexpected command")
								return
							}
						}
						if err := encoder.Encode(map[string]any{"return": result}); err != nil {
							runErr = err
							return
						}
					}
				}()
				return client, nil
			}}
			err := m.CaptureDisk(t.Context(), "socket", "/root.qcow2", "/parent.qcow2", "/capture.qcow2")
			for i := 0; i < 5; i++ {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if (err != nil) != (failure != "") {
				t.Fatalf("capture error: %v", err)
			}
			if want := []string{"query-block", "drive-backup", "query-jobs", "query-jobs", "job-dismiss"}; !reflect.DeepEqual(commands, want) {
				t.Fatalf("commands: %v", commands)
			}
		})
	}
}

func TestCaptureRejectsWrongLiveParent(t *testing.T) {
	dial, wait := scriptedQMP(t, qmpTestReply{command: "query-block", result: []any{map[string]any{"device": "root", "inserted": map[string]any{"image": map[string]any{"filename": "/root.qcow2", "full-backing-filename": "/wrong.qcow2"}}}}})
	err := (qmpMonitor{dial: dial}).CaptureDisk(t.Context(), "socket", "/root.qcow2", "/parent.qcow2", "/capture.qcow2")
	wait()
	if err == nil || err.Error() != "live root disk does not reference the recorded immutable parent" {
		t.Fatalf("error: %v", err)
	}
}

func TestCaptureCleanupCancelsAndDismissesActiveJob(t *testing.T) {
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-jobs", result: []captureJob{{ID: "capture", Status: "running"}}},
		qmpTestReply{command: "job-cancel", result: map[string]any{}},
		qmpTestReply{command: "query-jobs", result: []captureJob{{ID: "capture", Status: "concluded", Error: "cancelled"}}},
		qmpTestReply{command: "job-dismiss", result: map[string]any{}},
	)
	if err := (qmpMonitor{dial: dial}).cleanupCapture(t.Context(), "socket", "capture"); err != nil {
		t.Fatal(err)
	}
	wait()
}

func TestCaptureCleanupPreservesMonitorFailure(t *testing.T) {
	cause := errors.New("monitor disconnected")
	monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return nil, cause }}
	if err := monitor.cleanupCapture(t.Context(), "socket", "capture"); !errors.Is(err, cause) {
		t.Fatalf("lost cause: %v", err)
	}
}

func TestCaptureIdentifiesStandaloneRootBeforeBackup(t *testing.T) {
	dial, wait := scriptedQMP(t, qmpTestReply{command: "query-block", result: []any{map[string]any{"device": "root", "inserted": map[string]any{"image": map[string]any{"filename": "/root.qcow2"}}}}})
	err := (qmpMonitor{dial: dial}).CaptureDisk(t.Context(), "socket", "/root.qcow2", "/parent.qcow2", "/capture.qcow2")
	wait()
	if !errors.Is(err, ErrStandaloneRoot) {
		t.Fatalf("error=%v", err)
	}
}
