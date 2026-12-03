// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stack

import (
	"reflect"

	"github.com/NVIDIA/vmctl/internal/machinespec"
)

type stackDiffEffect string

const (
	stackDiffNone      stackDiffEffect = "none"
	stackDiffReconcile stackDiffEffect = "reconcile"
	stackDiffRestart   stackDiffEffect = "restart"
	stackDiffRecreate  stackDiffEffect = "recreate"
)

var machineSpecStackFields = map[machinespec.Field]string{
	machinespec.FieldImage:              "Image",
	machinespec.FieldArch:               "Arch",
	machinespec.FieldBoardType:          "Board",
	machinespec.FieldMachineType:        "MachineType",
	machinespec.FieldCPUModel:           "CPUModel",
	machinespec.FieldSMBIOSManufacturer: "SMBIOS",
	machinespec.FieldSMBIOSProduct:      "SMBIOS",
	machinespec.FieldSMBIOSSerial:       "SMBIOS",
	machinespec.FieldCPUs:               "CPUs",
	machinespec.FieldHugetlbBacked:      "HugetlbBacked",
	machinespec.FieldMemoryMerge:        "MemoryMerge",
	machinespec.FieldTPM:                "TPM",
	machinespec.FieldMemory:             "MemoryMiB",
	machinespec.FieldNICModel:           "NICModel",
	machinespec.FieldDiskController:     "Disk",
	machinespec.FieldFirmware:           "Firmware",
	machinespec.FieldNetbootProtocols:   "Netboot",
	machinespec.FieldBootOrder:          "BootOrder",
	machinespec.FieldNICs:               "NICs",
	machinespec.FieldAllowEgress:        "AllowEgress",
	machinespec.FieldPublications:       "Publish",
	machinespec.FieldEnvironment:        "Env",
	machinespec.FieldProbes:             "Probes",
}

// stackDiffEffectForMachineField resolves the guest effect from the stack
// schema field that owns a canonical machine-spec value. Derived platform and
// identity fields have no stack field and conservatively require recreation.
func stackDiffEffectForMachineField(field machinespec.Field) stackDiffEffect {
	stackField, ok := machineSpecStackFields[field]
	if !ok {
		return stackDiffRecreate
	}
	definition, ok := reflect.TypeFor[VMConfig]().FieldByName(stackField)
	if !ok {
		return stackDiffRecreate
	}
	effect := stackDiffEffect(definition.Tag.Get("stackdiff"))
	switch effect {
	case stackDiffNone, stackDiffReconcile, stackDiffRestart, stackDiffRecreate:
		return effect
	default:
		return stackDiffRecreate
	}
}
