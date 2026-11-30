// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	process "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"golang.org/x/sys/unix"
)

func daemonSpec(t *testing.T) Spec {
	t.Helper()
	dir := t.TempDir()
	return Spec{Operation: "test daemon start", Executable: "/bin/sh", Arguments: []string{"testdata/daemon.sh", filepath.Join(dir, "daemon.pid")}, PIDFile: filepath.Join(dir, "daemon.pid"), IdentityPath: filepath.Join(dir, "process.json")}
}
func cleanupProcess(t *testing.T, spec Spec) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := Stop(ctx, spec.IdentityPath); err != nil {
			t.Error(err)
		}
	})
}
func TestLaunchSurvivesRequestCancellationAndRecreation(t *testing.T) {
	spec := daemonSpec(t)
	cleanupProcess(t, spec)
	ctx, cancel := context.WithCancel(t.Context())
	if err := Launch(ctx, spec); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	// These calls have no in-memory launcher handle: recovery uses disk only.
	running, err := Running(t.Context(), spec.IdentityPath)
	if err != nil || !running {
		t.Fatalf("running=%v err=%v", running, err)
	}
	identity, found, err := load(spec.IdentityPath)
	if err != nil || !found || !identity.Complete() {
		t.Fatalf("identity=%+v found=%v error=%v", identity, found, err)
	}
	info, err := os.Stat(spec.IdentityPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("permissions=%s", info.Mode())
	}
	if err := Launch(t.Context(), spec); err == nil {
		t.Fatal("duplicate launch succeeded")
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if err := Stop(ctx, spec.IdentityPath); err != nil {
		t.Fatal(err)
	}
	if err := Stop(ctx, spec.IdentityPath); err != nil {
		t.Fatal(err)
	}
	if running, err := Running(t.Context(), spec.IdentityPath); err != nil || running {
		t.Fatalf("running=%v err=%v", running, err)
	}
	if err := Launch(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
}
func TestStopDoesNotSignalReusedPID(t *testing.T) {
	spec := daemonSpec(t)
	identity, err := process.Live().Identity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	identity.StartTime++
	if err := save(spec.IdentityPath, identity); err != nil {
		t.Fatal(err)
	}
	if err := Stop(t.Context(), spec.IdentityPath); err != nil {
		t.Fatal(err)
	}
	if running, err := Running(t.Context(), spec.IdentityPath); err != nil || running {
		t.Fatalf("running=%v err=%v", running, err)
	}
}
func TestUnrecordedPIDIsNotAdoptedOrSignaled(t *testing.T) {
	spec := daemonSpec(t)
	if err := os.WriteFile(spec.PIDFile, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Launch(t.Context(), spec); err == nil {
		t.Fatal("unrecorded live PID was overwritten")
	}
	if err := ValidateExisting(spec.IdentityPath, spec.PIDFile); err == nil {
		t.Fatal("unrecorded live PID was accepted")
	}
}
func TestCorruptIdentityAndSymlinkFailClosed(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(strconv.FormatBool(symlink), func(t *testing.T) {
			spec := daemonSpec(t)
			if symlink {
				if err := os.Symlink("/etc/passwd", spec.IdentityPath); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(spec.IdentityPath, []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Running(t.Context(), spec.IdentityPath); err == nil {
				t.Fatal("unsafe identity accepted")
			}
			if err := Stop(t.Context(), spec.IdentityPath); err == nil {
				t.Fatal("unsafe stop accepted")
			}
		})
	}
}
func TestLaunchFailurePreservesCause(t *testing.T) {
	err := Launch(t.Context(), Spec{Operation: "test launch", Executable: "/definitely-missing-vm-test"})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost cause: %v", err)
	}
}
func TestStopAfterExternalExit(t *testing.T) {
	spec := daemonSpec(t)
	cleanupProcess(t, spec)
	if err := Launch(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	identity, _, err := load(spec.IdentityPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Kill(identity.PID, unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := Stop(ctx, spec.IdentityPath); err != nil {
		t.Fatal(err)
	}
}

func TestFailedLauncherCleansPublishedDaemon(t *testing.T) {
	spec := daemonSpec(t)
	spec.Arguments = append(spec.Arguments, "7")
	if err := Launch(t.Context(), spec); err == nil {
		t.Fatal("launcher failure was lost")
	}
	identity, err := readPID(spec.PIDFile)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	match, _, err := process.Live().Match(identity)
	if err != nil {
		t.Fatal(err)
	}
	if match {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := stopIdentity(ctx, identity, spec.IdentityPath); err != nil {
			t.Error(err)
		}
		t.Fatal("failed launch left its daemon running")
	}
}

func TestFailureDiagnostic(t *testing.T) {
	cause := errors.New("test failure")
	err := failure("read process identity", "/runtime/process.json", cause)
	want := "managed process operation failed\n  operation: read process identity\n  process path: /runtime/process.json\n  system error: test failure"
	if err.Error() != want {
		t.Fatalf("diagnostic=%q, want %q", err.Error(), want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("cause lost")
	}
}

func TestLaunchRecordsDaemonStartedByCallerRunner(t *testing.T) {
	spec := daemonSpec(t)
	cleanupProcess(t, spec)
	native := spec
	spec.Executable = "/definitely-missing-vm-test"
	calls := 0
	spec.Run = func(ctx context.Context) error {
		calls++
		return run(ctx, native)
	}
	if err := Launch(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("caller runner calls = %d, want 1", calls)
	}
	if running, err := Running(t.Context(), spec.IdentityPath); err != nil || !running {
		t.Fatalf("running=%v err=%v", running, err)
	}
	cause := errors.New("caller runner failure")
	spec.Run = func(context.Context) error { return cause }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := Stop(ctx, spec.IdentityPath); err != nil {
		t.Fatal(err)
	}
	if err := Launch(t.Context(), spec); !errors.Is(err, cause) {
		t.Fatalf("caller runner error = %v, want %v", err, cause)
	}
}

func TestLaunchUsesWorkingDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := Launch(t.Context(), Spec{Operation: "test working directory", Executable: "/bin/sh", Directory: directory, Arguments: []string{"-c", "pwd -P > working-directory"}}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(directory, "working-directory"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want+"\n" {
		t.Fatalf("working directory = %q, want %q", got, want)
	}
}
