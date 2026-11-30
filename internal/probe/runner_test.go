// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	toolssh "github.com/NVIDIA/vmctl/internal/clients/ssh"
	sshdry "github.com/NVIDIA/vmctl/internal/clients/ssh/dryrun"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identity"
)

type fakeProvider struct {
	statuses []domain.ProbeStatus
	calls    int
}

type providerResult struct {
	observation domain.ProbeObservation
	err         error
}

type scriptedProvider struct {
	results []providerResult
	calls   int
}

func (p *scriptedProvider) Check(context.Context, domain.Machine, domain.ProbeSpec) (domain.ProbeObservation, error) {
	result := p.results[p.calls]
	p.calls++
	return result.observation, result.err
}

func classifiedProbeError(kind, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "probe attempt failed", Cause: classifyProviderFailure(kind, cause)}
}

func (p *fakeProvider) Check(context.Context, domain.Machine, domain.ProbeSpec) (domain.ProbeObservation, error) {
	status := p.statuses[p.calls]
	p.calls++
	return domain.ProbeObservation{Status: status, Detail: string(status)}, nil
}

func TestRunnerAttemptsAndBootScopedObservation(t *testing.T) {
	provider := &fakeProvider{statuses: []domain.ProbeStatus{domain.ProbeUnhealthy, domain.ProbeHealthy}}
	runner := Runner{Providers: map[string]Provider{"fake": provider}, Now: func() time.Time { return time.Unix(10, 0) }}
	machine := domain.Machine{Name: "node", Runtime: &domain.Runtime{BootID: "boot-2"}, Probes: &domain.ProbeRegistration{Health: &domain.ProbeSpec{Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 2}}}
	observation, err := runner.Check(t.Context(), machine, "health")
	if err != nil || observation.Status != domain.ProbeHealthy || observation.BootID != "boot-2" || provider.calls != 2 {
		t.Fatalf("observation = %#v, calls = %d, error = %v", observation, provider.calls, err)
	}
}

func TestRunnerUsesProviderSentinelsForAttemptPolicy(t *testing.T) {
	tests := []struct {
		name         string
		results      []providerResult
		wantStatus   domain.ProbeStatus
		wantCalls    int
		wantWarnings int
		wantErr      error
	}{
		{
			name: "protocol violation is terminal",
			results: []providerResult{{
				observation: domain.ProbeObservation{Status: domain.ProbeUnhealthy},
				err:         classifiedProbeError(ErrProtocolViolation, errors.New("invalid response frame")),
			}},
			wantStatus: domain.ProbeUnhealthy, wantCalls: 1, wantErr: ErrProtocolViolation,
		},
		{
			name: "transport failure retries",
			results: []providerResult{
				{observation: domain.ProbeObservation{Status: domain.ProbeUnavailable}, err: classifiedProbeError(ErrTransportUnavailable, errors.New("connection refused"))},
				{observation: domain.ProbeObservation{Status: domain.ProbeHealthy}},
			},
			wantStatus: domain.ProbeHealthy, wantCalls: 2,
		},
		{
			name: "cleanup failure warns and retries",
			results: []providerResult{
				{observation: domain.ProbeObservation{Status: domain.ProbeUnavailable}, err: classifiedProbeError(ErrCleanupFailed, errors.New("close failed"))},
				{observation: domain.ProbeObservation{Status: domain.ProbeHealthy}},
			},
			wantStatus: domain.ProbeHealthy, wantCalls: 2, wantWarnings: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &scriptedProvider{results: test.results}
			var warnings []error
			runner := Runner{Providers: map[string]Provider{"fake": provider}, Warn: func(err error) error {
				warnings = append(warnings, err)
				return nil
			}}
			machine := domain.Machine{Name: "node", Probes: &domain.ProbeRegistration{Health: &domain.ProbeSpec{
				Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 3,
			}}}
			observation, err := runner.Check(t.Context(), machine, "health")
			if observation.Status != test.wantStatus || provider.calls != test.wantCalls || len(warnings) != test.wantWarnings {
				t.Fatalf("observation = %#v, calls = %d, warnings = %d, error = %v", observation, provider.calls, len(warnings), err)
			}
			if test.wantErr == nil && err != nil {
				t.Fatalf("Check() error = %v", err)
			}
			if test.wantErr != nil && !errors.Is(err, test.wantErr) {
				t.Fatalf("Check() error = %v, want errors.Is(_, %v)", err, test.wantErr)
			}
			for _, warning := range warnings {
				if !errors.Is(warning, ErrCleanupFailed) {
					t.Fatalf("warning = %v, want cleanup classification", warning)
				}
			}
		})
	}
}

func TestRunnerDoesNotLogRelatedCleanupFailureOnTerminalError(t *testing.T) {
	protocolFailure := classifiedProbeError(ErrProtocolViolation, errors.New("invalid response frame"))
	cleanupFailure := classifiedProbeError(ErrCleanupFailed, errors.New("close failed"))
	provider := &scriptedProvider{results: []providerResult{{
		observation: domain.ProbeObservation{Status: domain.ProbeUnavailable},
		err:         diagnostic.WithRelated(protocolFailure, cleanupFailure),
	}}}
	warnings := 0
	runner := Runner{Providers: map[string]Provider{"fake": provider}, Warn: func(error) error { warnings++; return nil }}
	machine := domain.Machine{Name: "node", Probes: &domain.ProbeRegistration{Health: &domain.ProbeSpec{
		Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 3,
	}}}

	_, err := runner.Check(t.Context(), machine, "health")
	if !errors.Is(err, ErrProtocolViolation) || provider.calls != 1 || warnings != 0 {
		t.Fatalf("calls = %d, warnings = %d, error = %v", provider.calls, warnings, err)
	}
}

func TestRunnerWarnsAboutRelatedCleanupFailureBeforeRetry(t *testing.T) {
	transportFailure := classifiedProbeError(ErrTransportUnavailable, errors.New("connection reset"))
	cleanupFailure := &diagnostic.Error{
		Code:    diagnostic.CodeUnavailable,
		Summary: "HTTP probe response body could not be closed",
		Cause:   classifyProviderFailure(ErrCleanupFailed, errors.New("response body close failed")),
	}
	provider := &scriptedProvider{results: []providerResult{
		{
			observation: domain.ProbeObservation{Status: domain.ProbeUnavailable},
			err:         diagnostic.WithRelated(transportFailure, cleanupFailure),
		},
		{observation: domain.ProbeObservation{Status: domain.ProbeHealthy}},
	}}
	var warning string
	runner := Runner{Providers: map[string]Provider{"fake": provider}, Warn: func(err error) error {
		if provider.calls != 1 {
			t.Fatalf("warning emitted after %d provider calls, want immediately before retry", provider.calls)
		}
		if !errors.Is(err, ErrCleanupFailed) || errors.Is(err, ErrTransportUnavailable) {
			t.Fatalf("warning error = %v, want only cleanup failure", err)
		}
		warning = err.Error()
		return nil
	}}
	machine := domain.Machine{Name: "node", Probes: &domain.ProbeRegistration{Health: &domain.ProbeSpec{
		Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 2,
	}}}

	observation, err := runner.Check(t.Context(), machine, "health")
	if err != nil || observation.Status != domain.ProbeHealthy || provider.calls != 2 {
		t.Fatalf("observation = %#v, calls = %d, error = %v", observation, provider.calls, err)
	}
	want := "HTTP probe response body could not be closed\n  system error: response body close failed"
	if warning != want {
		t.Fatalf("warning = %q, want %q", warning, want)
	}
}

func TestRunnerReturnsWarningSinkFailureInsteadOfRetrying(t *testing.T) {
	writeErr := errors.New("standard error is closed")
	provider := &scriptedProvider{results: []providerResult{
		{observation: domain.ProbeObservation{Status: domain.ProbeUnavailable}, err: classifiedProbeError(ErrCleanupFailed, errors.New("close failed"))},
		{observation: domain.ProbeObservation{Status: domain.ProbeHealthy}},
	}}
	runner := Runner{Providers: map[string]Provider{"fake": provider}, Warn: func(error) error { return writeErr }}
	machine := domain.Machine{Name: "node", Probes: &domain.ProbeRegistration{Health: &domain.ProbeSpec{
		Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 3,
	}}}

	_, err := runner.Check(t.Context(), machine, "health")
	if !errors.Is(err, writeErr) || !errors.Is(err, ErrCleanupFailed) || provider.calls != 1 {
		t.Fatalf("calls = %d, error = %v", provider.calls, err)
	}
}

func TestRunnerWaitRetriesTransportUnavailableObservation(t *testing.T) {
	provider := &scriptedProvider{results: []providerResult{
		{observation: domain.ProbeObservation{Status: domain.ProbeUnavailable}, err: classifiedProbeError(ErrTransportUnavailable, errors.New("connection refused"))},
		{observation: domain.ProbeObservation{Status: domain.ProbeHealthy}},
	}}
	runner := Runner{Providers: map[string]Provider{"fake": provider}, Warn: func(error) error {
		t.Fatal("transport retry must not be logged as a cleanup warning")
		return nil
	}}
	machine := domain.Machine{Name: "node", Probes: &domain.ProbeRegistration{Readiness: &domain.ProbeSpec{
		Provider: "fake", Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1,
	}}}

	observation, err := runner.Wait(t.Context(), machine, "readiness")
	if err != nil || observation.Status != domain.ProbeHealthy || provider.calls != 2 {
		t.Fatalf("observation = %#v, calls = %d, error = %v", observation, provider.calls, err)
	}
}

func TestProviderClassificationPreservesUnderlyingSystemError(t *testing.T) {
	cause := errors.New("ssh read deadline could not be configured")
	err := classifiedProbeError(ErrDependencyUnavailable, cause)
	if !errors.Is(err, ErrDependencyUnavailable) || !errors.Is(err, cause) {
		t.Fatalf("error does not retain classification and cause: %v", err)
	}
	want := "probe attempt failed\n  system error: ssh read deadline could not be configured"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestSSHReadinessWaitSupportsMultipleReboots(t *testing.T) {
	provider := &fakeProvider{statuses: []domain.ProbeStatus{
		domain.ProbeHealthy, domain.ProbeUnhealthy,
		domain.ProbeHealthy, domain.ProbeUnhealthy,
		domain.ProbeHealthy,
	}}
	runner := Runner{Providers: map[string]Provider{"ssh": provider}}
	machine := domain.Machine{Name: "node", Probes: &domain.ProbeRegistration{Readiness: &domain.ProbeSpec{
		Provider: "ssh", Reboots: 2, Timeout: domain.ProbeDuration(time.Second),
		Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1,
	}}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	observation, err := runner.Wait(ctx, machine, "readiness")
	if err != nil || observation.Status != domain.ProbeHealthy || provider.calls != 5 {
		t.Fatalf("observation = %#v, calls = %d, error = %v", observation, provider.calls, err)
	}
}

func TestSSHCommandReadinessDoesNotInferNetworkBootReboot(t *testing.T) {
	provider := &fakeProvider{statuses: []domain.ProbeStatus{domain.ProbeHealthy}}
	runner := Runner{Providers: map[string]Provider{"ssh": provider}}
	machine := domain.Machine{Name: "node", BootOnceNetwork: true, Probes: &domain.ProbeRegistration{Readiness: &domain.ProbeSpec{
		Provider: "ssh", Command: []string{"test", "-f", "/etc/installed"},
		Timeout: domain.ProbeDuration(time.Second), Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1,
	}}}

	observation, err := runner.Wait(t.Context(), machine, "readiness")
	if err != nil || observation.Status != domain.ProbeHealthy || provider.calls != 1 {
		t.Fatalf("observation = %#v, calls = %d, error = %v", observation, provider.calls, err)
	}
}

func TestRunnerWaitExplainsUnavailableReadinessCheck(t *testing.T) {
	runner := Runner{Providers: map[string]Provider{
		"ssh": unavailableProvider{detail: "SSH client could not be started"},
	}}
	machine := domain.Machine{Name: "network", Probes: &domain.ProbeRegistration{Readiness: &domain.ProbeSpec{
		Provider: "ssh", Timeout: domain.ProbeDuration(time.Second),
		Interval: domain.ProbeDuration(time.Millisecond), Attempts: 1,
	}}}

	_, err := runner.Wait(t.Context(), machine, "readiness")
	want := "machine readiness could not be checked\n" +
		"  machine: network\n" +
		"  check: SSH\n" +
		"  reason: SSH client could not be started\n" +
		"  hint: verify that an OpenSSH client is installed and executable, then retry"
	if err == nil || err.Error() != want {
		t.Fatalf("Wait() error = %q, want %q", err, want)
	}
}

type unavailableProvider struct{ detail string }

func (p unavailableProvider) Check(context.Context, domain.Machine, domain.ProbeSpec) (domain.ProbeObservation, error) {
	return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: p.detail}, nil
}

type pipeDialer struct{ dial func() (net.Conn, error) }

func (d pipeDialer) DialContext(context.Context, uint32, uint32) (net.Conn, error) { return d.dial() }

type unixDialerFunc func(context.Context, string, string) (net.Conn, error)

func (f unixDialerFunc) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return f(ctx, network, address)
}

type deadlineFailureConn struct {
	net.Conn
	err error
}

func (c deadlineFailureConn) SetDeadline(time.Time) error     { return c.err }
func (c deadlineFailureConn) SetReadDeadline(time.Time) error { return c.err }

type closeFailureConn struct {
	net.Conn
	err error
}

func (c closeFailureConn) Close() error { return errors.Join(c.Conn.Close(), c.err) }

func TestSSHProviderReadsBannerWithoutConnectionDeadlineSupport(t *testing.T) {
	serverErr := make(chan error, 1)
	provider := SSHProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			_, writeErr := server.Write([]byte("SSH-"))
			serverErr <- errors.Join(writeErr, server.Close())
		}()
		return deadlineFailureConn{Conn: client, err: errors.New("deadline unsupported")}, nil
	}}}

	observation, err := provider.Check(t.Context(), domain.Machine{Name: "network", VsockCID: 42}, domain.ProbeSpec{Timeout: domain.ProbeDuration(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Status != domain.ProbeHealthy || observation.Detail != "SSH banner received" {
		t.Fatalf("observation = %#v, want healthy SSH banner", observation)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestSSHProviderStopsBannerReadAtTimeout(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	provider := SSHProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) { return client, nil }}}

	started := time.Now()
	observation, err := provider.Check(t.Context(), domain.Machine{Name: "network", VsockCID: 42}, domain.ProbeSpec{Timeout: domain.ProbeDuration(10 * time.Millisecond)})
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Check() took %s, want less than 1s", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Check() error = %v, want deadline exceeded", err)
	}
	if observation.Status != domain.ProbeUnhealthy || observation.Detail != "probe timed out" {
		t.Fatalf("observation = %#v, want timed-out SSH probe", observation)
	}
	want := "SSH readiness response could not be read\n" +
		"  machine: network\n" +
		"  system error: context deadline exceeded"
	if err.Error() != want {
		t.Fatalf("Check() error = %q, want %q", err, want)
	}
}

func TestProbeProvidersReportDeadlineConfigurationFailure(t *testing.T) {
	deadlineErr := errors.New("deadline unsupported")
	connection := func() net.Conn {
		client, server := net.Pipe()
		t.Cleanup(func() {
			if err := server.Close(); err != nil {
				t.Error(err)
			}
		})
		return deadlineFailureConn{Conn: client, err: deadlineErr}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	tests := []struct {
		name    string
		check   func() (domain.ProbeObservation, error)
		detail  string
		summary string
	}{
		{name: "cloud-init", check: func() (domain.ProbeObservation, error) {
			provider := CloudInitProvider{Dialer: unixDialerFunc(func(context.Context, string, string) (net.Conn, error) { return connection(), nil })}
			return provider.Check(ctx, domain.Machine{Runtime: &domain.Runtime{SerialPath: "/serial"}}, domain.ProbeSpec{})
		}, detail: "cloud-init readiness check setup failed", summary: "cloud-init readiness check could not be configured"},
		{name: "guest agent", check: func() (domain.ProbeObservation, error) {
			provider := GuestAgentProvider{Dialer: unixDialerFunc(func(context.Context, string, string) (net.Conn, error) { return connection(), nil })}
			return provider.Check(ctx, domain.Machine{Runtime: &domain.Runtime{GuestAgentPath: "/agent"}}, domain.ProbeSpec{Command: []string{"true"}})
		}, detail: "QEMU guest agent check setup failed", summary: "QEMU guest agent check could not be configured"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			observation, err := test.check()
			if err == nil || !errors.Is(err, deadlineErr) || !errors.Is(err, ErrDependencyUnavailable) || observation.Status != domain.ProbeUnavailable || observation.Detail != test.detail {
				t.Fatalf("observation = %#v, error = %v", observation, err)
			}
			want := test.summary + "\n  system error: deadline unsupported"
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestHTTPProviderUsesVsockDialerAndRejectsRedirect(t *testing.T) {
	serverErr := make(chan error, 1)
	provider := HTTPProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			var runErr error
			defer func() { serverErr <- errors.Join(runErr, server.Close()) }()
			request, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				runErr = err
				return
			}
			if request.URL.Path != "/healthz" {
				runErr = fmt.Errorf("path = %q", request.URL.Path)
				return
			}
			if _, err := server.Write([]byte("HTTP/1.1 302 Found\r\nLocation: /ok\r\nX-VM-Probe-Detail: deployment failed at agent enrollment\r\nContent-Length: 8\r\n\r\nredirect")); err != nil {
				runErr = err
			}
		}()
		return client, nil
	}}}
	spec := domain.ProbeSpec{Provider: "http", Method: "GET", Port: 8080, Path: "/healthz", SuccessStatuses: []int{200}}
	observation, err := provider.Check(t.Context(), domain.Machine{VsockCID: 42}, spec)
	if err != nil || observation.Status != domain.ProbeUnhealthy || !strings.Contains(observation.Detail, "302") ||
		!strings.Contains(observation.Detail, "deployment failed at agent enrollment") {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestSSHBannerProvider(t *testing.T) {
	serverErr := make(chan error, 1)
	provider := SSHProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			_, writeErr := server.Write([]byte("SSH-"))
			serverErr <- errors.Join(writeErr, server.Close())
		}()
		return client, nil
	}}}
	observation, err := provider.Check(t.Context(), domain.Machine{VsockCID: 42}, domain.ProbeSpec{Timeout: domain.ProbeDuration(time.Second)})
	if err != nil || observation.Status != domain.ProbeHealthy {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestSSHBannerProtocolViolationIsTerminallyClassified(t *testing.T) {
	serverErr := make(chan error, 1)
	provider := SSHProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			_, writeErr := server.Write([]byte("HTTP"))
			serverErr <- errors.Join(writeErr, server.Close())
		}()
		return client, nil
	}}}
	observation, err := provider.Check(t.Context(), domain.Machine{VsockCID: 42}, domain.ProbeSpec{Timeout: domain.ProbeDuration(time.Second)})
	if !errors.Is(err, ErrProtocolViolation) || observation.Status != domain.ProbeUnhealthy || observation.Detail != "invalid SSH response" {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestSSHBannerCloseFailureIsRecoverablyClassified(t *testing.T) {
	closeErr := errors.New("close deadline expired")
	serverErr := make(chan error, 1)
	provider := SSHProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			_, writeErr := server.Write([]byte("SSH-"))
			serverErr <- errors.Join(writeErr, server.Close())
		}()
		return closeFailureConn{Conn: client, err: closeErr}, nil
	}}}
	observation, err := provider.Check(t.Context(), domain.Machine{VsockCID: 42}, domain.ProbeSpec{Timeout: domain.ProbeDuration(time.Second)})
	if !errors.Is(err, ErrCleanupFailed) || !errors.Is(err, closeErr) || observation.Status != domain.ProbeUnavailable {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestSSHCommandProviderUsesSemanticClient(t *testing.T) {
	ssh := sshdry.New()
	provider := SSHProvider{
		Identity: testSSHIdentity(t, t.TempDir(), false), SSH: ssh,
		Executable: func() (string, error) { return "/opt/vm tools/vm", nil },
	}
	machine := domain.Machine{ID: "abcdef", VsockCID: 42, SSHUser: "ubuntu"}
	spec := domain.ProbeSpec{Command: []string{"test", "-f", "/run/ready"}}
	observation, err := provider.Check(t.Context(), machine, spec)
	if err != nil || observation.Status != domain.ProbeHealthy {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	actions := ssh.Actions()
	if len(actions) != 1 || actions[0].Operation != toolssh.OperationRun {
		t.Fatalf("actions = %#v", actions)
	}
	request := actions[0].Request
	if request.VMExecutable != "/opt/vm tools/vm" || request.MachineID != "abcdef" || request.VsockCID != 42 || request.User != "ubuntu" || len(request.Command) != 3 {
		t.Fatalf("request = %#v", request)
	}
}

func TestSSHCommandProviderVerifiesHostKeysOnlyWhenStrict(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(stateDir, "ssh", identity.KnownHostsFile)
	if err := os.WriteFile(knownHosts, []byte("vm-abcdef ssh-ed25519 AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{ID: "abcdef", VsockCID: 42, SSHUser: "ubuntu"}
	spec := domain.ProbeSpec{Command: []string{"true"}}
	for _, tc := range []struct {
		strict bool
		want   string
	}{{strict: false, want: ""}, {strict: true, want: knownHosts}} {
		ssh := sshdry.New()
		provider := SSHProvider{
			Identity: testSSHIdentity(t, stateDir, tc.strict), SSH: ssh,
			Executable: func() (string, error) { return "/usr/bin/vm", nil },
		}
		if observation, err := provider.Check(t.Context(), machine, spec); err != nil || observation.Status != domain.ProbeHealthy {
			t.Fatalf("strict=%v observation = %#v, error = %v", tc.strict, observation, err)
		}
		actions := ssh.Actions()
		if len(actions) != 1 || actions[0].Request.KnownHostsPath != tc.want {
			t.Fatalf("strict=%v actions = %#v, want KnownHostsPath %q", tc.strict, actions, tc.want)
		}
	}
}

func TestSSHCommandProviderStrictFailsClosedWithoutKnownHosts(t *testing.T) {
	ssh := sshdry.New()
	provider := SSHProvider{
		Identity: testSSHIdentity(t, t.TempDir(), true), SSH: ssh,
		Executable: func() (string, error) { return "/usr/bin/vm", nil },
	}
	observation, err := provider.Check(t.Context(), domain.Machine{ID: "abcdef", VsockCID: 42, SSHUser: "ubuntu"}, domain.ProbeSpec{Command: []string{"true"}})
	if err == nil || observation.Status != domain.ProbeUnavailable || !strings.Contains(err.Error(), "strict host key checking requires managed SSH known hosts") {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if actions := ssh.Actions(); len(actions) != 0 {
		t.Fatalf("SSH ran without a known_hosts file under strict checking: %#v", actions)
	}
}

func TestSSHCommandProviderClassifiesRemoteExit(t *testing.T) {
	ssh := sshdry.New()
	ssh.AddOutcome(sshdry.Outcome{Operation: toolssh.OperationRun, Result: toolssh.Result{ExitCode: 7}})
	provider := SSHProvider{
		Identity: testSSHIdentity(t, t.TempDir(), false), SSH: ssh,
		Executable: func() (string, error) { return "/usr/bin/vm", nil },
	}
	observation, err := provider.Check(t.Context(), domain.Machine{ID: "abcdef", VsockCID: 42, SSHUser: "vm"}, domain.ProbeSpec{Command: []string{"false"}})
	if err != nil || observation.Status != domain.ProbeUnhealthy || observation.ExitCode == nil || *observation.ExitCode != 7 || observation.Detail != "command exited with status 7" {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
}

func TestSSHCommandProviderClassifiesLocalClientFailure(t *testing.T) {
	ssh := sshdry.New()
	ssh.AddFault(sshdry.Fault{Operation: toolssh.OperationRun, Err: toolssh.ErrNotInstalled})
	provider := SSHProvider{
		Identity: testSSHIdentity(t, t.TempDir(), false), SSH: ssh,
		Executable: func() (string, error) { return "/usr/bin/vm", nil },
	}
	observation, err := provider.Check(t.Context(), domain.Machine{ID: "abcdef", VsockCID: 42, SSHUser: "vm"}, domain.ProbeSpec{Command: []string{"true"}})
	if err == nil || !errors.Is(err, toolssh.ErrNotInstalled) || !errors.Is(err, ErrDependencyUnavailable) || observation.Status != domain.ProbeUnavailable || observation.Detail != "SSH client could not be started" {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
}

func TestCloudInitProviderReadsFragmentedCurrentStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	serverErr := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverErr <- acceptErr
			return
		}
		var runErr error
		defer func() { serverErr <- errors.Join(runErr, conn.Close()) }()
		if _, err := conn.Write([]byte("boot text VM-CLOUD-")); err != nil {
			runErr = err
			return
		}
		if _, err := conn.Write([]byte("INIT/1 READY\n")); err != nil {
			runErr = err
		}
	}()
	machine := domain.Machine{Runtime: &domain.Runtime{SerialPath: path}}
	spec := domain.ProbeSpec{SuccessMarker: "VM-CLOUD-INIT/1 READY", FailureMarker: "VM-CLOUD-INIT/1 ERROR"}
	observation, err := (CloudInitProvider{}).Check(t.Context(), machine, spec)
	if err != nil || observation.Status != domain.ProbeHealthy {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestCloudInitProviderReadsDurableSerialLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.log")
	if err := os.WriteFile(path, []byte("boot text VM-CLOUD-INIT/1 READY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{Runtime: &domain.Runtime{SerialPath: path}}
	spec := domain.ProbeSpec{SuccessMarker: "VM-CLOUD-INIT/1 READY", FailureMarker: "VM-CLOUD-INIT/1 ERROR"}
	observation, err := (CloudInitProvider{}).Check(t.Context(), machine, spec)
	if err != nil || observation.Status != domain.ProbeHealthy {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
}

func TestCloudInitProviderFollowsGrowingSerialLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serial.log")
	if err := os.WriteFile(path, []byte("booting\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeErr := make(chan error, 1)
	go func() {
		time.Sleep(10 * time.Millisecond)
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			writeErr <- err
			return
		}
		_, err = file.WriteString("VM-CLOUD-INIT/1 READY\n")
		writeErr <- errors.Join(err, file.Close())
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	machine := domain.Machine{Runtime: &domain.Runtime{SerialPath: path}}
	spec := domain.ProbeSpec{SuccessMarker: "VM-CLOUD-INIT/1 READY", FailureMarker: "VM-CLOUD-INIT/1 ERROR"}
	observation, err := (CloudInitProvider{PollInterval: time.Millisecond}).Check(ctx, machine, spec)
	if err != nil || observation.Status != domain.ProbeHealthy {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-writeErr; err != nil {
		t.Fatal(err)
	}
}

func TestGuestAgentExecReportsCappedNonzeroOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qga.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	serverErr := make(chan error, 1)
	go func() { serverErr <- serveFakeAgent(listener, strings.Repeat("failure", 1000)) }()
	provider := GuestAgentProvider{PollInterval: time.Millisecond}
	machine := domain.Machine{Runtime: &domain.Runtime{GuestAgentPath: path}}
	spec := domain.ProbeSpec{Command: []string{"/bin/false"}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	observation, err := provider.Check(ctx, machine, spec)
	if err != nil || observation.Status != domain.ProbeUnhealthy || observation.ExitCode == nil || *observation.ExitCode != 7 || len(observation.Detail) > maxDetail {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func serveFakeAgent(listener net.Listener, output string) (returnErr error) {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, conn.Close()) }()
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadByte(); err != nil {
		return err
	}
	if _, err := reader.ReadBytes('\n'); err != nil {
		return err
	}
	if _, err := conn.Write([]byte("stale response\n\xff{\"return\":1}\n")); err != nil {
		return err
	}
	responses := []any{
		map[string]any{"return": map[string]any{"supported_commands": []map[string]any{{"name": "guest-exec", "enabled": true}, {"name": "guest-exec-status", "enabled": true}}}},
		map[string]any{"return": map[string]any{"pid": 99}},
		map[string]any{"return": map[string]any{"exited": true, "exitcode": 7, "err-data": base64.StdEncoding.EncodeToString([]byte(output))}},
	}
	for _, response := range responses {
		if _, err := reader.ReadBytes('\n'); err != nil {
			return
		}
		data, err := json.Marshal(response)
		if err != nil {
			return err
		}
		if _, err := conn.Write(append(data, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func TestHTTPTransportFailureIsUnhealthy(t *testing.T) {
	provider := HTTPProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) { return nil, errors.New("refused") }}}
	observation, err := provider.Check(t.Context(), domain.Machine{}, domain.ProbeSpec{Method: "GET", Path: "/", Port: 80})
	if err == nil || !errors.Is(err, ErrTransportUnavailable) || observation.Status != domain.ProbeUnhealthy {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
}

func TestHTTPMalformedResponseIsProtocolViolation(t *testing.T) {
	serverErr := make(chan error, 1)
	provider := HTTPProvider{Dialer: pipeDialer{dial: func() (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			var runErr error
			defer func() { serverErr <- errors.Join(runErr, server.Close()) }()
			if _, err := http.ReadRequest(bufio.NewReader(server)); err != nil {
				runErr = err
				return
			}
			if _, err := server.Write([]byte("not-http\r\n\r\n")); err != nil {
				runErr = err
			}
		}()
		return client, nil
	}}}
	observation, err := provider.Check(t.Context(), domain.Machine{}, domain.ProbeSpec{Method: "GET", Path: "/", Port: 80})
	if !errors.Is(err, ErrProtocolViolation) || observation.Status != domain.ProbeUnhealthy || observation.Detail != "invalid HTTP response" {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestCloudInitWithoutCurrentRuntimeIsUnavailable(t *testing.T) {
	observation, err := (CloudInitProvider{}).Check(t.Context(), domain.Machine{}, domain.ProbeSpec{})
	if !errors.Is(err, ErrDependencyUnavailable) || observation.Status != domain.ProbeUnavailable {
		t.Fatalf("observation = %#v, error = %v", observation, err)
	}
}

func TestProbeDetailsDoNotExposeHostErrors(t *testing.T) {
	t.Run("ssh identity path", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(statePath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		observation, err := (SSHProvider{StateDir: statePath}).Check(t.Context(), domain.Machine{}, domain.ProbeSpec{Command: []string{"true"}})
		if err == nil || diagnostic.Primary(err) == nil || observation.Detail != "managed SSH identity is unavailable" || strings.Contains(observation.Detail, statePath) {
			t.Fatalf("observation = %#v, error = %v", observation, err)
		}
	})

	t.Run("invalid HTTP request", func(t *testing.T) {
		observation, err := (HTTPProvider{}).Check(t.Context(), domain.Machine{}, domain.ProbeSpec{Method: "bad\nmethod", Path: "/"})
		if !errors.Is(err, ErrInvalidConfiguration) || observation.Detail != "HTTP probe request is invalid" {
			t.Fatalf("observation = %#v, error = %v", observation, err)
		}
	})

	t.Run("cloud-init socket path", func(t *testing.T) {
		secretPath := filepath.Join(t.TempDir(), "private-serial.sock")
		machine := domain.Machine{Runtime: &domain.Runtime{SerialPath: secretPath}}
		observation, err := (CloudInitProvider{}).Check(t.Context(), machine, domain.ProbeSpec{})
		if err == nil || observation.Detail != "connection unavailable" || strings.Contains(observation.Detail, secretPath) {
			t.Fatalf("observation = %#v, error = %v", observation, err)
		}
	})
}

func TestSSHCommandProviderUsesResolvedStackIdentity(t *testing.T) {
	client := sshdry.New()
	provider := SSHProvider{
		StateDir: t.TempDir(), SSH: client,
		Executable: func() (string, error) { return "/usr/bin/vm", nil },
		Identity: func(_ context.Context, machine domain.Machine) (identity.Identity, error) {
			if machine.Stack != "demo" {
				t.Fatal("lost stack ownership")
			}
			return identity.Identity{PrivateKeyPath: "/stack/key", KnownHostsPath: "/host/known_hosts"}, nil
		},
	}
	if _, err := provider.Check(t.Context(), domain.Machine{ID: "node", Stack: "demo", SSHUser: "vm"}, domain.ProbeSpec{Command: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	if len(actions) != 1 || actions[0].Request.IdentityPath != "/stack/key" || actions[0].Request.KnownHostsPath != "/host/known_hosts" {
		t.Fatal("probe ignored resolved identity")
	}
	provider.Identity = func(context.Context, domain.Machine) (identity.Identity, error) {
		return identity.Identity{}, errors.New("key unavailable")
	}
	if _, err := provider.Check(t.Context(), domain.Machine{Stack: "demo"}, domain.ProbeSpec{Command: []string{"true"}}); err == nil {
		t.Fatal("fell back after key resolution failure")
	}
	if len(client.Actions()) != 1 {
		t.Fatal("attempted SSH with the wrong key")
	}
}

func testSSHIdentity(t *testing.T, dir string, strict bool) func(context.Context, domain.Machine) (identity.Identity, error) {
	t.Helper()
	key, err := identity.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, _ domain.Machine) (identity.Identity, error) {
		return key.Materialize(ctx, dir, strict)
	}
}
