/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
/* check.py links QEMU's actual PCIe FLR helpers. Mock only the surrounding
 * machine services and the PCI reset boundary; never launch a hypervisor. */
#include "qemu/osdep.h"
#include "qemu/module.h"
#undef type_init
#define type_init(function)
#include "../vmctl-pci.c"

struct QEMUBH { bool scheduled; };
static VMCTLPCI *active;
static unsigned pci_resets, model_resets[2], event_calls, irq_resets, flushes;
static uint64_t model_pending[2];
static bool posted_write, terminal_failure;

Object *object_dynamic_cast_assert(Object *obj, const char *name,
                                  const char *file, int line, const char *func)
{
    return obj;
}
void memory_region_del_subregion(MemoryRegion *parent, MemoryRegion *child) { abort(); }
void object_unparent(Object *object) { abort(); }
QEMUBH *qemu_bh_new_full(QEMUBHFunc *cb, void *opaque, const char *name,
                         MemReentrancyGuard *guard) { abort(); }
void qemu_bh_delete(QEMUBH *bh) { abort(); }
void error_report(const char *fmt, ...) { abort(); }
void warn_report(const char *fmt, ...) { abort(); }
void msix_notify(PCIDevice *dev, unsigned vector) { abort(); }
void pci_set_irq(PCIDevice *dev, int level) { abort(); }
MemTxResult address_space_rw(const AddressSpace *as, hwaddr addr, MemTxAttrs attrs,
                             void *buf, hwaddr len, bool is_write) { abort(); }
uint16_t pcie_sriov_num_vfs(PCIDevice *dev) { return 0; }
void pcie_sriov_pf_reset(PCIDevice *dev) { abort(); }

/* No transfer occurs in this fixture, including through lockless RAM DMA. */
QEMU_DEFINE_CO_TLS(struct rcu_reader_data, rcu_reader)
unsigned long rcu_gp_ctr;
QemuEvent rcu_gp_event;
void qemu_event_set(QemuEvent *event) { abort(); }
int64_t address_space_cache_init(MemoryRegionCache *cache, const AddressSpace *as,
                                 hwaddr addr, hwaddr len, bool is_write)
{ abort(); }
void address_space_cache_invalidate(const MemoryRegionCache *cache, hwaddr addr,
                                     hwaddr len) { abort(); }
void address_space_cache_destroy(MemoryRegionCache *cache) { abort(); }

void qemu_flush_coalesced_mmio_buffer(void)
{
    posted_write = false;
    flushes++;
}
void qemu_bh_schedule(QEMUBH *bh) { bh->scheduled = true; }
void qemu_bh_cancel(QEMUBH *bh) { bh->scheduled = false; }
int msix_enabled(PCIDevice *dev)
{
    return pci_get_word(dev->config + dev->msix_cap + PCI_MSIX_FLAGS) &
        PCI_MSIX_FLAGS_ENABLE;
}
void msix_reset(PCIDevice *dev)
{
    assert(dev == &active->parent_obj);
    irq_resets++;
    pci_set_word(dev->config + dev->msix_cap + PCI_MSIX_FLAGS, 0);
}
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
void pci_device_reset(PCIDevice *dev)
{
    assert(dev == &active->parent_obj);
    assert(pci_get_word(dev->config + dev->exp.exp_cap + PCI_EXP_DEVCTL) &
           PCI_EXP_DEVCTL_BCR_FLR);
    pci_resets++;
    /* QEMU also resets PCI command, BAR and MSI state here. That behavior
     * belongs to QEMU; this fixture verifies our device callback dispatch. */
    vmctl_reset(DEVICE(dev));
}
static void reset_model(uint64_t handle)
{
    assert(handle == active->handle && vmctl_dma_owner == active);
    assert(!posted_write && !active->enumeration_ready);
    assert(!active->irq_bh->scheduled && !active->event_bh->scheduled);
    model_resets[handle - 1]++;
    model_pending[handle - 1] = 0;
    /* The native SDK reconciles fresh model state after reset. This new
     * notification must survive cancellation of old callbacks. */
    if (!terminal_failure) {
        vmctl_notify((uintptr_t)active);
    }
}
static uint32_t handle_events(uint64_t handle, char *message, uint32_t size)
{
    assert(handle == active->handle && vmctl_dma_owner == active);
    assert(model_pending[handle - 1] == 0 && !active->events_failed);
    event_calls++;
    return 0;
}

int main(void)
{
    VMCTLPCI devices[2] = {0}, previous = {0};
    uint8_t config[2][PCI_CONFIG_SPACE_SIZE] = {{0}};
    uint8_t masks[2][PCI_CONFIG_SPACE_SIZE] = {{0}};
    uint8_t compare_masks[2][PCI_CONFIG_SPACE_SIZE];
    memset(compare_masks, 0xff, sizeof(compare_masks));
    QEMUBH irq_bh[2] = {{0}}, event_bh[2] = {{0}};
    for (unsigned i = 0; i < 2; i++) {
        VMCTLPCI *s = &devices[i];
        s->parent_obj.config = config[i];
        s->parent_obj.wmask = masks[i];
        s->parent_obj.cmask = compare_masks[i];
        s->parent_obj.exp.exp_cap = 0x80;
        s->parent_obj.msix_cap = 0x40;
        s->handle = i + 1;
        s->no_intx = s->events = s->msix_initialized = s->coalesced_eq = true;
        s->msix_vectors = 2;
        s->irq_bh = &irq_bh[i];
        s->event_bh = &event_bh[i];
        s->reset = reset_model;
        s->handle_events = handle_events;
        s->pci_vpd_offset = 0x60;
        pci_set_long(config[i], 0x102115b3 + i);
        pcie_cap_flr_init(&s->parent_obj);
        assert(pci_get_long(config[i] + 0x80 + PCI_EXP_DEVCAP) & PCI_EXP_DEVCAP_FLR);
    }
    vmctl_dma_owner = &previous;
    const unsigned control = 0x80 + PCI_EXP_DEVCTL;

    /* An ordinary write, a zero trigger, and a low-byte bit at the same
     * position must not reset either function. Capability bits are read-only. */
    active = &devices[0];
    vmctl_write_config(&active->parent_obj, control, 0, 2);
    vmctl_write_config(&active->parent_obj, control, 0x80, 1);
    vmctl_write_config(&active->parent_obj, 0x80 + PCI_EXP_DEVCAP, 0, 4);
    assert(pci_resets == 0);
    assert(pci_get_long(config[0] + 0x80 + PCI_EXP_DEVCAP) & PCI_EXP_DEVCAP_FLR);

    const struct { unsigned offset, length; uint32_t value; } writes[] = {
        {control + 1, 1, 0x80},
        {control, 2, PCI_EXP_DEVCTL_BCR_FLR},
        {control, 4, PCI_EXP_DEVCTL_BCR_FLR},
        {control - 2, 4, UINT32_C(0x80000000)},
    };
    for (unsigned i = 0; i < ARRAY_SIZE(writes); i++) {
        unsigned target = i % 2;
        unsigned other = 1 - target;
        active = &devices[target];
        unsigned other_resets = model_resets[other];
        model_pending[target] = model_pending[other] = 0xff;
        active->enumeration_ready = true;
        active->event_bh->scheduled = active->irq_bh->scheduled = true;
        devices[other].event_bh->scheduled = devices[other].irq_bh->scheduled = true;
        pci_set_word(config[target] + 0x40 + PCI_MSIX_FLAGS, PCI_MSIX_FLAGS_ENABLE);
        pci_set_word(config[target] + 0x60 + PCI_VPD_ADDR, 0x8010);
        pci_set_long(config[target] + 0x60 + PCI_VPD_DATA, 0x12345678);
        posted_write = true;
        unsigned before_flushes = flushes;
        vmctl_write_config(&active->parent_obj, writes[i].offset,
                            writes[i].value, writes[i].length);
        assert(pci_resets == i + 1 && irq_resets == i + 1 && flushes == before_flushes + 1);
        assert(model_resets[target] == (i / 2) + 1);
        assert(model_resets[other] == other_resets && model_pending[other] == 0xff);
        assert(devices[other].event_bh->scheduled && devices[other].irq_bh->scheduled);
        assert(vmctl_dma_owner == &previous && !active->events_failed);
        assert(!active->enumeration_ready && !active->irq_bh->scheduled);
        assert(!msix_enabled(&active->parent_obj));
        assert(!(pci_get_word(config[target] + control) & PCI_EXP_DEVCTL_BCR_FLR));
        assert(pci_get_long(config[target]) == 0x102115b3 + target);
        assert(pci_get_word(config[target] + 0x60 + PCI_VPD_ADDR) == 0);
        assert(pci_get_long(config[target] + 0x60 + PCI_VPD_DATA) == 0);
        assert(active->event_bh->scheduled);
        active->event_bh->scheduled = false;
        vmctl_dispatch_events(active);
        assert(event_calls == i + 1 && vmctl_dma_owner == &previous);
        /* No second reset on reads or an unrelated subsequent write. */
        assert(vmctl_read_config(&active->parent_obj, control, 2) == 0);
        vmctl_write_config(&active->parent_obj, control, 0, 2);
        assert(pci_resets == i + 1);
    }
    /* A terminal event-handler error revokes the SDK notifier permanently.
     * FLR must preserve that contract rather than pretend to repair it. */
    active = &devices[0];
    active->events_failed = terminal_failure = true;
    active->event_bh->scheduled = active->irq_bh->scheduled = true;
    vmctl_write_config(&active->parent_obj, control, PCI_EXP_DEVCTL_BCR_FLR, 2);
    assert(pci_resets == 5 && model_resets[0] == 3);
    assert(active->events_failed && !active->event_bh->scheduled);
    vmctl_dispatch_events(active);
    assert(event_calls == 4);
    return 0;
}
