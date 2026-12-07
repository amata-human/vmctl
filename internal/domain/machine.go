// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/pciplan"
)

type MachineWaitResult struct {
	Machine   *Machine        `json:"machine,omitempty"`
	Operation *PowerOperation `json:"operation,omitempty"`
}

type MachineState string

const (
	MachineStopped MachineState = "stopped"
	MachineRunning MachineState = "running"
	MachineFrozen  MachineState = "frozen"
)

// Network boot protocols a stack VM's UEFI firmware may use. A machine's
// netboot protocols are the set it enables, not an order: EDK2 creates the PXE
// and HTTP boot options on the same NIC and decides their order itself.
const (
	NetbootProtocolPXE  = "pxe"
	NetbootProtocolHTTP = "http"
)

// CanonicalNetbootProtocols returns an enabled protocol set in its stored
// form: nil for the firmware default (PXE and HTTP), otherwise sorted and
// without duplicates. Callers validate the values first.
func CanonicalNetbootProtocols(protocols []string) []string {
	if len(protocols) == 0 {
		return nil
	}
	set := slices.Clone(protocols)
	slices.Sort(set)
	set = slices.Compact(set)
	if slices.Equal(set, []string{NetbootProtocolHTTP, NetbootProtocolPXE}) {
		return nil
	}
	return set
}

type Machine struct {
	ReconcileFailures    int                `json:"reconcile_failures,omitempty"` // Daemon-local consecutive failures, populated by machine list.
	QEMU                 *QEMURuntime       `json:"qemu,omitempty"`
	Hardware             *pciplan.Layout    `json:"hardware,omitempty"`
	ID                   string             `json:"id"`
	Name                 string             `json:"name"`
	Image                string             `json:"image"`
	BackingImageID       string             `json:"-"`
	BackingImageHash     string             `json:"image_hash,omitempty"`
	DiskPath             string             `json:"disk_path,omitempty"`
	Disk                 *MachineDisk       `json:"disk,omitempty"`
	ConfigDrivePath      string             `json:"config_drive_path,omitempty"`
	Arch                 string             `json:"arch"`
	BoardType            string             `json:"board_type,omitempty"`
	MachineType          string             `json:"machine_type,omitempty"`
	CPUModel             string             `json:"cpu_model,omitempty"`
	SMBIOSManufacturer   string             `json:"smbios_manufacturer,omitempty"`
	SMBIOSProduct        string             `json:"smbios_product,omitempty"`
	SMBIOSSerial         string             `json:"smbios_serial,omitempty"`
	NICModel             string             `json:"nic_model,omitempty"`
	PrimaryDisk          DiskAttachment     `json:"primary_disk,omitzero"`
	Firmware             string             `json:"firmware,omitempty"`
	FirmwareImage        string             `json:"firmware_image,omitempty"`
	FirmwareDigest       string             `json:"firmware_digest,omitempty"`
	BootOrder            []string           `json:"boot_order,omitempty"`
	NetbootProtocols     []string           `json:"netboot_protocols,omitempty"`
	CPUs                 int                `json:"cpus"`
	HugetlbBacked        bool               `json:"hugetlb_backed,omitempty"`
	MemoryMergeDisabled  bool               `json:"memory_merge_disabled,omitempty"`
	TPM                  bool               `json:"tpm,omitempty"`
	MemoryMiB            int                `json:"memory_mib"`
	NICs                 []MachineNIC       `json:"nics"`
	Devices              []DeviceAttachment `json:"devices,omitempty"`
	Volumes              []VolumeAttachment `json:"volumes,omitempty"`
	AllowEgress          bool               `json:"allow_egress,omitempty"`
	Publications         []PortPublication  `json:"publications,omitempty"`
	Env                  map[string]string  `json:"env,omitempty"`
	BootOnceNetwork      bool               `json:"boot_once_network,omitempty"` // Immutable image preference; seeds a new machine's pending request.
	BootSetting          *BootSetting       `json:"boot_setting,omitempty"`
	BootIntent           *BootIntent        `json:"boot_intent,omitempty"`
	VsockCID             uint32             `json:"vsock_cid"`
	SSHUser              string             `json:"ssh_user"`
	ImageProbes          *ProbeRegistration `json:"image_probes,omitempty"`
	ProbeOverride        *ProbeOverride     `json:"probe_override,omitempty"`
	Probes               *ProbeRegistration `json:"probes,omitempty"`
	ReadinessObservation *ProbeObservation  `json:"readiness_observation,omitempty"`
	HealthObservation    *ProbeObservation  `json:"health_observation,omitempty"`
	ForceStopID          string             `json:"-"`
	DesiredState         MachineState       `json:"desired_state"`
	LastObservedState    MachineState       `json:"last_observed_state,omitempty"`
	DesiredRevision      int64              `json:"-"` // Store revision used to fence lifecycle completions.
	LastReconciledAt     *time.Time         `json:"last_reconciled_at"`
	State                MachineState       `json:"state"`
	Runtime              *Runtime           `json:"runtime,omitempty"`
	CreatedAt            time.Time          `json:"created_at"`
	Stack                string             `json:"stack,omitempty"`
}

// MediaBootSelection identifies immutable content, independently of its guest
// slot or launch-time device index. It deliberately survives media ejection so
// an invalidated request fails at launch instead of booting a different device.
type MediaBootSelection struct {
	MediaID     string            `json:"media_id"`
	SHA256      string            `json:"sha256"`
	BMCID       string            `json:"bmc_id,omitempty"`
	OwnerDevice *DeviceMediaOwner `json:"owner_device,omitempty"`
	SizeBytes   int64             `json:"size_bytes,omitempty"`
}

// MachineDisk is a fresh observation of one machine's writable disk. Allocated
// bytes cover only the machine-owned overlay, not shared backing-image layers.
type MachineDisk struct {
	AllocatedSizeBytes int64 `json:"allocated_size_bytes"`
	VirtualSizeBytes   int64 `json:"virtual_size_bytes"`
}

type PortPublication struct {
	ListenAddress string `json:"listen_address"`
	HostPort      int    `json:"host_port"`
	GuestPort     int    `json:"guest_port"`
	Protocol      string `json:"protocol"`
}

// PublicationEndpoint identifies the host listener independently of its guest destination.
type PublicationEndpoint struct {
	Address  string
	Port     int
	Protocol string
}

func ParsePublicationAddress(address string) (netip.Addr, error) {
	parsed, err := netip.ParseAddr(address)
	if err != nil || parsed.Zone() != "" {
		return netip.Addr{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "publication bind address is invalid",
			Fields: []diagnostic.Field{{Label: "received address", Value: address}, {Label: "expected", Value: "numeric IPv4 or IPv6 address without a zone"}}, Cause: err}
	}
	return parsed.Unmap(), nil
}

func (p PortPublication) Endpoint() PublicationEndpoint {
	return PublicationEndpoint{Address: p.ListenAddress, Port: p.HostPort, Protocol: p.Protocol}
}

func (e PublicationEndpoint) HostPort() string {
	return net.JoinHostPort(e.Address, strconv.Itoa(e.Port))
}

func (e PublicationEndpoint) ConflictsWith(other PublicationEndpoint) bool {
	if e.Port != other.Port || e.Protocol != other.Protocol {
		return false
	}
	if e.Address == other.Address {
		return true
	}
	if strings.Contains(e.Address, ":") != strings.Contains(other.Address, ":") {
		return false
	}
	return e.Address == "0.0.0.0" || other.Address == "0.0.0.0" || e.Address == "::" || other.Address == "::"
}

// RuntimeVolumeAttachments records the ordered attachments used by a launch.
// A nil record means an older runtime has no launch evidence; an empty record
// means the runtime was launched without volumes.
type RuntimeVolumeAttachments struct {
	Volumes []VolumeAttachment `json:"volumes"`
}

// QEMURuntime identifies an immutable runtime directory selected for a launch.
type QEMURuntime struct {
	MachineType string `json:"machine_type,omitempty"`
	BuildID     string `json:"build_id"`
	Version     string `json:"version"`
	Directory   string `json:"directory"`
}

type Runtime struct {
	QEMU                   *QEMURuntime              `json:"qemu,omitempty"`
	VolumeAttachments      *RuntimeVolumeAttachments `json:"volume_attachments,omitempty"`
	Hardware               *pciplan.Layout           `json:"hardware,omitempty"`
	Generation             string                    `json:"generation"`
	Phase                  RuntimePhase              `json:"phase"`
	Accelerator            acceleration.Policy       `json:"accelerator,omitempty"`
	PIDFile                string                    `json:"pid_file"`
	PID                    int                       `json:"pid,omitempty"`
	ProcessStartTime       uint64                    `json:"process_start_time,omitempty"`
	HostBootID             string                    `json:"host_boot_id,omitempty"`
	QMPPath                string                    `json:"qmp_path"`
	LogPath                string                    `json:"log_path"`
	NICs                   []RuntimeNIC              `json:"nics,omitempty"`
	BootID                 string                    `json:"boot_id,omitempty"`
	GuestAgentPath         string                    `json:"guest_agent_path,omitempty"`
	SerialPath             string                    `json:"serial_path,omitempty"`
	NamespacePID           int                       `json:"namespace_pid,omitempty"`
	NetworkTopologyVersion int                       `json:"network_topology_version,omitempty"`
	StartedAt              time.Time                 `json:"started_at,omitempty"`
}

type RuntimePhase string

const (
	RuntimePrepared  RuntimePhase = "prepared"
	RuntimeLaunching RuntimePhase = "launching"
	RuntimeRunning   RuntimePhase = "running"
	RuntimeCleaning  RuntimePhase = "cleaning"
	RuntimeOrphaned  RuntimePhase = "orphaned"

	LegacyRuntimeGeneration = "legacy"
)

type MachineNIC struct {
	LinkDown       bool   `json:"link_down,omitempty"`
	AttachmentName string `json:"attachment_name,omitempty"`
	NativeDevice   string `json:"native_device,omitempty"`
	AttachmentID   string `json:"attachment_id"`
	Slot           int    `json:"slot"`
	NetworkID      string `json:"network_id"`
	NetworkName    string `json:"network_name"`
	MAC            string `json:"mac"`
	IP             string `json:"ip,omitempty"`
}

// NormalizeMachineNICs upgrades registrations created before stable NIC slots
// existed and canonicalizes newly resolved machine definitions. Legacy NICs
// retain network-based identity; named NICs identify their logical attachment.
func NormalizeMachineNICs(machine *Machine) {

	used := make(map[int]struct{}, len(machine.NICs))
	for index := range machine.NICs {
		nic := &machine.NICs[index]
		if nic.AttachmentID == "" {
			continue
		}
		used[nic.Slot] = struct{}{}
	}
	for index := range machine.NICs {
		nic := &machine.NICs[index]
		if nic.AttachmentID != "" {
			continue
		}
		nic.AttachmentID = nic.NetworkID
		if nic.AttachmentName != "" {
			nic.AttachmentID = NamedNICAttachmentID(nic.AttachmentName)
		}
		if nic.AttachmentID == "" {
			nic.AttachmentID = nic.NetworkName
		}
		start := 0
		for slot := start; ; slot++ {
			if _, exists := used[slot]; exists {
				continue
			}
			nic.Slot = slot
			used[slot] = struct{}{}
			break
		}
	}
	if machine.Runtime == nil {
		return
	}
	if machine.Runtime.Generation == "" {
		machine.Runtime.Generation = LegacyRuntimeGeneration
	}
	if machine.Runtime.Phase == "" {
		if machine.State == MachineStopped {
			machine.Runtime.Phase = RuntimeLaunching
		} else {
			machine.Runtime.Phase = RuntimeRunning
		}
	}
	byNetwork := make(map[string]MachineNIC, len(machine.NICs))
	byAttachment := make(map[string]MachineNIC, len(machine.NICs))
	for _, nic := range machine.NICs {
		if nic.AttachmentName == "" {
			byNetwork[nic.NetworkID] = nic
		}
		byAttachment[nic.AttachmentID] = nic
	}
	for index := range machine.Runtime.NICs {
		runtimeNIC := &machine.Runtime.NICs[index]
		desired, exists := byAttachment[runtimeNIC.AttachmentID]
		if !exists {
			desired, exists = byNetwork[runtimeNIC.NetworkID]
		}
		if !exists {
			continue
		}
		if runtimeNIC.AttachmentID == "" {
			runtimeNIC.AttachmentID = desired.AttachmentID
			runtimeNIC.Slot = desired.Slot
		}
		if runtimeNIC.DeviceID == "" && desired.NativeDevice == "" {
			runtimeNIC.DeviceID = fmt.Sprintf("nic-device-%d", runtimeNIC.Slot)
		}
		if runtimeNIC.NetdevID == "" && desired.NativeDevice == "" {
			runtimeNIC.NetdevID = fmt.Sprintf("nic-netdev-%d", runtimeNIC.Slot)
		}
		if runtimeNIC.Phase == "" {
			runtimeNIC.Phase = RuntimeNICAttached
		}
	}
}

type RuntimeNIC struct {
	AttachmentID string          `json:"attachment_id"`
	Slot         int             `json:"slot"`
	NetworkID    string          `json:"network_id"`
	Tap          string          `json:"tap"`
	NamespacePID int             `json:"namespace_pid,omitempty"`
	DeviceID     string          `json:"device_id"`
	NetdevID     string          `json:"netdev_id"`
	Phase        RuntimeNICPhase `json:"phase"`
}

type RuntimeNICPhase string

const (
	RuntimeNICPrepared    RuntimeNICPhase = "prepared"
	RuntimeNICAttached    RuntimeNICPhase = "attached"
	RuntimeNICLinkPending RuntimeNICPhase = "link-pending"
)

// GuestNICCount excludes native device uplinks, which consume no managed PCI NIC slot.
func GuestNICCount(nics []MachineNIC) int {
	count := 0
	for _, nic := range nics {
		if nic.NativeDevice == "" {
			count++
		}
	}
	return count
}
