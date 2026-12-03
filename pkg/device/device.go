// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package device defines the in-process native PCI device contract.
package device

// PeerID identifies an authorized remote attachment, independently of its port.
type PeerID string

// PeerInfo describes one member. Port is a role and need not be unique.
type PeerInfo struct {
	ID        PeerID
	Port      string
	Connected bool
}

type Message struct {
	From PeerID
	Data []byte
}

type SendResult uint8

const MaxMessageSize = 10 * 1024

const (
	SendInvalid      SendResult = iota // Empty or oversized payload.
	SendQueued                         // Accepted locally; delivery is not acknowledged.
	SendFull                           // This peer's outgoing queue is full.
	SendDisconnected                   // This authorized peer is currently offline.
	SendUnauthorized                   // The destination is outside authorized membership.
)

// Peers is the membership and messaging capability supplied by vmctl core.
// List returns a detached snapshot, including authorized disconnected peers.
// Membership is fixed for the attachment's lifetime; port names need not be
// unique. Calls never wait for network I/O. Queues are bounded per peer.
// Empty payloads and payloads larger than MaxMessageSize return SendInvalid.
// TrySend copies the payload. SendQueued means queued locally, not delivered.
// Messages are ordered per peer connection; there is no order across peers.
// A disconnect discards queued messages; delivery acknowledgements belong to
// the device protocol. TryReceive transfers ownership of Data to the caller
// and fairly polls peers so a busy sender cannot starve the others.
type Peers interface {
	List() []PeerInfo
	TrySend(to PeerID, data []byte) SendResult
	TryReceive() (Message, bool)
}

// PCIIdentity describes the identity exposed by one attachment. ClassID contains
// the PCI base class and subclass; the programming interface is zero.
type PCIIdentity struct {
	VendorID uint16 `json:"vendor_id"`
	DeviceID uint16 `json:"device_id"`
	ClassID  uint16 `json:"class_id"`
	Revision uint8  `json:"revision"`
}

// PCIInterface declares one port's PCI identity and contiguous 32-bit memory
// BARs. Each entry gives the size of that BAR, starting with BAR0. Interfaces
// have one level INTx interrupt unless NoINTx is set. MSI-X reserves BAR5 for
// the frontend-owned table and pending-bit array. The model owns register behavior.
type PCIInterface struct {
	I2C *I2CTarget `json:"i2c,omitempty"`
	// USBParameter selects USB when the named device parameter is true.
	// An empty selector on a USB endpoint declares a USB-only port.
	USBParameter string `json:"usb_parameter,omitempty"`
	USBEndpoint  bool   `json:"usb_endpoint,omitempty"`
	// Checkpoint declares author-defined execution state serialization.
	Checkpoint bool `json:"checkpoint,omitempty"`
	// Network declares one optional managed Ethernet uplink, without another PCI function.
	Network bool `json:"network,omitempty"`
	// PowerControl declares ownership of this chip's power and boot lifecycle.
	// It is device metadata, not a stack lifecycle grant. Existing packages omit it.
	PowerControl bool `json:"power_control,omitempty"`
	// ConsoleControl declares exclusive serial access to this chip.
	// It is independent of power ownership and absent from existing packages.
	ConsoleControl bool `json:"console_control,omitempty"`
	// Chip declares a VM-backed chip power endpoint with no PCI presentation.
	Chip bool        `json:"chip,omitempty"`
	PCI  PCIIdentity `json:"pci,omitzero"`
	BARs []uint64    `json:"bars,omitempty"`
	// BAR64Mask marks prefetchable 64-bit BARs. The following slot must be zero.
	BAR64Mask      uint8  `json:"bar64_mask,omitempty"`
	DMA            bool   `json:"dma,omitempty"`
	Events         bool   `json:"events,omitempty"`
	NoINTx         bool   `json:"no_intx,omitempty"`
	MSIXVectors    uint32 `json:"msix_vectors,omitempty"`
	DeferredReady  bool   `json:"deferred_ready,omitempty"`
	SRIOV          *SRIOV `json:"sriov,omitempty"`
	PCIVendorBytes uint32 `json:"pci_vendor_bytes,omitempty"`
	PCIVPDBytes    uint32 `json:"pci_vpd_bytes,omitempty"`
	PCIROMBytes    uint32 `json:"pci_rom_bytes,omitempty"`
}

// PCIROMModel exposes immutable PCI expansion ROM bytes. The frontend owns
// the ROM BAR and its enable/address registers, independently of ordinary BARs.
type PCIROMModel interface{ ReadPCIROM(uint64, uint32) uint64 }

// Model runs on QEMU's main thread. Read and Write describe little-endian
// accesses within the selected BAR. IRQ is a level, sampled on that same thread.
// No method may block on its peers. Transport, authentication and reconnection
// belong to the framework.
type Model interface {
	Read(bar uint32, offset uint64, size uint32) uint64
	Write(bar uint32, offset, value uint64, size uint32)
	Reset()
	IRQ() bool
}

// Host supplies hypervisor services for the VM containing this attachment.
// It is independent of Peers, which communicates with other attachments.
type Host interface {
	// Memory obtains this PCI function's DMA capability. It can be acquired in
	// setup, but transfers require a live device callback. An attachment
	// that does not declare DMA receives an error instead of a capability.
	Memory() (Memory, error)
	// Notifier obtains the frontend wakeup capability declared by OnEvent.
	Notifier() (Notifier, error)
}

// MaxDMATransfer bounds one synchronous copy to or from guest memory.
const MaxDMATransfer = 1 << 20

// Memory copies bytes in this PCI function's DMA address space. Addresses are
// guest DMA addresses, never host pointers. The frontend applies PCI bus-master
// enablement and any guest IOMMU translation.
// Accesses to MMIO are rejected; this capability does not support peer-to-peer
// PCI transactions.
//
// Calls are permitted only synchronously from Read, Write, Reset, IRQ or
// MSIXPending, HandleEvents or PCI vendor-capability callbacks, on the frontend thread.
// Setup callbacks, background goroutines and
// closed instances cannot access guest memory. Each callback must do bounded
// work; large queues must be processed over several callbacks.
//
// Buffers are borrowed only for the call and contain raw guest bytes, without
// endian conversion. A failed transfer may have copied a prefix; callers must
// handle the error before using a read result or reporting a write complete.
type Memory interface {
	Read(address uint64, destination []byte) error
	Write(address uint64, source []byte) error
}

// MSIXModel supplies pending notifications on the frontend dispatch thread.
// Each set bit requests the corresponding declared vector (at most 64). Polls
// consume notifications only while MSI-X is enabled; the frontend preserves
// masked notifications in its pending-bit array. Calls must be bounded and may
// use this function's Memory capability, just like BAR callbacks.
type MSIXModel interface{ MSIXPending() uint64 }

// MSIXWordModel extends notification polling beyond 64 vectors.
type MSIXWordModel interface{ MSIXPendingWord(uint32) uint64 }

// PCIVendorModel handles the payload of a standard PCI vendor capability.
// Offsets are relative to its header; the frontend owns bytes 0–2. Callbacks
// use little-endian values and run on the same dispatch thread as BAR accesses.
type PCIVendorModel interface {
	ReadPCIVendor(offset uint64, size uint32) uint64
	WritePCIVendor(offset, value uint64, size uint32)
}

// PCIVPDModel supplies read-only PCI Vital Product Data. Offsets are aligned
// dword offsets into the declared data, not PCI configuration space. Values
// are little endian. Reads run on the frontend thread and must not block or
// use DMA. The model owns record encoding and identity persistence.
type PCIVPDModel interface{ ReadPCIVPD(offset uint32) uint32 }

// VFModel constructs a VF with an independent DMA capability. The frontend
// closes all VFs before resetting or closing the PF. VF models may borrow the
// PF's peers and VMD services; closing a VF must not close those shared services.
type VFModel interface {
	OpenVF(index uint16, memory Memory) (Model, error)
}

// SRIOV describes a PF's immutable reservation. One dedicated PCI bus supports
// the PF plus at most 255 VFs. Dynamic capacity may narrow this at enumeration.
type SRIOV struct {
	Dynamic  bool   `json:"dynamic,omitempty"`
	TotalVFs uint16 `json:"total_vfs"`
	DeviceID uint16 `json:"device_id"`
}

// ReadyModel delays PCI enumeration until asynchronous initialization finishes.
// The nonblocking callback is sampled on the frontend thread until true, once
// per reset. It cannot use DMA; initialization workers use VMD services instead.
type ReadyModel interface{ Ready() bool }

// VFCapacityModel supplies a count bounded by SRIOV.TotalVFs. It is sampled once
// when the PF becomes ready after each reset and must not block or use DMA.
type VFCapacityModel interface{ VFCapacity() uint16 }
