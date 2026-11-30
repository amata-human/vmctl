// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/NVIDIA/vmctl/internal/action"
	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/recoverymatrix"
)

type copyRecoverySCP struct {
	mu     sync.Mutex
	guest  map[string][]byte
	latest toolscp.Request
}

func (c *copyRecoverySCP) Copy(ctx context.Context, request toolscp.Request) error {
	return action.Do(ctx, toolscp.CopyAction, func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.latest = request
		switch request.Direction {
		case toolscp.ToMachine:
			payload, err := os.ReadFile(request.LocalPath) // #nosec G304 -- recovery fixture path comes from the command under test
			if err != nil {
				return err
			}
			c.guest[request.GuestPath] = append([]byte(nil), payload...)
			return nil
		case toolscp.FromMachine:
			payload, ok := c.guest[request.GuestPath]
			if !ok {
				return fmt.Errorf("guest fixture path %q does not exist", request.GuestPath)
			}
			return os.WriteFile(request.LocalPath, payload, 0o600)
		default:
			return fmt.Errorf("unexpected copy direction %d", request.Direction)
		}
	})
}

func (c *copyRecoverySCP) guestContents(path string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.guest[path]...)
}

func (c *copyRecoverySCP) request() toolscp.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

type cliCopyRecoveryFixture struct {
	cli       *testCLI
	scp       *copyRecoverySCP
	args      []string
	payload   []byte
	localPath string
	guestPath string
	direction toolscp.Direction
}

func newCLICopyRecoveryFixture(t *testing.T, direction toolscp.Direction) *cliCopyRecoveryFixture {
	t.Helper()
	var stdout, stderr bytes.Buffer
	command := newTestCLI(&stdout, &stderr)
	command.Store = stateWithCopyMachine(t, domain.MachineRunning)
	command.Reconciler = nil
	command.workingDirectory = t.TempDir()
	if _, err := command.Store.GuestSSHIdentity(t.Context(), domain.Machine{}); err != nil {
		t.Fatalf("prepare managed identity: %v", err)
	}
	scp := &copyRecoverySCP{guest: make(map[string][]byte)}
	command.CopySCP = scp
	fixture := &cliCopyRecoveryFixture{
		cli: command, scp: scp, payload: []byte("recovery payload"),
		localPath: filepath.Join(command.workingDirectory, "payload"), guestPath: "/tmp/payload",
		direction: direction,
	}
	if direction == toolscp.ToMachine {
		if err := os.WriteFile(fixture.localPath, fixture.payload, 0o600); err != nil {
			t.Fatalf("write local source fixture: %v", err)
		}
		fixture.args = []string{"cp", "./payload", "node:/tmp/payload"}
	} else {
		scp.guest[fixture.guestPath] = append([]byte(nil), fixture.payload...)
		fixture.args = []string{"cp", "node:/tmp/payload", "./payload"}
	}
	return fixture
}

func runCLICopyRecovery(ctx context.Context, fixture *cliCopyRecoveryFixture) error {
	if code := fixture.cli.Run(ctx, fixture.args); code != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("copy command exited with status %d", code)
	}
	return nil
}

func verifyCLICopyRecovery(t *testing.T, fixture *cliCopyRecoveryFixture) {
	t.Helper()
	var payload []byte
	if fixture.direction == toolscp.ToMachine {
		payload = fixture.scp.guestContents(fixture.guestPath)
	} else {
		var err error
		payload, err = os.ReadFile(fixture.localPath) // #nosec G304 -- fixed recovery fixture path
		if err != nil {
			t.Fatalf("read recovered local destination: %v", err)
		}
	}
	if !bytes.Equal(payload, fixture.payload) {
		t.Fatalf("recovered payload = %q, want %q", payload, fixture.payload)
	}
	request := fixture.scp.request()
	if request.Direction != fixture.direction || request.LocalPath != fixture.localPath || request.GuestPath != fixture.guestPath {
		t.Fatalf("recovered SCP request = %#v", request)
	}
}

func TestCLICopyRecoversAfterEveryTransferBoundary(t *testing.T) {
	for _, test := range []struct {
		name      string
		direction toolscp.Direction
	}{
		{name: "local to machine", direction: toolscp.ToMachine},
		{name: "machine to local", direction: toolscp.FromMachine},
	} {
		t.Run(test.name, func(t *testing.T) {
			recoverymatrix.Exercise(t, recoverymatrix.Scenario[*cliCopyRecoveryFixture]{
				New:             func(t *testing.T) *cliCopyRecoveryFixture { return newCLICopyRecoveryFixture(t, test.direction) },
				Run:             runCLICopyRecovery,
				Verify:          verifyCLICopyRecovery,
				CancelAtActions: true,
				WantPlan:        []string{toolscp.CopyAction},
			})
		})
	}
}
