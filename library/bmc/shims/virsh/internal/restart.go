// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// GracefulRestartForceAfterEnv opts a BMC into escalating its own
// GracefulRestart requests to ForceRestart. Unset, empty or zero leaves
// GracefulRestart unchanged: it can wait for the guest indefinitely, as some
// physical BMCs do. The vm daemon never escalates on its own; this setting
// makes the BMC the caller that explicitly asks for ForceRestart.
const GracefulRestartForceAfterEnv = "VM_BMC_GRACEFUL_RESTART_FORCE_AFTER"

// MaximumGracefulRestartForceAfter bounds the setting and the watcher's lifetime.
const MaximumGracefulRestartForceAfter = time.Hour

const defaultEscalationPollInterval = 5 * time.Second

// gracefulShutdownTimeoutCode is the daemon's failure code for a guest that
// did not complete a graceful shutdown before its deadline.
const gracefulShutdownTimeoutCode = "graceful_shutdown_timeout"

// ParseGracefulRestartForceAfter reads the opt-in escalation delay.
// An empty value or zero disables escalation.
func ParseGracefulRestartForceAfter(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "0" {
		return 0, nil
	}
	after, err := time.ParseDuration(value)
	if err != nil || after < 0 || after > MaximumGracefulRestartForceAfter {
		return 0, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "BMC graceful restart escalation delay is invalid",
			Fields: []diagnostic.Field{
				{Label: "setting", Value: GracefulRestartForceAfterEnv},
				{Label: "received value", Value: value},
				{Label: "expected", Value: "empty or 0 (off), or a duration such as 5m, at most 1h"},
			},
		}
	}
	return after, nil
}

// EscalationStarter starts a watcher that outlives the virsh invocation.
// bmc-mock waits for virsh to exit, so the watcher must not block it.
type EscalationStarter func(operationID string, after time.Duration) error

// armGracefulRestartEscalation finds the GracefulRestart operation the daemon
// just accepted and hands it to the watcher.
func (c Client) armGracefulRestartEscalation(ctx context.Context) error {
	if c.GracefulRestartForceAfter <= 0 {
		return nil
	}
	armFailure := func(reason string, cause error) error {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "BMC graceful restart was accepted but its escalation could not be armed",
			Fields: []diagnostic.Field{{Label: "reason", Value: reason}}, Cause: cause,
		}
	}
	if c.StartEscalation == nil {
		return armFailure("no escalation watcher is configured", nil)
	}
	operation, err := c.queryOperation(ctx, "")
	if err != nil {
		return armFailure("the accepted operation could not be queried", err)
	}
	if operation == nil || operation.Action != "GracefulRestart" {
		return armFailure("the latest operation is not the accepted GracefulRestart", nil)
	}
	switch operation.Status {
	case "accepted", "running":
	default:
		// It already finished; there is nothing to escalate.
		return nil
	}
	if err := c.StartEscalation(operation.ID, c.GracefulRestartForceAfter); err != nil {
		return armFailure("the escalation watcher could not be started", err)
	}
	return nil
}

// ClaimGracefulRestartWatch makes a watcher the only one for its operation.
// The daemon coalesces a repeated GracefulRestart into the operation that is
// already active, so a second reboot request arms a second watcher for the same
// operation. Each watcher holds an exclusive lock on a per-operation file in
// dir for as long as it runs; a watcher that finds the lock held is a duplicate
// and must exit without acting, so one operation is escalated at most once. The
// kernel releases the lock when the watcher exits.
func ClaimGracefulRestartWatch(dir, operationID string) (release func(), claimed bool, err error) {
	if operationID == "" || strings.Trim(operationID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		return nil, false, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC graceful restart watcher operation id is invalid"}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false, err
	}
	file, err := root.OpenFile("vm-bmc-virsh-watch-"+operationID+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	_ = root.Close()
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() { _ = file.Close() }, true, nil
}

func (c Client) queryOperation(ctx context.Context, operationID string) (*PowerOperation, error) {
	arguments := []string{"power-query", PowerTargetDomain}
	if operationID != "" {
		arguments = append(arguments, operationID)
	}
	output, err := c.Run(ctx, arguments)
	if err != nil {
		return nil, err
	}
	var response powerResponse
	if err := json.Unmarshal([]byte(output), &response); err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power operation query cannot be decoded", Cause: err}
	}
	return response.Operation, nil
}

// WatchGracefulRestart escalates one GracefulRestart to ForceRestart.
//
// It issues ForceRestart when the daemon fails the operation because the guest
// did not shut down in time (graceful_shutdown_timeout) or recommends
// ForceRestart, or when the operation is still accepted or running after the
// configured delay, whichever comes first. The timeout alone is enough: the
// daemon omits its recommendation while the failed operation still owns the
// target's boot intent, which is exactly the case of a guest that never shut
// down. A ForceRestart issued while the graceful operation is active
// supersedes it. The watcher exits without acting once the operation
// succeeds, is canceled or superseded, or fails for any other reason.
func (c Client) WatchGracefulRestart(ctx context.Context, operationID string, after time.Duration, log io.Writer) error {
	if operationID == "" || after <= 0 || after > MaximumGracefulRestartForceAfter {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC graceful restart watcher arguments are invalid"}
	}
	logf := func(format string, values ...any) {
		_, _ = fmt.Fprintf(log, "vm-bmc-virsh: graceful restart %s: "+format+"\n", append([]any{operationID}, values...)...)
	}
	interval := c.EscalationPollInterval
	if interval <= 0 {
		interval = defaultEscalationPollInterval
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	deadline := now().Add(after)
	// The daemon fails a graceful restart on its own timeout; stop watching an
	// operation that has neither finished nor been escalated well after both.
	giveUp := deadline.Add(MaximumGracefulRestartForceAfter)
	escalate := func(reason string) error {
		logf("escalating to ForceRestart: %s", reason)
		if _, err := c.Run(ctx, []string{"reset", PowerTargetDomain}); err != nil {
			logf("ForceRestart request failed: %s", err)
			return err
		}
		logf("ForceRestart requested")
		return nil
	}
	for {
		operation, err := c.queryOperation(ctx, operationID)
		switch {
		case err != nil:
			logf("query failed: %s", err)
		case operation == nil:
			logf("operation is no longer reported; not escalating")
			return nil
		default:
			switch operation.Status {
			case "succeeded", "canceled", "superseded":
				return nil
			case "failed":
				if operation.RecommendedAction == "ForceRestart" {
					return escalate("the daemon recommends ForceRestart after " + failureCode(operation))
				}
				if failureCode(operation) == gracefulShutdownTimeoutCode {
					return escalate("the guest did not shut down (" + gracefulShutdownTimeoutCode + ")")
				}
				logf("failed with %s; not escalating", failureCode(operation))
				return nil
			}
			if !now().Before(deadline) {
				return escalate(fmt.Sprintf("still %s after %s", operation.Status, after))
			}
		}
		if !now().Before(giveUp) {
			logf("stopped watching without a result")
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

func failureCode(operation *PowerOperation) string {
	if operation.Failure != nil && operation.Failure.Code != "" {
		return operation.Failure.Code
	}
	return "an unspecified failure"
}
