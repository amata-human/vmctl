// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package tpmclear

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func TestClearPreservesEndorsementIdentity(t *testing.T) {
	for _, tc := range []struct {
		name          string
		clearDisabled bool
	}{{"tpm", false}, {"tpm,with-comma", false}, {"clear-disabled", true}} {
		t.Run(tc.name, func(t *testing.T) {
			testClearPreservesEndorsementIdentity(t, tc.name, tc.clearDisabled)
		})
	}
}

func testClearPreservesEndorsementIdentity(t *testing.T, stateName string, clearDisabled bool) {
	t.Helper()
	tools := []string{"swtpm", "tpm2_createprimary", "tpm2_nvdefine", "tpm2_getcap"}
	if clearDisabled {
		tools = append(tools, "tpm2_clearcontrol")
	}
	for _, name := range tools {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(name + " unavailable")
		}
	}
	// Unix socket paths are length limited.
	root, err := os.MkdirTemp("", "vtpm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, stateName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(root, "sock")
	snapshot := func(before bool) []byte {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		cmd := exec.CommandContext(ctx, "swtpm", "socket", "--tpm2", "--tpmstate", "dir=.", "--server", "type=unixio,path="+socket, "--ctrl", "type=unixio,path="+socket+".ctrl", "--flags", "not-need-init,startup-clear")
		cmd.Dir = dir
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		defer func() { cancel(); _ = cmd.Wait(); _ = os.Remove(socket); _ = os.Remove(socket + ".ctrl") }()
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(socket); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		run := func(name string, args ...string) []byte {
			t.Helper()
			c := exec.CommandContext(ctx, name, args...)
			c.Dir = root
			c.Env = append(os.Environ(), "TPM2TOOLS_TCTI=swtpm:path="+socket)
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v: %s", name, err, out)
			}
			return out
		}
		if before {
			run("tpm2_nvdefine", "0x1500016", "-C", "o", "-s", "8")
			if clearDisabled {
				// The guest's lockout authority can disable clearing; the BMC's
				// offline platform authority must re-enable it before clearing.
				run("tpm2_clearcontrol", "-C", "l", "s")
			}
		}
		if clearDisabled {
			properties := run("tpm2_getcap", "properties-variable")
			want := "disableClear: 0"
			if before {
				want = "disableClear: 1"
			}
			if !strings.Contains(strings.Join(strings.Fields(string(properties)), " "), want) {
				t.Fatalf("expected %s in permanent properties: %s", want, properties)
			}
		}
		handles := run("tpm2_getcap", "handles-nv-index")
		if bytes.Contains(bytes.ToLower(handles), []byte("1500016")) != before {
			t.Fatalf("unexpected NV handles %s", handles)
		}
		run("tpm2_createprimary", "-C", "e", "-G", "ecc", "-o", "ek.pub")
		key, err := os.ReadFile(filepath.Join(root, "ek.pub"))
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	before := snapshot(true)
	for range 2 {
		if err := StageClear(dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := ApplyPendingClear(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir + ".clear-pending"); !os.IsNotExist(err) {
		t.Fatalf("marker after clear: %v", err)
	}
	if !bytes.Equal(before, snapshot(false)) {
		t.Fatal("endorsement primary changed")
	}
}

func TestFailedClearRetainsRequest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tpm")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ApplyPendingClear(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err := StageClear(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	err := ApplyPendingClear(t.Context(), dir)
	var diag *diagnostic.Error
	if !errors.As(err, &diag) || diag.Code != diagnostic.CodeUnavailable || !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing-emulator failure lost its classification or cause: %v", err)
	}
	want := fmt.Sprintf("pending TPM clear could not be applied\n  TPM state directory: %s\n  pending request: retained for retry\n  reason: start TPM clear emulator: exec: \"swtpm\": executable file not found in $PATH\n  hint: install swtpm on the host and retry the machine's cold start", dir)
	if err.Error() != want {
		t.Fatalf("diagnostic = %q, want %q", err.Error(), want)
	}
	if _, err := os.Stat(dir + ".clear-pending"); err != nil {
		t.Fatal(err)
	}
}

func TestClearDiagnosticPreservesFailureDetails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
		code  diagnostic.Code
		hint  string
	}{
		{"deadline", context.DeadlineExceeded, diagnostic.CodeTimeout, "check host load and TPM emulator responsiveness, then retry the machine's cold start"},
		{"socket deadline", os.ErrDeadlineExceeded, diagnostic.CodeTimeout, "check host load and TPM emulator responsiveness, then retry the machine's cold start"},
		{"permission", os.ErrPermission, diagnostic.CodePermission, "check TPM state permissions and host security-policy denials, then retry the machine's cold start"},
		{"TPM rejection", errors.New("TPM2_Clear: TPM returned 0x120"), diagnostic.CodeUnavailable, "resolve the reported problem and retry the machine's cold start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := fmt.Errorf("offline clear: %w", tc.cause)
			err := clearDiagnostic("pending TPM clear could not be applied", "/state/tpm", "retained for retry", cause)
			var diag *diagnostic.Error
			if !errors.As(err, &diag) || diag.Code != tc.code || !errors.Is(err, tc.cause) {
				t.Fatalf("failure classification or cause was lost: %v", err)
			}
			want := "pending TPM clear could not be applied\n  TPM state directory: /state/tpm\n  pending request: retained for retry\n  reason: " + cause.Error() + "\n  hint: " + tc.hint
			if err.Error() != want {
				t.Fatalf("diagnostic = %q, want %q", err.Error(), want)
			}
		})
	}
}
