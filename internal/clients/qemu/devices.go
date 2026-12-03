// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/deviceartifact"
	"github.com/NVIDIA/vmctl/internal/devicecore"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/pkg/device"
	"golang.org/x/sys/unix"
)

type NativeDevice struct {
	ID                  string
	Parameters          map[string]string
	NetworkFile         *os.File
	NetworkRequired     bool
	NetworkFD           int
	PCIAddress          string
	Daemon              *deviceipc.Configuration
	Filesystem          bool
	FilesystemDirectory string
	Library             string
	Interface           device.PCIInterface
	Configuration       transport.Configuration
}

func nativeConfigName(index int) string { return "device-" + strconv.Itoa(index) + ".json" }

func removeDeviceConfigurations(directory *os.File, path string, count int) error {
	var result error
	for i := 0; i < count; i++ {
		result = errors.Join(result, removeRuntimeArtifact(directory, path, nativeConfigName(i), "device launch configuration"))
	}
	return result
}

func nativeDeviceArguments(request StartRequest, runtime Runtime, isa, machine string) ([]string, error) {
	if len(request.Devices) == 0 {
		return nil, nil
	}
	board := domain.MachineTypeFamily(machine)
	if !((isa == "x86_64" && board == "q35") || (isa == "aarch64" && board == "virt")) {
		for _, d := range request.Devices {
			if d.Interface.UsesUSB(d.Parameters) {
				return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "board cannot attach the requested native USB peripheral", Fields: []diagnostic.Field{{Label: "VM", Value: request.Name}, {Label: "board", Value: board}, {Label: "attachment", Value: d.ID}, {Label: "port", Value: d.Configuration.Port}}}
			}
		}
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native PCI devices require x86_64 q35 or aarch64 virt guests"}
	}
	if request.Hardware == nil {
		planned, err := planHardwareForHost(request, isa)
		if err != nil {
			return nil, err
		}
		request = planned
	}
	var args []string
	order := make([]int, 0, len(request.Devices))
	usbPorts := 0
	positions := make([]pciplan.Assignment, len(request.Devices))
	for i, d := range request.Devices {
		if d.Interface.UsesUSB(d.Parameters) {
			if d.PCIAddress != "" || !filepath.IsAbs(d.Library) {
				return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "USB port requires an absolute library path and cannot have a PCI address"}
			}
			if err := device.ValidatePort(d.Interface); err != nil {
				return nil, err
			}
			controllerID := pciplan.NativeUSBController(usbPorts)
			if usbPorts%pciplan.USBPortsPerController == 0 {
				controller, err := request.Hardware.Lookup(controllerID)
				if err != nil {
					return nil, err
				}
				args = append(args, "-device", "qemu-xhci,id="+controllerID+",bus="+pciplan.BusName(controller.Address.Bus)+",addr="+controller.Address.QEMU()+",multifunction=on")
			}
			usbPorts++
			args = append(args, nativeUSBEndpointArguments(d, i, runtime, controllerID+".0")...)
			continue
		}
		position, err := request.Hardware.Lookup(nativeIdentity(d, i))
		if err != nil {
			return nil, err
		}
		positions[i] = position
		order = append(order, i)
	}
	slices.SortStableFunc(order, func(i, j int) int {
		a, b := positions[i].Address, positions[j].Address
		return a.Bus*256 + a.Devfn() - b.Bus*256 - b.Devfn()
	})
	for _, i := range order {
		d := request.Devices[i]
		placement, err := request.Hardware.Lookup(nativeIdentity(d, i))
		if err != nil {
			return nil, err
		}
		if d.NetworkRequired && d.NetworkFile == nil {
			return nil, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "device network descriptor is missing"}
		}
		if !filepath.IsAbs(d.Library) {
			return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "native PCI device configuration is invalid"}
		}
		if err := deviceartifact.ValidatePCIInterface(d.Interface); err != nil {
			return nil, err
		}
		// QEMU's key/value parser escapes a literal comma by doubling it.
		escape := func(s string) string { return strings.ReplaceAll(s, ",", ",,") }
		config := filepath.Join(filepath.Dir(runtime.PIDFile), nativeConfigName(i))
		suffix := ""
		if i != 0 {
			suffix = "-" + strconv.Itoa(i)
		}
		port := pciplan.BusName(placement.Address.Bus)
		pci := d.Interface.PCI
		addr := placement.Address.QEMU()
		frontend := fmt.Sprintf("vmctl-pci,id=vm-native-device%s,bus=%s,addr=%s,library=%s,config=%s,vendor-id=%d,device-id=%d,class-id=%d,revision=%d", suffix, port, addr, escape(d.Library), escape(config), pci.VendorID, pci.DeviceID, pci.ClassID, pci.Revision)
		if d.Interface.Checkpoint {
			frontend += ",checkpoint=on"
			if request.RestoreExecution != "" {
				frontend += ",checkpoint-restore=on"
			}
		}
		for bar, size := range d.Interface.BARs {
			frontend += fmt.Sprintf(",bar%d-size=%d", bar, size)
		}
		if d.Interface.BAR64Mask != 0 {
			frontend += fmt.Sprintf(",bar64-mask=%d", d.Interface.BAR64Mask)
		}
		if d.Interface.NoINTx {
			frontend += ",no-intx=on"
		}
		if d.Interface.Events {
			frontend += ",events=on"
		}
		if d.Interface.MSIXVectors != 0 {
			frontend += fmt.Sprintf(",msix-vectors=%d", d.Interface.MSIXVectors)
		}
		if d.Interface.PCIVendorBytes != 0 {
			frontend += fmt.Sprintf(",pci-vendor-bytes=%d", d.Interface.PCIVendorBytes)
		}
		if d.Interface.PCIVPDBytes != 0 {
			frontend += fmt.Sprintf(",pci-vpd-bytes=%d", d.Interface.PCIVPDBytes)
		}
		if d.Interface.PCIROMBytes != 0 {
			frontend += fmt.Sprintf(",pci-rom-bytes=%d", d.Interface.PCIROMBytes)
		}
		if request.BootOnceNetwork || len(request.BootOrder) != 0 {
			bootDevice, selected := oneShotNetworkBootDevice(request, isa)
			if selected && bootDevice == nativeDeviceID(i) {
				frontend += ",bootindex=" + strconv.Itoa(networkBootIndex(request))
			}
		}
		if !d.Interface.UsesUSB(d.Parameters) && d.Interface.DeferredReady {
			frontend += ",deferred-ready=on"
		}
		if v := d.Interface.SRIOV; v != nil {
			frontend += fmt.Sprintf(",sriov-vfs=%d,vf-device-id=%d", v.TotalVFs, v.DeviceID)
			frontend += fmt.Sprintf(",vf-offset=%d", placement.VFFirst-placement.Address.Devfn())
			if v.Dynamic {
				frontend += ",dynamic-vfs=on"
			}
		}
		if d.Interface.DMA {
			frontend += ",dma=on"
		}
		args = append(args, "-device", frontend+",multifunction=on")
	}
	return args, nil
}

// nativeUSBEndpointArguments attaches a peripheral to an existing USB bus.
// Board launchers can supply an onboard bus without constructing a PCI controller.
func nativeUSBEndpointArguments(d NativeDevice, index int, runtime Runtime, bus string) []string {
	id := fmt.Sprintf("native-usb-%d", index)
	escape := func(s string) string { return strings.ReplaceAll(s, ",", ",,") }
	dir := filepath.Dir(runtime.PIDFile)
	socket := escape(filepath.Join(dir, fmt.Sprintf("u%d.sock", index)))
	return []string{
		"-chardev", "socket,id=" + id + ",path=" + socket + ",server=on,wait=off",
		"-device", "usb-redir,id=" + id + ",chardev=" + id + ",bus=" + bus,
		"-device", "vmctl-usb-endpoint,library=" + escape(d.Library) + ",config=" + escape(filepath.Join(dir, nativeConfigName(index))) + ",socket=" + socket,
	}
}

func nativeDeviceID(index int) string {
	if index == 0 {
		return "vm-native-device"
	}
	return "vm-native-device-" + strconv.Itoa(index)
}

func hasDeferredNativeDevices(request StartRequest) bool {
	for _, d := range request.Devices {
		if !d.Interface.UsesUSB(d.Parameters) && d.Interface.DeferredReady {
			return true
		}
	}
	return false
}
func writeDeviceConfigurations(directory *os.File, directoryPath string, devices []NativeDevice) error {
	for i, d := range devices {
		if err := d.Configuration.Validate(); err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device peer authorization is invalid", Cause: err}
		}
		config := devicecore.Configuration{Parameters: d.Parameters, Configuration: d.Configuration, Interface: &d.Interface, NetworkFD: d.NetworkFD}
		if d.NetworkFD != 0 && (!d.Interface.Network || d.NetworkFD < 3) {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device network grant is invalid"}
		}
		if d.Daemon != nil {
			config.Daemon = d.Daemon
			if err := config.Daemon.Validate(d.Configuration.Port); err != nil {
				return err
			}
		}
		if d.Filesystem {
			if !filepath.IsAbs(d.FilesystemDirectory) {
				return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device filesystem grant is missing"}
			}
			config.Filesystem = d.FilesystemDirectory
		} else if d.FilesystemDirectory != "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device filesystem was not declared"}
		}
		data, err := json.Marshal(config) // #nosec G117 -- private launch material goes only to an owner-only runtime file, removed after device realization.
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "device launch configuration cannot be encoded", Cause: err}
		}
		if err := writeDeviceConfiguration(directory, directoryPath, nativeConfigName(i), data); err != nil {
			return err
		}
	}
	return nil
}

func writeDeviceConfiguration(directory *os.File, path, name string, data []byte) (returnErr error) {
	if err := removeRuntimeArtifact(directory, path, name, "device launch configuration"); err != nil {
		return err
	}
	fd, err := unix.Openat(int(directory.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return runtimeValidationError(path, "device launch configuration cannot be created", err)
	}
	file := os.NewFile(uintptr(fd), filepath.Join(path, name))
	defer func() {
		if err := file.Close(); err != nil {
			returnErr = errors.Join(returnErr, runtimeValidationError(path, "device launch configuration cannot be closed", err))
		}
	}()
	if _, err := file.Write(data); err != nil {
		return runtimeValidationError(path, "device launch configuration cannot be written", err)
	}
	if err := file.Sync(); err != nil {
		return runtimeValidationError(path, "device launch configuration cannot be saved", err)
	}
	return nil
}
