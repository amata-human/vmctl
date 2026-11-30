// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"

	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
)

func readyNamespaceClient() *Live {
	return &Live{
		processAliveByID: func(int) (bool, error) { return true, nil },
		inspectProcess: func(pid int) (runtimeprocess.Identity, error) {
			return runtimeprocess.Identity{PID: pid, StartTime: 77, HostBootID: "host-boot", State: 'S'}, nil
		},
		readlink: func(string) (string, error) { return "new-network", nil },
		readFile: func(string) ([]byte, error) { return []byte("vm\x00_network-anchor\x00owner\x00"), nil },
	}
}

func TestNamespaceReadinessWaitsForExecIdentity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := readyNamespaceClient()
		commands := []string{
			"unshare\x00--user\x00--map-root-user\x00--net\x00--\x00vm\x00_network-anchor\x00owner\x00",
			"", // procfs can expose an empty command line during exec.
			"vm\x00_network-anchor\x00owner\x00",
		}
		reads := 0
		client.readFile = func(string) ([]byte, error) {
			command := commands[min(reads, len(commands)-1)]
			reads++
			return []byte(command), nil
		}
		if err := client.waitForNamespaceReady(t.Context(), 4242, "owner", "host-network", make(chan error)); err != nil {
			t.Fatal(err)
		}
		if reads != len(commands) {
			t.Fatalf("readiness returned after %d observations, before the final anchor identity", reads)
		}
	})
}

func TestNamespaceReadinessRejectsWrongOwnerAndIncompleteIdentity(t *testing.T) {
	for _, condition := range []string{"wrong owner", "missing start time", "missing boot ID", "host namespace"} {
		t.Run(condition, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := readyNamespaceClient()
				switch condition {
				case "wrong owner":
					client.readFile = func(string) ([]byte, error) { return []byte("vm\x00_network-anchor\x00other\x00"), nil }
				case "host namespace":
					client.readlink = func(string) (string, error) { return "host-network", nil }
				default:
					client.inspectProcess = func(pid int) (runtimeprocess.Identity, error) {
						identity := runtimeprocess.Identity{PID: pid, StartTime: 77, HostBootID: "host-boot", State: 'S'}
						if condition == "missing start time" {
							identity.StartTime = 0
						} else {
							identity.HostBootID = ""
						}
						return identity, nil
					}
				}
				if err := client.waitForNamespaceReady(t.Context(), 4242, "owner", "host-network", make(chan error)); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("unsafe namespace readiness = %v, want timeout", err)
				}
			})
		})
	}
}

func TestNamespaceReadinessPreservesInspectionFailure(t *testing.T) {
	client := readyNamespaceClient()
	client.readFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
	if err := client.waitForNamespaceReady(t.Context(), 4242, "owner", "host-network", make(chan error)); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("readiness error = %v", err)
	}
}

func TestNamespaceReadinessReportsEarlyExit(t *testing.T) {
	client := readyNamespaceClient()
	client.readFile = func(string) ([]byte, error) { return nil, nil }
	exited := make(chan error, 1)
	exited <- nil
	if err := client.waitForNamespaceReady(t.Context(), 4242, "owner", "host-network", exited); err == nil {
		t.Fatal("exited anchor reported ready")
	}
}
