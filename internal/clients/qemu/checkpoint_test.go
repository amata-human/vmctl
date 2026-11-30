// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NVIDIA/vmctl/pkg/device"
)

func TestRestoreCommandLoadsExecutionWithoutRunning(t *testing.T) {
	_, args, err := commandForHost(StartRequest{Name: "restore", Architecture: "x86_64", CPUs: 1, MemoryMiB: 512, DiskPath: "/disk", RestoreExecution: "/saved/execution.bin", LeavePaused: true}, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.Index(args, "-incoming")
	if index < 0 || args[index+1] != "file:/saved/execution.bin" || !slices.Contains(args, "-S") {
		t.Fatalf("unsafe restore arguments: %v", args)
	}
}
func TestExecutionCaptureRequiresPause(t *testing.T) {
	dial, wait := scriptedQMP(t, qmpTestReply{command: "query-status", result: map[string]any{"status": "running"}})
	if err := (qmpMonitor{dial: dial}).SaveExecution(t.Context(), "socket", filepath.Join(t.TempDir(), "execution"), 1024<<20); err == nil {
		t.Fatal("captured a running guest")
	}
	wait()
}
func TestExecutionCaptureChecksMigrationResult(t *testing.T) {
	for _, status := range []string{"completed", "failed"} {
		t.Run(status, func(t *testing.T) {
			replies := []qmpTestReply{{command: "query-status", result: map[string]any{"status": "paused"}}, {command: "query-migrate-parameters", result: map[string]any{"max-bandwidth": 134217728}}, {command: "migrate-set-parameters", result: map[string]any{}, arguments: map[string]any{"max-bandwidth": 1073741824}}, {command: "migrate", result: map[string]any{}}, {command: "query-migrate", result: map[string]any{"status": status, "error-desc": "device cannot migrate"}}}
			if status == "failed" {
				replies = append(replies, qmpTestReply{command: "migrate_cancel", result: map[string]any{}})
			}
			replies = append(replies, qmpTestReply{command: "migrate-set-parameters", result: map[string]any{}, arguments: map[string]any{"max-bandwidth": 134217728}})
			dial, wait := scriptedQMP(t, replies...)
			err := (qmpMonitor{dial: dial}).SaveExecution(t.Context(), "socket", filepath.Join(t.TempDir(), "execution"), 1024<<20)
			wait()
			if (err == nil) != (status == "completed") {
				t.Fatalf("result %v", err)
			}
		})
	}
}

func TestRestoreWaitsForCompletedMigrationAndPausedGuest(t *testing.T) {
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-migrate", result: map[string]any{"status": "active"}},
		qmpTestReply{command: "query-migrate", result: map[string]any{"status": "completed"}},
		qmpTestReply{command: "query-status", result: map[string]any{"status": "paused"}},
	)
	if err := (qmpMonitor{dial: dial}).WaitRestore(t.Context(), "socket"); err != nil {
		t.Fatal(err)
	}
	wait()
}
func TestRestoreRejectsFailedMigration(t *testing.T) {
	dial, wait := scriptedQMP(t, qmpTestReply{command: "query-migrate", result: map[string]any{"status": "failed", "error-desc": "incompatible device"}})
	if err := (qmpMonitor{dial: dial}).WaitRestore(t.Context(), "socket"); err == nil {
		t.Fatal("accepted failed migration")
	}
	wait()
}

func TestDeviceCheckpointControlRequiresPausedMachine(t *testing.T) {
	dial, wait := scriptedQMP(t, qmpTestReply{command: "query-status", result: map[string]any{"status": "running"}})
	if err := (qmpMonitor{dial: dial}).SetDeviceFrozen(t.Context(), "socket", 0, true); err == nil {
		t.Fatal("froze device on running CPUs")
	}
	wait()
}

func TestExecutionCaptureRestoresBandwidthAfterSetFailure(t *testing.T) {
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-status", result: map[string]any{"status": "paused"}},
		qmpTestReply{command: "query-migrate-parameters", result: map[string]any{"max-bandwidth": 67108864}},
		qmpTestReply{command: "migrate-set-parameters", arguments: map[string]any{"max-bandwidth": 536870912}, failureClass: "GenericError", failureDescription: "setting failed"},
		qmpTestReply{command: "migrate-set-parameters", arguments: map[string]any{"max-bandwidth": 67108864}, result: map[string]any{}},
	)
	if err := (qmpMonitor{dial: dial}).SaveExecution(t.Context(), "socket", filepath.Join(t.TempDir(), "execution"), 512<<20); err == nil {
		t.Fatal("lost parameter failure")
	}
	wait()
}

func TestExecutionCaptureRejectsMissingBandwidth(t *testing.T) {
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-status", result: map[string]any{"status": "paused"}},
		qmpTestReply{command: "query-migrate-parameters", result: map[string]any{}},
	)
	if err := (qmpMonitor{dial: dial}).SaveExecution(t.Context(), "socket", filepath.Join(t.TempDir(), "execution"), 1024<<20); err == nil || err.Error() != "QEMU migration parameters omit max-bandwidth" {
		t.Fatalf("unexpected error: %v", err)
	}
	wait()
}

func TestExecutionCaptureReportsBandwidthRestoreFailure(t *testing.T) {
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-status", result: map[string]any{"status": "paused"}},
		qmpTestReply{command: "query-migrate-parameters", result: map[string]any{"max-bandwidth": 134217728}},
		qmpTestReply{command: "migrate-set-parameters", result: map[string]any{}},
		qmpTestReply{command: "migrate", result: map[string]any{}},
		qmpTestReply{command: "query-migrate", result: map[string]any{"status": "completed"}},
		qmpTestReply{command: "migrate-set-parameters", failureClass: "GenericError", failureDescription: "restore failed"},
	)
	err := (qmpMonitor{dial: dial}).SaveExecution(t.Context(), "socket", filepath.Join(t.TempDir(), "execution"), 1024<<20)
	if err == nil || !strings.Contains(err.Error(), "restore QEMU migration bandwidth") {
		t.Fatalf("lost restore failure: %v", err)
	}
	wait()
}

type cancelOnCloseConnection struct {
	net.Conn
	cancel context.CancelFunc
}

func (c cancelOnCloseConnection) Close() error {
	defer c.cancel()
	return c.Conn.Close()
}

func TestExecutionCaptureRestoresBandwidthAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dial, wait := scriptedQMP(t,
		qmpTestReply{command: "query-status", result: map[string]any{"status": "paused"}},
		qmpTestReply{command: "query-migrate-parameters", result: map[string]any{"max-bandwidth": 67108864}},
		qmpTestReply{command: "migrate-set-parameters", arguments: map[string]any{"max-bandwidth": 536870912}, result: map[string]any{}},
		qmpTestReply{command: "migrate", result: map[string]any{}},
		qmpTestReply{command: "query-migrate", result: map[string]any{"status": "active"}},
		qmpTestReply{command: "migrate_cancel", result: map[string]any{}},
		qmpTestReply{command: "migrate-set-parameters", arguments: map[string]any{"max-bandwidth": 67108864}, result: map[string]any{}},
	)
	calls := 0
	monitor := qmpMonitor{dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		calls++
		if calls == 5 {
			return cancelOnCloseConnection{conn, cancel}, nil
		}
		return conn, nil
	}}
	err := monitor.SaveExecution(ctx, "socket", filepath.Join(t.TempDir(), "execution"), 512<<20)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
	wait()
}

func TestExecutionCaptureRejectsInvalidBandwidth(t *testing.T) {
	for _, bandwidth := range []uint64{0, 1 << 63} {
		if err := (qmpMonitor{}).SaveExecution(t.Context(), "socket", "unused", bandwidth); err == nil || err.Error() != "checkpoint migration bandwidth must be between 1 and 9223372036854775807 bytes/s" {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}

func TestNativeCheckpointRestoreArguments(t *testing.T) {
	for _, checkpoint := range []bool{false, true} {
		for _, restore := range []bool{false, true} {
			request := StartRequest{Architecture: "x86_64", CPUs: 1, MemoryMiB: 512, Devices: []NativeDevice{{Library: "/devices/model.so", Interface: device.PCIInterface{PCI: device.PCIIdentity{VendorID: 1, DeviceID: 2}, BARs: []uint64{4096}, Checkpoint: checkpoint}}}}
			if restore {
				request.RestoreExecution = "/execution.bin"
				request.LeavePaused = true
			}
			_, args, err := commandForHost(request, Runtime{PIDFile: "/run/vm/qemu.pid"}, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			command := strings.Join(args, " ")
			if strings.Contains(command, ",checkpoint=on") != checkpoint || strings.Contains(command, ",checkpoint-restore=on") != (checkpoint && restore) {
				t.Fatalf("checkpoint=%v restore=%v: incorrect native restore arguments: %s", checkpoint, restore, command)
			}
		}
	}
}

// The delayed peer returns a migration failure so this test can distinguish a
// completed QMP exchange from an early negotiation timeout.
func TestRestoreNegotiationCanExceedCaptureTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dial, wait := scriptedQMP(t, qmpTestReply{
			greetingDelay: 6 * time.Second,
			command:       "query-migrate",
			result:        map[string]any{"status": "failed", "error-desc": "test migration failure"},
		})
		err := (qmpMonitor{dial: dial}).WaitRestore(t.Context(), "socket")
		wait()
		if err == nil || err.Error() != "incoming execution restore failed: test migration failure" {
			t.Fatalf("restore did not finish delayed QMP negotiation: %v", err)
		}
	})
}

func TestRestoreNegotiationHonorsContext(t *testing.T) {
	for _, mode := range []string{"restore deadline", "caller deadline", "caller cancellation"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				wantDuration := 5 * time.Minute
				wantError := context.DeadlineExceeded
				if mode == "caller deadline" {
					var deadlineCancel context.CancelFunc
					ctx, deadlineCancel = context.WithTimeout(ctx, time.Second)
					defer deadlineCancel()
					wantDuration = time.Second
				} else if mode == "caller cancellation" {
					wantDuration = time.Second
					wantError = context.Canceled
					go func() { time.Sleep(time.Second); cancel() }()
				}
				client, server := net.Pipe()
				defer func() {
					if err := server.Close(); err != nil {
						t.Error(err)
					}
				}()
				monitor := qmpMonitor{dial: func(context.Context, string, string) (net.Conn, error) { return client, nil }}
				start := time.Now()
				err := monitor.WaitRestore(ctx, "socket")
				if !errors.Is(err, wantError) {
					t.Fatalf("restore error = %v, want %v", err, wantError)
				}
				if elapsed := time.Since(start); elapsed != wantDuration {
					t.Fatalf("restore waited %v, want %v", elapsed, wantDuration)
				}
				var b [1]byte
				if _, err := server.Read(b[:]); !errors.Is(err, io.EOF) {
					t.Fatalf("QMP connection not closed: %v", err)
				}
			})
		})
	}
}
