// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package subprocess

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/commandlog"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
)

func failureBundleContents(t *testing.T, result error) string {
	t.Helper()
	primary := diagnostic.Primary(result)
	if primary != nil {
		for _, field := range primary.Fields {
			if field.Label == "failure bundle" {
				data, err := os.ReadFile(field.Value)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
		}
	}
	t.Fatalf("missing failure bundle path: %v", result)
	return ""
}

func TestCanceledSubprocessRecordsFinalCauseInBundle(t *testing.T) {
	t.Setenv(DebugDirectoryEnvironment, "")
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("request disconnected before tool startup")
	cancel(cause)
	ctx, bundle := commandlog.BeginFailureBundle(ctx, filepath.Join(t.TempDir(), "failures"), "image build", nil)
	err := Run(ctx, Spec{Operation: "packer build", Executable: "sh", Arguments: []string{"-c", "exit 0"}})
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatalf("subprocess failure = %v, want caller cancellation and cause", err)
	}
	text := failureBundleContents(t, bundle.Finish(err))
	// Check the invocation record separately from the overall build diagnostic:
	// recording before joining the cancellation cause would lose it here.
	_, transcript, found := strings.Cut(text, "--- combined output ---\n")
	if !found || !strings.Contains(transcript, "start error: "+cause.Error()+"\ncontext canceled\n") {
		t.Fatalf("invocation transcript lost the final cancellation cause: %s", text)
	}
}

func TestFailureBundleCapturesOutputByDefaultAndRedactsEffectivePackerVariables(t *testing.T) {
	t.Setenv(DebugDirectoryEnvironment, "")
	secret := "secret-left,\"token\"\nsecret-right"
	encoded := `secret-left%!(PACKER_COMMA)"token"\nsecret-right`
	quotedEncoded := `secret-left%!(PACKER_COMMA)\"token\"\nsecret-right`
	ctx := invocation.WithProcessState(t.Context(), t.TempDir(), []string{
		"PATH=" + os.Getenv("PATH"), "PKR_VAR_inherited=" + secret,
	})
	ctx, bundle := commandlog.BeginFailureBundle(ctx, filepath.Join(t.TempDir(), "failures"), "image build", nil)
	commandlog.SetFailurePhase(ctx, "packer build")
	err := Run(ctx, Spec{
		Operation: "packer build", Executable: "sh",
		Arguments: []string{"-c", "printf 'stdout marker\\n'; printf '%s\\n' \"$PKR_VAR_inherited\"; printf '%s\\n' '" + encoded + "' '" + quotedEncoded + "'; printf 'nested stderr marker\\n' >&2; exit 23"},
		Stdout:    io.Discard, Stderr: io.Discard,
	})
	if err == nil {
		t.Fatal("failing subprocess succeeded")
	}
	result := bundle.Finish(err)
	if !errors.Is(result, err) {
		t.Fatalf("subprocess failure was lost: %v", result)
	}
	primary := diagnostic.Primary(result)
	var path string
	if primary != nil {
		for _, field := range primary.Fields {
			if field.Label == "failure bundle" {
				path = field.Value
			}
		}
	}
	if path == "" {
		t.Fatalf("missing failure bundle path: %v", result)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	text := string(data)
	for _, marker := range []string{"stdout marker", "nested stderr marker", "[redacted]", "packer build"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("bundle missing %q", marker)
		}
	}
	for _, forbidden := range []string{secret, encoded, quotedEncoded, "secret-left", "secret-right", "PKR_VAR_inherited="} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("bundle retained a credential or environment value: %q", forbidden)
		}
	}
}
