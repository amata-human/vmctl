// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// SRIOV declares virtual-function capacity before Attach. The callback creates
// one VF only when the guest enables it. Index is zero based. VF setup must
// declare the PF's hardware geometry with the supplied VF device ID, without
// another SRIOV declaration. VFs borrow the PF's peers and VMD services, whose
// lifetime ends with the PF. Workers start after geometry checks and must stop
// in OnClose. The PF must declare any filesystem requirement needed by its VFs.
// VFs share peer queues; models must coordinate consumption of their traffic.
func (s *Setup) SRIOV(total, deviceID uint16, setup func(*Setup, uint16) error) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if total == 0 || total > 255 || deviceID == 0 || setup == nil || s.vfSetup != nil {
		return setupError("device SR-IOV requires one declaration of 1 to 255 VFs, a device ID and a setup handler")
	}
	s.layout.SRIOV = &device.SRIOV{TotalVFs: total, DeviceID: deviceID}
	s.vfSetup = setup
	return nil
}

func (m *attachedModel) OpenVF(index uint16, dma device.Memory) (device.Model, error) {
	return m.OpenVFEvents(index, dma, nil)
}

func (m *attachedModel) OpenVFEvents(index uint16, dma device.Memory, notifier device.Notifier) (device.Model, error) {
	return m.openVFEventsMode(index, dma, notifier, false)
}

// Restore opens an enabled child only after its frozen parent state has loaded.
// OnAttach is deferred until the complete machine is ready to resume.
func (m *attachedModel) openVFEventsMode(index uint16, dma device.Memory, notifier device.Notifier, frozen bool) (device.Model, error) {
	if m.closed || m.gated != frozen || frozen && !m.frozen || m.layout.SRIOV == nil || !m.Ready() || index >= m.VFCapacity() || m.children[index] != nil {
		return nil, setupError("device virtual function is unavailable or already open")
	}
	vf, err := configureEvents(m.Port(), m.peers, func(s *Setup) error {
		return m.vfSetup(s, index)
	}, dma, m.vmd, notifier, m.parameters)
	if err != nil {
		return nil, err
	}
	expected := m.description()
	expected.PCI.DeviceID = expected.SRIOV.DeviceID
	expected.SRIOV = nil
	expected.DeferredReady = false
	expected.PCIVendorBytes = 0
	expected.PCIVPDBytes = 0
	expected.PCIROMBytes = 0
	actual := vf.description()
	if !reflect.DeepEqual(actual, expected) {
		return nil, errors.Join(vfGeometryError(m.Port(), index, expected, actual), vf.Close())
	}
	if vf.filesystem {
		if _, err := m.vmd.FS(); err != nil {
			return nil, errors.Join(err, vf.Close())
		}
	}
	if frozen {
		if err := vf.Freeze(context.Background()); err != nil {
			return nil, errors.Join(err, vf.Close())
		}
		vf.attachPending = true
	} else if vf.onAttach != nil {
		if err := vf.onAttach(); err != nil {
			return nil, errors.Join(err, vf.Close())
		}
	}
	if m.children == nil {
		m.children = make(map[uint16]*attachedModel)
	}
	m.children[index] = vf
	vf.parent, vf.vfIndex = m, index
	return vf, nil
}

// Keep the full interface comparison as the rejection gate. Describe the first
// mismatch in a stable order so the diagnostic fits the native ABI error buffer.
func vfGeometryError(port string, index uint16, expected, actual device.PCIInterface) error {
	fields := []diagnostic.Field{{Label: "port", Value: port}, {Label: "VF index", Value: fmt.Sprint(index)}}
	difference := func(field, want, got string) {
		if want != got && len(fields) == 2 {
			fields = append(fields, diagnostic.Field{Label: "expected " + field, Value: want}, diagnostic.Field{Label: "actual " + field, Value: got})
		}
	}
	state := func(enabled bool) string {
		if enabled {
			return "enabled"
		}
		return "disabled"
	}
	difference("PCI vendor ID", fmt.Sprintf("0x%04x", expected.PCI.VendorID), fmt.Sprintf("0x%04x", actual.PCI.VendorID))
	difference("PCI device ID", fmt.Sprintf("0x%04x", expected.PCI.DeviceID), fmt.Sprintf("0x%04x", actual.PCI.DeviceID))
	difference("PCI class ID", fmt.Sprintf("0x%04x", expected.PCI.ClassID), fmt.Sprintf("0x%04x", actual.PCI.ClassID))
	difference("PCI revision", fmt.Sprintf("0x%02x", expected.PCI.Revision), fmt.Sprintf("0x%02x", actual.PCI.Revision))
	difference("BAR count", fmt.Sprint(len(expected.BARs)), fmt.Sprint(len(actual.BARs)))
	for i := range min(len(expected.BARs), len(actual.BARs)) {
		difference(fmt.Sprintf("BAR%d size", i), fmt.Sprintf("%d bytes", expected.BARs[i]), fmt.Sprintf("%d bytes", actual.BARs[i]))
	}
	difference("checkpoint", state(expected.Checkpoint), state(actual.Checkpoint))
	difference("DMA", state(expected.DMA), state(actual.DMA))
	difference("event dispatch", state(expected.Events), state(actual.Events))
	difference("INTx", state(!expected.NoINTx), state(!actual.NoINTx))
	difference("MSI-X vector count", fmt.Sprint(expected.MSIXVectors), fmt.Sprint(actual.MSIXVectors))
	difference("deferred readiness", state(expected.DeferredReady), state(actual.DeferredReady))
	difference("nested SR-IOV", state(expected.SRIOV != nil), state(actual.SRIOV != nil))
	difference("PCI vendor capability size", fmt.Sprintf("%d bytes", expected.PCIVendorBytes), fmt.Sprintf("%d bytes", actual.PCIVendorBytes))
	difference("PCI VPD size", fmt.Sprintf("%d bytes", expected.PCIVPDBytes), fmt.Sprintf("%d bytes", actual.PCIVPDBytes))
	difference("PCI option ROM size", fmt.Sprintf("%d bytes", expected.PCIROMBytes), fmt.Sprintf("%d bytes", actual.PCIROMBytes))
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "device virtual function does not match its declared hardware geometry",
		Fields: fields, Hint: "update the VF setup to use the expected value",
	}
}

func openVF(parent *deviceInstance, index uint16, backend device.Memory) (*deviceInstance, error) {
	return openVFEvents(parent, index, backend, nil)
}

func openVFEvents(parent *deviceInstance, index uint16, backend device.Memory, signal func()) (*deviceInstance, error) {
	return openVFEventsMode(parent, index, backend, signal, false)
}

func openVFEventsMode(parent *deviceInstance, index uint16, backend device.Memory, signal func(), frozen bool) (*deviceInstance, error) {
	factory, ok := parent.Model.(device.VFModel)
	if !ok || backend == nil || parent.memory.closed.Load() {
		return nil, setupError("native device requires an SR-IOV-capable model and VF DMA")
	}
	memory := &dmaAccess{backend: backend}
	var notifier *eventNotifier
	var model device.Model
	var err error
	if signal != nil {
		notifier = &eventNotifier{signal: signal}
	}
	if frozen {
		if pf, ok := parent.Model.(*attachedModel); ok {
			// Do not place a nil *eventNotifier in the Notifier interface.
			var signaler device.Notifier
			if notifier != nil {
				signaler = notifier
			}
			model, err = pf.openVFEventsMode(index, memory, signaler, true)
		} else {
			err = setupError("frozen virtual function requires a native checkpoint parent")
		}
	} else if signal != nil {
		if eventFactory, ok := parent.Model.(device.EventVFModel); ok {
			model, err = eventFactory.OpenVFEvents(index, memory, notifier)
		} else {
			err = setupError("event-driven device requires a VF event factory")
		}
	} else {
		model, err = factory.OpenVF(index, memory)
	}
	if err == nil && model == nil {
		err = setupError("native device VF factory returned no model")
	}
	if err != nil {
		if notifier != nil {
			notifier.close()
		}
		memory.closed.Store(true)
		if diagnostic.Primary(err) == nil {
			err = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device virtual function cannot initialize", Cause: err}
		}
		return nil, err
	}
	instance := &deviceInstance{Instance: &devicecore.Instance{Model: model}, memory: memory, notifier: notifier, family: parent.callbackFamily()}
	if notifier != nil {
		if _, ok := model.(device.EventModel); !ok {
			return nil, errors.Join(setupError("event-driven device requires an event handler"), instance.Close())
		}
		instance.startPeerEvents(parent.Instance.SubscribePeerChanges)
	}
	return instance, nil
}
