// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"sync"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

var registration struct {
	sync.RWMutex
	definition *definition
}

type definition struct {
	name  string
	ports []string
	setup SetupFunc
}

// RegisterSetup installs a self-describing ABI 2 device. Setup runs afresh for
// each attachment. It must declare identical hardware during metadata generation
// and runtime; runtime rejects a mismatch with the pinned interface descriptor.
// Call this once from init. It is the only device registration entry point.
func RegisterSetup(name string, ports []string, setup SetupFunc) error {
	registration.Lock()
	defer registration.Unlock()
	if setup == nil || registration.definition != nil {
		return setupError("native device must register exactly one setup callback")
	}
	if !device.ValidName(name) || !validPorts(ports) {
		return setupError("native device setup requires a name and at least one distinct port")
	}
	registration.definition = &definition{name: name, ports: slices.Clone(ports), setup: setup}
	return nil
}

type deviceInstance struct {
	checkpointData []byte
	// ABI callbacks share a guard across a PF and its VFs. Model workers must
	// still use notifications rather than entering the model themselves.
	callbackMu sync.Mutex
	family     *deviceInstance
	*devicecore.Instance
	memory               *dmaAccess
	notifier             *eventNotifier
	eventStop, eventDone chan struct{}
}

func (i *deviceInstance) Close() error {
	if i.notifier != nil {
		i.notifier.close()
	}
	if i.eventStop != nil {
		close(i.eventStop)
		<-i.eventDone
		i.eventStop = nil
	}
	i.memory.closed.Store(true)
	return i.Instance.Close()
}

func open(path string) (*deviceInstance, error) { return openDMA(path, nil) }

func openDMA(path string, backend device.Memory) (*deviceInstance, error) {
	return openEvents(path, backend, nil)
}

func openEvents(path string, backend device.Memory, signal func()) (*deviceInstance, error) {
	return openEventsMode(path, backend, signal, false)
}

func openEventsMode(path string, backend device.Memory, signal func(), frozen bool) (*deviceInstance, error) {
	registration.RLock()
	d := registration.definition
	registration.RUnlock()
	if d == nil {
		return nil, setupError("native device has no registered setup callback")
	}
	memory := &dmaAccess{backend: backend}
	var notifier *eventNotifier
	if signal != nil {
		notifier = &eventNotifier{signal: signal}
	}
	var notifications device.Notifier
	if notifier != nil {
		notifications = notifier
	}
	host := &attachmentHost{memory: memory, notifier: notifications}
	events := false
	i, err := devicecore.OpenParameterized(path, func(port string, peers device.Peers, vmd device.VMD, expected *device.PCIInterface, parameters map[string]string) (device.Model, error) {
		events = expected != nil && expected.Events
		if events && notifier == nil {
			_, err := host.Notifier()
			return nil, err
		}
		if expected != nil && expected.DMA && backend == nil {
			return nil, dmaError(ErrDMADisabled)
		}
		var capability device.Memory
		if backend != nil {
			capability = memory
		}
		return d.openRuntimeEventsMode(port, peers, expected, capability, vmd, notifications, frozen, parameters)
	})
	if err != nil {
		if notifier != nil {
			notifier.close()
		}
		memory.closed.Store(true)
		return nil, err
	}
	instance := &deviceInstance{Instance: i, memory: memory, notifier: notifier}
	if events {
		if _, ok := i.Model.(device.EventModel); !ok {
			return nil, errors.Join(setupError("event-driven device requires an event handler"), instance.Close())
		}
		instance.startPeerEvents(i.SubscribePeerChanges)
	}
	return instance, nil
}

func (d *definition) openDMA(port string, peers device.Peers, expected *device.PCIInterface, dma device.Memory) (device.Model, error) {
	return d.openRuntime(port, peers, expected, dma, devicefs.Unavailable{})
}
func (d *definition) openRuntime(port string, peers device.Peers, expected *device.PCIInterface, dma device.Memory, vmd device.VMD) (device.Model, error) {
	return d.openRuntimeEvents(port, peers, expected, dma, vmd, nil)
}

func (d *definition) openRuntimeEvents(port string, peers device.Peers, expected *device.PCIInterface, dma device.Memory, vmd device.VMD, notifier device.Notifier, parameters ...map[string]string) (device.Model, error) {
	return d.openRuntimeEventsMode(port, peers, expected, dma, vmd, notifier, false, parameters...)
}

func (d *definition) openRuntimeEventsMode(port string, peers device.Peers, expected *device.PCIInterface, dma device.Memory, vmd device.VMD, notifier device.Notifier, frozen bool, parameters ...map[string]string) (device.Model, error) {
	if !slices.Contains(d.ports, port) {
		return nil, setupError("native device setup does not declare the selected port")
	}
	if expected == nil {
		return nil, setupError("native device setup requires its expected interface")
	}
	validate := device.ValidatePCIInterface
	if expected.I2C != nil {
		validate = device.ValidatePort
	}
	if err := validate(*expected); err != nil {
		return nil, err
	}
	m, err := configureEvents(port, peers, d.setup, dma, vmd, notifier, parameters...)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(m.description(), *expected) {
		return nil, errors.Join(&diagnostic.Error{Code: diagnostic.CodeConflict,
			Summary: "native device interface does not match its descriptor",
			Fields:  []diagnostic.Field{{Label: "device", Value: d.name}, {Label: "port", Value: port}},
			Hint:    "rebuild the device package from this source with 'vm devices build'"}, m.Close())
	}
	if m.filesystem {
		if _, err := vmd.FS(); err != nil {
			return nil, errors.Join(err, m.Close())
		}
	}
	if frozen {
		if err := m.Freeze(context.Background()); err != nil {
			return nil, errors.Join(err, m.Close())
		}
		m.attachPending = true
		return m, nil
	}
	if m.onAttach != nil {
		if err := m.onAttach(); err != nil {
			return nil, errors.Join(err, m.Close())
		}
	}
	return m, nil
}

// WriteDescriptor writes the interface declared by the registered setup. Call
// it from the device's main; 'vm devices build' runs main to record the result
// in the package, and vmctl passes it to QEMU before loading the library. It is
// never called by the daemon or during pull/list. No peer transport is opened.
// Every temporary model is closed.
func WriteDescriptor(w io.Writer) error {
	registration.RLock()
	d := registration.definition
	registration.RUnlock()
	if d == nil {
		return setupError("native device descriptor generation requires RegisterSetup")
	}
	descriptor := device.Descriptor{ABI: 2, Name: d.name, Ports: make(map[string]device.PCIInterface, len(d.ports))}
	for _, port := range d.ports {
		m, err := configureEvents(port, metadataPeers{}, d.setup, metadataDMA{}, devicefs.Unavailable{}, &eventNotifier{signal: func() {}})
		if err != nil {
			return err
		}
		descriptor.Ports[port] = m.description()
		descriptor.Filesystem = descriptor.Filesystem || m.filesystem
		if err := m.Close(); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device metadata cleanup failed", Cause: err}
		}
	}
	if err := device.ValidateDescriptor(descriptor); err != nil {
		return err
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(descriptor); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device descriptor cannot be written", Cause: err}
	}
	return nil
}

type metadataPeers struct{}

// Metadata preserves the runtime's observable-peer capability without opening
// endpoints or starting workers. Every subscriber gets the initial hint only.
func (metadataPeers) Subscribe() device.PeerSubscription {
	changed := make(chan struct{}, 1)
	changed <- struct{}{}
	return &metadataSubscription{changed: changed}
}

type metadataSubscription struct {
	changed chan struct{}
	once    sync.Once
}

func (s *metadataSubscription) Changes() <-chan struct{} { return s.changed }
func (s *metadataSubscription) Close()                   { s.once.Do(func() { close(s.changed) }) }

func (metadataPeers) AppendPeers(dst []device.PeerInfo) []device.PeerInfo { return dst }

func (metadataPeers) List() []device.PeerInfo                         { return nil }
func (metadataPeers) TrySend(device.PeerID, []byte) device.SendResult { return device.SendUnauthorized }
func (metadataPeers) TryReceive() (device.Message, bool)              { return device.Message{}, false }

func validPorts(ports []string) bool {
	if len(ports) < 1 {
		return false
	}
	seen := make(map[string]bool, len(ports))
	for _, port := range ports {
		if !device.ValidName(port) || seen[port] {
			return false
		}
		seen[port] = true
	}
	return true
}

type metadataDMA struct{}

func (metadataDMA) Read(uint64, []byte) error  { return dmaError(ErrDMAUnavailable) }
func (metadataDMA) Write(uint64, []byte) error { return dmaError(ErrDMAUnavailable) }
