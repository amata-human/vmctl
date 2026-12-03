// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"errors"
	"maps"
	"slices"

	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// SetupFunc declares one attachment and finishes by calling Setup.Attach.
// It runs synchronously, both when generating metadata and when QEMU opens an
// attachment. It must not wait for peers or start work that outlives OnClose.
// Hardware declarations must depend only on Port, never on peer connectivity.
type SetupFunc func(*Setup) error

// Setup collects a port's bus, resources and callbacks. Only the setup callback
// may use its registration methods; it must not call them concurrently.
// Attach freezes registration and returns immediately. QEMU subsequently owns
// callback dispatch; setup and handlers must never block its execution thread.
type Setup struct {
	i2c              device.I2CHandler
	checkpointer     device.Checkpointer
	parameters       map[string]string
	layout           device.PCIInterface
	vmd              device.VMD
	filesystem       bool
	onAttach         func() error
	onEvent          func() error
	manualPeerEvents bool
	notifier         device.Notifier
	port             string
	peers            device.Peers
	regions          []regionHandler
	barMemory        []*BARMemory
	pciVendor        regionHandler
	pciVPD           func(uint32) uint32
	pciROM           []byte
	interrupts       []func() bool
	msix             func(uint32) uint64
	vfSetup          func(*Setup, uint16) error
	ready            func() bool
	vfCapacity       func() uint16
	reset            func()
	close            func() error
	sealed           bool
	attached         bool
	dma              *dmaAccess
}

type regionHandler struct {
	read  func(uint64, uint32) uint64
	write func(uint64, uint64, uint32)
}

func setupError(summary string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary}
}

// Port identifies the logical endpoint being created, independently of its host.
func (s *Setup) Port() string { return s.port }

// Parameter returns a host-configured value shared by every attachment of this
// logical device. Metadata generation has no parameters; parameters must not
// change the declared hardware interface. The returned strings are read-only.
func (s *Setup) Parameter(name string) (string, bool) {
	value, ok := s.parameters[name]
	return value, ok
}

// Peers supplies core's nonblocking transport. Metadata generation supplies an
// empty membership with no connections; it never opens transport endpoints.
func (s *Setup) Peers() device.Peers { return s.peers }

// EnableDMA declares access to this attachment's guest memory before Attach.
// Obtain the capability through Host().Memory(); use it only from frontend
// callbacks. Metadata generation supplies an inert capability.
func (s *Setup) EnableDMA() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.DMA {
		return setupError("device setup accepts exactly one DMA declaration")
	}
	if _, err := s.Host().Memory(); err != nil {
		return err
	}
	s.layout.DMA = true
	return nil
}

// Host supplies runtime capabilities independently of peer messaging.
func (s *Setup) Host() device.Host {
	if s.dma == nil {
		return &attachmentHost{memory: &dmaAccess{}, notifier: s.notifier}
	}
	return &attachmentHost{memory: s.dma, notifier: s.notifier}
}

func (s *Setup) mutable() error {
	if s.sealed {
		return setupError("device setup is sealed")
	}
	return nil
}

// PCI selects the PCI frontend and its guest-visible identity.
func (s *Setup) PCI(identity device.PCIIdentity) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.PCI != (device.PCIIdentity{}) {
		return setupError("device setup must select exactly one bus")
	}
	if identity.VendorID == 0 || identity.DeviceID == 0 {
		return setupError("device PCI identity requires nonzero vendor and device IDs")
	}
	s.layout.PCI = identity
	return nil
}

// BAR adds a little-endian memory BAR. Registration order determines its
// index. A nil read returns zero and a nil write ignores writes; at least one
// handler is required. Handlers receive an offset within this region.
func (s *Setup) BAR(size uint64, read func(uint64, uint32) uint64, write func(uint64, uint64, uint32)) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if size < 4096 || size > 1<<30 || size&(size-1) != 0 {
		return setupError("device memory region requires a power-of-two size from 4 KiB to 1 GiB")
	}
	if len(s.regions) == 6 {
		return setupError("device PCI setup supports at most six memory regions")
	}
	if read == nil && write == nil {
		return setupError("device memory region requires a read or write handler")
	}
	s.layout.BARs = append(s.layout.BARs, size)
	s.regions = append(s.regions, regionHandler{read: read, write: write})
	return nil
}

// BAR64 adds a prefetchable 64-bit memory BAR and reserves its upper PCI slot.
// Subsequent registrations and BARReadMemory use physical PCI slot indices.
func (s *Setup) BAR64(size uint64, read func(uint64, uint32) uint64, write func(uint64, uint64, uint32)) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if len(s.regions) > 4 {
		return setupError("device 64-bit BAR requires two available PCI slots")
	}
	index := len(s.regions)
	if err := s.BAR(size, read, write); err != nil {
		return err
	}
	s.layout.BAR64Mask |= 1 << index
	s.layout.BARs = append(s.layout.BARs, 0)
	s.regions = append(s.regions, regionHandler{})
	return nil
}

// INTx adds the PCI INTx level callback. QEMU samples it after accesses
// and periodically; no Go worker calls into QEMU to assert an interrupt.
func (s *Setup) INTx(level func() bool) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if level == nil {
		return setupError("device interrupt requires a level handler")
	}
	if s.msix != nil {
		return setupError("device INTx and MSI-X declarations are mutually exclusive")
	}
	if s.layout.NoINTx {
		return setupError("device no-interrupt declaration is mutually exclusive with INTx and MSI-X")
	}
	if len(s.interrupts) != 0 {
		return setupError("device PCI setup supports at most one interrupt")
	}
	s.interrupts = append(s.interrupts, level)
	return nil
}

// MSIX declares 1–64 MSI-X vectors and a bounded notification poll callback.
// The PCI frontend owns the table and pending-bit array in BAR5. Model memory
// regions must therefore fit BAR0–BAR4. INTx and MSI-X are mutually exclusive.
func (s *Setup) MSIX(vectors uint32, pending func() uint64) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if vectors == 0 || vectors > 64 || pending == nil || s.msix != nil {
		return setupError("device MSI-X requires one declaration of 1 to 64 vectors and a notification handler")
	}
	if len(s.interrupts) != 0 {
		return setupError("device INTx and MSI-X declarations are mutually exclusive")
	}
	if s.layout.NoINTx {
		return setupError("device no-interrupt declaration is mutually exclusive with INTx and MSI-X")
	}
	s.layout.NoINTx = true
	s.layout.MSIXVectors, s.msix = vectors, func(word uint32) uint64 {
		if word == 0 {
			return pending()
		}
		return 0
	}
	return nil
}

// MSIXWords declares up to 2048 vectors. Each callback consumes one 64-vector
// pending word; word 0 contains vectors 0..63. The frontend polls words in order.
func (s *Setup) MSIXWords(vectors uint32, pending func(uint32) uint64) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if vectors == 0 || vectors > 2048 || pending == nil || s.msix != nil {
		return setupError("device MSI-X requires one declaration of 1 to 2048 vectors and a word notification handler")
	}
	if len(s.interrupts) != 0 {
		return setupError("device INTx and MSI-X declarations are mutually exclusive")
	}
	if s.layout.NoINTx {
		return setupError("device no-interrupt declaration is mutually exclusive with INTx and MSI-X")
	}
	s.layout.NoINTx = true
	s.layout.MSIXVectors, s.msix = vectors, pending
	return nil
}

// I2CTarget declares package-owned placement and registers a byte-level handler.
func (s *Setup) I2CTarget(bus, address uint8, handler device.I2CHandler) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if handler == nil || s.layout.I2C != nil {
		return setupError("I2C target requires one handler per port")
	}
	s.layout.I2C = &device.I2CTarget{Bus: bus, Address: address}
	s.i2c = handler
	return nil
}

// USBEndpoint declares a USB-only port implementing USB endpoint ABI 1.
func (s *Setup) USBEndpoint() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.USBEndpoint {
		return setupError("device setup accepts one USB declaration per port")
	}
	s.layout.USBEndpoint = true
	return nil
}

// USBEndpointWhen declares USB as an alternative to the normal PCI function.
func (s *Setup) USBEndpointWhen(parameter string) error {
	if !device.ValidName(parameter) {
		return setupError("invalid USB transport selector")
	}
	if err := s.USBEndpoint(); err != nil {
		return err
	}
	s.layout.USBParameter = parameter
	return nil
}

// NoInterrupts declares a PCI function without INTx or MSI-X. It is mutually
// exclusive with INTx and MSIX. Omitting all three retains the default INTx
// interface with its interrupt level permanently deasserted.
func (s *Setup) NoInterrupts() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if len(s.interrupts) != 0 || s.msix != nil {
		return setupError("device no-interrupt declaration is mutually exclusive with INTx and MSI-X")
	}
	if s.layout.NoINTx {
		return setupError("device setup accepts exactly one no-interrupt declaration")
	}
	s.layout.NoINTx = true
	return nil
}

// OnReset registers the required device reset callback.
func (s *Setup) OnReset(reset func()) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if reset == nil || s.reset != nil {
		return setupError("device setup requires exactly one reset handler")
	}
	s.reset = reset
	return nil
}

// OnClose optionally registers cleanup, called once before closing peers, also
// after failed setup and metadata generation. It must stop any owned workers.
func (s *Setup) OnClose(close func() error) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if close == nil || s.close != nil {
		return setupError("device setup accepts exactly one nonnil close handler")
	}
	s.close = close
	return nil
}

// ControlPower declares that this device owns the attached chip's complete power
// and boot lifecycle. Call it before AttachChip. The daemon still validates the
// live source, exact target binding and stack epoch for every operation. Console
// access remains independent. Existing AttachChip declarations gain no authority.
func (s *Setup) ControlPower() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.PowerControl {
		return setupError("device setup accepts exactly one power control declaration")
	}
	s.layout.PowerControl = true
	return nil
}

// ControlConsole declares exclusive serial access to the attached chip.
// Call it before AttachChip. It grants no power operations or access to other
// machines. Existing AttachChip declarations gain no authority.
func (s *Setup) ControlConsole() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.layout.ConsoleControl {
		return setupError("device setup accepts exactly one console control declaration")
	}
	s.layout.ConsoleControl = true
	return nil
}

// AttachChip declares a chip owned by vmd. It creates no guest PCI function,
// model worker or peer connection. The host obtains its handle from VMD.Chip.
func (s *Setup) AttachChip() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.reset != nil || s.onAttach != nil || s.close != nil || s.filesystem {
		return setupError("chip power port cannot declare native callbacks or filesystem access")
	}
	s.layout.Chip = true
	return s.Attach()
}

// Attach validates and freezes the layout. It neither starts a loop nor blocks;
// the setup callback must return so QEMU can finish realizing the device.
func (s *Setup) Attach() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if err := device.ValidatePort(s.layout); err != nil {
		return err
	}
	if s.reset == nil && s.layout.I2C == nil && !s.layout.Chip && !s.layout.UsesUSB(nil) {
		return setupError("device setup requires exactly one reset handler")
	}
	s.sealed, s.attached = true, true
	return nil
}

type attachedModel struct {
	attachPending bool
	*Setup
	closed       bool
	gated        bool
	frozen       bool
	children     map[uint16]*attachedModel
	parent       *attachedModel
	vfIndex      uint16
	readyLatched bool
	vfLimit      uint16
}

func configure(port string, peers device.Peers, setup SetupFunc) (*attachedModel, error) {
	return configureDMA(port, peers, setup, nil)
}

func configureDMA(port string, peers device.Peers, setup SetupFunc, dma device.Memory) (*attachedModel, error) {
	return configureRuntime(port, peers, setup, dma, devicefs.Unavailable{})
}

func configureRuntime(port string, peers device.Peers, setup SetupFunc, dma device.Memory, vmd device.VMD) (*attachedModel, error) {
	return configureEvents(port, peers, setup, dma, vmd, nil)
}

func configureEvents(port string, peers device.Peers, setup SetupFunc, dma device.Memory, vmd device.VMD, notifier device.Notifier, parameters ...map[string]string) (*attachedModel, error) {
	s := &Setup{port: port, peers: peers, vmd: vmd, dma: &dmaAccess{backend: dma}, notifier: notifier}
	if len(parameters) != 0 {
		s.parameters = maps.Clone(parameters[0])
	}
	err := setup(s)
	s.sealed = true
	if err == nil && !s.attached {
		err = setupError("device setup returned without calling Attach")
	}
	m := &attachedModel{Setup: s}
	if err != nil {
		err = errors.Join(err, m.Close())
		if diagnostic.Primary(err) == nil {
			err = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device setup failed", Cause: err}
		}
		return nil, err
	}
	return m, nil
}

func (m *attachedModel) validAccess(region uint32, offset uint64, size uint32) bool {
	if m.closed || m.gated || uint64(region) >= uint64(len(m.regions)) || (size != 1 && size != 2 && size != 4 && size != 8) {
		return false
	}
	length := m.layout.BARs[region]
	return offset < length && uint64(size) <= length-offset
}

func (m *attachedModel) Read(region uint32, offset uint64, size uint32) uint64 {
	if !m.validAccess(region, offset, size) {
		return 0
	}
	for _, memory := range m.barMemory {
		if memory.bar == region && offset >= memory.offset && offset-memory.offset < uint64(len(memory.data)) && uint64(size) <= uint64(len(memory.data))-(offset-memory.offset) {
			return memory.read(offset-memory.offset, size)
		}
	}
	if m.regions[region].read == nil {
		return 0
	}
	return m.regions[region].read(offset, size)
}

func (m *attachedModel) Write(region uint32, offset, value uint64, size uint32) {
	if m.validAccess(region, offset, size) && m.regions[region].write != nil {
		m.regions[region].write(offset, value, size)
	}
}

func (m *attachedModel) Reset() {
	if !m.closed && !m.gated && m.reset != nil {
		m.readyLatched = false
		m.vfLimit = 0
		m.reset()
	}
}
func (m *attachedModel) IRQ() bool {
	return !m.closed && !m.gated && len(m.interrupts) != 0 && m.interrupts[0]()
}

func (m *attachedModel) MSIXPending() uint64 { return m.MSIXPendingWord(0) }
func (m *attachedModel) MSIXPendingWord(word uint32) uint64 {
	if m.closed || m.gated || m.msix == nil || word >= (m.layout.MSIXVectors+63)/64 {
		return 0
	}
	count := min(uint32(64), m.layout.MSIXVectors-word*64)
	return m.msix(word) & (^uint64(0) >> (64 - count))
}

func (m *attachedModel) Close() error {
	if m.closed {
		return nil
	}
	m.closed = true
	for _, memory := range m.barMemory {
		memory.close()
	}
	if notifier, ok := m.notifier.(*eventNotifier); ok {
		notifier.close()
	}
	var result error
	for index := uint16(0); index < 255; index++ {
		if child := m.children[index]; child != nil {
			result = errors.Join(result, child.Close())
		}
	}
	if m.parent != nil {
		delete(m.parent.children, m.vfIndex)
	}
	if m.dma != nil {
		m.dma.closed.Store(true)
	}
	if m.close != nil {
		result = errors.Join(result, m.close())
	}
	return result
}

func (m *attachedModel) description() device.PCIInterface {
	d := m.layout
	d.BARs = slices.Clone(d.BARs)
	if d.SRIOV != nil {
		value := *d.SRIOV
		d.SRIOV = &value
	}

	return d
}

// VMD supplies the logical device's services. File operations belong in workers
// started by OnAttach; metadata generation grants no filesystem.
func (s *Setup) VMD() device.VMD { return s.vmd }

// UseFilesystem declares the device-level filesystem requirement. A declaration
// on any port opts the whole logical device's package in.
func (s *Setup) UseFilesystem() error {
	if err := s.mutable(); err != nil {
		return err
	}
	if s.filesystem {
		return setupError("device setup accepts exactly one filesystem declaration")
	}
	s.filesystem = true
	return nil
}

// OnAttach registers runtime initialization after the complete setup matches
// its packaged interface. Metadata generation never invokes it. Start workers
// here without blocking the frontend, and stop/join them in OnClose.
// Workers must report asynchronous failures when they occur, with device/port
// context; do not defer reporting until OnClose or report the same error twice.
func (s *Setup) OnAttach(start func() error) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if start == nil || s.onAttach != nil {
		return setupError("device setup accepts exactly one nonnil attach handler")
	}
	s.onAttach = start
	return nil
}
