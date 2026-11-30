// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"time"

	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type commandRunner interface {
	Run(context.Context, subprocess.Spec) error
	Output(context.Context, subprocess.Spec) ([]byte, error)
}

type liveRunner struct{}

func (liveRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	return subprocess.Run(ctx, spec)
}
func (liveRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	return subprocess.Output(ctx, spec)
}

type Live struct {
	runner               commandRunner
	enter                func(context.Context, int) (int, func() error, error)
	processAliveByID     func(int) (bool, error)
	inspectProcess       func(int) (runtimeprocess.Identity, error)
	readlink             func(string) (string, error)
	readFile             func(string) ([]byte, error)
	namespaceStopTimeout time.Duration
}

var _ Client = (*Live)(nil)

func NewLive(configs ...vmdconfig.VMDConfig) *Live {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return &Live{runner: liveRunner{}, inspectProcess: runtimeprocess.Live().Identity, namespaceStopTimeout: config.NetworkNamespaceStopTimeout}
}

func (c *Live) commandRunner() commandRunner {
	if c.runner == nil {
		return liveRunner{}
	}
	return c.runner
}

func isPermissionError(err error) bool {
	detail := err.Error()
	var captured interface{ DebugOutput() string }
	if errors.As(err, &captured) {
		detail += "\n" + captured.DebugOutput()
	}
	lower := strings.ToLower(detail)
	return errors.Is(err, syscall.EPERM) || strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "permission denied")
}
