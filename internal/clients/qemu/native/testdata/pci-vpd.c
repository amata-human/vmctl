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
MemTxResult address_space_rw(const AddressSpace *as, hwaddr addr, MemTxAttrs attrs,
                             void *buf, hwaddr len, bool is_write) { abort(); }


void qemu_bh_schedule(QEMUBH *bh) { abort(); }
void qemu_bh_cancel(QEMUBH *bh) { abort(); }
int msix_enabled(PCIDevice *dev) { return 0; }

void warn_report(const char *fmt, ...) { abort(); }

static unsigned reads, resets;
static uint32_t last_offset;
static bool ready;

Object *object_dynamic_cast_assert(Object *obj, const char *name,
                                  const char *file, int line, const char *func)
{
    return obj;
}
uint16_t pcie_sriov_num_vfs(PCIDevice *dev) { return 0; }
void pcie_sriov_pf_reset(PCIDevice *dev) { abort(); }
void msix_reset(PCIDevice *dev) { }
void pci_set_irq(PCIDevice *dev, int level) { abort(); }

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
static uint32_t read_vpd(uint64_t handle, uint32_t offset)
{
    assert(vmctl_dma_owner == NULL && offset % 4 == 0);
    reads++;
    last_offset = offset;
    return 0x12340000 | (handle << 8) | offset;
}
static uint32_t ready_model(uint64_t handle) { return ready; }
static void reset_model(uint64_t handle) { resets++; }

int main(void)
{
    VMCTLPCI first = {0}, second = {0}, previous = {0};
    uint8_t config[PCI_CONFIG_SPACE_SIZE] = {0};
    uint8_t other_config[PCI_CONFIG_SPACE_SIZE] = {0};
    uint8_t masks[PCI_CONFIG_SPACE_SIZE] = {0};
    uint8_t compare_masks[PCI_CONFIG_SPACE_SIZE];
    memset(compare_masks, 0xff, sizeof(compare_masks));
    first.parent_obj.cmask = compare_masks;
    first.parent_obj.config = config;
    first.parent_obj.wmask = masks;
    first.handle = 1;
    first.no_intx = true;
    first.pci_vpd_offset = 0x40;
    first.pci_vpd_bytes = 64;
    first.read_pci_vpd = read_vpd;
    first.reset = reset_model;
    first.ready = ready_model;
    first.deferred_ready = true;
    config[0x40] = PCI_CAP_ID_VPD;
    config[0x41] = 0x80;
    pci_set_word(masks + 0x42, 0xfffc);
    vmctl_vpd_reset(&first);
    vmctl_dma_owner = &previous;

    vmctl_write_config(&first.parent_obj, 0x42, 4, 2);
    assert(reads == 0); /* Deferred enumeration also defers VPD. */
    ready = true;
    assert(vmctl_read_config(&first.parent_obj, 0x40, 2) == 0x8003);
    vmctl_write_config(&first.parent_obj, 0x42, 4, 2);
    assert(reads == 1 && last_offset == 4 && vmctl_dma_owner == &previous);
    assert(vmctl_read_config(&first.parent_obj, 0x42, 2) == 0x8004);
    assert(vmctl_read_config(&first.parent_obj, 0x44, 4) == 0x12340104);
    assert(vmctl_read_config(&first.parent_obj, 0x45, 1) == 1);
    assert(vmctl_read_config(&first.parent_obj, 0x46, 2) == 0x1234);
    assert(reads == 1); /* Polling and data reads do not call the model. */

    /* QEMU compares read-only PCI config against the fresh destination.
     * A completed read must migrate even though its result is not zero. */
    uint8_t destination[PCI_CONFIG_SPACE_SIZE];
    memcpy(destination, config, sizeof(destination));
    memset(destination + 0x42, 0, 6);
    for (unsigned i = 0; i < PCI_CONFIG_SPACE_SIZE; i++) {
        assert(((config[i] ^ destination[i]) & compare_masks[i] & ~masks[i]) == 0);
        assert(compare_masks[i] == ((i >= 0x44 && i < 0x48) ? 0 : 0xff));
    }
    /* Identity, capability chaining and reserved address bits still reject
     * mismatches. Restorable data does not become guest-writable. */
    for (unsigned i = 0x40; i < 0x43; i++) {
        assert(((config[i] ^ (destination[i] ^ 1)) & compare_masks[i] & ~masks[i]) != 0);
    }
    vmctl_write_config(&first.parent_obj, 0x44, 0xdeadbeef, 4);
    assert(vmctl_read_config(&first.parent_obj, 0x44, 4) == 0x12340104);
    for (unsigned i = 0x44; i < 0x48; i++) {
        assert(masks[i] == 0);
    }

    /* Low-byte staging waits for the high-byte command. */
    vmctl_write_config(&first.parent_obj, 0x42, 8, 1);
    assert(reads == 1);
    vmctl_write_config(&first.parent_obj, 0x43, 0, 1);
    assert(reads == 2 && last_offset == 8);
    vmctl_write_config(&first.parent_obj, 0x40, 0x000cffff, 4);
    assert(reads == 3 && last_offset == 12);
    assert(vmctl_read_config(&first.parent_obj, 0x40, 4) == 0x800c8003);

    vmctl_write_config(&first.parent_obj, 0x44, 0xdeadbeef, 4);
    vmctl_write_config(&first.parent_obj, 0x42, 0x800c, 2);
    assert(reads == 3 && vmctl_read_config(&first.parent_obj, 0x42, 2) == 12);
    vmctl_write_config(&first.parent_obj, 0x42, 12, 2);
    assert(reads == 4 && vmctl_read_config(&first.parent_obj, 0x44, 4) == 0x1234010c);

    vmctl_write_config(&first.parent_obj, 0x42, 63, 2);
    assert(last_offset == 60 && reads == 5); /* Low address bits reserved. */
    vmctl_write_config(&first.parent_obj, 0x42, 64, 2);
    assert(reads == 5 && vmctl_read_config(&first.parent_obj, 0x44, 4) == UINT32_MAX);
    assert(vmctl_read_config(&first.parent_obj, 0x42, 2) == 0x8040);
    vmctl_write_config(&first.parent_obj, 0x42, 0x7fff, 2);
    assert(reads == 5 && vmctl_read_config(&first.parent_obj, 0x44, 4) == UINT32_MAX);
    first.pci_vpd_bytes = 32768;
    vmctl_write_config(&first.parent_obj, 0x42, 0x7ffc, 2);
    assert(reads == 6 && last_offset == 32764);

    second = first;
    second.parent_obj.config = other_config;
    second.handle = 2;
    vmctl_write_config(&second.parent_obj, 0x42, 0, 2);
    assert(vmctl_read_config(&second.parent_obj, 0x44, 4) == 0x12340200);
    assert(vmctl_read_config(&first.parent_obj, 0x42, 2) == 0xfffc);
    vmctl_reset((DeviceState *)&first);
    assert(resets == 1 && vmctl_dma_owner == &previous);
    assert(vmctl_read_config(&first.parent_obj, 0x42, 2) == 0);
    assert(vmctl_read_config(&first.parent_obj, 0x44, 4) == 0);
    assert(vmctl_read_config(&second.parent_obj, 0x44, 4) == 0x12340200);
    vmctl_write_config(&first.parent_obj, 0x42, 0, 2);
    assert(vmctl_read_config(&first.parent_obj, 0x44, 4) == 0x12340100);
    unsigned before = reads;
    first.handle = 0;
    vmctl_write_config(&first.parent_obj, 0x42, 0, 2);
    assert(reads == before && vmctl_dma_owner == &previous);
    return 0;
}
