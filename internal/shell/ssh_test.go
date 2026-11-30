// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package shell

import (
	"errors"
	"testing"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	sshdry "github.com/NVIDIA/vmctl/internal/clients/ssh/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

func TestOpenDescribesManagedSSHSession(t *testing.T) {
	ssh := sshdry.New()
	client := Client{VMExecutable: "/opt/vm tools/vm", Identity: identity.Identity{PrivateKeyPath: "/state/identity", KnownHostsPath: "/state/identity.known_hosts"}, SSH: ssh}
	machine := domain.Machine{ID: "abcdef", Name: "node", VsockCID: 42, SSHUser: "ubuntu"}
	command := []string{"printf", "%s\n", "two words", "it's literal", "$HOME"}
	if err := client.Open(t.Context(), machine, command); err != nil {
		t.Fatal(err)
	}
	actions := ssh.Actions()
	want := toolssh.SessionRequest{
		VMExecutable: "/opt/vm tools/vm", IdentityPath: "/state/identity", KnownHostsPath: "/state/identity.known_hosts",
		MachineID: "abcdef", VsockCID: 42, User: "ubuntu", Command: command,
	}
	if len(actions) != 1 || actions[0].Request.MachineID != want.MachineID || actions[0].Request.VMExecutable != want.VMExecutable || actions[0].Request.IdentityPath != want.IdentityPath || actions[0].Request.KnownHostsPath != want.KnownHostsPath || actions[0].Request.User != want.User || len(actions[0].Request.Command) != len(want.Command) {
		t.Fatalf("actions = %#v, want request %#v", actions, want)
	}
}

func TestOpenUsesDefaultSSHUser(t *testing.T) {
	ssh := sshdry.New()
	err := (Client{SSH: ssh}).Open(t.Context(), domain.Machine{ID: "abcdef", Name: "node", VsockCID: 42}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := ssh.Actions()[0].Request.User; got != "vm" {
		t.Fatalf("user = %q, want vm", got)
	}
}

func TestOpenMapsMissingSSHClient(t *testing.T) {
	ssh := sshdry.New()
	ssh.AddFault(sshdry.Fault{Operation: toolssh.OperationOpen, Err: toolssh.ErrNotInstalled})
	err := (Client{SSH: ssh}).Open(t.Context(), domain.Machine{Name: "node", VsockCID: 42}, nil)
	const want = "SSH client is not installed\n  required executable: ssh\n  hint: install an OpenSSH client and retry"
	if err == nil || err.Error() != want || !errors.Is(err, toolssh.ErrNotInstalled) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
