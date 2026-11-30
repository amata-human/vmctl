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
void qemu_flush_coalesced_mmio_buffer(void) {}

struct QEMUBH { QEMUBHFunc *callback; VMCTLPCI *owner; bool scheduled; };
static unsigned bh_created, bh_deleted, event_calls;
QEMUBH *qemu_bh_new_full(QEMUBHFunc *cb, void *opaque, const char *name,
                         MemReentrancyGuard *guard)
{
    QEMUBH *bh = calloc(1, sizeof(*bh));
    assert(bh);
    bh->callback = cb;
    bh->owner = opaque;
    bh_created++;
    return bh;
}
void qemu_bh_schedule(QEMUBH *bh) { assert(bh); bh->scheduled = true; }
void qemu_bh_cancel(QEMUBH *bh) { bh->scheduled = false; }
void qemu_bh_delete(QEMUBH *bh)
{
    assert(!bh->owner->handle); /* The model revokes notify before deletion. */
    bh_deleted++;
    free(bh);
}
void error_report(const char *fmt, ...) { abort(); }
void msix_notify(PCIDevice *dev, unsigned vector) { abort(); }
int msix_enabled(PCIDevice *dev) { return 0; }

/* This fixture never performs DMA, including the optional RAM-cache path. */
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

static bool ready_value, fail_vf;
static uint16_t capacity_value, active_vfs;
static unsigned capacity_calls, resets, opens, closes, warnings;
static unsigned pci_resets, vf_resets[4];
static bool fail_backend;
static VMCTLPCI *active;
void warn_report(const char *fmt, ...) { warnings++; }
MemTxResult address_space_rw(const AddressSpace *as, hwaddr addr, MemTxAttrs attrs,
                             void *buf, hwaddr len, bool is_write)
{
    abort();
}
static uint64_t open_model(uint64_t parent, uint16_t index, VMCTLDMATransfer transfer,
                           uintptr_t opaque, char *message, uint32_t size)
{
    assert(parent == 1 && active->enumeration_ready && index < capacity_value);
    opens++;
    if (fail_backend && index == 1) {
        snprintf(message, size, "fixture backend failure");
        return 0;
    }
    return index + 2;
}
static uint64_t open_event_model(uint64_t parent, uint16_t index,
                                 VMCTLDMATransfer transfer, VMCTLNotify notify,
                                 uintptr_t opaque, char *message, uint32_t size)
{
    VMCTLPCI *vf = (VMCTLPCI *)opaque;
    assert(vf->event_bh && !vf->events_failed);
    notify(opaque);
    assert(vf->event_bh->scheduled);
    return open_model(parent, index, transfer, opaque, message, size);
}
static uint32_t handle_event_model(uint64_t handle, char *message, uint32_t size)
{
    assert(vmctl_dma_owner && vmctl_dma_owner->handle == handle);
    event_calls++;
    return 0;
}
static void close_model(uint64_t handle)
{
    assert(handle >= 2 && handle <= 5);
    closes++;
}
Object *object_dynamic_cast_assert(Object *obj, const char *name,
                                  const char *file, int line, const char *func)
{
    return obj;
}
uint32_t pci_default_read_config(PCIDevice *dev, uint32_t address, int length)
{
    uint32_t value = 0;
    for (unsigned i = 0; i < length; i++) {
        value |= (uint32_t)dev->config[address + i] << (8 * i);
    }
    return value;
}
uint16_t pcie_sriov_num_vfs(PCIDevice *dev) { return active_vfs; }
void pci_default_write_config(PCIDevice *dev, uint32_t address,
                              uint32_t value, int length)
{
    for (unsigned i = 0; i < length; i++) {
        dev->config[address + i] = value >> (8 * i);
    }
    const unsigned control = 0x100 + PCI_SRIOV_CTRL;
    if (address <= control && address + length > control) {
        if (pci_get_word(dev->config + control) & PCI_SRIOV_CTRL_VFE) {
            active_vfs = pci_get_word(dev->config + 0x100 + PCI_SRIOV_NUM_VF);
            if (fail_vf && active_vfs) { active_vfs--; }
        } else {
            active_vfs = 0;
        }
    }
}
void pcie_sriov_pf_reset(PCIDevice *dev)
{
    active_vfs = 0;
    pci_set_word(dev->config + 0x100 + PCI_SRIOV_CTRL, 0);
    pci_set_word(dev->config + 0x100 + PCI_SRIOV_NUM_VF, 0);
}
void msix_reset(PCIDevice *dev) { }
void pci_set_irq(PCIDevice *dev, int level) { abort(); }
void pci_device_reset(PCIDevice *dev)
{
    assert(pci_get_word(dev->config + dev->exp.exp_cap + PCI_EXP_DEVCTL) &
           PCI_EXP_DEVCTL_BCR_FLR);
    pci_resets++;
    vmctl_reset(DEVICE(dev));
}
static void reset_model(uint64_t handle)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    assert(active_vfs == 0 && !active->enumeration_ready);
    ready_value = false;
    resets++;
}
static void reset_vf_model(uint64_t handle)
{
    assert(handle >= 2 && handle <= 5);
    VMCTLPCI *vf = VMCTL_PCI(active->parent_obj.exp.sriov_pf.vf[handle - 2]);
    assert(vmctl_dma_owner == vf && !vf->enumeration_ready);
    assert(vf->event_bh && !vf->event_bh->scheduled);
    assert(active_vfs == 2 && active->handle == 1 && active->enumeration_ready);
    vf_resets[handle - 2]++;
    vmctl_notify((uintptr_t)vf);
}
static uint32_t ready_model(uint64_t handle)
{
    assert(handle == 1 && vmctl_dma_owner == NULL);
    return ready_value;
}
static uint16_t capacity_model(uint64_t handle)
{
    assert(handle == 1 && vmctl_dma_owner == NULL);
    capacity_calls++;
    return capacity_value;
}
int main(void)
{
    VMCTLPCI device = {0}, previous = {0}, children[4] = {0};
    PCIDevice *vfs[4];
    uint8_t vf_config[4][PCIE_CONFIG_SPACE_SIZE] = {{0}};
    uint8_t vf_masks[4][PCIE_CONFIG_SPACE_SIZE] = {{0}};
    for (unsigned i = 0; i < 4; i++) {
        vfs[i] = &children[i].parent_obj;
        vfs[i]->config = vf_config[i];
        vfs[i]->wmask = vf_masks[i];
        vfs[i]->exp.exp_cap = 0x80;
        pcie_cap_flr_init(vfs[i]);
        children[i].open_vf = open_model;
        children[i].close = close_model;
        children[i].reset = reset_vf_model;
    }
    device.parent_obj.exp.sriov_pf.vf = vfs;
    uint8_t config[PCIE_CONFIG_SPACE_SIZE] = {0};
    uint8_t masks[PCIE_CONFIG_SPACE_SIZE] = {0};
    device.parent_obj.config = config;
    device.parent_obj.wmask = masks;
    device.parent_obj.exp.exp_cap = 0x80;
    pcie_cap_flr_init(&device.parent_obj);
    const unsigned flr_control = 0x80 + PCI_EXP_DEVCTL;
    device.handle = 1;
    device.sriov_vfs = 4;
    device.no_intx = true;
    device.reset = reset_model;
    active = &device;
    device.deferred_ready = device.dynamic_vfs = true;
    device.ready = ready_model;
    device.vf_capacity = capacity_model;
    vmctl_dma_owner = &previous;
    pci_set_long(config, 0x123411f0);
    assert(vmctl_read_config(&device.parent_obj, 0, 4) == 0xffff0001U);
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_NUM_VF, 2, 2);
    assert(pci_get_word(config + 0x100 + PCI_SRIOV_NUM_VF) == 0);
    assert(capacity_calls == 0 && vmctl_dma_owner == &previous);
    assert(opens == 0 && closes == 0);
    ready_value = true;
    capacity_value = 2;
    assert(vmctl_read_config(&device.parent_obj, 0, 4) == 0x123411f0);
    assert(capacity_calls == 1 && vmctl_dma_owner == &previous);
    capacity_value = 4;
    ready_value = false;
    assert(vmctl_read_config(&device.parent_obj, 0x100 + PCI_SRIOV_TOTAL_VF, 2) == 2);
    assert(capacity_calls == 1); /* Cannot change live enumeration. */
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_NUM_VF, 3, 2);
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 0 && !(config[0x100 + PCI_SRIOV_CTRL] & PCI_SRIOV_CTRL_VFE));
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_NUM_VF, 2, 2);
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 2 && opens == 2 && closes == 0);
    assert(children[0].handle == 2 && children[1].handle == 3);
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_NUM_VF, 1, 2);
    assert(pci_get_word(config + 0x100 + PCI_SRIOV_NUM_VF) == 2);
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, 0, 2);
    assert(active_vfs == 0);
    assert(closes == 2 && !children[0].handle && !children[1].handle);
    fail_backend = true;
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 0 && warnings == 1 && closes == 3);
    assert(!children[0].handle && !children[1].handle);
    fail_backend = false;
    fail_vf = true;
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 0 && !(config[0x100 + PCI_SRIOV_CTRL] & PCI_SRIOV_CTRL_VFE));
    fail_vf = false;
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 2);
    /* PF FLR closes its owned VF models and withdraws readiness, just as
     * the existing device-reset lifecycle does. The real QEMU FLR helper
     * must reach that lifecycle through a guest config-space write. */
    vmctl_write_config(&device.parent_obj, flr_control, PCI_EXP_DEVCTL_BCR_FLR, 2);
    assert(pci_resets == 1 && !(pci_get_word(config + flr_control) & PCI_EXP_DEVCTL_BCR_FLR));
    assert(resets == 1 && active_vfs == 0 && vmctl_dma_owner == &previous);
    assert(closes == 7 && !children[0].handle && !children[1].handle);
    assert(vmctl_read_config(&device.parent_obj, 0, 4) == 0xffff0001U);
    ready_value = true;
    capacity_value = 255;
    assert(vmctl_read_config(&device.parent_obj, 0x100 + PCI_SRIOV_TOTAL_VF, 2) == 4);
    assert(capacity_calls == 2 && vmctl_dma_owner == &previous);
    for (unsigned i = 0; i < 4; i++) {
        children[i].events = children[i].no_intx = true;
        children[i].open_vf_events = open_event_model;
        children[i].handle_events = handle_event_model;
    }
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_NUM_VF, 2, 2);
    for (unsigned cycle = 0; cycle < 2; cycle++) {
        vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
        assert(active_vfs == 2);
        /* Reset each VF in turn while its sibling has pending work. Its
         * model and notifier survive, and neither the PF nor sibling reset. */
        VMCTLPCI *target = &children[cycle];
        VMCTLPCI *sibling = &children[1 - cycle];
        unsigned saved_closes = closes, saved_opens = opens;
        unsigned sibling_resets = vf_resets[1 - cycle];
        QEMUBH *target_bh = target->event_bh, *sibling_bh = sibling->event_bh;
        vmctl_write_config(&target->parent_obj, flr_control, PCI_EXP_DEVCTL_BCR_FLR, 2);
        assert(pci_resets == cycle + 2 && vf_resets[cycle] == 1);
        assert(resets == 1 && vf_resets[1 - cycle] == sibling_resets);
        assert(active_vfs == 2 && children[0].handle == 2 && children[1].handle == 3);
        assert(closes == saved_closes && opens == saved_opens);
        assert(target->event_bh == target_bh && target_bh->scheduled);
        assert(sibling->event_bh == sibling_bh && sibling_bh->scheduled);
        assert(!target->enumeration_ready && vmctl_dma_owner == &previous);
        assert(!(pci_get_word(vf_config[cycle] + flr_control) & PCI_EXP_DEVCTL_BCR_FLR));
        for (unsigned i = 0; i < 2; i++) {
            QEMUBH *bh = children[i].event_bh;
            assert(bh && bh->scheduled);
            bh->callback(bh->owner);
        }
        children[0].events_failed = true;
        vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, 0, 2);
        assert(active_vfs == 0 && !children[0].event_bh && !children[1].event_bh);
    }
    assert(bh_created == 4 && bh_deleted == 4 && event_calls == 4);
    fail_backend = true;
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 0 && warnings == 2);
    assert(bh_created == 6 && bh_deleted == 6);
    assert(!children[0].handle && !children[1].handle);
    assert(!children[0].event_bh && !children[1].event_bh);
    /* A PF FLR with event-enabled children must close their models before
     * deleting callback contexts; no retained VF may keep scheduling work. */
    fail_backend = false;
    vmctl_write_config(&device.parent_obj, 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE, 2);
    assert(active_vfs == 2 && bh_created == 8);
    vmctl_write_config(&device.parent_obj, flr_control + 1, 0x80, 1);
    assert(pci_resets == 4 && resets == 2 && active_vfs == 0);
    assert(vf_resets[0] == 1 && vf_resets[1] == 1);
    assert(bh_deleted == 8 && !children[0].handle && !children[1].handle);
    assert(!children[0].event_bh && !children[1].event_bh);
    assert(vmctl_dma_owner == &previous);
    return 0;
}
