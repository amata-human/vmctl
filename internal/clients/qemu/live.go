// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"os"
	gort "runtime"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/passt"
	"github.com/NVIDIA/vmctl/internal/egress"
	"github.com/NVIDIA/vmctl/internal/launch"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type Runner interface {
	Run(context.Context, string, []*os.File, ...string) error
}

// DirectoryRunner can launch a tool in its own working directory without
// changing the daemon's working directory or request environment.
type DirectoryRunner interface {
	Runner
	RunInDirectory(context.Context, string, string, []*os.File, ...string) error
}

type Monitor interface {
	Execute(context.Context, string, string) error
	HumanMonitorCommand(context.Context, string, string) (string, error)
}

type BootIndexMonitor interface {
	SetBootIndex(context.Context, string, string, int) error
}

type NativeReadinessMonitor interface {
	NativeReady(context.Context, string, string) (bool, error)
}

type StatusMonitor interface {
	Status(context.Context, string) (RuntimeState, error)
}

type NICLinkMonitor interface {
	SetNICLink(ctx context.Context, socket, deviceID string, up bool) error
}

type NICMonitor interface {
	AttachNIC(context.Context, string, NIC) error
}

type NICObservationMonitor interface {
	ObserveNIC(context.Context, string, NIC) (NICObservation, error)
}

type NICBackendMonitor interface {
	RemoveNICBackend(context.Context, string, NIC) error
}

type Process interface {
	Alive(string) (bool, error)
	Wait(context.Context, string) error
}

type Egress interface {
	Start(context.Context, string, []passt.Forward) error
	Stop(context.Context, string) error
	Managed(string) (bool, error)
	Update(context.Context, string, passt.Forward, bool) error
	Present(context.Context, string, passt.Forward) (bool, error)
}

type Live struct {
	VersionOutput      func(context.Context, subprocess.Spec) ([]byte, error)
	Egress             Egress
	ObserveBeforeStart func(context.Context, StartRequest, Runtime) error
	NativeExecutable   func(string) (string, error)
	RuntimeDir         string
	HostArchitecture   string
	Runner             Runner
	Monitor            Monitor
	Process            Process
	Now                func() time.Time
	Stat               func(string) (os.FileInfo, error)
	ReadFile           func(string) ([]byte, error)
	KVMProbe           func() error
	Warn               func(error)
	InspectProcess     func(string) (runtimeprocess.Identity, bool, error)
	InspectIdentity    func(int) (runtimeprocess.Identity, error)
}

var _ Client = (*Live)(nil)
var _ StartPlanner = (*Live)(nil)

func NewLive(runtimeDir string) *Live {
	identityInspector := runtimeprocess.Live()
	return &Live{
		Egress: egress.New(), RuntimeDir: runtimeDir, HostArchitecture: gort.GOARCH,
		Runner: execRunner{}, Monitor: newMonitor(), Process: osProcess{}, Now: time.Now,
		KVMProbe: probeKVM, Warn: warnKVMFallback, InspectProcess: InspectProcess,
		InspectIdentity: identityInspector.Identity,
	}
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, files []*os.File, args ...string) error {
	return launch.Launch(ctx, launch.Spec{Operation: "qemu start", Executable: name, Arguments: args, ExtraFiles: files})
}

func (execRunner) RunInDirectory(ctx context.Context, directory, name string, files []*os.File, args ...string) error {
	return launch.Launch(ctx, launch.Spec{Operation: "TPM tool start", Executable: name, Directory: directory, Arguments: args, ExtraFiles: files})
}

func (c *Live) monitor() Monitor {
	if c.Monitor != nil {
		return c.Monitor
	}
	return newMonitor()
}

func (c *Live) process() Process {
	if c.Process != nil {
		return c.Process
	}
	return osProcess{}
}
