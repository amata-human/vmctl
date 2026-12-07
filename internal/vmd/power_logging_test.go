// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type failedRestartExecutor struct {
	PowerExecutor
	cause error
}

func (e failedRestartExecutor) RecoverRestart(context.Context, string, domain.PowerOperation, vmdconfig.VMDConfig) error {
	return fmt.Errorf("launch replacement runtime: %w", e.cause)
}

func TestPowerWorkerLogsOriginalRestartFailure(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	broker.Executor = failedRestartExecutor{PowerExecutor: broker.Executor, cause: errors.New("QMP resume acknowledgement lost")}
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	broker.runWorker(logging.WithLogger(t.Context(), logger), resolved, operation, false)
	text := output.String()
	for _, want := range []string{"level=ERROR", "BMC power operation failed", "operation_id=operation-id", "action=ForceRestart", "target_machine_id=target-id", "runtime_generation=original", "launch replacement runtime: QMP resume acknowledgement lost"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	if strings.Count(text, "QMP resume acknowledgement lost") != 1 {
		t.Fatalf("original error must be logged once: %s", text)
	}
	failed, err := store.PowerOperation(t.Context(), operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != domain.PowerOperationFailed {
		t.Fatalf("operation status = %s", failed.Status)
	}
}

func TestPowerWorkerLogsExpiredLaunch(t *testing.T) {
	broker, store, resolved := reviewPowerBroker(t)
	broker.workers = map[string]context.CancelCauseFunc{"operation-id": func(error) {}}
	if _, err := broker.Apply(t.Context(), 88, "ForceRestart"); err != nil {
		t.Fatal(err)
	}
	operation, err := store.ActivePowerOperation(t.Context(), "target-id")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "target-id", func(m *domain.Machine) error {
		m.State = domain.MachineStopped
		m.Runtime.Phase = domain.RuntimeLaunching
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	operation.CreatedAt = time.Now().Add(-2 * resolved.Config.ActionTimeout)
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	broker.runWorker(logging.WithLogger(t.Context(), logger), resolved, operation, false)
	for _, want := range []string{"level=ERROR", "operation_id=operation-id", "runtime_phase=launching", "machine_state=stopped", "power operation exceeded its action deadline: context deadline exceeded"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("missing %q in %s", want, output.String())
		}
	}
}
