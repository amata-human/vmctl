/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include "qemu/osdep.h"
#include "qemu/module.h"
#undef type_init
#define type_init(function)
#include "../vmctl-pci.c"

/* This fixture never requests a PCI function reset. */
void pci_device_reset(PCIDevice *dev) { abort(); }

/* Callback-only fixtures never install read-memory apertures. */
void memory_region_del_subregion(MemoryRegion *parent, MemoryRegion *child) { abort(); }
void object_unparent(Object *object) { abort(); }
void qemu_flush_coalesced_mmio_buffer(void) {}

QEMUBH *qemu_bh_new_full(QEMUBHFunc *cb, void *opaque, const char *name,
                         MemReentrancyGuard *guard) { abort(); }
void qemu_bh_delete(QEMUBH *bh) { abort(); }
void error_report(const char *fmt, ...) { abort(); }
void msix_notify(PCIDevice *dev, unsigned vector) { abort(); }
void pci_set_irq(PCIDevice *dev, int level) { abort(); }
MemTxResult address_space_rw(const AddressSpace *as, hwaddr addr, MemTxAttrs attrs,
                             void *buf, hwaddr len, bool is_write) { abort(); }


void qemu_bh_schedule(QEMUBH *bh) { abort(); }
void qemu_bh_cancel(QEMUBH *bh) { abort(); }
int msix_enabled(PCIDevice *dev) { return 0; }

void warn_report(const char *fmt, ...) { abort(); }
void msix_reset(PCIDevice *dev) { abort(); }

static VMCTLPCI *active;
static unsigned reads, writes;
static uint32_t last_offset, last_size;
static uint64_t last_value;

Object *object_dynamic_cast_assert(Object *obj, const char *name,
                                  const char *file, int line, const char *func)
{
    return obj;
}

uint16_t pcie_sriov_num_vfs(PCIDevice *dev) { return 0; }

uint32_t pci_default_read_config(PCIDevice *dev, uint32_t address, int length)
{
    uint32_t value = 0;
    for (unsigned i = 0; i < length; i++) {
        value |= (uint32_t)dev->config[address + i] << (8 * i);
    }
    return value;
}

void pci_default_write_config(PCIDevice *dev, uint32_t address,
                              uint32_t value, int length)
{
    for (unsigned i = 0; i < length; i++) {
        uint8_t mask = dev->wmask[address + i];
        dev->config[address + i] = (dev->config[address + i] & ~mask) |
                                   ((value >> (8 * i)) & mask);
    }
}

static uint64_t read_vendor(uint64_t handle, uint64_t offset, uint32_t size)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    reads++;
    last_offset = offset;
    last_size = size;
    return UINT64_MAX;
}

static void write_vendor(uint64_t handle, uint64_t offset, uint64_t value,
                         uint32_t size)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    writes++;
    last_offset = offset;
    last_value = value;
    last_size = size;
}

int main(void)
{
    VMCTLPCI device = {0}, previous = {0};
    uint8_t config[PCI_CONFIG_SPACE_SIZE] = {0};
    uint8_t masks[PCI_CONFIG_SPACE_SIZE] = {0};
    device.parent_obj.config = config;
    device.parent_obj.wmask = masks;
    device.handle = 1;
    device.pci_vendor_offset = 0x40;
    device.pci_vendor_bytes = 24;
    device.read_pci_vendor = read_vendor;
    device.write_pci_vendor = write_vendor;
    config[0x40] = PCI_CAP_ID_VNDR;
    config[0x41] = 0x80;
    config[0x42] = 24;
    active = &device;
    vmctl_dma_owner = &previous;
    assert(vmctl_read_config(&device.parent_obj, 0x40, 4) == 0xff188009);
    assert(vmctl_dma_owner == &previous && last_offset == 0 && last_size == 4);
    assert(vmctl_read_config(&device.parent_obj, 0x42, 2) == 0xff18);
    assert(vmctl_read_config(&device.parent_obj, 0x44, 4) == UINT32_MAX);
    assert(vmctl_read_config(&device.parent_obj, 0x58, 4) == 0 && reads == 3);
    vmctl_write_config(&device.parent_obj, 0x40, 0xabcdef01, 4);
    assert(writes == 1 && last_offset == 3 && last_value == 0xab && last_size == 1);
    assert(vmctl_dma_owner == &previous);
    assert(pci_default_read_config(&device.parent_obj, 0x40, 4) == 0x00188009);
    vmctl_write_config(&device.parent_obj, 0x42, 0x1234, 2);
    assert(writes == 2 && last_offset == 3 && last_value == 0x12 && last_size == 1);
    vmctl_write_config(&device.parent_obj, 0x44, 0x98765432, 4);
    assert(writes == 3 && last_offset == 4 && last_value == 0x98765432 && last_size == 4);
    vmctl_write_config(&device.parent_obj, 0x40, 0xffff, 2);
    vmctl_write_config(&device.parent_obj, 0x58, 0xffff, 2);
    assert(writes == 3);
    device.handle = 0;
    vmctl_write_config(&device.parent_obj, 0x44, 1, 4);
    assert(vmctl_read_config(&device.parent_obj, 0x44, 4) == 0);
    assert(writes == 3 && reads == 3 && vmctl_dma_owner == &previous);
    return 0;
}
