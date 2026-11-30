// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package backend

import (
	"context"
	"io"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type VM interface {
	Start(context.Context, domain.Machine, domain.NetworkAttachment, StartOptions) (*domain.Runtime, error)
	Stop(context.Context, domain.Machine) error
	Kill(context.Context, domain.Machine) error
	Freeze(context.Context, domain.Machine) error
	Unfreeze(context.Context, domain.Machine) error
}

// StartPreparer resolves the durable runtime locator and network attachment
// metadata before a VM process is launched. Lifecycle services persist this
// incomplete runtime while the machine remains stopped so a replacement
// worker can observe and finish a launch whose owner exits before acknowledging it.
type StartPreparer interface {
	PrepareStart(context.Context, domain.Machine, domain.NetworkAttachment, StartOptions) (*domain.Runtime, error)
}

// BootGatedStarter starts with CPUs paused, configures boot priority for the
// reserved lifetime, and checks the intent fence before first execution.
// A fence error must leave the CPUs paused. Resume acknowledgement may be
// uncertain; callers retain accepted boot intent until execution is observed.
type BootGatedStarter interface {
	StartWithBootGate(context.Context, domain.Machine, domain.NetworkAttachment, StartOptions, func(context.Context) error) (*domain.Runtime, error)
}

type RuntimeDiscovery struct {
	Runtime       domain.Runtime
	Alive         bool
	LaunchPresent bool
}

type RuntimeDiscoverer interface {
	DiscoverRuntimes(context.Context, domain.Machine) ([]RuntimeDiscovery, error)
}

type StartOptions struct {
	RestoreExecution string
	LeavePaused      bool
	// DeviceFilesystems contains vmd-derived private grants, never user paths.
	DeviceFilesystems    map[string]string
	DeviceStateDirectory string
	BootMedia            *domain.VolumeAttachment
	WaitForCloudInit     bool
	Accelerator          acceleration.Policy
	// TPM attaches a persistent TPM 2.0 emulator. Lifecycle derives its paths
	// from the owning state directory; nil means the machine has no TPM.
	TPM *TPMOptions
}

// TPMOptions locates one machine's persistent TPM state and the manufacturer
// CA, shared by every machine in the state directory, that signs a new TPM's
// endorsement-key and platform certificates.
type TPMOptions struct {
	StateDirectory                string
	CertificateAuthorityDirectory string
}

type PortPublisher interface {
	Publish(context.Context, domain.Machine, domain.PortPublication) error
	Unpublish(context.Context, domain.Machine, domain.PortPublication) error
}

// PortPublicationObserver reports the applied runtime state of one exact
// publication. Services use it to resolve an ambiguous publish or unpublish
// result before compensating or retrying a mutation.
type PortPublicationObserver interface {
	PublicationPresent(context.Context, domain.Machine, domain.PortPublication) (bool, error)
}

type NetworkLinkSetter interface {
	SetNetworkLink(ctx context.Context, machine domain.Machine, nic domain.RuntimeNIC, up bool) error
}

type NetworkAttacher interface {
	AttachNetwork(context.Context, domain.Machine, domain.MachineNIC, domain.NICAttachment) (domain.RuntimeNIC, error)
}

// NetworkAttachmentObservation reports the independently observable QEMU
// effects for one VM-owned managed NIC identity.
type NetworkAttachmentObservation struct {
	DevicePresent bool
	NetdevID      string
}

// NetworkAttachmentObserver inspects one managed NIC without changing it.
type NetworkAttachmentObserver interface {
	ObserveNetworkAttachment(context.Context, domain.Machine, domain.RuntimeNIC) (NetworkAttachmentObservation, error)
}

// NetworkAttachmentCleaner removes an unreferenced netdev-only QEMU effect.
// Callers must first prove that the corresponding frontend device is absent.
type NetworkAttachmentCleaner interface {
	RemoveNetworkAttachmentBackend(context.Context, domain.Machine, domain.RuntimeNIC) error
}

type ConsoleOpener interface {
	OpenConsole(domain.Machine) (io.ReadCloser, error)
}

// ConsoleConnector opens a live, bidirectional machine serial console.
type ConsoleConnector interface {
	ConnectConsole(context.Context, domain.Machine) (io.ReadWriteCloser, error)
}

// BootObservation distinguishes an existing process from executing guest CPUs.
type BootObservation struct {
	Identity domain.ProcessIdentity
	State    string
}

const (
	BootAbsent    = "absent"
	BootPaused    = "paused"
	BootExecuting = "executing"
)

// BootRecovery operates only on the saved generation. Lifecycle owns retries.
type BootRecovery interface {
	ObserveBoot(context.Context, domain.Machine) (BootObservation, error)
	ResumeBoot(context.Context, domain.Machine, StartOptions, func(context.Context) error) error
}
