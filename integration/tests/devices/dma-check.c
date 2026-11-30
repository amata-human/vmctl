/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 * Test-only guest module: allocate buffers with the kernel DMA API and drive
 * the membership fixture. No runtime guest driver is added to vmctl.
 */
#include <linux/dma-mapping.h>
#include <linux/io.h>
#include <linux/module.h>
#include <linux/pci.h>

#define LIMIT (1U << 20)
static unsigned int passed;
module_param(passed, uint, 0444);

static u64 copy_dma(void __iomem *bar, u64 src, u64 dst, u64 length)
{
    writeq(src, bar + 0x40);
    writeq(dst, bar + 0x48);
    writeq(length, bar + 0x50);
    writeq(1, bar + 0x58);
    return readq(bar + 0x60);
}

static int exercise(struct pci_dev *pdev)
{
    static const unsigned int sizes[] = {1, 17, 4096, 65537, LIMIT};
    void __iomem *bar;
    unsigned char *buffer;
    dma_addr_t address;
    unsigned int i, j;
    int result;

    result = pci_enable_device(pdev);
    if (result) { return result; }
    result = pci_request_region(pdev, 0, "vmctl-dma-check");
    if (result) { goto disable; }
    result = -ENOMEM;
    bar = pci_iomap(pdev, 0, 0);
    if (!bar) { goto release; }
    if (pdev->device == 0x11f3) {
        result = copy_dma(bar, 0, 0, 1) == 2 ? 0 : -EIO;
        goto unmap;
    }
    result = dma_set_mask_and_coherent(&pdev->dev, DMA_BIT_MASK(64));
    if (result) { goto unmap; }
    result = -ENOMEM;
    buffer = dma_alloc_coherent(&pdev->dev, 2 * LIMIT, &address, GFP_KERNEL);
    if (!buffer) { goto unmap; }
    result = -EIO;
    for (i = 0; i < LIMIT; i++) { buffer[i] = (i * 17 + pdev->device) & 255; }
    memset(buffer + LIMIT, 0, LIMIT);
    dma_wmb();
    pci_clear_master(pdev);
    if (copy_dma(bar, address, address + LIMIT, 17) != 1) { goto free; }
    if (memchr_inv(buffer + LIMIT, 0, LIMIT)) { goto free; }
    pci_set_master(pdev);
    writeq(2, bar + 0x58);
    if (readq(bar + 0x60)) { goto free; }
    for (j = 0; j < ARRAY_SIZE(sizes); j++) {
        memset(buffer + LIMIT, 0, LIMIT);
        dma_wmb();
        if (copy_dma(bar, address, address + LIMIT, sizes[j])) { goto free; }
        dma_rmb();
        if (memcmp(buffer, buffer + LIMIT, sizes[j])) { goto free; }
        if (memchr_inv(buffer + LIMIT + sizes[j], 0, LIMIT - sizes[j])) { goto free; }
    }
    /* The first rejected access must not corrupt the valid destination. */
    memset(buffer + LIMIT, 0, LIMIT);
    dma_wmb();
    if (copy_dma(bar, ~0ULL, address + LIMIT, 1) != 1 ||
        copy_dma(bar, ~0ULL, address + LIMIT, 2) != 1 ||
        copy_dma(bar, address, address + LIMIT, LIMIT + 1) != 1 ||
        copy_dma(bar, pci_resource_start(pdev, 0), address + LIMIT, 8) != 1) { goto free; }
    dma_rmb();
    if (memchr_inv(buffer + LIMIT, 0, LIMIT)) { goto free; }
    if (copy_dma(bar, address, ~0ULL, 1) != 1 ||
        copy_dma(bar, address, ~0ULL, 2) != 1 ||
        copy_dma(bar, address, pci_resource_start(pdev, 0), 8) != 1) { goto free; }
    /* Faults leave the instance usable, and disabling bus mastering applies
     * again after successful transfers. */
    pci_clear_master(pdev);
    if (copy_dma(bar, address, address + LIMIT, 17) != 1) { goto free; }
    pci_set_master(pdev);
    if (copy_dma(bar, address, address + LIMIT, 17)) { goto free; }
    dma_rmb();
    if (memcmp(buffer, buffer + LIMIT, 17)) { goto free; }
    result = 0;
free:
    pci_clear_master(pdev);
    dma_free_coherent(&pdev->dev, 2 * LIMIT, buffer, address);
unmap:
    pci_iounmap(pdev, bar);
release:
    pci_release_region(pdev, 0);
disable:
    pci_disable_device(pdev);
    return result;
}

static int __init dma_check_init(void)
{
    struct pci_dev *pdev = NULL;
    int result;
    while ((pdev = pci_get_device(0x1234, PCI_ANY_ID, pdev))) {
        if (pdev->device < 0x11f1 || pdev->device > 0x11f3) { continue; }
        if (pdev->driver) { result = -EBUSY; }
        else { result = exercise(pdev); }
        if (result) {
            pr_err("vmctl DMA check failed for %s: %d\n", pci_name(pdev), result);
            pci_dev_put(pdev);
            return result;
        }
        passed++;
        pr_info("vmctl DMA check passed for %s\n", pci_name(pdev));
    }
    return passed ? 0 : -ENODEV;
}
static void __exit dma_check_exit(void) {}
module_init(dma_check_init);
module_exit(dma_check_exit);
MODULE_LICENSE("Dual MIT/GPL");
