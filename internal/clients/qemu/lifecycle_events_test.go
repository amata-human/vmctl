// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLifecycleQMPSeparatesResetPauseAndDisconnect(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprint(shutdown), func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "qmp")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := listener.Close(); err != nil {
					t.Error(err)
				}
			}()
			done := make(chan error, 1)
			go func() {
				done <- func() (result error) {
					conn, err := listener.Accept()
					if err != nil {
						return err
					}
					defer func() { result = errors.Join(result, conn.Close()) }()
					enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
					if err := enc.Encode(map[string]any{"QMP": map[string]any{}}); err != nil {
						return err
					}
					for _, command := range []string{"qmp_capabilities", "query-status"} {
						var request map[string]string
						if err := dec.Decode(&request); err != nil {
							return err
						}
						if request["execute"] != command {
							return fmt.Errorf("command=%v", request)
						}
						reply := map[string]any{}
						if command == "query-status" {
							reply["status"] = "running"
						}
						if err := enc.Encode(map[string]any{"return": reply}); err != nil {
							return err
						}
					}
					names := []string{"STOP", "RESET", "RESUME", "NIC_RX_FILTER_CHANGED"}
					if shutdown {
						names = append(names, "SHUTDOWN")
					}
					for i, name := range names {
						if err := enc.Encode(map[string]any{"event": name, "timestamp": map[string]int{"seconds": 100, "microseconds": i}}); err != nil {
							return err
						}
					}
					return nil
				}()
			}()
			var events []LifecycleObservation
			err = WatchLifecycle(t.Context(), socket, func(power MachinePowerState) error {
				if power != MachinePowerOn {
					return fmt.Errorf("snapshot power=%s", power)
				}
				return nil
			}, func(event LifecycleObservation) error { events = append(events, event); return nil })
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			if shutdown && err != nil {
				t.Fatal(err)
			}
			if !shutdown && (err == nil || !strings.HasPrefix(err.Error(), "machine lifecycle observation failed")) {
				t.Fatalf("disconnect error=%v", err)
			}
			want := []LifecycleKind{LifecyclePaused, LifecycleReset, LifecycleResumed}
			if shutdown {
				want = append(want, LifecycleStopped)
			}
			var kinds []LifecycleKind
			for _, event := range events {
				kinds = append(kinds, event.Kind)
			}
			if !reflect.DeepEqual(kinds, want) {
				t.Fatalf("events=%+v", events)
			}
			if events[1].Power != MachinePowerPaused {
				t.Fatal("reset unpaused the observed machine")
			}
		})
	}
}

func TestLifecycleConnectionCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := WatchLifecycle(ctx, filepath.Join(t.TempDir(), "missing"), func(MachinePowerState) error { return nil }, func(LifecycleObservation) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}

func TestLifecycleMonitorIsInstalledBeforeCPUsRun(t *testing.T) {
	_, args, err := commandForHost(StartRequest{ObserveLifecycle: true}, Runtime{QMPPath: "/runtime/qmp.sock"}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"-qmp unix:/runtime/lifecycle.sock,server=on,wait=off", "-S"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s in %s", want, joined)
		}
	}
}

func TestLifecycleObservationPrecedesResume(t *testing.T) {
	monitor := &recordingControlMonitor{}
	called := false
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Monitor: monitor, ObserveBeforeStart: func(context.Context, StartRequest, Runtime) error {
		if len(monitor.commands) != 0 {
			return fmt.Errorf("CPUs ran before observation")
		}
		called = true
		return nil
	}}
	if err := client.configureOneShotBoot(t.Context(), StartRequest{ObserveLifecycle: true}, Runtime{}, "amd64"); err != nil {
		t.Fatal(err)
	}
	if !called || !reflect.DeepEqual(monitor.commands, []string{"cont"}) {
		t.Fatalf("called=%v commands=%v", called, monitor.commands)
	}
	sentinel := errors.New("observation unavailable")
	monitor.commands = nil
	client.ObserveBeforeStart = func(context.Context, StartRequest, Runtime) error { return sentinel }
	if err := client.configureOneShotBoot(t.Context(), StartRequest{ObserveLifecycle: true}, Runtime{}, "amd64"); !errors.Is(err, sentinel) {
		t.Fatalf("error=%v", err)
	}
	if len(monitor.commands) != 0 {
		t.Fatal("CPUs resumed without observation")
	}
}
