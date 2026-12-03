//go:build ignore

/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 *
 * Native PCI frontend for vmctl's in-process Go device ABI, QEMU 11.1.
 * Load Go only at realize: QEMU has already completed -daemonize's fork.
 */
#include "qemu/osdep.h"
#include "qemu/host-utils.h"
#include "hw/pci/pci.h"
#include "hw/i2c/i2c.h"
#include "hw/pci/pci_device.h"
#include "hw/pci/pcie.h"
#include "hw/pci/msix.h"
#include "hw/core/qdev-properties.h"
#include "system/system.h"
#include "system/runstate.h"
#include "system/memory_cached.h"
#include "qapi/error.h"
#include "qemu/module.h"
#include "qemu/timer.h"
#include "qemu/main-loop.h"
#include "qemu/error-report.h"
#include "qemu/rcu.h"
#include "migration/vmstate.h"
#include <gmodule.h>

#define TYPE_VMCTL_PCI "vmctl-pci"
#define TYPE_VMCTL_VF "vmctl-vf"
OBJECT_DECLARE_SIMPLE_TYPE(VMCTLPCI, VMCTL_PCI)

typedef uint32_t (*VMCTLDMATransfer)(uintptr_t, uint64_t, void *, uint32_t, uint32_t);
typedef void (*VMCTLNotify)(uintptr_t);

/* A Go worker must never enter QEMU's memory subsystem. Track the dispatched
 * instance per OS thread, preserving the owner across nested callbacks. */
static __thread VMCTLPCI *vmctl_dma_owner;

typedef struct VMCTLBar {
    MemoryRegion region;
    VMCTLPCI *device;
    uint32_t index;
} VMCTLBar;

typedef struct VMCTLReadMemory {
    MemoryRegion region;
    VMCTLBar *bar;
    uint64_t offset;
    struct VMCTLReadMemory *next;
} VMCTLReadMemory;

struct VMCTLPCI {
    PCIDevice parent_obj;
    bool checkpoint_enabled;
    bool checkpoint_restore;
    uint64_t (*open_frozen)(char *, VMCTLDMATransfer, VMCTLNotify, uintptr_t, char *, uint32_t);
    uint64_t (*open_vf_frozen)(uint64_t, uint16_t, VMCTLDMATransfer, VMCTLNotify, uintptr_t, char *, uint32_t);
    bool checkpoint_frozen;
    uint16_t checkpoint_vf_capacity;
    uint32_t checkpoint_length;
    uint8_t *checkpoint_data;
    uint32_t (*checkpoint)(uint64_t, uint32_t, char *, uint32_t *, char *, uint32_t);
    VMCTLBar bars[6];
    VMCTLReadMemory *read_memory;
    uint32_t (*bar_memory)(uint64_t, uint32_t, uint32_t *, uint64_t *, uint64_t *);
    void (*bind_bar_memory)(uint64_t, uint32_t, void *);
    QEMUTimer *timer;
    QEMUBH *event_bh;
    QEMUBH *irq_bh;
    bool events;
    bool events_failed;
    bool lockless;
    bool coalesced_eq;
    bool coalesced_uar;
    /* Readers pin handle/BH lifetime; Go serializes actual model access. */
    GRWLock callback_lifetime;
    char *library;
    char *config;
    uint16_t vendor_id;
    uint16_t device_id;
    uint16_t class_id;
    uint8_t revision;
    uint64_t bar_sizes[6];
    uint8_t bar64_mask;
    bool dma;
    bool no_intx;
    uint32_t msix_vectors;
    bool msix_initialized;

    uint32_t pci_vendor_bytes;
    int pci_vendor_offset;
    uint32_t pci_vpd_bytes;
    int pci_vpd_offset;
    uint32_t pci_rom_bytes;
    MemoryRegion option_rom;
    int32_t bootindex;

    uint16_t sriov_vfs;
    uint16_t vf_offset;
    uint16_t vf_device_id;
    bool deferred_ready;
    bool dynamic_vfs;
    bool enumeration_ready;
    uint64_t handle;
    uint32_t (*abi)(void);
    uint32_t (*serialized_callbacks)(void);
    uint64_t (*open)(char *, char *, uint32_t);
    uint64_t (*open_dma)(char *, VMCTLDMATransfer, uintptr_t, char *, uint32_t);
    uint64_t (*open_events)(char *, VMCTLDMATransfer, VMCTLNotify, uintptr_t, char *, uint32_t);
    uint64_t (*open_vf_events)(uint64_t, uint16_t, VMCTLDMATransfer, VMCTLNotify, uintptr_t, char *, uint32_t);
    uint32_t (*handle_events)(uint64_t, char *, uint32_t);
    uint64_t (*read)(uint64_t, uint32_t, uint64_t, uint32_t);
    void (*write)(uint64_t, uint32_t, uint64_t, uint64_t, uint32_t);
    uint64_t (*read_msix)(uint64_t, uint32_t, uint64_t, uint32_t, uint64_t *, uint32_t);
    void (*write_msix)(uint64_t, uint32_t, uint64_t, uint64_t, uint32_t, uint64_t *, uint32_t);
    void (*reset)(uint64_t);
    uint32_t (*irq)(uint64_t);
    uint64_t (*msix_pending)(uint64_t);
    uint64_t (*msix_pending_word)(uint64_t, uint32_t);

    uint64_t (*read_pci_vendor)(uint64_t, uint64_t, uint32_t);
    void (*write_pci_vendor)(uint64_t, uint64_t, uint64_t, uint32_t);
    uint32_t (*read_pci_vpd)(uint64_t, uint32_t);
    uint64_t (*read_pci_rom)(uint64_t, uint64_t, uint32_t);
    uint64_t (*open_vf)(uint64_t, uint16_t, VMCTLDMATransfer, uintptr_t, char *, uint32_t);
    uint32_t (*ready)(uint64_t);
    uint16_t (*vf_capacity)(uint64_t);
    void (*close)(uint64_t);
};

/* Readiness and capacity are sampled before enumeration, not on every read
 * of an active device. Reset is the only way to reopen that decision. */
static bool vmctl_enumeration_ready(VMCTLPCI *s)
{
    if (s->enumeration_ready) {
        return true;
    }
    VMCTLPCI *previous = vmctl_dma_owner;
    vmctl_dma_owner = NULL;
    if (s->deferred_ready && !s->ready(s->handle)) {
        vmctl_dma_owner = previous;
        return false;
    }
    if (s->dynamic_vfs) {
        uint16_t count = MIN(s->sriov_vfs, s->vf_capacity(s->handle));
        pci_set_word(s->parent_obj.config + 0x100 + PCI_SRIOV_TOTAL_VF, count);
        pci_set_word(s->parent_obj.config + 0x100 + PCI_SRIOV_INITIAL_VF, count);
    }
    vmctl_dma_owner = previous;
    s->enumeration_ready = true;
    return true;
}

static uint32_t vmctl_read_config(PCIDevice *pdev, uint32_t address, int length)
{
    VMCTLPCI *s = VMCTL_PCI(pdev);
    if (s->handle && !vmctl_enumeration_ready(s)) {
        return address == 0 && length == 4 ? 0xffff0001U : 0xffffffffU;
    }
    uint32_t value = pci_default_read_config(pdev, address, length);
    if (s->handle && s->pci_vendor_bytes && address >= s->pci_vendor_offset &&
        address + length <= s->pci_vendor_offset + s->pci_vendor_bytes) {
        uint32_t relative = address - s->pci_vendor_offset;
        VMCTLPCI *previous = vmctl_dma_owner;
        vmctl_dma_owner = s;
        uint32_t payload = s->read_pci_vendor(s->handle, relative, length);
        vmctl_dma_owner = previous;
        for (unsigned i = 0; i < length; i++) {
            if (relative + i >= 3) {
                uint32_t mask = 0xffU << (8 * i);
                value = (value & ~mask) | (payload & mask);
            }
        }
    }
    return value;
}

static uint64_t vmctl_rom_read(void *opaque, hwaddr offset, unsigned size)
{
    VMCTLPCI *s = opaque;
    return s->handle ? s->read_pci_rom(s->handle, offset, size) : UINT64_MAX;
}

static void vmctl_rom_write(void *opaque, hwaddr offset, uint64_t value,
                            unsigned size)
{
    /* Expansion ROM contents are immutable, including across function reset. */
}

static const MemoryRegionOps vmctl_rom_ops = {
    .read = vmctl_rom_read,
    .write = vmctl_rom_write,
    .endianness = DEVICE_LITTLE_ENDIAN,
    .valid = { .min_access_size = 1, .max_access_size = 8, .unaligned = true },
    .impl = { .min_access_size = 1, .max_access_size = 8, .unaligned = true },
};

static bool vmctl_get_ready(Object *obj, Error **errp)
{
    VMCTLPCI *s = VMCTL_PCI(obj);
    return s->handle && vmctl_enumeration_ready(s);
}

static void vmctl_vpd_reset(VMCTLPCI *s)
{
    if (s->pci_vpd_offset > 0) {
        memset(s->parent_obj.config + s->pci_vpd_offset + PCI_VPD_ADDR, 0, 6);
        /* VPD read results change without guest writes. PCI migration must
         * load these bytes instead of comparing them with reset defaults.
         * Keep wmask unchanged: the data remains read-only to the guest. */
        memset(s->parent_obj.cmask + s->pci_vpd_offset + PCI_VPD_DATA, 0, 4);
    }
}

static void vmctl_vpd_write(VMCTLPCI *s, uint32_t address, int length)
{
    if (!s->handle || !s->pci_vpd_bytes) {
        return;
    }
    unsigned command = s->pci_vpd_offset + PCI_VPD_ADDR;
    /* Dispatch only when the completion/command flag byte is written. This
     * also supports byte writes and a dword spanning the protected header. */
    if (address > command + 1 || address + length <= command + 1) {
        return;
    }
    uint8_t *config = s->parent_obj.config;
    uint16_t offset = pci_get_word(config + command);
    if (offset & PCI_VPD_ADDR_F) {
        /* All data is read-only. Complete writes without changing it. */
        pci_set_word(config + command, offset & ~PCI_VPD_ADDR_F);
        return;
    }
    uint32_t data = UINT32_MAX;
    if (offset < s->pci_vpd_bytes) {
        VMCTLPCI *previous = vmctl_dma_owner;
        vmctl_dma_owner = NULL;
        data = s->read_pci_vpd(s->handle, offset);
        vmctl_dma_owner = previous;
    }
    pci_set_long(config + s->pci_vpd_offset + PCI_VPD_DATA, data);
    pci_set_word(config + command, offset | PCI_VPD_ADDR_F);
}

static uint32_t vmctl_dma(uintptr_t opaque, uint64_t address, void *buffer,
                          uint32_t length, uint32_t write);

static void vmctl_notify(uintptr_t opaque);
static void vmctl_handle_events(void *opaque);
static void vmctl_close_model(VMCTLPCI *s);
static void vmctl_deliver_irq(void *opaque);
static void vmctl_prepare_irq(VMCTLPCI *s)
{
    if (s->events && s->msix_vectors &&
        g_strcmp0(g_getenv("VM_NATIVE_DEFER_MSIX"), "1") == 0) {
        s->irq_bh = qemu_bh_new_guarded(vmctl_deliver_irq, s,
                                      &DEVICE(s)->mem_reentrancy_guard);
    }
}

static void vmctl_close_vfs(VMCTLPCI *s)
{
    PCIDevice **vfs = s->parent_obj.exp.sriov_pf.vf;
    if (!vfs) {
        return;
    }
    for (unsigned i = 0; i < s->sriov_vfs; i++) {
        VMCTLPCI *vf = VMCTL_PCI(vfs[i]);
        vmctl_close_model(vf);
        vf->events_failed = false;
        if (vf->msix_initialized) {
            msix_reset(&vf->parent_obj);
        }
    }
}

/* Config writes cannot return an error. Report a failed backend once and
 * leave the entire VF group disabled so the guest can retry activation. */
static bool vmctl_open_vfs_mode(VMCTLPCI *s, uint16_t count, bool frozen)
{
    for (unsigned i = 0; i < count; i++) {
        VMCTLPCI *vf = VMCTL_PCI(s->parent_obj.exp.sriov_pf.vf[i]);
        char message[1024] = {0};
        g_rw_lock_writer_lock(&vf->callback_lifetime);
        vmctl_prepare_irq(vf);
        if (vf->events) {
            vf->event_bh = qemu_bh_new_guarded(vmctl_handle_events, vf,
                                            &DEVICE(vf)->mem_reentrancy_guard);
        }
        if (frozen) {
            vf->handle = s->open_vf_frozen(s->handle, i, vmctl_dma,
                vf->events ? vmctl_notify : NULL, (uintptr_t)vf, message, sizeof(message));
            vf->checkpoint_frozen = vf->handle != 0;
        } else if (vf->events) {
            vf->handle = vf->open_vf_events(s->handle, i, vmctl_dma,
                vmctl_notify, (uintptr_t)vf, message, sizeof(message));
        } else {
            vf->handle = vf->open_vf(s->handle, i, vmctl_dma, (uintptr_t)vf,
                                     message, sizeof(message));
        }
        g_rw_lock_writer_unlock(&vf->callback_lifetime);
        if (!vf->handle) {
            warn_report("vmctl virtual function could not be enabled\n"
                        "  VF index: %u\n  system error: %s", i, message);
            vmctl_close_vfs(s);
            return false;
        }
    }
    return true;
}

static bool vmctl_open_vfs(VMCTLPCI *s, uint16_t count)
{
    return vmctl_open_vfs_mode(s, count, false);
}

static void vmctl_write_config(PCIDevice *pdev, uint32_t address,
                               uint32_t value, int length)
{
    VMCTLPCI *s = VMCTL_PCI(pdev);
    if (s->handle && !vmctl_enumeration_ready(s)) {
        return;
    }
    if (s->sriov_vfs) {
        const unsigned control = 0x100 + PCI_SRIOV_CTRL;
        const unsigned number = 0x100 + PCI_SRIOV_NUM_VF;
        if (pci_get_word(pdev->config + control) & PCI_SRIOV_CTRL_VFE) {
            /* NumVFs is read-only while VFs are enabled. */
            for (unsigned i = 0; i < length; i++) {
                if (address + i >= number && address + i < number + 2) {
                    uint32_t mask = 0xffU << (8 * i);
                    value = (value & ~mask) | ((uint32_t)pdev->config[address + i] << (8 * i));
                }
            }
        }
        if (address <= control && address + length > control) {
            uint16_t count = pci_get_word(pdev->config + 0x100 + PCI_SRIOV_TOTAL_VF);
            uint16_t requested = pci_get_word(pdev->config + number);
            uint32_t enable = (uint32_t)PCI_SRIOV_CTRL_VFE << (8 * (control - address));
            bool was_enabled = pci_get_word(pdev->config + control) & PCI_SRIOV_CTRL_VFE;
            if (!requested || requested > count ||
                ((value & enable) && !was_enabled && !vmctl_open_vfs(s, requested))) {
                value &= ~enable;
            }
        }
    }
    bool was_msix_enabled = s->events && s->msix_vectors && msix_enabled(pdev);
    pci_default_write_config(pdev, address, value, length);
    /* Use QEMU's function reset path, including PCI command/BAR state, rather
     * than resetting only the Go model. The helper consumes the FLR request
     * synchronously and leaves its write-only trigger clear for guest reads. */
    pcie_cap_flr_write_config(pdev, address, value, length);
    if (s->event_bh && !s->events_failed && s->msix_vectors &&
        !was_msix_enabled && msix_enabled(pdev)) {
        /* A completion retained while disabled needs no new device event. */
        qemu_bh_schedule(s->event_bh);
    }
    vmctl_vpd_write(s, address, length);
    if (s->sriov_vfs) {
        const unsigned control = 0x100 + PCI_SRIOV_CTRL;
        uint16_t flags = pci_get_word(pdev->config + control);
        uint16_t requested = pci_get_word(pdev->config + 0x100 + PCI_SRIOV_NUM_VF);
        if ((flags & PCI_SRIOV_CTRL_VFE) && pcie_sriov_num_vfs(pdev) != requested) {
            /* A failed VF setup must not leave a partially enabled group. */
            pci_default_write_config(pdev, control, flags & ~PCI_SRIOV_CTRL_VFE, 2);
        }
        if (!(pci_get_word(pdev->config + control) & PCI_SRIOV_CTRL_VFE)) {
            vmctl_close_vfs(s);
        }
    }
    if (s->handle && s->pci_vendor_bytes && address >= s->pci_vendor_offset &&
        address + length <= s->pci_vendor_offset + s->pci_vendor_bytes) {
        uint32_t relative = address - s->pci_vendor_offset;
        VMCTLPCI *previous = vmctl_dma_owner;
        vmctl_dma_owner = s;
        if (relative >= 3) {
            s->write_pci_vendor(s->handle, relative, value, length);
        } else if (relative + length > 3) {
            s->write_pci_vendor(s->handle, 3, value >> (8 * (3 - relative)), 1);
        }
        vmctl_dma_owner = previous;
    }
}

/* Experimental lockless DMA never enters a slow MMIO/IOMMU path while Go
 * owns its model mutex. Mapping pins RAM across address-space updates. */
static MemTxResult vmctl_dma_ram(VMCTLPCI *s, uint64_t address, void *buffer,
                                uint32_t length, bool write)
{
    RCU_READ_LOCK_GUARD();
    uint8_t *bytes = buffer;
    dma_barrier(pci_get_address_space(&s->parent_obj),
                write ? DMA_DIRECTION_FROM_DEVICE : DMA_DIRECTION_TO_DEVICE);
    while (length) {
        MemoryRegionCache cache = {0};
        int64_t mapped = address_space_cache_init(&cache,
            pci_get_address_space(&s->parent_obj), address, length, write);
        if (mapped <= 0 || !cache.ptr || !memory_region_is_ram(cache.mrs.mr)) {
            address_space_cache_destroy(&cache);
            return MEMTX_ACCESS_ERROR;
        }
        if (write) {
            memcpy(cache.ptr, bytes, mapped);
            address_space_cache_invalidate(&cache, 0, mapped);
        } else {
            memcpy(bytes, cache.ptr, mapped);
        }
        address_space_cache_destroy(&cache);
        address += mapped;
        bytes += mapped;
        length -= mapped;
    }
    return MEMTX_OK;
}

static uint32_t vmctl_dma(uintptr_t opaque, uint64_t address, void *buffer,
                          uint32_t length, uint32_t write)
{
    VMCTLPCI *s = (VMCTLPCI *)opaque;
    /* Check the thread-local owner before dereferencing the retained opaque. */
    if (vmctl_dma_owner != s || !s->dma || !s->handle) {
        return 2;
    }
    if (length > (1U << 20) || write > 1 ||
        (length && (!buffer || address > UINT64_MAX - (length - 1)))) {
        return 1;
    }
    if (!length) {
        return 0;
    }
    /* Restrict this capability to memory: a guest-supplied address must not
     * recursively dispatch MMIO into this or another device model. */
    MemTxAttrs attrs = MEMTXATTRS_UNSPECIFIED;
    attrs.memory = 1;
    MemTxResult result = s->lockless
        ? vmctl_dma_ram(s, address, buffer, length, write)
        : pci_dma_rw(&s->parent_obj, address, buffer, length,
            write ? DMA_DIRECTION_FROM_DEVICE : DMA_DIRECTION_TO_DEVICE, attrs);
    /* Keep MemTxResult flags while reserving 1/2 for contract failures. */
    return (uint32_t)result << 2;
}

static void vmctl_update_irq(VMCTLPCI *s)
{
    if (s->irq_bh) {
        qemu_bh_cancel(s->irq_bh);
    }
    if (!s->handle) {
        return;
    }
    if (s->msix_vectors && msix_enabled(&s->parent_obj)) {
        for (unsigned base = 0; base < s->msix_vectors; base += 64) {
            uint64_t pending = s->msix_vectors > 64
                ? s->msix_pending_word(s->handle, base / 64)
                : s->msix_pending(s->handle);
            for (unsigned bit = 0; bit < 64 && base + bit < s->msix_vectors; bit++) {
                if (pending & (1ULL << bit)) {
                    msix_notify(&s->parent_obj, base + bit);
                }
            }
        }
    } else if (!s->no_intx) {
        pci_set_irq(&s->parent_obj, s->irq(s->handle) != 0);
    }
}

static void vmctl_deliver_msix_words(VMCTLPCI *s, const uint64_t *pending)
{
    for (unsigned base = 0; base < s->msix_vectors; base += 64) {
        uint64_t bits = pending[base / 64];
        while (bits) {
            unsigned bit = ctz64(bits);
            bits &= bits - 1;
            if (base + bit < s->msix_vectors) {
                msix_notify(&s->parent_obj, base + bit);
            }
        }
    }
}

/* Coalesce interrupt queries at the main-loop boundary. MMIO still executes
 * under the normal BQL; DMA ownership and guest-visible register results are
 * unchanged. INTx keeps its immediate level semantics. */
static void vmctl_deliver_irq(void *opaque)
{
    VMCTLPCI *s = opaque;
    VMCTLPCI *previous = vmctl_dma_owner;
    vmctl_dma_owner = s;
    vmctl_update_irq(s);
    vmctl_dma_owner = previous;
}

static void vmctl_request_irq(VMCTLPCI *s)
{
    if (s->irq_bh && msix_enabled(&s->parent_obj)) {
        qemu_bh_schedule(s->irq_bh);
    } else {
        vmctl_update_irq(s);
    }
}

static uint64_t vmctl_read(void *opaque, hwaddr offset, unsigned size)
{
    VMCTLBar *bar = opaque;
    VMCTLPCI *s = bar->device;
    if (s->lockless) {
        g_rw_lock_reader_lock(&s->callback_lifetime);
    }
    if (!s->handle) {
        if (s->lockless) {
            g_rw_lock_reader_unlock(&s->callback_lifetime);
        }
        return UINT64_MAX;
    }
    VMCTLPCI *previous = vmctl_dma_owner;
    vmctl_dma_owner = s;
    uint64_t result;
    if (!s->lockless && !s->irq_bh && s->read_msix &&
        s->msix_vectors && msix_enabled(&s->parent_obj)) {
        uint64_t pending[32] = {0};
        result = s->read_msix(s->handle, bar->index, offset, size,
                              pending, (s->msix_vectors + 63) / 64);
        vmctl_deliver_msix_words(s, pending);
    } else {
        result = s->read(s->handle, bar->index, offset, size);
        if (s->lockless) {
            qemu_bh_schedule(s->event_bh);
        } else {
            vmctl_request_irq(s);
        }
    }
    vmctl_dma_owner = previous;
    if (s->lockless) {
        g_rw_lock_reader_unlock(&s->callback_lifetime);
    }
    return result;
}

static void vmctl_write(void *opaque, hwaddr offset, uint64_t value,
                        unsigned size)
{
    VMCTLBar *bar = opaque;
    VMCTLPCI *s = bar->device;
    if (s->lockless) {
        g_rw_lock_reader_lock(&s->callback_lifetime);
    }
    if (!s->handle) {
        if (s->lockless) {
            g_rw_lock_reader_unlock(&s->callback_lifetime);
        }
        return;
    }
    VMCTLPCI *previous = vmctl_dma_owner;
    vmctl_dma_owner = s;
    if (!s->lockless && !s->irq_bh && s->write_msix &&
        s->msix_vectors && msix_enabled(&s->parent_obj)) {
        uint64_t pending[32] = {0};
        s->write_msix(s->handle, bar->index, offset, value, size,
                       pending, (s->msix_vectors + 63) / 64);
        vmctl_deliver_msix_words(s, pending);
    } else {
        s->write(s->handle, bar->index, offset, value, size);
        if (s->lockless) {
            qemu_bh_schedule(s->event_bh);
        } else {
            vmctl_request_irq(s);
        }
    }
    vmctl_dma_owner = previous;
    if (s->lockless) {
        g_rw_lock_reader_unlock(&s->callback_lifetime);
    }
}

static const MemoryRegionOps vmctl_ops = {
    .read = vmctl_read,
    .write = vmctl_write,
    .endianness = DEVICE_LITTLE_ENDIAN,
    .valid = { .min_access_size = 1, .max_access_size = 8 },
    .impl = { .min_access_size = 1, .max_access_size = 8 },
};

/* Experimental mlx5 SF mailbox layout: only the first UAR's EQ consumer
 * doorbells are posted. Command, CQ and SQ doorbells remain synchronous.
 * KVM drains posted writes before ordinary MMIO; peer callbacks and reset
 * also flush explicitly so they never inspect stale EQ arm state. */
static void vmctl_coalesce_sf_eq(VMCTLPCI *s, unsigned bar)
{
    /* Experimental packet-doorbell posting. A timer drains otherwise idle
     * rings so the first SQ kick cannot wait forever for another MMIO access.
     * Keep firmware mailboxes (the first two pages) synchronous. */
    if (!s->lockless && s->events && !pci_is_vf(&s->parent_obj) &&
        s->vendor_id == 0x15b3 &&
        g_strcmp0(getenv("VM_NATIVE_MLX5_COALESCE_UAR"), "1") == 0 &&
        ((bar == 0 && s->bar_sizes[bar] == (UINT64_C(1) << 20)) ||
         (bar == 2 && s->bar_sizes[bar] == (UINT64_C(64) << 20)))) {
        unsigned windows = bar == 2 ? 64 : 1;
        for (unsigned sf = 0; sf < windows; sf++) {
            memory_region_add_coalescing(&s->bars[bar].region,
                ((uint64_t)sf << 20) + 0x2000, (UINT64_C(1) << 20) - 0x2000);
        }
        s->coalesced_eq = s->coalesced_uar = true;
        return;
    }
    if (s->lockless || s->vendor_id != 0x15b3 || bar != 2 ||
        s->bar_sizes[bar] != (UINT64_C(64) << 20) ||
        g_strcmp0(getenv("VM_NATIVE_MLX5_COALESCE_EQ"), "1") != 0) {
        return;
    }
    for (unsigned sf = 0; sf < 64; sf++) {
        memory_region_add_coalescing(&s->bars[bar].region,
                                    ((uint64_t)sf << 20) + 0x2040, 12);
    }
    s->coalesced_eq = true;
}

static void vmctl_poll(void *opaque)
{
    VMCTLPCI *s = opaque;
    if (s->coalesced_uar) {
        /* Timer callbacks enter without the device I/O guard. Draining SQ
         * kicks schedules the normal guarded event callback through Notify. */
        qemu_flush_coalesced_mmio_buffer();
        if (s->events) {
            timer_mod(s->timer, qemu_clock_get_ms(QEMU_CLOCK_VIRTUAL) + 1);
            return;
        }
    }
    VMCTLPCI *previous = vmctl_dma_owner;
    vmctl_dma_owner = s;
    /* Go never calls QEMU from a Go-created thread. */
    vmctl_update_irq(s);
    vmctl_dma_owner = previous;
    timer_mod(s->timer, qemu_clock_get_ms(QEMU_CLOCK_VIRTUAL) + 1);
}

/* The sole callback Go may invoke from a worker: schedule, never dispatch.
 * VMDeviceClose revokes this capability before event_bh is deleted. */
static void vmctl_notify(uintptr_t opaque)
{
    VMCTLPCI *s = (VMCTLPCI *)opaque;
    qemu_bh_schedule(s->event_bh);
}

static void vmctl_handle_events(void *opaque)
{
    VMCTLPCI *s = opaque;
    if (!s->handle || s->events_failed || s->checkpoint_frozen) {
        return;
    }
    char message[1024] = {0};
    VMCTLPCI *previous = vmctl_dma_owner;
    vmctl_dma_owner = s;
    uint32_t result = s->handle_events(s->handle, message, sizeof(message));
    if (!result) {
        vmctl_update_irq(s);
    }
    vmctl_dma_owner = previous;
    if (result) {
        s->events_failed = true;
        qemu_bh_cancel(s->event_bh);
        error_report("%s", message);
    }
}

/* Posted MMIO must drain before the event callback enters the device guard.
 * A guarded BH would engage it before this flush and reject the queued writes
 * as recursive I/O. Preserve the same guard around the actual model callback. */
static void vmctl_dispatch_events(void *opaque)
{
    VMCTLPCI *s = opaque;
    MemReentrancyGuard *guard = &DEVICE(s)->mem_reentrancy_guard;
    if (s->coalesced_eq) {
        qemu_flush_coalesced_mmio_buffer();
    }
    bool previous = guard->engaged_in_io;
    guard->engaged_in_io = true;
    vmctl_handle_events(s);
    guard->engaged_in_io = previous;
}

/* ROM-device regions map reads into KVM RAM while writes retain MMIO
 * callbacks. In particular, guest stores must never dirty the read snapshot. */
static uint64_t vmctl_memory_read(void *opaque, hwaddr offset, unsigned size)
{
    VMCTLReadMemory *memory = opaque;
    return vmctl_read(memory->bar, memory->offset + offset, size);
}

static void vmctl_memory_write(void *opaque, hwaddr offset, uint64_t value,
                               unsigned size)
{
    VMCTLReadMemory *memory = opaque;
    vmctl_write(memory->bar, memory->offset + offset, value, size);
}

static const MemoryRegionOps vmctl_memory_ops = {
    .read = vmctl_memory_read,
    .write = vmctl_memory_write,
    .endianness = DEVICE_LITTLE_ENDIAN,
    .valid = { .min_access_size = 1, .max_access_size = 8 },
    .impl = { .min_access_size = 1, .max_access_size = 8 },
};

static bool vmctl_map_read_memory(VMCTLPCI *s, Error **errp)
{
    if (!s->handle || !s->bar_memory || !s->bind_bar_memory) {
        /* Deferred VF models do not exist at realization. They retain the
         * SDK callback fallback when enabled, as do older libraries. */
        return true;
    }
    for (uint32_t index = 0; ; index++) {
        uint32_t bar;
        uint64_t offset, size;
        if (!s->bar_memory(s->handle, index, &bar, &offset, &size)) {
            return true;
        }
        if (bar >= ARRAY_SIZE(s->bars) || !size ||
            offset > s->bar_sizes[bar] || size > s->bar_sizes[bar] - offset ||
            offset % 4096 || size % 4096) {
            error_setg(errp, "invalid vmctl BAR read-memory range at index %u", index);
            return false;
        }
        for (VMCTLReadMemory *other = s->read_memory; other; other = other->next) {
            if (other->bar == &s->bars[bar] &&
                offset < other->offset + memory_region_size(&other->region) &&
                other->offset < offset + size) {
                error_setg(errp, "overlapping vmctl BAR read-memory ranges");
                return false;
            }
        }
        if (offset % getpagesize() || size % getpagesize()) {
            continue; /* Correct callback fallback on hosts with larger pages. */
        }
        VMCTLReadMemory *memory = g_new0(VMCTLReadMemory, 1);
        g_autofree char *name = g_strdup_printf("vmctl-bar%u-read%u", bar, index);
        memory->bar = &s->bars[bar];
        memory->offset = offset;
        if (!memory_region_init_rom_device(&memory->region, OBJECT(s),
                &vmctl_memory_ops, memory, name, size, errp)) {
            g_free(memory);
            return false;
        }
        if (s->lockless) {
            memory_region_enable_lockless_io(&memory->region);
        }
        s->bind_bar_memory(s->handle, index, memory_region_get_ram_ptr(&memory->region));
        memory_region_add_subregion_overlap(&memory->bar->region, offset,
                                             &memory->region, 1);
        memory->next = s->read_memory;
        s->read_memory = memory;
    }
}

static void vmctl_close_model(VMCTLPCI *s)
{
    if (s->coalesced_eq) {
        qemu_flush_coalesced_mmio_buffer();
    }
    g_rw_lock_writer_lock(&s->callback_lifetime);
    if (s->handle) {
        s->close(s->handle);
        s->handle = 0;
    }
    while (s->read_memory) {
        VMCTLReadMemory *memory = s->read_memory;
        s->read_memory = memory->next;
        memory_region_del_subregion(&memory->bar->region, &memory->region);
        object_unparent(OBJECT(&memory->region));
        g_free(memory);
    }
    if (s->irq_bh) {
        qemu_bh_delete(s->irq_bh);
        s->irq_bh = NULL;
    }
    if (s->event_bh) {
        qemu_bh_delete(s->event_bh);
        s->event_bh = NULL;
    }
    g_rw_lock_writer_unlock(&s->callback_lifetime);
}

static void vmctl_reset(DeviceState *dev)
{
    VMCTLPCI *s = VMCTL_PCI(dev);
    if (s->coalesced_eq) {
        qemu_flush_coalesced_mmio_buffer();
    }
    if (s->handle) {
        if (s->irq_bh) {
            qemu_bh_cancel(s->irq_bh);
        }
        if (s->event_bh) {
            qemu_bh_cancel(s->event_bh);
        }
        if (s->sriov_vfs) {
            pcie_sriov_pf_reset(&s->parent_obj);
            vmctl_close_vfs(s);
        }
        s->enumeration_ready = false;
        vmctl_vpd_reset(s);
        VMCTLPCI *previous = vmctl_dma_owner;
        vmctl_dma_owner = s;
        s->reset(s->handle);
        vmctl_dma_owner = previous;
        if (!s->no_intx) {
            pci_set_irq(&s->parent_obj, 0);
        }
        if (s->msix_initialized) {
            msix_reset(&s->parent_obj);
        }
    }
}

/* VF BAR apertures must match the PF's SR-IOV sizing, including wide tables. */
static uint32_t vmctl_vf_msix_pba_offset(uint32_t vectors)
{
    return MAX(2048U, vectors * PCI_MSIX_ENTRY_SIZE);
}

static uint64_t vmctl_vf_msix_bar_size(uint32_t vectors)
{
    uint64_t end = vmctl_vf_msix_pba_offset(vectors) + ((vectors + 63) / 64) * 8;
    uint64_t size = 4096;
    while (size < end) {
        size <<= 1;
    }
    return size;
}

static void vmctl_realize(PCIDevice *pdev, Error **errp)
{
    VMCTLPCI *s = VMCTL_PCI(pdev);
    GModule *module;
    char message[1024] = { 0 };
    bool is_vf = pci_is_vf(pdev);
    VMCTLPCI *pf = NULL;
    s->lockless = g_strcmp0(g_getenv("VM_NATIVE_LOCKLESS_IO"), "1") == 0;
    if (is_vf) {
        pf = VMCTL_PCI(pcie_sriov_get_pf(pdev));
        s->library = g_strdup(pf->library);
        s->config = g_strdup(pf->config);
        s->vendor_id = pf->vendor_id;
        s->device_id = pf->vf_device_id;
        s->class_id = pf->class_id;
        s->revision = pf->revision;
        s->no_intx = true;
        s->events = pf->events;
        s->checkpoint_enabled = pf->checkpoint_enabled;
        s->checkpoint_restore = pf->checkpoint_restore;
        s->msix_vectors = pf->msix_vectors;
        s->dma = true;
        memcpy(s->bar_sizes, pf->bar_sizes, sizeof(s->bar_sizes));
        s->bar64_mask = pf->bar64_mask;
    }

    if (!s->library || !s->config || !s->vendor_id || !s->device_id ||
        !s->bar_sizes[0]) {
        error_setg(errp, "vmctl-pci requires a library, launch configuration, PCI identity and memory BARs");
        return;
    }
    if (s->bar64_mask & ~0x1f) {
        error_setg(errp, "vmctl-pci 64-bit BAR mask selects an invalid lower slot");
        return;
    }
    for (unsigned i = 0; i < ARRAY_SIZE(s->bars); i++) {
        if (!(s->bar64_mask & (1u << i))) { continue; }
        if (i + 1 >= ARRAY_SIZE(s->bars) || !s->bar_sizes[i] ||
            s->bar_sizes[i + 1] || (s->bar64_mask & (1u << (i + 1)))) {
            error_setg(errp, "vmctl-pci 64-bit BAR requires a reserved zero upper slot");
            return;
        }
    }
    bool gap = false;
    for (unsigned i = 0; i < ARRAY_SIZE(s->bars); i++) {
        uint64_t size = s->bar_sizes[i];
        if (!size) {
            if (i && (s->bar64_mask & (1u << (i - 1)))) { continue; }
            gap = true;
            continue;
        }
        if (gap || size < 4096 || size > (1ULL << 30) || (size & (size - 1))) {
            error_setg(errp, "vmctl-pci requires contiguous power-of-two memory BARs from 4 KiB to 1 GiB");
            return;
        }
    }
    if (s->msix_vectors > 2048 || (s->msix_vectors &&
        (!s->no_intx || s->bar_sizes[5] || (s->bar64_mask & (1u << 4))))) {
        error_setg(errp, "vmctl-pci MSI-X requires 1 to 2048 vectors, no INTx and an unused BAR5");
        return;
    }
    if (s->pci_vendor_bytes && (is_vf || s->pci_vendor_bytes < 4 ||
        s->pci_vendor_bytes > 32 || s->pci_vendor_bytes % 4)) {
        error_setg(errp, "vmctl-pci vendor capability requires a PF and 4 to 32 bytes in whole dwords");
        return;
    }
    if (s->pci_vpd_bytes && (is_vf || s->pci_vpd_bytes < 4 ||
        s->pci_vpd_bytes > 32768 || s->pci_vpd_bytes % 4)) {
        error_setg(errp, "vmctl-pci VPD requires a PF and 4 bytes to 32 KiB in whole dwords");
        return;
    }
    if (s->pci_rom_bytes && (is_vf || s->pci_rom_bytes < 512 ||
        s->pci_rom_bytes > (16U << 20) ||
        (s->pci_rom_bytes & (s->pci_rom_bytes - 1)))) {
        error_setg(errp, "vmctl-pci option ROM requires a PF and a power-of-two size from 512 bytes to 16 MiB");
        return;
    }
    if (s->sriov_vfs > 255 || (s->sriov_vfs &&
        (!s->vf_device_id || !s->dma || !s->msix_vectors)) ||
        (s->dynamic_vfs && !s->sriov_vfs)) {
        error_setg(errp, "vmctl-pci SR-IOV requires 1 to 255 VFs, a VF device ID, DMA and MSI-X");
        return;
    }
    module = g_module_open(s->library, G_MODULE_BIND_LOCAL);
    if (!module) {
        error_setg(errp, "load vmctl device library: %s", g_module_error());
        return;
    }
    /* A Go runtime cannot be unloaded, including after failed realization. */
    g_module_make_resident(module);
#define LOAD(symbol, field) do { \
    if (!g_module_symbol(module, symbol, (gpointer *)&s->field)) { \
        error_setg(errp, "load vmctl device ABI: %s", g_module_error()); \
        return; \
    } \
} while (0)
    LOAD("VMDeviceABI", abi);
    if (s->abi() != 2) {
        error_setg(errp, "vmctl-pci requires device library ABI 2");
        return;
    }
    LOAD("VMDeviceOpen", open);
    if (s->checkpoint_restore) { LOAD("VMDeviceOpenFrozen", open_frozen); }
    if (s->dma) {
        LOAD("VMDeviceOpenDMA", open_dma);
    }
    g_module_symbol(module, "VMDeviceBARMemory", (gpointer *)&s->bar_memory);
    g_module_symbol(module, "VMDeviceBindBARMemory", (gpointer *)&s->bind_bar_memory);
    LOAD("VMDeviceRead", read);
    LOAD("VMDeviceWrite", write);
    if (g_strcmp0(getenv("VM_NATIVE_FUSED_MSIX"), "1") == 0) {
        /* Older device packages retain the separate callback path. */
        g_module_symbol(module, "VMDeviceReadMSIX", (gpointer *)&s->read_msix);
        g_module_symbol(module, "VMDeviceWriteMSIX", (gpointer *)&s->write_msix);
    }
    LOAD("VMDeviceReset", reset);
    LOAD("VMDeviceIRQ", irq);
    if (s->msix_vectors) {
        LOAD("VMDeviceMSIXPending", msix_pending);
        if (s->msix_vectors > 64) {
            LOAD("VMDeviceMSIXPendingWord", msix_pending_word);
        }
    }
    if (s->pci_vendor_bytes) {
        LOAD("VMDeviceReadPCIVendor", read_pci_vendor);
        LOAD("VMDeviceWritePCIVendor", write_pci_vendor);
    }
    if (s->pci_vpd_bytes) {
        LOAD("VMDeviceReadPCIVPD", read_pci_vpd);
    }
    if (s->pci_rom_bytes) {
        LOAD("VMDeviceReadPCIROM", read_pci_rom);
    }
    if (s->sriov_vfs || is_vf) {
        LOAD("VMDeviceOpenVF", open_vf);
    }
    if (s->deferred_ready) {
        LOAD("VMDeviceReady", ready);
    }
    if (s->dynamic_vfs) {
        LOAD("VMDeviceVFCapacity", vf_capacity);
    }
    LOAD("VMDeviceClose", close);
    if (s->checkpoint_enabled) {
        LOAD("VMDeviceCheckpoint", checkpoint);
        /* Optional extension: older checkpoint packages remain runnable. */
        g_module_symbol(module, "VMDeviceOpenVFFrozen", (gpointer *)&s->open_vf_frozen);
    }
    if (s->events) {
        LOAD("VMDeviceOpenEvents", open_events);
        LOAD("VMDeviceHandleEvents", handle_events);
        if (s->sriov_vfs || is_vf) {
            LOAD("VMDeviceOpenVFEvents", open_vf_events);
        }
    }
    if (s->lockless) {
        if (!s->events) {
            error_setg(errp, "lockless native I/O requires event dispatch");
            return;
        }
        LOAD("VMDeviceSerializedCallbacks", serialized_callbacks);
        if (s->serialized_callbacks() != 1) {
            error_setg(errp, "lockless native I/O requires serialized model callbacks");
            return;
        }
    }
#undef LOAD
    /* QEMU 10.2 realizes every VF with its PF. Backend VF models must wait
     * until the guest enables them, after deferred PF readiness and capacity. */
    if (!is_vf) {
        vmctl_prepare_irq(s);
        if (s->events) {
            s->event_bh = qemu_bh_new(vmctl_dispatch_events, s);
            s->handle = (s->checkpoint_restore ? s->open_frozen : s->open_events)(s->config, s->dma ? vmctl_dma : NULL,
                vmctl_notify, (uintptr_t)s, message, sizeof(message));
        } else if (s->checkpoint_restore) {
            s->handle = s->open_frozen(s->config, s->dma ? vmctl_dma : NULL,
                NULL, (uintptr_t)s, message, sizeof(message));
        } else {
            s->handle = s->dma ?
                s->open_dma(s->config, vmctl_dma, (uintptr_t)s, message, sizeof(message)) :
                s->open(s->config, message, sizeof(message));
        }
        if (!s->handle) {
            vmctl_close_model(s);
            error_setg(errp, "initialize vmctl device: %s", message);
            return;
        }
    }
    pci_config_set_vendor_id(pdev->config, s->vendor_id);
    pci_config_set_device_id(pdev->config, s->device_id);
    pci_config_set_class(pdev->config, s->class_id);
    pdev->config[PCI_REVISION_ID] = s->revision;
    pdev->config[PCI_INTERRUPT_PIN] = s->no_intx ? 0 : 1;
    pcie_endpoint_cap_init(pdev, 0x80);
    /* Every native model supplies the required OnReset callback. */
    pcie_cap_flr_init(pdev);
    if (s->pci_rom_bytes) {
        memory_region_init_io(&s->option_rom, OBJECT(s), &vmctl_rom_ops, s,
                              "vmctl-option-rom", s->pci_rom_bytes);
        pci_register_bar(pdev, PCI_ROM_SLOT, PCI_BASE_ADDRESS_SPACE_MEMORY,
                         &s->option_rom);
    }
    if (s->pci_vendor_bytes) {
        s->pci_vendor_offset = pci_add_capability(pdev, PCI_CAP_ID_VNDR, 0,
                                                  s->pci_vendor_bytes, errp);
        if (s->pci_vendor_offset < 0) {
            vmctl_close_model(s);
            pcie_cap_exit(pdev);
            return;
        }
        pdev->config[s->pci_vendor_offset + 2] = s->pci_vendor_bytes;
        memset(pdev->wmask + s->pci_vendor_offset, 0, s->pci_vendor_bytes);
    }
    if (s->pci_vpd_bytes) {
        s->pci_vpd_offset = pci_add_capability(pdev, PCI_CAP_ID_VPD, 0,
                                               PCI_CAP_VPD_SIZEOF, errp);
        if (s->pci_vpd_offset < 0) {
            vmctl_close_model(s);
            pcie_cap_exit(pdev);
            return;
        }
        memset(pdev->wmask + s->pci_vpd_offset, 0, PCI_CAP_VPD_SIZEOF);
        /* VPD data transfers are dword aligned. Only the address and command
         * are writable; the header and returned data stay frontend-owned. */
        pci_set_word(pdev->wmask + s->pci_vpd_offset + PCI_VPD_ADDR, 0xfffc);
        vmctl_vpd_reset(s);
    }
    for (unsigned i = 0; i < ARRAY_SIZE(s->bars); i++) {
        if (!s->bar_sizes[i]) { continue; }
        VMCTLBar *bar = &s->bars[i];
        g_autofree char *name = g_strdup_printf("vmctl-device-bar%u", i);
        bar->device = s;
        bar->index = i;
        memory_region_init_io(&bar->region, OBJECT(s), &vmctl_ops, bar,
                              name, s->bar_sizes[i]);
        if (s->lockless) {
            memory_region_enable_lockless_io(&bar->region);
        }
        pci_register_bar(pdev, i, PCI_BASE_ADDRESS_SPACE_MEMORY |
                         ((s->bar64_mask & (1u << i)) ?
                          PCI_BASE_ADDRESS_MEM_TYPE_64 | PCI_BASE_ADDRESS_MEM_PREFETCH : 0),
                         &bar->region);
        vmctl_coalesce_sf_eq(s, i);
    }
    if (!vmctl_map_read_memory(s, errp)) {
        vmctl_close_model(s);
        pcie_cap_exit(pdev);
        return;
    }
    if (s->msix_vectors) {
        int result;
        if (is_vf) {
            memory_region_init(&pdev->msix_exclusive_bar, OBJECT(s), "vmctl-vf-msix",
                               vmctl_vf_msix_bar_size(s->msix_vectors));
            result = msix_init(pdev, s->msix_vectors,
                              &pdev->msix_exclusive_bar, 5, 0,
                              &pdev->msix_exclusive_bar, 5,
                              vmctl_vf_msix_pba_offset(s->msix_vectors), 0, errp);
            if (!result) {
                pci_register_bar(pdev, 5, PCI_BASE_ADDRESS_SPACE_MEMORY,
                                 &pdev->msix_exclusive_bar);
            }
        } else {
            result = msix_init_exclusive_bar(pdev, s->msix_vectors, 5, errp);
        }
        if (result < 0) {
            vmctl_close_model(s);
            pcie_cap_exit(pdev);
            return;
        }
        s->msix_initialized = true;
        for (unsigned i = 0; i < s->msix_vectors; i++) {
            msix_vector_use(pdev, i);
        }
    }
    if (s->sriov_vfs) {
        if (!pcie_sriov_pf_init(pdev, 0x100, TYPE_VMCTL_VF, s->vf_device_id,
                                s->sriov_vfs, s->sriov_vfs, s->vf_offset, 1, errp)) {
            if (s->msix_initialized) {
                msix_uninit_exclusive_bar(pdev);
                s->msix_initialized = false;
            }
            vmctl_close_model(s);
            pcie_cap_exit(pdev);
            return;
        }
        for (unsigned i = 0; i < ARRAY_SIZE(s->bars); i++) {
            if (!s->bar_sizes[i]) { continue; }
            pcie_sriov_pf_init_vf_bar(pdev, i, PCI_BASE_ADDRESS_SPACE_MEMORY |
                                    ((s->bar64_mask & (1u << i)) ?
                                     PCI_BASE_ADDRESS_MEM_TYPE_64 | PCI_BASE_ADDRESS_MEM_PREFETCH : 0),
                                    s->bar_sizes[i]);
        }
        pcie_sriov_pf_init_vf_bar(pdev, 5, PCI_BASE_ADDRESS_SPACE_MEMORY,
                                  vmctl_vf_msix_bar_size(s->msix_vectors));
    }
    if (s->coalesced_uar || (!s->events && (!s->no_intx || s->msix_vectors))) {
        s->timer = timer_new_ms(QEMU_CLOCK_VIRTUAL, vmctl_poll, s);
        timer_mod(s->timer, qemu_clock_get_ms(QEMU_CLOCK_VIRTUAL) + 1);
    }
}

static void vmctl_exit(PCIDevice *pdev)
{
    VMCTLPCI *s = VMCTL_PCI(pdev);
    if (s->sriov_vfs) {
        /* QEMU owns the full preallocated array, including hidden VFs. */
        pci_set_word(pdev->config + 0x100 + PCI_SRIOV_TOTAL_VF, s->sriov_vfs);
        pcie_sriov_pf_exit(pdev);
    }
    if (s->timer) {
        timer_del(s->timer);
        timer_free(s->timer);
    }
    if (s->msix_initialized) {
        msix_uninit_exclusive_bar(pdev);
    }
    vmctl_close_model(s);
    g_free(s->checkpoint_data);
    pcie_cap_exit(pdev);
}

static const Property vmctl_properties[] = {
    DEFINE_PROP_BOOL("checkpoint-restore", VMCTLPCI, checkpoint_restore, false),
    DEFINE_PROP_BOOL("checkpoint", VMCTLPCI, checkpoint_enabled, false),
    DEFINE_PROP_STRING("library", VMCTLPCI, library),
    DEFINE_PROP_STRING("config", VMCTLPCI, config),
    DEFINE_PROP_BOOL("dma", VMCTLPCI, dma, false),
    DEFINE_PROP_BOOL("events", VMCTLPCI, events, false),
    DEFINE_PROP_BOOL("no-intx", VMCTLPCI, no_intx, false),
    DEFINE_PROP_UINT16("sriov-vfs", VMCTLPCI, sriov_vfs, 0),
    DEFINE_PROP_UINT16("vf-offset", VMCTLPCI, vf_offset, 1),
    DEFINE_PROP_UINT16("vf-device-id", VMCTLPCI, vf_device_id, 0),
    DEFINE_PROP_BOOL("deferred-ready", VMCTLPCI, deferred_ready, false),
    DEFINE_PROP_BOOL("dynamic-vfs", VMCTLPCI, dynamic_vfs, false),
    DEFINE_PROP_UINT32("msix-vectors", VMCTLPCI, msix_vectors, 0),

    DEFINE_PROP_UINT32("pci-vendor-bytes", VMCTLPCI, pci_vendor_bytes, 0),
    DEFINE_PROP_UINT32("pci-vpd-bytes", VMCTLPCI, pci_vpd_bytes, 0),
    DEFINE_PROP_UINT32("pci-rom-bytes", VMCTLPCI, pci_rom_bytes, 0),
    DEFINE_PROP_UINT16("vendor-id", VMCTLPCI, vendor_id, 0),
    DEFINE_PROP_UINT16("device-id", VMCTLPCI, device_id, 0),
    DEFINE_PROP_UINT16("class-id", VMCTLPCI, class_id, 0),
    DEFINE_PROP_UINT8("revision", VMCTLPCI, revision, 0),
    DEFINE_PROP_UINT8("bar64-mask", VMCTLPCI, bar64_mask, 0),
    DEFINE_PROP_UINT64("bar0-size", VMCTLPCI, bar_sizes[0], 0),
    DEFINE_PROP_UINT64("bar1-size", VMCTLPCI, bar_sizes[1], 0),
    DEFINE_PROP_UINT64("bar2-size", VMCTLPCI, bar_sizes[2], 0),
    DEFINE_PROP_UINT64("bar3-size", VMCTLPCI, bar_sizes[3], 0),
    DEFINE_PROP_UINT64("bar4-size", VMCTLPCI, bar_sizes[4], 0),
    DEFINE_PROP_UINT64("bar5-size", VMCTLPCI, bar_sizes[5], 0),
};

#define VMCTL_CHECKPOINT_MAX (64U << 20)
#define VMCTL_CHECKPOINT_VFS 1

static bool vmctl_checkpoint_frozen(Object *obj, Error **errp)
{
    return VMCTL_PCI(obj)->checkpoint_frozen;
}

static void vmctl_checkpoint_one(VMCTLPCI *s, bool frozen, Error **errp)
{
    char message[1024] = {0};
    if (!s->handle || !s->checkpoint_enabled || !s->checkpoint) {
        error_setg(errp, "native device has no checkpoint support");
        return;
    }
    if (frozen && runstate_is_running()) {
        error_setg(errp, "native device checkpoint requires a paused machine");
        return;
    }
    qemu_flush_coalesced_mmio_buffer();
    if (s->checkpoint(s->handle, frozen ? 0 : 4, NULL, NULL,
                      message, sizeof(message))) {
        error_setg(errp, "%s", message);
        return;
    }
    s->checkpoint_frozen = frozen;
    if (!frozen && s->event_bh) {
        qemu_bh_schedule(s->event_bh);
    }
}

/* The PF owns the checkpoint control property. Each enabled VF still has an
 * independent VMState payload, DMA domain, and MSI-X state. */
static void vmctl_set_checkpoint_frozen(Object *obj, bool frozen, Error **errp)
{
    VMCTLPCI *s = VMCTL_PCI(obj);
    Error *err = NULL;
    if (frozen && s->sriov_vfs && pcie_sriov_num_vfs(&s->parent_obj) && !s->open_vf_frozen) {
        error_setg(errp, "native VF checkpoint requires the frozen-VF factory; rebuild the device package");
        return;
    }
    if (!frozen) {
        vmctl_checkpoint_one(s, false, &err);
        if (err) { error_propagate(errp, err); return; }
    }
    if (s->sriov_vfs) {
        for (unsigned i = 0; i < s->sriov_vfs; i++) {
            VMCTLPCI *vf = VMCTL_PCI(s->parent_obj.exp.sriov_pf.vf[i]);
            if (!vf->handle) { continue; }
            vmctl_checkpoint_one(vf, frozen, &err);
            if (err) {
                error_prepend(&err, "VF %u: ", i);
                error_propagate(errp, err);
                return;
            }
        }
    }
    if (frozen) {
        vmctl_checkpoint_one(s, true, errp);
    }
}

static int vmctl_checkpoint_pre_save(void *opaque)
{
    VMCTLPCI *s = opaque;
    char message[1024] = {0};
    s->checkpoint_vf_capacity = s->sriov_vfs ?
        pci_get_word(s->parent_obj.config + 0x100 + PCI_SRIOV_TOTAL_VF) : 0;
    if (!s->handle && pci_is_vf(&s->parent_obj)) {
        s->checkpoint_length = 0;
        return 0;
    }
    if (!s->checkpoint_enabled || !s->checkpoint || !s->checkpoint_frozen) {
        error_report("native device must be checkpoint-enabled and frozen before capture");
        return -EINVAL;
    }
    if (s->checkpoint(s->handle, 1, NULL, &s->checkpoint_length, message, sizeof(message))) {
        error_report("%s", message);
        return -EINVAL;
    }
    if (!s->checkpoint_length || s->checkpoint_length > VMCTL_CHECKPOINT_MAX) {
        return -E2BIG;
    }
    g_free(s->checkpoint_data);
    s->checkpoint_data = g_malloc(s->checkpoint_length);
    if (s->checkpoint(s->handle, 2, (char *)s->checkpoint_data,
                      &s->checkpoint_length, message, sizeof(message))) {
        error_report("%s", message);
        return -EINVAL;
    }
    return 0;
}

static int vmctl_checkpoint_pre_load(void *opaque)
{
    VMCTLPCI *s = opaque;
    if (!s->handle && pci_is_vf(&s->parent_obj)) {
        return 0;
    }
    Error *err = NULL;
    vmctl_set_checkpoint_frozen(OBJECT(s), true, &err);
    if (err) {
        error_report_err(err);
        return -EINVAL;
    }
    g_clear_pointer(&s->checkpoint_data, g_free);
    return 0;
}

/* PCI migration checks readonly bytes before the model payload is loaded.
 * Frozen-open models deliberately do not enumerate, so their default maximum
 * VF capacity can differ from the exact capacity exposed at capture time.
 * Load this bounded prefix before VMSTATE_PCI_DEVICE, without enabling VFs or
 * consulting a fresh model. Version 1 streams have no prefix. */
static bool vmctl_checkpoint_capacity_valid(void *opaque, int version_id)
{
    VMCTLPCI *s = opaque;
    if (version_id < 2) {
        return true;
    }
    if (s->checkpoint_vf_capacity > s->sriov_vfs) {
        return false;
    }
    if (s->sriov_vfs) {
        pci_set_word(s->parent_obj.config + 0x100 + PCI_SRIOV_TOTAL_VF,
                     s->checkpoint_vf_capacity);
        pci_set_word(s->parent_obj.config + 0x100 + PCI_SRIOV_INITIAL_VF,
                     s->checkpoint_vf_capacity);
    }
    return true;
}

static bool vmctl_checkpoint_size_valid(void *opaque, int version_id)
{
    VMCTLPCI *s = opaque;
    return s->checkpoint_length <= VMCTL_CHECKPOINT_MAX;
}

static bool vmctl_checkpoint_has_msix(void *opaque, int version_id)
{
    return VMCTL_PCI(opaque)->msix_initialized;
}

static int vmctl_checkpoint_post_load(void *opaque, int version_id)
{
    VMCTLPCI *s = opaque;
    char message[1024] = {0};
    if (!s->handle && pci_is_vf(&s->parent_obj) && !s->checkpoint_length) {
        return 0;
    }
    if (!s->checkpoint_length || s->checkpoint(s->handle, 3,
        (char *)s->checkpoint_data, &s->checkpoint_length, message, sizeof(message))) {
        error_report("native device restore failed: %s", message);
        return -EINVAL;
    }
    g_clear_pointer(&s->checkpoint_data, g_free);
    if (s->sriov_vfs && pcie_sriov_num_vfs(&s->parent_obj)) {
        unsigned count = pcie_sriov_num_vfs(&s->parent_obj);
        if (!s->open_vf_frozen || count > s->checkpoint_vf_capacity ||
            !vmctl_open_vfs_mode(s, count, true)) {
            error_report("native VF checkpoint restore could not open %u frozen functions", count);
            return -EINVAL;
        }
    }
    return 0;
}

static const VMStateField vmctl_checkpoint_fields[] = {
        VMSTATE_UINT16_V(checkpoint_vf_capacity, VMCTLPCI, 2),
        VMSTATE_VALIDATE("saved native SR-IOV capacity", vmctl_checkpoint_capacity_valid),
        VMSTATE_PCI_DEVICE(parent_obj, VMCTLPCI),
        VMSTATE_MSIX_TEST(parent_obj, VMCTLPCI, vmctl_checkpoint_has_msix),
        VMSTATE_BOOL(enumeration_ready, VMCTLPCI),
        VMSTATE_UINT32(checkpoint_length, VMCTLPCI),
        VMSTATE_VALIDATE("bounded native model checkpoint", vmctl_checkpoint_size_valid),
        VMSTATE_VBUFFER_ALLOC_UINT32(checkpoint_data, VMCTLPCI, 1, NULL, checkpoint_length),
        VMSTATE_END_OF_LIST()
};

static const VMStateDescription vmctl_vmstate = {
    .name = TYPE_VMCTL_PCI,
    .version_id = 2,
    .minimum_version_id = 1,
    .pre_save = vmctl_checkpoint_pre_save,
    .pre_load = vmctl_checkpoint_pre_load,
    .post_load = vmctl_checkpoint_post_load,
    .fields = vmctl_checkpoint_fields,
};

/* PF realization creates/registers its VFs first. Load the parent payload
 * first so its native VF enablement and policy exist before frozen VF open. */
static const VMStateDescription vmctl_vf_vmstate = {
    .name = TYPE_VMCTL_PCI,
    .version_id = 2,
    .minimum_version_id = 1,
    .pre_save = vmctl_checkpoint_pre_save,
    .pre_load = vmctl_checkpoint_pre_load,
    .post_load = vmctl_checkpoint_post_load,
    .fields = vmctl_checkpoint_fields,
    .priority = MIG_PRI_LOW,
};


static void vmctl_class_init(ObjectClass *klass, const void *data)
{
    DeviceClass *dc = DEVICE_CLASS(klass);
    PCIDeviceClass *pc = PCI_DEVICE_CLASS(klass);
    pc->realize = vmctl_realize;
    pc->exit = vmctl_exit;
    pc->config_read = vmctl_read_config;
    pc->config_write = vmctl_write_config;
    dc->desc = "vmctl native Go PCI device (prototype)";
    dc->vmsd = &vmctl_vmstate;
    dc->hotpluggable = false;
    device_class_set_legacy_reset(dc, vmctl_reset);
    device_class_set_props(dc, vmctl_properties);
    object_class_property_add_bool(klass, "enumeration-ready", vmctl_get_ready, NULL);
    object_class_property_add_bool(klass, "checkpoint-frozen", vmctl_checkpoint_frozen, vmctl_set_checkpoint_frozen);
}

static void vmctl_instance_init(Object *obj)
{
    g_rw_lock_init(&VMCTL_PCI(obj)->callback_lifetime);
    device_add_bootindex_property(obj, &VMCTL_PCI(obj)->bootindex,
                                 "bootindex", NULL, DEVICE(obj));
}

static void vmctl_instance_finalize(Object *obj)
{
    g_rw_lock_clear(&VMCTL_PCI(obj)->callback_lifetime);
}

static const TypeInfo vmctl_info = {
    .name = TYPE_VMCTL_PCI,
    .parent = TYPE_PCI_DEVICE,
    .instance_size = sizeof(VMCTLPCI),
    .instance_init = vmctl_instance_init,
    .instance_finalize = vmctl_instance_finalize,
    .class_init = vmctl_class_init,
    .interfaces = (InterfaceInfo[]) {
        { INTERFACE_PCIE_DEVICE },
        { }
    },
};

static void vmctl_vf_class_init(ObjectClass *klass, const void *data)
{
    DeviceClass *dc = DEVICE_CLASS(klass);
    dc->desc = "vmctl native Go SR-IOV virtual function";
    dc->vmsd = &vmctl_vf_vmstate;
    dc->user_creatable = false;
    dc->hotpluggable = true;
}

static const TypeInfo vmctl_vf_info = {
    .name = TYPE_VMCTL_VF,
    .parent = TYPE_VMCTL_PCI,
    .class_init = vmctl_vf_class_init,
};

/* Realize after daemonization. The library consumes the same owner-only
 * launch configuration as a PCI function but has no guest DMA or MMIO. */
#define TYPE_VMCTL_USB_ENDPOINT "vmctl-usb-endpoint"
OBJECT_DECLARE_SIMPLE_TYPE(VMCTLUSBEndpoint, VMCTL_USB_ENDPOINT)
struct VMCTLUSBEndpoint {
    DeviceState parent_obj;
    char *library, *config, *socket;
    uint64_t handle;
    void (*close)(uint64_t);
};

static void vmctl_usb_realize(DeviceState *dev, Error **errp)
{
    VMCTLUSBEndpoint *s = VMCTL_USB_ENDPOINT(dev);
    uint64_t (*open_usb)(char *, char *, char *, uint32_t);
    char message[1024] = { 0 };
    if (!s->library || !s->config || !s->socket) {
        error_setg(errp, "vmctl-usb-endpoint requires library, config and socket");
        return;
    }
    GModule *module = g_module_open(s->library, G_MODULE_BIND_LOCAL);
    if (!module) {
        error_setg(errp, "load USB endpoint library: %s", g_module_error());
        return;
    }
    if (!g_module_symbol(module, "VMDeviceOpenUSB1", (gpointer *)&open_usb) ||
        !g_module_symbol(module, "VMDeviceCloseUSB1", (gpointer *)&s->close)) {
        error_setg(errp, "device library lacks USB endpoint ABI 1: %s", g_module_error());
        g_module_close(module);
        return;
    }
    g_module_make_resident(module);
    g_module_close(module);
    s->handle = open_usb(s->config, s->socket, message, sizeof(message));
    if (!s->handle) {
        error_setg(errp, "open USB endpoint: %.*s", (int)sizeof(message), message);
    }
}

static void vmctl_usb_unrealize(DeviceState *dev)
{
    VMCTLUSBEndpoint *s = VMCTL_USB_ENDPOINT(dev);
    if (s->handle) {
        s->close(s->handle);
        s->handle = 0;
    }
}

static const Property vmctl_usb_props[] = {
    DEFINE_PROP_STRING("library", VMCTLUSBEndpoint, library),
    DEFINE_PROP_STRING("config", VMCTLUSBEndpoint, config),
    DEFINE_PROP_STRING("socket", VMCTLUSBEndpoint, socket),
};

static const VMStateDescription vmctl_usb_vmstate = {
    .name = TYPE_VMCTL_USB_ENDPOINT,
    .unmigratable = true,
};

static void vmctl_usb_class_init(ObjectClass *klass, const void *data)
{
    DeviceClass *dc = DEVICE_CLASS(klass);
    dc->realize = vmctl_usb_realize;
    dc->unrealize = vmctl_usb_unrealize;
    dc->vmsd = &vmctl_usb_vmstate;
    dc->hotpluggable = false;
    device_class_set_props(dc, vmctl_usb_props);
}

static const TypeInfo vmctl_usb_info = {
    .name = TYPE_VMCTL_USB_ENDPOINT,
    .parent = TYPE_DEVICE,
    .instance_size = sizeof(VMCTLUSBEndpoint),
    .class_init = vmctl_usb_class_init,
};


/* Native ABI 2 with synchronous I2C target callbacks. The device package
 * owns the register protocol and its per-attachment state. */
#define TYPE_VMCTL_I2C "vmctl-i2c-target"
OBJECT_DECLARE_SIMPLE_TYPE(VMCTLI2C, VMCTL_I2C)

struct VMCTLI2C {
    I2CSlave parent_obj;
    char *library, *config;
    uint64_t handle;
    uint32_t (*transfer)(uint64_t, uint32_t, uint8_t);
    uint32_t (*reply)(uint64_t, uint8_t *, uint8_t *, uint32_t);
    I2CBus *bus;
    QEMUBH *reply_bh;
    uint8_t dest, data[255];
    unsigned len, pos;
    bool started;
    void (*close)(uint64_t);
    void (*reset)(uint64_t);
};

enum {
    VMCTL_I2C_START_WRITE, VMCTL_I2C_START_READ, VMCTL_I2C_WRITE,
    VMCTL_I2C_READ, VMCTL_I2C_NACK, VMCTL_I2C_STOP,
};

/* The ASPEED target ACKs the address and each byte asynchronously. */
static void vmctl_i2c_send_reply(void *opaque)
{
    VMCTLI2C *s = opaque;
    if (!s->started) {
        if (!i2c_start_send_async(s->bus, s->dest)) {
            s->started = true;
            return;
        }
    } else {
        if (s->pos < s->len && !i2c_send_async(s->bus, s->data[s->pos++])) {
            return;
        }
        i2c_end_transfer(s->bus);
    }
    s->started = false;
    s->len = 0;
    i2c_bus_release(s->bus);
}

static void vmctl_i2c_cancel_reply(VMCTLI2C *s)
{
    I2CPendingMaster *node;
    if (!s->len) {
        return;
    }
    QSIMPLEQ_FOREACH(node, &s->bus->pending_masters, entry) {
        if (node->bh == s->reply_bh) {
            QSIMPLEQ_REMOVE(&s->bus->pending_masters, node, I2CPendingMaster, entry);
            g_free(node);
            break;
        }
    }
    if (s->bus->bh == s->reply_bh) {
        if (s->started) {
            i2c_end_transfer(s->bus);
        }
        i2c_bus_release(s->bus);
    }
    qemu_bh_cancel(s->reply_bh);
    s->started = false;
    s->len = 0;
}

static int vmctl_i2c_event(I2CSlave *dev, enum i2c_event event)
{
    VMCTLI2C *s = VMCTL_I2C(dev);
    switch (event) {
    case I2C_START_SEND:
        return s->transfer(s->handle, VMCTL_I2C_START_WRITE, 0);
    case I2C_START_RECV:
        return s->transfer(s->handle, VMCTL_I2C_START_READ, 0);
    case I2C_NACK:
        return s->transfer(s->handle, VMCTL_I2C_NACK, 0);
    case I2C_FINISH:
        s->transfer(s->handle, VMCTL_I2C_STOP, 0);
        if (s->reply && !s->len) {
            unsigned len = s->reply(s->handle, &s->dest, s->data, sizeof(s->data));
            if (len && len <= sizeof(s->data) && s->dest < 128 &&
                s->dest != dev->address && s->dest != 0) {
                s->len = len;
                s->pos = 0;
                i2c_bus_master(s->bus, s->reply_bh);
            }
        }
        return 0;
    default:
        return 1;
    }
}

static int vmctl_i2c_send(I2CSlave *dev, uint8_t value)
{
    VMCTLI2C *s = VMCTL_I2C(dev);
    return s->transfer(s->handle, VMCTL_I2C_WRITE, value);
}

static uint8_t vmctl_i2c_recv(I2CSlave *dev)
{
    VMCTLI2C *s = VMCTL_I2C(dev);
    return s->transfer(s->handle, VMCTL_I2C_READ, 0);
}

static void vmctl_i2c_realize(DeviceState *dev, Error **errp)
{
    VMCTLI2C *s = VMCTL_I2C(dev);
    uint64_t (*open_device)(char *, char *, uint32_t);
    char message[1024] = { 0 };
    if (!s->library || !s->config) {
        error_setg(errp, "vmctl-i2c-target requires library and config");
        return;
    }
    GModule *module = g_module_open(s->library, G_MODULE_BIND_LOCAL);
    if (!module) {
        error_setg(errp, "load I2C target library: %s", g_module_error());
        return;
    }
    if (!g_module_symbol(module, "VMDeviceOpen", (gpointer *)&open_device) ||
        !g_module_symbol(module, "VMDeviceI2CTransfer1", (gpointer *)&s->transfer) ||
        !g_module_symbol(module, "VMDeviceReset", (gpointer *)&s->reset) ||
        !g_module_symbol(module, "VMDeviceClose", (gpointer *)&s->close)) {
        error_setg(errp, "device library lacks native I2C target ABI: %s", g_module_error());
        g_module_close(module);
        return;
    }
    g_module_symbol(module, "VMDeviceI2CReply1", (gpointer *)&s->reply);
    g_module_make_resident(module);
    g_module_close(module);
    s->handle = open_device(s->config, message, sizeof(message));
    if (!s->handle) {
        error_setg(errp, "open I2C target: %.*s", (int)sizeof(message), message);
    } else if (s->reply) {
        s->bus = I2C_BUS(qdev_get_parent_bus(dev));
        s->reply_bh = qemu_bh_new(vmctl_i2c_send_reply, s);
    }
}

static void vmctl_i2c_unrealize(DeviceState *dev)
{
    VMCTLI2C *s = VMCTL_I2C(dev);
    if (s->handle) {
        vmctl_i2c_cancel_reply(s);
        if (s->reply_bh) {
            qemu_bh_delete(s->reply_bh);
        }
        s->close(s->handle);
        s->handle = 0;
    }
}

static void vmctl_i2c_reset(DeviceState *dev)
{
    VMCTLI2C *s = VMCTL_I2C(dev);
    if (s->handle) {
        vmctl_i2c_cancel_reply(s);
        s->reset(s->handle);
    }
}

static const Property vmctl_i2c_props[] = {
    DEFINE_PROP_STRING("library", VMCTLI2C, library),
    DEFINE_PROP_STRING("config", VMCTLI2C, config),
};

static const VMStateDescription vmctl_i2c_vmstate = {
    .name = TYPE_VMCTL_I2C,
    .unmigratable = true,
};

static void vmctl_i2c_class_init(ObjectClass *klass, const void *data)
{
    DeviceClass *dc = DEVICE_CLASS(klass);
    I2CSlaveClass *ic = I2C_SLAVE_CLASS(klass);
    dc->realize = vmctl_i2c_realize;
    dc->unrealize = vmctl_i2c_unrealize;
    dc->vmsd = &vmctl_i2c_vmstate;
    dc->hotpluggable = false;
    device_class_set_legacy_reset(dc, vmctl_i2c_reset);
    device_class_set_props(dc, vmctl_i2c_props);
    ic->send = vmctl_i2c_send;
    ic->recv = vmctl_i2c_recv;
    ic->event = vmctl_i2c_event;
}

static const TypeInfo vmctl_i2c_info = {
    .name = TYPE_VMCTL_I2C,
    .parent = TYPE_I2C_SLAVE,
    .instance_size = sizeof(VMCTLI2C),
    .class_init = vmctl_i2c_class_init,
};

static void vmctl_register(void)
{
    type_register_static(&vmctl_info);
    type_register_static(&vmctl_vf_info);
    type_register_static(&vmctl_usb_info);
    type_register_static(&vmctl_i2c_info);
}
type_init(vmctl_register)
