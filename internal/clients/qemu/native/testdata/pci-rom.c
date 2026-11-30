/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include "qemu/osdep.h"
#include "qemu/module.h"
#undef type_init
#define type_init(function)
#include "../vmctl-pci.c"

/* Callback-only fixtures never install read-memory apertures. */
void memory_region_del_subregion(MemoryRegion *parent, MemoryRegion *child) { abort(); }
void object_unparent(Object *object) { abort(); }

static unsigned reads;
static uint64_t read_rom(uint64_t handle, uint64_t offset, uint32_t size)
{
    assert(handle == 7 && offset == 1 && size == 4);
    reads++;
    return 0x123456aa;
}

int main(void)
{
    VMCTLPCI s = { .handle = 7, .read_pci_rom = read_rom };
    assert(vmctl_rom_ops.read(&s, 1, 4) == 0x123456aa && reads == 1);
    vmctl_rom_ops.write(&s, 1, 0, 4);
    assert(vmctl_rom_ops.read(&s, 1, 4) == 0x123456aa && reads == 2);
    s.handle = 0;
    assert(vmctl_rom_ops.read(&s, 1, 4) == UINT64_MAX && reads == 2);
    return 0;
}
