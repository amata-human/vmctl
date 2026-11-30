// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func TestReadVersionUsesLaunchEmulator(t *testing.T) {
	for _, tc := range []struct{ guest, host, executable string }{
		{"amd64", "arm64", "qemu-system-x86_64"},
		{"x86_64", "amd64", "qemu-system-x86_64"},
		{"arm64", "amd64", "qemu-system-aarch64"},
		{"host", "arm64", "qemu-system-aarch64"},
		{"", "amd64", "qemu-system-x86_64"},
	} {
		t.Run(tc.guest+"_on_"+tc.host, func(t *testing.T) {
			version, err := readVersion(t.Context(), tc.guest, tc.host, func(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
				if spec.Executable != tc.executable || !reflect.DeepEqual(spec.Arguments, []string{"--version"}) || !spec.CaptureOutput {
					t.Fatalf("version probe = %#v", spec)
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 5*time.Second || time.Until(deadline) <= 0 {
					t.Fatal("version probe must have a bounded deadline")
				}
				return []byte("QEMU emulator version 9.2.4 (Ubuntu 1:9.2.4-1)\nCopyright (c) QEMU developers\n"), nil
			})
			if err != nil || version != "9.2.4" {
				t.Fatalf("version = %q, error = %v", version, err)
			}
		})
	}
}

func TestReadVersionPreservesReleaseIdentity(t *testing.T) {
	for _, version := range []string{"9.2.4", "10.0.0-rc1", "9.2.4+vmctl.1", "10.0.0-rc1+vmctl.1"} {
		t.Run(version, func(t *testing.T) {
			got, err := readVersion(t.Context(), "amd64", "amd64", func(context.Context, subprocess.Spec) ([]byte, error) {
				return []byte("QEMU emulator version " + version + "\n"), nil
			})
			if err != nil || got != version {
				t.Fatalf("version = %q, error = %v", got, err)
			}
		})
	}
	for _, output := range []string{"", "9.2.4", "QEMU emulator version 9.2", "QEMU emulator version 9.2.4unexpected"} {
		t.Run("invalid_"+output, func(t *testing.T) {
			_, err := readVersion(t.Context(), "amd64", "amd64", func(context.Context, subprocess.Spec) ([]byte, error) {
				return []byte(output), nil
			})
			want := "QEMU version output is not recognized\n  executable: qemu-system-x86_64\n  hint: use a QEMU executable that reports its version with '--version'"
			if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
		})
	}
}

func TestReadVersionPreservesProbeFailure(t *testing.T) {
	for _, cause := range []error{exec.ErrNotFound, context.DeadlineExceeded, context.Canceled} {
		t.Run(cause.Error(), func(t *testing.T) {
			_, err := readVersion(t.Context(), "amd64", "amd64", func(context.Context, subprocess.Spec) ([]byte, error) {
				return nil, cause
			})
			code := diagnostic.CodeUnavailable
			if errors.Is(cause, context.DeadlineExceeded) {
				code = diagnostic.CodeTimeout
			}
			want := "QEMU version could not be read\n  executable: qemu-system-x86_64\n  system error: " + cause.Error()
			if !errors.Is(err, cause) || !diagnostic.IsCode(err, code) || err.Error() != want {
				t.Fatalf("error = %v, want wrapped cause and %s", err, want)
			}
		})
	}
	_, err := readVersion(t.Context(), "unknown", "amd64", func(context.Context, subprocess.Spec) ([]byte, error) {
		t.Fatal("unsupported architecture invoked QEMU")
		return nil, nil
	})
	want := "QEMU version cannot be selected for this architecture\n  guest architecture: unknown\n  system error: unsupported machine architecture: unknown"
	if !errors.Is(err, architecture.ErrUnsupported) || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestStreamReconnectAcrossQEMUReleases(t *testing.T) {
	for _, tc := range []struct{ version, want string }{{"8.0.0", "reconnect=1"}, {"8.2.2", "reconnect=1"}, {"9.1.0", "reconnect=1"}, {"9.2.0", "reconnect-ms=1000"}, {"10.2.1", "reconnect-ms=1000"}} {
		got, err := streamReconnect(tc.version)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.version, got, err, tc.want)
		}
	}
	if _, err := streamReconnect("7.2.0"); err == nil {
		t.Fatal("accepted QEMU without stream reconnect")
	}
}

func TestPasstMinimumVersionDiagnostic(t *testing.T) {
	_, err := streamReconnect("7.2.0")
	want := "QEMU is too old for managed passt networking\n  installed version: 7.2.0\n  minimum version: 8.0\n  hint: upgrade QEMU to version 8.0 or newer"
	if err == nil || err.Error() != want {
		t.Fatalf("diagnostic=%v", err)
	}
}

func TestRunningVersionUsesSavedExecutable(t *testing.T) {
	for _, version := range []string{"10.2.4", "9.2.4+vmctl.1", "10.0.0-rc1"} {
		t.Run(version, func(t *testing.T) {
			calls := 0
			live := &Live{
				InspectIdentity: func(pid int) (runtimeprocess.Identity, error) {
					calls++
					return runtimeprocess.Identity{PID: pid, StartTime: 42, HostBootID: "boot"}, nil
				},
				VersionOutput: func(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
					if spec.Executable != "/proc/123/exe" || !reflect.DeepEqual(spec.Arguments, []string{"--version"}) {
						t.Fatalf("wrong executable probe: %+v", spec)
					}
					return []byte("QEMU emulator version " + version + "\n"), nil
				},
				NativeExecutable: func(string) (string, error) { t.Fatal("queried installed emulator"); return "", nil },
			}
			got, err := live.RunningVersion(t.Context(), Target{Name: "node", Runtime: Runtime{PID: 123, ProcessStartTime: 42, HostBootID: "boot"}})
			if err != nil || got != version || calls != 2 {
				t.Fatalf("got %q, %v, identity checks %d", got, err, calls)
			}
		})
	}
}
func TestRunningVersionRejectsChangedProcess(t *testing.T) {
	for _, changedAt := range []int{1, 2} {
		t.Run(fmt.Sprint(changedAt), func(t *testing.T) {
			calls, probes := 0, 0
			live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil },
				InspectIdentity: func(pid int) (runtimeprocess.Identity, error) {
					calls++
					start := uint64(42)
					if calls >= changedAt {
						start++
					}
					return runtimeprocess.Identity{PID: pid, StartTime: start, HostBootID: "boot"}, nil
				},
				VersionOutput: func(context.Context, subprocess.Spec) ([]byte, error) {
					probes++
					return []byte("QEMU emulator version 11.1.0"), nil
				},
			}
			_, err := live.RunningVersion(t.Context(), Target{Name: "node", Runtime: Runtime{PID: 123, ProcessStartTime: 42, HostBootID: "boot"}})
			if !errors.Is(err, ErrProcessIdentityMismatch) || probes != changedAt-1 {
				t.Fatalf("unsafe identity: %v, probes %d", err, probes)
			}
		})
	}
}
func TestRunningVersionUnavailableDiagnostic(t *testing.T) {
	_, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }}).RunningVersion(t.Context(), Target{Name: "node"})
	want := "running QEMU version could not be read\n  machine: node\n  system error: saved QEMU process identity is incomplete"
	if err == nil || err.Error() != want {
		t.Fatalf("diagnostic: %v", err)
	}
}

func TestLaunchVersionMatchesDeviceSelection(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprint(native), func(t *testing.T) {
			selected := ""
			live := &Live{HostArchitecture: "amd64", NativeExecutable: func(name string) (string, error) { return "/managed/" + name, nil }, VersionOutput: func(_ context.Context, spec subprocess.Spec) ([]byte, error) {
				selected = spec.Executable
				return []byte("QEMU emulator version 11.1.0"), nil
			}}
			request := StartRequest{Architecture: "amd64"}
			if native {
				request.Devices = append(request.Devices, NativeDevice{})
			}
			got, err := live.LaunchVersion(t.Context(), request)
			want := "/managed/qemu-system-x86_64"
			if err != nil || got != "11.1.0" || selected != want {
				t.Fatalf("version %q selected %q: %v", got, selected, err)
			}
		})
	}
}
