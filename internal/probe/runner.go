// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

const maxDetail = 4096

type Provider interface {
	Check(context.Context, domain.Machine, domain.ProbeSpec) (domain.ProbeObservation, error)
}

type Runner struct {
	Providers map[string]Provider
	Now       func() time.Time
	// Warn handles a recoverable provider error immediately before Runner
	// retries it. When nil, Runner writes the warning through the standard
	// logger so a cleanup failure is never silently discarded.
	Warn func(error) error
}

var fallbackWarningLogger = log.New(os.Stderr, "", 0)

func (r Runner) Check(ctx context.Context, machine domain.Machine, kind string) (domain.ProbeObservation, error) {
	spec := selectedSpec(machine.Probes, kind)
	if spec == nil {
		return r.observation(machine, kind, domain.ProbeUnknown, "no "+kind+" probe registered", nil), nil
	}
	provider, ok := r.Providers[spec.Provider]
	if !ok {
		observation := r.observation(machine, kind, domain.ProbeUnavailable, "provider "+spec.Provider+" is not installed", nil)
		return observation, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "configured probe provider is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "provider", Value: spec.Provider}},
			Hint:   "install or enable the configured provider before retrying",
			Cause:  classifyProviderFailure(ErrDependencyUnavailable, nil),
		}
	}
	var observation domain.ProbeObservation
	var checkErr error
	for attempt := 1; attempt <= spec.Attempts; attempt++ {
		var cleanupWarning error
		attemptCtx, cancel := context.WithTimeout(ctx, spec.Timeout.Duration())
		observation, checkErr = provider.Check(attemptCtx, machine, *spec)
		cancel()
		observation.Kind = kind
		observation.ObservedAt = r.now()
		if machine.Runtime != nil {
			observation.BootID = machine.Runtime.BootID
		}
		observation.Detail = bounded(observation.Detail)
		if checkErr != nil {
			if isTerminalProviderFailure(checkErr) || !isRetryableProviderFailure(checkErr) {
				return observation, checkErr
			}
			if attempt == spec.Attempts {
				return observation, checkErr
			}
			cleanupWarning = findProviderFailure(checkErr, ErrCleanupFailed)
		} else if observation.Status == domain.ProbeHealthy || observation.Status == domain.ProbeUnavailable || attempt == spec.Attempts {
			return observation, checkErr
		}
		if !waitInterval(ctx, spec.Interval.Duration()) {
			detail, waitErr := probeContextReason(ctx)
			observation = r.observation(machine, kind, domain.ProbeUnhealthy, detail, nil)
			return observation, diagnostic.WithRelated(waitErr, checkErr)
		}
		if cleanupWarning != nil {
			if warnErr := r.warn(cleanupWarning); warnErr != nil {
				return observation, warningWriteError(warnErr, checkErr)
			}
		}
	}
	return observation, checkErr
}

func (r Runner) Wait(ctx context.Context, machine domain.Machine, kind string) (domain.ProbeObservation, error) {
	spec := selectedSpec(machine.Probes, kind)
	if spec == nil {
		observation := r.observation(machine, kind, domain.ProbeUnknown, "no "+kind+" probe registered", nil)
		hint := ""
		if kind == "readiness" {
			hint = "configure a readiness probe or omit '--wait-ready'"
		}
		return observation, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "machine has no " + kind + " probe", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: hint}
	}
	requiredReboots := spec.Reboots
	if requiredReboots == 0 && spec.Provider == "ssh" && len(spec.Command) == 0 && machine.BootOnceNetwork {
		requiredReboots = 1
	}
	seenReady, online, reboots := false, false, 0
	var lastCheckErr error
	for {
		var cleanupWarning error
		observation, checkErr := r.Check(ctx, machine, kind)
		if checkErr != nil {
			if isTerminalProviderFailure(checkErr) || !isRetryableProviderFailure(checkErr) {
				return observation, checkErr
			}
			lastCheckErr = checkErr
			cleanupWarning = findProviderFailure(checkErr, ErrCleanupFailed)
		} else if observation.Status == domain.ProbeUnavailable {
			return observation, unavailableCheckError(machine, kind, spec.Provider, observation.Detail, nil)
		}
		if spec.Provider == "cloud-init" && observation.Status == domain.ProbeUnhealthy && observation.Detail == "cloud-init failure marker received" {
			return observation, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "cloud-init reported a readiness failure", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: "inspect the machine console or cloud-init logs"}
		}
		if observation.Status == domain.ProbeHealthy && checkErr == nil {
			if kind != "readiness" || spec.Provider != "ssh" || requiredReboots == 0 || reboots >= requiredReboots {
				return observation, nil
			}
			seenReady, online = true, true
		} else if seenReady && online {
			reboots++
			online = false
		}
		if !waitInterval(ctx, spec.Interval.Duration()) {
			detail, waitErr := probeContextReason(ctx)
			observation = r.observation(machine, kind, domain.ProbeUnhealthy, detail, nil)
			summary := "machine did not become " + map[string]string{"readiness": "ready", "health": "healthy"}[kind] + " before the timeout"
			return observation, &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: summary, Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "provider", Value: spec.Provider}, {Label: "last status", Value: observation.Detail}}, Hint: fmt.Sprintf("run 'vm health %s' and inspect the machine console", machine.Name), Cause: waitErr, Related: []error{lastCheckErr}}
		}
		if cleanupWarning != nil {
			if warnErr := r.warn(cleanupWarning); warnErr != nil {
				return observation, warningWriteError(warnErr, checkErr)
			}
		}
	}
}

func unavailableCheckError(machine domain.Machine, kind, provider, reason string, cause error) error {
	return &diagnostic.Error{
		Code:    diagnostic.CodeUnavailable,
		Summary: "machine " + kind + " could not be checked",
		Fields: []diagnostic.Field{
			{Label: "machine", Value: machine.Name},
			{Label: "check", Value: probeProviderName(provider)},
			{Label: "reason", Value: reason},
		},
		Hint:  unavailableCheckHint(machine.Name, kind, provider, reason),
		Cause: cause,
	}
}

func probeProviderName(provider string) string {
	switch provider {
	case "ssh":
		return "SSH"
	case "http":
		return "HTTP"
	case "guest-agent":
		return "QEMU guest agent"
	case "cloud-init":
		return "cloud-init"
	default:
		return provider
	}
}

func unavailableCheckHint(machine, kind, provider, reason string) string {
	if provider == "ssh" {
		switch reason {
		case "managed SSH identity is unavailable":
			return "check access to the vm state directory and retry"
		case "vm executable could not be located":
			return "retry using the repository-built vm executable"
		case "SSH probe has no user":
			return "configure an SSH user for the " + kind + " check and retry"
		case "SSH client could not be started":
			return "verify that an OpenSSH client is installed and executable, then retry"
		}
	}
	if strings.HasPrefix(reason, "provider ") && strings.HasSuffix(reason, " is not installed") {
		return "use a vm build that supports the configured " + provider + " check"
	}
	switch provider {
	case "guest-agent":
		return fmt.Sprintf("run 'vm inspect %s' to check the guest-agent transport", machine)
	case "cloud-init":
		return fmt.Sprintf("run 'vm inspect %s' and inspect the machine console", machine)
	case "http":
		return "check the configured HTTP endpoint and retry"
	case "ssh":
		return "check the local SSH client and " + kind + " configuration, then retry"
	default:
		return "resolve the " + kind + " check failure and retry"
	}
}

func selectedSpec(registration *domain.ProbeRegistration, kind string) *domain.ProbeSpec {
	if registration == nil {
		return nil
	}
	if kind == "health" {
		return registration.Health
	}
	return registration.Readiness
}

func (r Runner) observation(machine domain.Machine, kind string, status domain.ProbeStatus, detail string, exitCode *int) domain.ProbeObservation {
	observation := domain.ProbeObservation{Kind: kind, Status: status, ObservedAt: r.now(), Detail: bounded(detail), ExitCode: exitCode}
	if machine.Runtime != nil {
		observation.BootID = machine.Runtime.BootID
	}
	return observation
}

func (r Runner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r Runner) warn(err error) error {
	if r.Warn != nil {
		return r.Warn(err)
	}
	return fallbackWarningLogger.Output(2, fmt.Sprintf("warning: probe cleanup failed; retrying\n  %s", strings.ReplaceAll(err.Error(), "\n", "\n  ")))
}

func warningWriteError(writeErr, providerErr error) error {
	return diagnostic.WithRelated(&diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "probe cleanup warning could not be written",
		Cause: writeErr,
	}, providerErr)
}

func isPrimaryProviderFailure(err, target error) bool {
	return diagnostic.IsPrimary(err, target)
}

// findProviderFailure returns the diagnostic whose primary path carries the
// requested provider classification. Related cleanup failures must be passed
// to the warning sink directly because rendering the combined error preserves
// the primary transport diagnostic and would hide the cleanup detail.
func findProviderFailure(err, target error) error {
	if err == nil {
		return nil
	}
	if isPrimaryProviderFailure(err, target) {
		return err
	}
	if structured, ok := err.(*diagnostic.Error); ok {
		if failure := findProviderFailure(structured.Cause, target); failure != nil {
			return failure
		}
		for _, related := range structured.Related {
			if failure := findProviderFailure(related, target); failure != nil {
				return failure
			}
		}
		return nil
	}
	if wrapped, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range wrapped.Unwrap() {
			if failure := findProviderFailure(cause, target); failure != nil {
				return failure
			}
		}
		return nil
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return findProviderFailure(wrapped.Unwrap(), target)
	}
	return nil
}

func waitInterval(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func bounded(value string) string {
	return BoundDetail(value)
}

func BoundDetail(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= maxDetail {
		return value
	}
	const suffix = "…"
	value = value[:maxDetail-len(suffix)]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value + suffix
}

func connectionReason(ctx context.Context, err error) (string, error) {
	if contextErr := ctx.Err(); contextErr != nil || errors.Is(err, context.DeadlineExceeded) {
		detail, contextErr := probeContextReason(ctx)
		return detail, diagnostic.WithRelated(contextErr, err)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "connection refused", err
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return "connection timed out", err
	}
	return "connection unavailable", err
}

func probeContextReason(ctx context.Context) (string, error) {
	contextErr := ctx.Err()
	if errors.Is(contextErr, context.Canceled) {
		return "probe canceled", contextErr
	}
	if contextErr == nil {
		contextErr = context.DeadlineExceeded
	}
	return "probe timed out", contextErr
}

func closeProbeResource(observation domain.ProbeObservation, current error, closer io.Closer, resource string) (domain.ProbeObservation, error) {
	if closeErr := closer.Close(); closeErr != nil {
		closeFailure := &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: resource + " could not be closed",
			Cause: classifyProviderFailure(ErrCleanupFailed, closeErr),
		}
		if current != nil {
			return observation, diagnostic.WithRelated(current, closeFailure)
		}
		observation.Status = domain.ProbeUnavailable
		observation.Detail = resource + " could not be closed"
		return observation, closeFailure
	}
	return observation, current
}
