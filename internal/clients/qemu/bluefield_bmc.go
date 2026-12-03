// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package qemu

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// The vendor device tree maps the management interface to the third on-chip MAC.
func blueFieldBMCCommand(r StartRequest, rt Runtime) (string, []string, error) {
	var problem string
	switch {
	case r.Firmware == "":
		problem = "boot flash is required"
	case r.DiskPath == "":
		problem = "writable SPI flash is required"
	case len(r.NICs) > 1:
		problem = "at most one management NIC is supported"
	case len(r.NICs) != 0 && r.AllowEgress:
		problem = "management NIC and host egress are mutually exclusive"
	case len(r.Volumes) > 0:
		problem = "additional volumes are unsupported"
	case r.BootOnceVolumeID != "" || r.BootOnceNetwork:
		problem = "one-shot boot overrides are unsupported"
	case r.TPMStateDir != "":
		problem = "TPM attachment is unsupported"
	}
	if problem != "" {
		return "", nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "invalid BlueField BMC launch configuration",
			Fields: []diagnostic.Field{{Label: "machine", Value: r.Name}, {Label: "problem", Value: problem}}}
	}
	escape := func(s string) string { return strings.ReplaceAll(s, ",", ",,") }
	a := []string{"-name", r.Name, "-machine", r.MachineType, "-display", "none", "-daemonize", "-pidfile", rt.PIDFile, "-qmp", "unix:" + rt.QMPPath + ",server=on,wait=off", "-D", rt.LogPath,
		"-drive", "if=mtd,format=raw,snapshot=on,file=" + escape(r.Firmware),
		"-drive", "if=none,id=bmc-rw,format=qcow2,file=" + escape(r.DiskPath), "-device", "mx66l1g45g,bus=ssi.2,drive=bmc-rw"}
	for i, d := range r.Devices {
		if target := d.Interface.I2C; target != nil {
			config := filepath.Join(filepath.Dir(rt.PIDFile), nativeConfigName(i))
			a = append(a, "-device", fmt.Sprintf("vmctl-i2c-target,bus=aspeed.i2c.bus.%d,address=%d,library=%s,config=%s", target.Bus, target.Address, escape(d.Library), escape(config)))
			continue
		}
		if !d.Interface.UsesUSB(d.Parameters) || d.PCIAddress != "" {
			return "", nil, fmt.Errorf("board %s binding %s port %s requires unsupported PCI attachment", r.BoardType, d.ID, d.Configuration.Port)
		}
		a = append(a, nativeUSBEndpointArguments(d, i, rt, "usb-bus.0")...)
	}
	if rt.ConsolePath != "" {
		a = append(a, "-chardev", "socket,id=console,path="+escape(rt.ConsolePath)+",server=on,wait=off,logfile="+escape(rt.SerialPath)+",logappend=on", "-serial", "chardev:console")
	}
	// Unused onboard MACs have no network peer.
	if len(r.NICs) > 0 || r.AllowEgress {
		for i := 0; i < 2; i++ {
			a = append(a, "-nic", fmt.Sprintf("hubport,hubid=%d", i+1))
		}
		if r.AllowEgress {
			a = append(a, "-netdev", "stream,id=egress,server=off,addr.type=unix,addr.path="+escape(filepath.Join(filepath.Dir(rt.QMPPath), "egress.sock"))+",reconnect-ms=1000", "-net", "nic,netdev=egress")
		} else {
			n := r.NICs[0]
			backend := "tap,ifname=" + escape(n.Tap) + ",script=no,downscript=no"
			if n.File != nil {
				backend = "tap,fd=3"
			}
			// QMP set_link addresses the onboard NIC via its named network peer.
			backend += ",id=" + n.linkID()
			if n.MAC != "" {
				backend += ",mac=" + n.MAC
			}
			a = append(a, "-nic", backend)
		}
	} else {
		a = append(a, "-nic", "none")
	}
	if r.ObserveLifecycle {
		a = append(a, "-qmp", "unix:"+LifecycleSocket(rt.QMPPath)+",server=on,wait=off")
	}
	if hasDisconnectedNIC(r) || r.LeavePaused || r.ObserveLifecycle || r.BeforeGuestStart != nil || r.RestoreExecution != "" {
		a = append(a, "-S")
	}
	if r.RestoreExecution != "" {
		a = append(a, "-incoming", "file:"+r.RestoreExecution)
	}
	return "qemu-system-aarch64", a, nil
}
