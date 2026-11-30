// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

type Dialer interface {
	DialContext(context.Context, uint32, uint32) (net.Conn, error)
}

type SSHProvider struct {
	Identity func(context.Context, domain.Machine) (identity.Identity, error)
	Dialer   Dialer
	StateDir string
	// StrictHostKeyChecking verifies guest host keys against the managed
	// known_hosts file for command probes.
	StrictHostKeyChecking bool
	Executable            func() (string, error)
	SSH                   toolssh.Client
}

func (p SSHProvider) Check(ctx context.Context, machine domain.Machine, spec domain.ProbeSpec) (domain.ProbeObservation, error) {
	if len(spec.Command) == 0 {
		if p.Dialer == nil {
			return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "SSH transport provider is unavailable"}, &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "SSH readiness transport provider is unavailable",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
				Hint:   "install or enable the SSH transport provider before retrying",
				Cause:  classifyProviderFailure(ErrDependencyUnavailable, nil),
			}
		}
		conn, err := p.Dialer.DialContext(ctx, machine.VsockCID, 22)
		if err != nil {
			detail, cause := connectionReason(ctx, err)
			return domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: detail}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "SSH readiness connection failed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrTransportUnavailable, cause)}
		}
		banner, err := readSSHBanner(ctx, conn, spec.Timeout.Duration())
		if err != nil {
			detail, cause := connectionReason(ctx, err)
			observation := domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: detail}
			failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "SSH readiness response could not be read", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrTransportUnavailable, cause)}
			return closeProbeResource(observation, failure, conn, "SSH readiness connection")
		}
		if banner != "SSH-" {
			failure := &diagnostic.Error{
				Code: diagnostic.CodeUnavailable, Summary: "SSH readiness response is invalid",
				Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
				Hint:   "verify that the guest SSH service is listening on port 22",
				Cause:  classifyProviderFailure(ErrProtocolViolation, nil),
			}
			return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: "invalid SSH response"}, failure, conn, "SSH readiness connection")
		}
		return closeProbeResource(domain.ProbeObservation{Status: domain.ProbeHealthy, Detail: "SSH banner received"}, nil, conn, "SSH readiness connection")
	}
	resolve := p.Identity
	if resolve == nil {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "managed SSH identity is unavailable"}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "SSH identity resolver is unavailable",
			Cause: classifyProviderFailure(ErrDependencyUnavailable, nil),
		}
	}
	managedIdentity, err := resolve(ctx, machine)
	if err != nil {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "managed SSH identity is unavailable"}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "managed SSH identity is unavailable for readiness check",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrDependencyUnavailable, err),
		}
	}
	var executable string
	if p.Executable != nil {
		executable, err = p.Executable()
	} else {
		executable, err = os.Executable()
	}
	if err != nil {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "vm executable could not be located"}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm executable could not be located for SSH readiness", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrDependencyUnavailable, err)}
	}
	user := spec.User
	if user == "" {
		user = machine.SSHUser
	}
	if user == "" {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "SSH probe has no user"}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "SSH readiness probe has no user",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "configure an SSH user for the readiness check and retry",
			Cause:  classifyProviderFailure(ErrInvalidConfiguration, nil),
		}
	}
	client := p.SSH
	if client == nil {
		client = toolssh.NewLive(nil, nil, nil)
	}
	result, err := client.Run(ctx, toolssh.SessionRequest{
		VMExecutable: executable, IdentityPath: managedIdentity.PrivateKeyPath, KnownHostsPath: managedIdentity.KnownHostsPath,
		MachineID: machine.ID, VsockCID: machine.VsockCID, User: user,
		Command: spec.Command,
	})
	if err != nil {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "SSH client could not be started"}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "SSH readiness command could not be started", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrDependencyUnavailable, err)}
	}
	if result.ExitCode == 0 {
		return domain.ProbeObservation{Status: domain.ProbeHealthy, Detail: "command completed"}, nil
	}
	code := result.ExitCode
	return domain.ProbeObservation{Status: domain.ProbeUnhealthy, ExitCode: &code, Detail: fmt.Sprintf("command exited with status %d", code)}, nil
}

type sshBannerResult struct {
	banner string
	err    error
}

func readSSHBanner(ctx context.Context, conn io.Reader, timeout time.Duration) (string, error) {
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result := make(chan sshBannerResult, 1)
	go func() {
		banner := make([]byte, 4)
		_, err := io.ReadFull(conn, banner)
		result <- sshBannerResult{banner: string(banner), err: err}
	}()

	select {
	case <-readCtx.Done():
		return "", readCtx.Err()
	case result := <-result:
		return result.banner, result.err
	}
}
