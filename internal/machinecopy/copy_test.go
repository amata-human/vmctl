// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machinecopy

import (
	"errors"
	"testing"

	toolscp "github.com/NVIDIA/vmctl/internal/clients/scp"
	scpdry "github.com/NVIDIA/vmctl/internal/clients/scp/dryrun"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

func TestCopyDescribesManagedSCPTransfer(t *testing.T) {
	scp := scpdry.New()
	client := Client{VMExecutable: "/opt/vm tools/vm", Identity: identity.Identity{PrivateKeyPath: "/state/identity", KnownHostsPath: "/state/identity.known_hosts"}, SCP: scp}
	machine := domain.Machine{ID: "abcdef", Name: "node", VsockCID: 42, SSHUser: "ubuntu"}
	request := Request{LocalPath: "/work/input", GuestPath: "tmp/output", Direction: toolscp.ToMachine}
	if err := client.Copy(t.Context(), machine, request); err != nil {
		t.Fatal(err)
	}
	requests := scp.Requests()
	want := toolscp.Request{
		VMExecutable: "/opt/vm tools/vm", IdentityPath: "/state/identity", KnownHostsPath: "/state/identity.known_hosts",
		MachineID: "abcdef", VsockCID: 42, User: "ubuntu",
		LocalPath: "/work/input", GuestPath: "tmp/output", Direction: toolscp.ToMachine,
	}
	if len(requests) != 1 || requests[0] != want {
		t.Fatalf("SCP requests = %#v, want %#v", requests, want)
	}
}

func TestCopyUsesDefaultSSHUser(t *testing.T) {
	scp := scpdry.New()
	if err := (Client{SCP: scp}).Copy(t.Context(), domain.Machine{VsockCID: 42}, Request{}); err != nil {
		t.Fatal(err)
	}
	if got := scp.Requests()[0].User; got != "vm" {
		t.Fatalf("SCP user = %q, want vm", got)
	}
}

func TestCopyMapsMissingSCPClient(t *testing.T) {
	scp := scpdry.New()
	scp.SetError(&toolscp.StartError{Executable: "scp", Missing: true, Cause: errors.New("missing")})
	err := (Client{SCP: scp}).Copy(t.Context(), domain.Machine{Name: "node", VsockCID: 42}, Request{})
	const want = "SCP client is not installed\n  required executable: scp\n  hint: install an OpenSSH client and retry"
	if err == nil || err.Error() != want || !errors.Is(err, toolscp.ErrNotInstalled) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestCopyRejectsMissingVsockIdentity(t *testing.T) {
	scp := scpdry.New()
	err := (Client{SCP: scp}).Copy(t.Context(), domain.Machine{Name: "node"}, Request{})
	const want = "machine does not expose a file-copy connection\n  machine: node\n  missing field: vsock CID\n  hint: recreate the machine with a valid runtime configuration"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if len(scp.Requests()) != 0 {
		t.Fatal("invalid machine invoked SCP")
	}
}
