/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include "qemu/osdep.h"
#include "qemu/module.h"
#undef type_init
#define type_init(function)
#include "../vmctl-pci.c"

/* Metadata-only dependencies: no PCI or MSI-X deserializer is called here. */
const VMStateInfo vmstate_info_uint16 = {0};
const VMStateInfo vmstate_info_uint32 = {0};
const VMStateInfo vmstate_info_bool = {0};
const VMStateInfo vmstate_info_buffer = {0};
const VMStateDescription vmstate_pci_device = {0};
const VMStateDescription vmstate_msix = {0};
Object *object_dynamic_cast_assert(Object *obj, const char *name,
                                  const char *file, int line, const char *func)
{
    return obj;
}

/* Exercise the actual VMState callbacks in load order, before PCI validates
 * readonly config bytes. No guest, model library, or hypervisor is launched. */
int main(void)
{
    VMCTLPCI s = {0};
    uint8_t config[PCIE_CONFIG_SPACE_SIZE] = {0};
    s.parent_obj.config = config;
    s.sriov_vfs = 63;
    const VMStateField *capacity = NULL, *validate = NULL;
    for (const VMStateField *f = vmctl_vmstate.fields; f->name; f++) {
        if (!strcmp(f->name, "parent_obj")) { break; }
        if (!strcmp(f->name, "checkpoint_vf_capacity")) { capacity = f; }
        if (!strcmp(f->name, "saved native SR-IOV capacity")) { validate = f; }
    }
    assert(capacity && validate && validate->field_exists);
    assert(vmctl_vmstate.version_id == 2 && capacity->version_id == 2);
    assert(capacity->size == sizeof(uint16_t));
    for (uint16_t saved = 0; saved <= 63; saved++) {
        pci_set_word(config + 0x100 + PCI_SRIOV_TOTAL_VF, 63);
        pci_set_word(config + 0x100 + PCI_SRIOV_INITIAL_VF, 63);
        memcpy((char *)&s + capacity->offset, &saved, sizeof(saved));
        assert(validate->field_exists(&s, 2));
        assert(pci_get_word(config + 0x100 + PCI_SRIOV_TOTAL_VF) == saved);
        assert(pci_get_word(config + 0x100 + PCI_SRIOV_INITIAL_VF) == saved);
    }
    uint16_t invalid = 64;
    memcpy((char *)&s + capacity->offset, &invalid, sizeof(invalid));
    assert(!validate->field_exists(&s, 2));
    assert(pci_get_word(config + 0x100 + PCI_SRIOV_TOTAL_VF) == 63);
    /* Version 1 has no capacity prefix and must leave PCI defaults alone. */
    assert(validate->field_exists(&s, 1));
    assert(pci_get_word(config + 0x100 + PCI_SRIOV_TOTAL_VF) == 63);
    s.sriov_vfs = 0;
    assert(!validate->field_exists(&s, 2));
    return 0;
}
