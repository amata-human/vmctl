// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"golang.org/x/term"
)

// #nosec G101 -- Environment variable name, not a credential.
const snapshotPasswordVariable = "VM_STACK_SNAPSHOT_PASSWORD"

// Keep the request password out of application and child-process environments.
// The daemon already receives caller environment over its authenticated socket;
// it must never consult its own process environment for this password.
func (c *CLI) captureSnapshotPassword(ctx context.Context) context.Context {
	c.snapshotPasswordEnv = ""
	c.snapshotPasswordSet = false
	environment := c.environment
	if c.executionMode != executionDaemon && environment == nil {
		environment = os.Environ()
	}
	filtered := make([]string, 0, len(environment))
	for _, entry := range environment {
		if v, ok := strings.CutPrefix(entry, snapshotPasswordVariable+"="); ok {
			c.snapshotPasswordEnv = v
			c.snapshotPasswordSet = true
		} else {
			filtered = append(filtered, entry)
		}
	}
	if c.snapshotPasswordSet {
		c.environment = filtered
		ctx = invocation.WithProcessState(ctx, c.workingDirectory, filtered)
	}
	return ctx
}

func (c *CLI) snapshotPassword(confirm bool) (string, error) {
	if c.snapshotPasswordSet {
		if c.snapshotPasswordEnv == "" {
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "snapshot password must not be empty", Hint: "set VM_STACK_SNAPSHOT_PASSWORD to a nonempty value or unset it to prompt"}
		}
		return c.snapshotPasswordEnv, nil
	}
	read := c.readSnapshotPassword
	if read == nil {
		f, ok := c.Stdin.(*os.File)
		if !ok || !term.IsTerminal(int(f.Fd())) {
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "snapshot password prompt requires a terminal", Hint: "set VM_STACK_SNAPSHOT_PASSWORD for noninteractive use"}
		}
		read = func() ([]byte, error) { return term.ReadPassword(int(f.Fd())) }
	}
	if _, err := fmt.Fprint(c.Stderr, "Snapshot password: "); err != nil {
		return "", err
	}
	password, err := read()
	if err != nil {
		return "", err
	}
	defer clear(password)
	if _, err := fmt.Fprintln(c.Stderr); err != nil {
		return "", err
	}
	if len(password) == 0 {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "snapshot password must not be empty"}
	}
	if confirm {
		if _, err := fmt.Fprint(c.Stderr, "Confirm snapshot password: "); err != nil {
			return "", err
		}
		again, err := read()
		if err != nil {
			return "", err
		}
		defer clear(again)
		if _, err := fmt.Fprintln(c.Stderr); err != nil {
			return "", err
		}
		if string(password) != string(again) {
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "snapshot passwords do not match"}
		}
	}
	return string(password), nil
}
