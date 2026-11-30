/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
/* Exercise the actual frontend callbacks without launching a hypervisor. */
#include "qemu/osdep.h"
#include "qemu/module.h"
#undef type_init
#define type_init(function)
#include "../vmctl-pci.c"

/* This fixture never requests a PCI function reset. */
void pci_device_reset(PCIDevice *dev) { abort(); }

QEMUBH *qemu_bh_new_full(QEMUBHFunc *cb, void *opaque, const char *name,
                         MemReentrancyGuard *guard) { abort(); }
MemTxResult address_space_rw(const AddressSpace *as, hwaddr addr, MemTxAttrs attrs,
                             void *buf, hwaddr len, bool is_write) { abort(); }
void warn_report(const char *fmt, ...) { abort(); }


/* No read apertures are installed in this callback-only fixture. */
void memory_region_del_subregion(MemoryRegion *parent, MemoryRegion *child) { abort(); }
void object_unparent(Object *object) { abort(); }

bool memory_region_init_rom_device(MemoryRegion *mr, Object *owner,
                                   const MemoryRegionOps *ops, void *opaque,
                                   const char *name, uint64_t size, Error **errp)
{ abort(); }
uint64_t memory_region_size(const MemoryRegion *mr) { abort(); }
void memory_region_enable_lockless_io(MemoryRegion *mr) { abort(); }
void *memory_region_get_ram_ptr(const MemoryRegion *mr) { abort(); }
void memory_region_add_subregion_overlap(MemoryRegion *parent, hwaddr offset,
                                         MemoryRegion *child, int priority) { abort(); }
void error_setg_internal(Error **errp, const char *src, int line,
                         const char *func, const char *fmt, ...) { abort(); }
static unsigned memory_queries;
static uint32_t query_memory(uint64_t handle, uint32_t index, uint32_t *bar,
                             uint64_t *offset, uint64_t *size)
{
    assert(handle == 1 && index == 0);
    memory_queries++;
    return 0;
}
static void bind_memory(uint64_t handle, uint32_t index, void *memory) { abort(); }

static VMCTLPCI *active;
static unsigned coalesced_ranges, coalesced_flushes;
static bool posted_eq, test_posted_uar;
static int64_t timer_deadline;
int64_t qemu_clock_get_ns(QEMUClockType type) { return 100000000; }
void timer_mod(QEMUTimer *timer, int64_t expire) { timer_deadline = expire; }
static MemoryRegion *coalesced_region;
void memory_region_add_coalescing(MemoryRegion *mr, hwaddr offset, uint64_t size)
{
    assert(mr == coalesced_region && coalesced_ranges < 64);
    assert(offset == ((uint64_t)coalesced_ranges << 20) +
           (test_posted_uar ? 0x2000 : 0x2040));
    assert(size == (test_posted_uar ? (UINT64_C(1) << 20) - 0x2000 : 12));
    coalesced_ranges++;
}
void qemu_flush_coalesced_mmio_buffer(void)
{
    assert(!DEVICE(active)->mem_reentrancy_guard.engaged_in_io);
    coalesced_flushes++;
    posted_eq = false;
}

static unsigned intx_calls, reset_calls, msix_resets, polls;
static uint64_t pending_bits, delivered;
static uint64_t high_delivered[3];
struct QEMUBH { bool scheduled; bool deleted; };
static unsigned events, failures, closes;
static bool continue_event, fail_event;
void qemu_bh_schedule(QEMUBH *bh) { assert(!bh->deleted); bh->scheduled = true; }
void qemu_bh_cancel(QEMUBH *bh) { bh->scheduled = false; }
void qemu_bh_delete(QEMUBH *bh) { assert(closes == 1); bh->deleted = true; }
void error_report(const char *format, ...) { failures++; }
uint16_t pcie_sriov_num_vfs(PCIDevice *dev) { return 0; }
void pci_default_write_config(PCIDevice *dev, uint32_t address,
                              uint32_t value, int length)
{
    for (unsigned i = 0; i < length; i++) {
        dev->config[address + i] = value >> (8 * i);
    }
}
static uint32_t event_model(uint64_t handle, char *message, uint32_t capacity)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    assert(!posted_eq);
    assert(DEVICE(active)->mem_reentrancy_guard.engaged_in_io);
    events++;
    if (continue_event) {
        continue_event = false;
        vmctl_notify((uintptr_t)active);
    }
    if (fail_event) {
        snprintf(message, capacity, "terminal event error");
        return 1;
    }
    return 0;
}
static void close_model(uint64_t handle)
{
    assert(handle == 1 && !active->event_bh->deleted);
    assert(!posted_eq);
    closes++;
}
static void dispatch(VMCTLPCI *s)
{
    if (s->event_bh->scheduled) {
        s->event_bh->scheduled = false;
        vmctl_dispatch_events(s);
        assert(!DEVICE(s)->mem_reentrancy_guard.engaged_in_io);
    }
}

Object *object_dynamic_cast_assert(Object *obj, const char *name,
                                  const char *file, int line, const char *func)
{
    return obj;
}

void pci_set_irq(PCIDevice *dev, int level)
{
    assert(dev->config[PCI_INTERRUPT_PIN] >= 1);
    assert(dev->config[PCI_INTERRUPT_PIN] <= 4);
    intx_calls++;
}

int msix_enabled(PCIDevice *dev)
{
    return pci_get_word(dev->config + dev->msix_cap + PCI_MSIX_FLAGS) & PCI_MSIX_FLAGS_ENABLE;
}

void pcie_sriov_pf_reset(PCIDevice *dev) { abort(); }

void msix_reset(PCIDevice *dev) { msix_resets++; }
void msix_notify(PCIDevice *dev, unsigned vector)
{
    assert(vector < 228);
    if (vector < 64) delivered |= UINT64_C(1) << vector;
    else high_delivered[vector / 64 - 1] |= UINT64_C(1) << (vector % 64);
}

static void reset_model(uint64_t handle)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    pending_bits = 0;
    assert(!posted_eq);
    reset_calls++;
}

static uint32_t irq_model(uint64_t handle)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    return 1;
}

static uint64_t pending_model(uint64_t handle)
{
    assert(handle == 1 && vmctl_dma_owner == active);
    polls++;
    uint64_t value = pending_bits;
    pending_bits = 0;
    return value;
}

static uint64_t pending_word_model(uint64_t handle, uint32_t word)
{
    assert(handle == 1 && word < 4);
    return UINT64_MAX;
}

static unsigned fused_reads, fused_writes, legacy_reads;
static uint64_t read_fused(uint64_t handle, uint32_t bar, uint64_t offset,
                           uint32_t size, uint64_t *pending, uint32_t words)
{
    assert(handle == 1 && bar == 1 && offset == 0x18 && size == 4);
    assert(words == 4 && vmctl_dma_owner == active);
    fused_reads++;
    pending[0] = 1;
    pending[3] = (UINT64_C(1) << 35) | (UINT64_C(1) << 36);
    return 0x456;
}
static void write_fused(uint64_t handle, uint32_t bar, uint64_t offset,
                        uint64_t value, uint32_t size, uint64_t *pending,
                        uint32_t words)
{
    assert(value == 0xbeef);
    read_fused(handle, bar, offset, size, pending, words);
    fused_reads--;
    fused_writes++;
}
static uint64_t read_legacy(uint64_t handle, uint32_t bar, uint64_t offset,
                            uint32_t size)
{
    legacy_reads++;
    return 0x123;
}

int main(void)
{
    /* QEMU realizes VF shells before opening their backend models. Never
     * enter cgo's handle table for a VF that has not been enabled yet. */
    VMCTLPCI deferred = { .bar_memory = query_memory, .bind_bar_memory = bind_memory };
    assert(vmctl_map_read_memory(&deferred, NULL));
    assert(memory_queries == 0);
    deferred.handle = 1;
    assert(vmctl_map_read_memory(&deferred, NULL));
    assert(memory_queries == 1);

    /* Table and pending bits must fit disjointly in the advertised VF BAR. */
    const unsigned vectors[] = {1, 64, 128, 129, 228, 256, 2048};
    for (unsigned i = 0; i < ARRAY_SIZE(vectors); i++) {
        uint64_t pba = vmctl_vf_msix_pba_offset(vectors[i]);
        uint64_t size = vmctl_vf_msix_bar_size(vectors[i]);
        assert(pba >= vectors[i] * PCI_MSIX_ENTRY_SIZE);
        assert((pba & 7) == 0);
        assert(pba + ((vectors[i] + 63) / 64) * 8 <= size);
        assert(size >= 4096 && (size & (size - 1)) == 0);
    }

    VMCTLPCI device = {0}, previous = {0};
    uint8_t config[PCI_CONFIG_SPACE_SIZE] = {0};
    device.parent_obj.config = config;
    device.parent_obj.msix_cap = 0x40;
    device.handle = 1;
    device.reset = reset_model;
    device.irq = irq_model;
    device.msix_pending = pending_model;
    device.no_intx = true;
    device.msix_vectors = 64;
    device.msix_initialized = true;
    active = &device;
    vmctl_dma_owner = &previous;
    vmctl_reset((DeviceState *)&device);
    assert(vmctl_dma_owner == &previous);
    assert(reset_calls == 1 && msix_resets == 1 && intx_calls == 0);

    vmctl_dma_owner = &device;
    pending_bits = UINT64_C(1) << 63 | 5;
    vmctl_update_irq(&device);
    assert(polls == 0 && pending_bits != 0); /* Disabled: do not consume. */
    pci_set_word(config + device.parent_obj.msix_cap + PCI_MSIX_FLAGS,
                 PCI_MSIX_FLAGS_ENABLE);
    vmctl_update_irq(&device);
    assert(polls == 1 && delivered == (UINT64_C(1) << 63 | 5));
    assert(pending_bits == 0 && intx_calls == 0);
    delivered = 0;
    device.msix_vectors = 2;
    pending_bits = UINT64_MAX;
    vmctl_update_irq(&device);
    assert(delivered == 3); /* Never dispatch undeclared vectors. */

    device.msix_vectors = 228;
    device.msix_pending_word = pending_word_model;
    vmctl_update_irq(&device);
    assert(high_delivered[0] == UINT64_MAX && high_delivered[1] == UINT64_MAX);
    assert(high_delivered[2] == ((UINT64_C(1) << 36) - 1));

    /* One model crossing captures read/write results and all IRQ words.
     * Delivery remains immediate, masks undeclared vectors, and restores DMA. */
    VMCTLBar bar = { .device = &device, .index = 1 };
    device.read_msix = read_fused;
    device.write_msix = write_fused;
    device.read = read_legacy;
    delivered = 0;
    memset(high_delivered, 0, sizeof(high_delivered));
    unsigned saved_polls = polls;
    vmctl_dma_owner = &previous;
    assert(vmctl_read(&bar, 0x18, 4) == 0x456);
    vmctl_write(&bar, 0x18, 0xbeef, 4);
    assert(fused_reads == 1 && fused_writes == 1 && legacy_reads == 0);
    assert(polls == saved_polls && delivered == 1);
    assert(high_delivered[2] == (UINT64_C(1) << 35));
    assert(vmctl_dma_owner == &previous);
    /* A mapped read aperture retains BAR-relative callback addresses and IRQ
     * delivery on writes, including the fused callback path. */
    VMCTLReadMemory aperture = { .bar = &bar, .offset = 0x10 };
    assert(vmctl_memory_read(&aperture, 8, 4) == 0x456);
    vmctl_memory_write(&aperture, 8, 0xbeef, 4);
    assert(fused_reads == 2 && fused_writes == 2 && legacy_reads == 0);
    assert(vmctl_dma_owner == &previous);
    pci_set_word(config + device.parent_obj.msix_cap + PCI_MSIX_FLAGS, 0);
    assert(vmctl_read(&bar, 0x18, 4) == 0x123);
    assert(fused_reads == 2 && legacy_reads == 1); /* Disabled: do not consume. */
    pci_set_word(config + device.parent_obj.msix_cap + PCI_MSIX_FLAGS,
                 PCI_MSIX_FLAGS_ENABLE);
    device.read_msix = NULL;
    device.write_msix = NULL;
    vmctl_dma_owner = &device;

    device.msix_vectors = 0;
    device.msix_initialized = false;
    vmctl_update_irq(&device);
    assert(intx_calls == 0); /* Polling-only device. */
    device.no_intx = false;
    config[PCI_INTERRUPT_PIN] = 1;
    vmctl_update_irq(&device);
    vmctl_reset((DeviceState *)&device);
    assert(intx_calls == 2 && reset_calls == 2 && msix_resets == 1);
    /* Worker notification only schedules; dispatch owns DMA and interrupts. */
    QEMUBH bh = {0};
    device.event_bh = &bh;
    device.events = true;
    device.handle_events = event_model;
    device.close = close_model;
    device.msix_vectors = 2;
    device.msix_initialized = true;
    device.no_intx = true;
    device.enumeration_ready = true;
    vmctl_dma_owner = &previous;
    delivered = 0;
    pending_bits = 1;
    continue_event = true;
    vmctl_notify((uintptr_t)&device);
    vmctl_notify((uintptr_t)&device);
    assert(events == 0 && delivered == 0 && vmctl_dma_owner == &previous);
    dispatch(&device);
    assert(events == 1 && delivered == 1 && vmctl_dma_owner == &previous);
    dispatch(&device);
    assert(events == 2 && !bh.scheduled); /* Continuation, then idle. */
    for (unsigned i = 0; i < 100; i++) dispatch(&device);
    assert(events == 2);

    pci_set_word(config + device.parent_obj.msix_cap + PCI_MSIX_FLAGS, 0);
    pending_bits = 2;
    delivered = 0;
    vmctl_notify((uintptr_t)&device);
    dispatch(&device);
    assert(pending_bits == 2 && delivered == 0);
    /* Enabling MSI-X releases a completion even with no new queue work. */
    vmctl_write_config(&device.parent_obj,
        device.parent_obj.msix_cap + PCI_MSIX_FLAGS, PCI_MSIX_FLAGS_ENABLE, 2);
    assert(bh.scheduled);
    dispatch(&device);
    assert(pending_bits == 0 && delivered == 2 && vmctl_dma_owner == &previous);

    /* Coalescing covers only the SF EQ doorbells and flushes before events. */
    device.vendor_id = 0x15b3;
    device.bar_sizes[2] = UINT64_C(64) << 20;
    coalesced_region = &device.bars[2].region;
    g_unsetenv("VM_NATIVE_MLX5_COALESCE_EQ");
    vmctl_coalesce_sf_eq(&device, 2);
    assert(coalesced_ranges == 0);
    g_setenv("VM_NATIVE_MLX5_COALESCE_EQ", "1", true);
    vmctl_coalesce_sf_eq(&device, 1);
    device.lockless = true;
    vmctl_coalesce_sf_eq(&device, 2);
    assert(coalesced_ranges == 0);
    device.lockless = false;
    vmctl_coalesce_sf_eq(&device, 2);
    assert(coalesced_ranges == 64 && device.coalesced_eq);
    posted_eq = true;
    vmctl_notify((uintptr_t)&device);
    dispatch(&device);
    assert(!posted_eq && coalesced_flushes == 1);

    /* Posting packet doorbells must still make progress with no subsequent
     * guest MMIO or incoming packet. The timer flushes outside the guard and
     * does not add an IRQ poll to event-driven devices. */
    g_setenv("VM_NATIVE_MLX5_COALESCE_UAR", "1", true);
    coalesced_ranges = 0;
    test_posted_uar = true;
    device.events = true;
    vmctl_coalesce_sf_eq(&device, 2);
    assert(coalesced_ranges == 64 && device.coalesced_uar);
    coalesced_ranges = 0;
    coalesced_region = &device.bars[0].region;
    device.bar_sizes[0] = UINT64_C(1) << 20;
    vmctl_coalesce_sf_eq(&device, 0);
    assert(coalesced_ranges == 1);
    posted_eq = true;
    unsigned timer_polls = polls;
    vmctl_poll(&device);
    assert(!posted_eq && timer_deadline == 101 && polls == timer_polls);
    assert(vmctl_dma_owner == &previous);
    g_unsetenv("VM_NATIVE_MLX5_COALESCE_UAR");

    /* Repeated MMIO notification requests share one pending IRQ callback.
     * The eventual callback consumes all pending bits with the right owner. */
    QEMUBH irq_bh = {0};
    device.irq_bh = &irq_bh;
    delivered = 0;
    pending_bits = 3;
    unsigned before_polls = polls;
    vmctl_dma_owner = &device;
    vmctl_request_irq(&device);
    vmctl_request_irq(&device);
    vmctl_dma_owner = &previous;
    assert(irq_bh.scheduled && polls == before_polls && delivered == 0);
    vmctl_deliver_irq(&device);
    assert(!irq_bh.scheduled && polls == before_polls + 1 && delivered == 3);
    assert(vmctl_dma_owner == &previous);
    pending_bits = 1;
    vmctl_request_irq(&device);
    assert(irq_bh.scheduled);
    vmctl_notify((uintptr_t)&device);
    posted_eq = true;
    vmctl_reset((DeviceState *)&device);
    assert(!posted_eq && !bh.scheduled && !irq_bh.scheduled && vmctl_dma_owner == &previous);
    fail_event = continue_event = true;
    vmctl_notify((uintptr_t)&device);
    dispatch(&device);
    assert(failures == 1 && device.events_failed && !bh.scheduled);
    vmctl_notify((uintptr_t)&device);
    dispatch(&device);
    assert(failures == 1);
    posted_eq = true;
    vmctl_close_model(&device);
    assert(closes == 1 && device.handle == 0 && !device.event_bh && bh.deleted);
    assert(!device.irq_bh && irq_bh.deleted);
    return 0;
}
