// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package qemu isolates QEMU process and monitor-protocol behavior behind a
// semantic interface. Callers describe a virtual machine; only this package
// constructs QEMU arguments or speaks QMP.
package qemu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

type Client interface {
	Start(context.Context, StartRequest) (Runtime, error)
	Stop(context.Context, Target) error
	Kill(context.Context, Target) error
	Pause(context.Context, Target) error
	Resume(context.Context, Target) error
	AttachNIC(context.Context, Target, NIC) error
	PublishPort(context.Context, Target, PortForward) error
	UnpublishPort(context.Context, Target, PortForward) error
	Observe(context.Context, Target) (Observation, error)
}

// StartPlanner resolves owner-controlled runtime paths without launching a
// process. The returned runtime has no process identity, but its logical boot
// ID is allocated before launch so recovery can persist it.
type StartPlanner interface {
	PlanStart(context.Context, StartRequest) (Runtime, error)
}

// PortForwardObserver reports whether one exact forwarding rule is present in
// the QEMU userspace network backend.
type PortForwardObserver interface {
	PortForwardPresent(context.Context, Target, PortForward) (bool, error)
}

// RuntimeStateObserver distinguishes running and paused QEMU processes. The
// ordinary Observe method remains the inexpensive liveness boundary used by
// reconciliation.
type RuntimeStateObserver interface {
	RuntimeState(context.Context, Target) (RuntimeState, error)
}

// ProcessObserver reports the exact durable identity behind a QEMU PID file.
type ProcessObserver interface {
	ObserveProcess(context.Context, Target) (ProcessObservation, error)
}

// LaunchObserver reports whether an unresolved runtime locator still belongs
// to a QEMU launcher or daemon, even before its PID file is published.
type LaunchObserver interface {
	ObserveLaunch(context.Context, Target) (LaunchObservation, error)
}

type RuntimeDiscoverer interface {
	DiscoverRuntimes(context.Context, string) ([]RuntimeDiscovery, error)
}

type RuntimeDiscovery struct {
	Runtime       Runtime
	Alive         bool
	LaunchPresent bool
}

type ProcessObservation struct {
	Alive      bool
	PID        int
	StartTime  uint64
	HostBootID string
}

type LaunchObservation struct {
	Present bool
}

type NICLinkSetter interface {
	SetNICLink(ctx context.Context, target Target, deviceID string, up bool) error
}

// NICObserver reports whether a VM-owned PCI frontend exists and, when it
// does, which network backend it references.
type NICObserver interface {
	ObserveNIC(context.Context, Target, NIC) (NICObservation, error)
}

// NICBackendCleaner removes a VM-owned network backend after its frontend has
// been proven absent.
type NICBackendCleaner interface {
	RemoveNICBackend(context.Context, Target, NIC) error
}

type StartRequest struct {
	BoardType           string
	QEMU                *domain.QEMURuntime
	Hardware            *pciplan.Layout
	RestoreExecution    string
	LeavePaused         bool
	ObserveLifecycle    bool
	ID                  string
	Generation          string
	BootID              string
	Name                string
	Architecture        string
	MachineType         string
	CPUModel            string
	SMBIOSManufacturer  string
	SMBIOSProduct       string
	SMBIOSSerial        string
	NICModel            string
	Disk                domain.DiskAttachment
	Firmware            string
	NetbootProtocols    []string
	CPUs                int
	MemoryMergeDisabled bool
	HugetlbBacked       bool
	MemoryMiB           int
	DiskPath            string
	ConfigDrivePath     string
	// BootOrder is the reserved default order, absent for an explicit override.
	BootOrder []string
	// ResetBootOrder restores the default after firmware snapshots a one-time override.
	ResetBootOrder   []string
	BootPersistent   bool
	BootOnceNetwork  bool
	BootOnceVolumeID string
	BeforeGuestStart func(context.Context) error
	VsockCID         uint32
	GuestAgent       bool
	WaitForCloudInit bool
	Accelerator      acceleration.Policy
	NICs             []NIC
	AllowEgress      bool
	PortForwards     []PortForward
	Devices          []NativeDevice
	Volumes          []Volume
	// TPMStateDir attaches a persistent swtpm TPM 2.0 whose state lives in
	// this directory; empty means no TPM.
	TPMStateDir string
	// TPMCADir holds the local CA that signs a new TPM's endorsement-key and
	// platform certificates.
	TPMCADir string
}

type NIC struct {
	LinkDown     bool
	PCIBus       string
	PCIAddress   string
	AttachmentID string
	Slot         int
	DeviceID     string
	NetdevID     string
	Model        string
	Tap          string
	MAC          string
	File         *os.File
	NamespacePID int
}

// Volume describes a launch attachment, including its controller.
type Volume struct {
	// AttachmentSlot stabilizes QEMU object identity for named data disks.
	AttachmentSlot *int
	Controller     string
	ID             string
	Path           string
	Serial         string
	ReadOnly       bool
	// Media marks BMC virtual media, which firmware must be able to read.
	Media bool
}

type NICObservation struct {
	DevicePresent bool
	NetdevID      string
}

type PortForward struct {
	ListenAddress string
	HostPort      int
	GuestPort     int
	Protocol      string
}

type Runtime struct {
	QEMU                   *domain.QEMURuntime
	Hardware               *pciplan.Layout
	Generation             string
	Accelerator            acceleration.Policy
	PIDFile                string
	PID                    int
	ProcessStartTime       uint64
	HostBootID             string
	QMPPath                string
	LogPath                string
	BootID                 string
	GuestAgentPath         string
	SerialPath             string
	ConsolePath            string
	NetworkTopologyVersion int
	TPMSocketPath          string
	TPMPIDFile             string
}

type Target struct {
	ID      string
	Name    string
	Runtime Runtime
}

type RuntimeState string

const (
	RuntimeStopped RuntimeState = "stopped"
	RuntimeRunning RuntimeState = "running"
	RuntimePaused  RuntimeState = "paused"
)

func DescribeOperation(operation Operation) string {
	switch operation {
	case OperationStart:
		return "start QEMU process"
	case OperationStop:
		return "request QEMU shutdown"
	case OperationKill:
		return "force QEMU stop"
	case OperationPause:
		return "pause QEMU execution"
	case OperationResume:
		return "resume QEMU execution"
	case OperationSetNICLink:
		return "set QEMU network link state"
	case OperationAttachNIC:
		return "attach QEMU network interface"
	case OperationObserveNIC:
		return "inspect QEMU network interface"
	case OperationRemoveNICBackend:
		return "remove QEMU network backend"
	case OperationPublishPort:
		return "publish QEMU port forward"
	case OperationUnpublishPort:
		return "remove QEMU port forward"
	default:
		return "perform QEMU mutation"
	}
}

type Observation struct {
	State RuntimeState
}

type Operation string

const (
	OperationStart            Operation = "qemu.start"
	OperationStop             Operation = "qemu.stop"
	OperationKill             Operation = "qemu.kill"
	OperationPause            Operation = "qemu.pause"
	OperationResume           Operation = "qemu.resume"
	OperationSetNICLink       Operation = "qemu.set-nic-link"
	OperationAttachNIC        Operation = "qemu.attach-nic"
	OperationObserveNIC       Operation = "qemu.observe-nic"
	OperationRemoveNICBackend Operation = "qemu.remove-nic-backend"
	OperationPublishPort      Operation = "qemu.publish-port"
	OperationUnpublishPort    Operation = "qemu.unpublish-port"
	OperationObserve          Operation = "qemu.observe"
)

// QMPCommandError preserves the structured QMP error class at the protocol
// boundary so callers never need to parse human-oriented descriptions.
type QMPCommandError struct {
	Command     string
	Class       string
	Description string
}

func (e *QMPCommandError) Error() string {
	return fmt.Sprintf("QMP %s failed (%s): %s", e.Command, e.Class, e.Description)
}

var (
	ErrInvalidPIDFile          = errors.New("invalid QEMU PID file")
	ErrKVMInitialization       = errors.New("QEMU could not initialize KVM on this host")
	ErrKVMUnavailable          = errors.New("KVM acceleration is unavailable")
	ErrAccelerationConflict    = errors.New("QEMU accelerator policy conflicts with the machine type")
	ErrNotInstalled            = errors.New("QEMU is not installed")
	ErrUnsupportedArch         = errors.New("unsupported QEMU architecture")
	ErrRuntimeAlreadyPresent   = errors.New("QEMU runtime already exists")
	ErrRuntimeNotFound         = errors.New("QEMU runtime was not found")
	ErrInvalidTransition       = errors.New("invalid QEMU runtime transition")
	ErrUnsafeRuntimeDirectory  = errors.New("unsafe QEMU runtime directory")
	ErrProcessIdentityMismatch = errors.New("QEMU process identity does not match saved runtime")
)

type AccelerationError struct {
	Policy acceleration.Policy
	Reason string
	Kind   error
	Cause  error
}

func (e *AccelerationError) Error() string {
	return fmt.Sprintf("QEMU accelerator %s cannot be used: %s", e.Policy, e.Reason)
}

func (e *AccelerationError) Unwrap() []error {
	var causes []error
	if e.Kind != nil {
		causes = append(causes, e.Kind)
	}
	if e.Cause != nil {
		causes = append(causes, e.Cause)
	}
	return causes
}

type ProcessIdentityError struct {
	SavedPID           int
	SavedStartTime     uint64
	SavedHostBootID    string
	ObservedPID        int
	ObservedStartTime  uint64
	ObservedHostBootID string
}

func (e *ProcessIdentityError) Error() string {
	return fmt.Sprintf("%v: saved PID %d, observed PID %d", ErrProcessIdentityMismatch, e.SavedPID, e.ObservedPID)
}

func (e *ProcessIdentityError) Unwrap() error { return ErrProcessIdentityMismatch }

type PathOperation string

const (
	PathValidateRuntimeDirectory PathOperation = "validate-runtime-directory"
	PathCreateRuntimeDirectory   PathOperation = "create-runtime-directory"
	PathRemoveRuntimeArtifact    PathOperation = "remove-runtime-artifact"
	PathOpenRuntimeArtifact      PathOperation = "open-runtime-artifact"
)

type PathError struct {
	Operation PathOperation
	Artifact  string
	Path      string
	Reason    string
	Cause     error
}

func (e *PathError) Error() string {
	detail := e.Reason
	if detail == "" && e.Cause != nil {
		detail = e.Cause.Error()
	}
	return fmt.Sprintf("%s %s: %s", e.Operation, e.Path, detail)
}
func (e *PathError) Unwrap() error { return e.Cause }

type ArchitectureError struct {
	Architecture string
	Cause        error
}

func (e *ArchitectureError) Error() string {
	return fmt.Sprintf("%v: %s", ErrUnsupportedArch, e.Architecture)
}
func (e *ArchitectureError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrUnsupportedArch}
	}
	return []error{ErrUnsupportedArch, e.Cause}
}

type StartError struct {
	Executable string
	LogPath    string
	Missing    bool
	Cause      error
}

func (e *StartError) Error() string { return fmt.Sprintf("start %s: %v", e.Executable, e.Cause) }
func (e *StartError) Unwrap() error { return e.Cause }
func (e *StartError) Is(target error) bool {
	return target == ErrNotInstalled && e.Missing || errors.Is(e.Cause, target)
}

type ControlError struct {
	Operation string
	Socket    string
	Cause     error
}

func (e *ControlError) Error() string { return fmt.Sprintf("%s QEMU: %v", e.Operation, e.Cause) }
func (e *ControlError) Unwrap() error { return e.Cause }

type WaitError struct {
	Mode    string
	PIDFile string
	Cause   error
}

func (e *WaitError) Error() string { return fmt.Sprintf("wait for %s QEMU stop: %v", e.Mode, e.Cause) }
func (e *WaitError) Unwrap() error { return e.Cause }

type ForwardError struct {
	Operation string
	Forward   PortForward
	Output    string
	Cause     error
}

func (e *ForwardError) Error() string {
	if e.Output != "" {
		return fmt.Sprintf("%s QEMU port forward: %s", e.Operation, e.Output)
	}
	return fmt.Sprintf("%s QEMU port forward: %v", e.Operation, e.Cause)
}
func (e *ForwardError) Unwrap() error { return e.Cause }

type Action struct {
	Sequence  int
	Operation Operation
	MachineID string
	Forward   *PortForward
	NIC       *NIC
	At        time.Time
}

const NetworkTopologyVersion = pciplan.NetworkTopologyVersion

func SupportsNetworkHotplug(request StartRequest) bool {
	return supportsNetworkHotplugForHost(request, runtime.GOARCH)
}

func supportsNetworkHotplugForHost(request StartRequest, hostArchitecture string) bool {
	guestArchitecture, err := architecture.Resolve(request.Architecture, hostArchitecture)
	if err != nil || guestArchitecture != architecture.X86_64 {
		return false
	}
	if !domain.IsQ35(request.MachineType) {
		return false
	}
	return request.NICModel == "" || request.NICModel == "virtio-net-pci"
}
