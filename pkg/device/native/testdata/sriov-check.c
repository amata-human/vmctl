/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <assert.h>
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

typedef uint32_t (*dma_fn)(uintptr_t, uint64_t, void *, uint32_t, uint32_t);
static uint32_t transfer(uintptr_t owner, uint64_t address, void *buffer,
                         uint32_t length, uint32_t write)
{
    assert(address == 0 && length == 8 && !write);
    uint64_t value = owner;
    memcpy(buffer, &value, 8);
    return 0;
}
int main(int argc, char **argv)
{
    assert(argc == 3);
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr, "%s\n", dlerror()); return 1; }
    uint64_t (*open_pf)(char *, dma_fn, uintptr_t, char *, uint32_t) = dlsym(library, "VMDeviceOpenDMA");
    uint64_t (*open_vf)(uint64_t, uint16_t, dma_fn, uintptr_t, char *, uint32_t) = dlsym(library, "VMDeviceOpenVF");
    uint64_t (*read_device)(uint64_t, uint32_t, uint64_t, uint32_t) = dlsym(library, "VMDeviceRead");
    void (*write_device)(uint64_t, uint32_t, uint64_t, uint64_t, uint32_t) = dlsym(library, "VMDeviceWrite");
    uint32_t (*ready)(uint64_t) = dlsym(library, "VMDeviceReady");
    uint16_t (*capacity)(uint64_t) = dlsym(library, "VMDeviceVFCapacity");
    void (*reset)(uint64_t) = dlsym(library, "VMDeviceReset");
    void (*close_device)(uint64_t) = dlsym(library, "VMDeviceClose");
    uint64_t (*read_vendor)(uint64_t,uint64_t,uint32_t) = dlsym(library, "VMDeviceReadPCIVendor");
    assert(read_vendor);
    assert(open_pf && open_vf && read_device && write_device && ready && capacity && reset && close_device);
    char message[1024] = {0};
    uint64_t pf = open_pf(argv[2], transfer, 100, message, sizeof(message));
    if (!pf) { fprintf(stderr, "%s\n", message); return 1; }
    assert(!ready(pf) && capacity(pf) == 0);
    assert(!open_vf(pf, 0, transfer, 200, message, sizeof(message)));
    write_device(pf, 0, 8, 1, 8);
    assert(ready(pf) && capacity(pf) == 2);
    write_device(pf, 0, 16, 1, 8);
    assert(capacity(pf) == 2); /* Remains fixed until reset. */
    uint64_t a = open_vf(pf, 0, transfer, 200, message, sizeof(message));
    uint64_t b = open_vf(pf, 1, transfer, 300, message, sizeof(message));
    assert(a && b && a != b);
    assert(read_vendor(pf, 0, 4) == UINT64_C(0xaa000000));
    assert(read_vendor(a, 0, 4) == 0 && read_vendor(b, 0, 4) == 0);
    assert(read_device(pf, 0, 0, 8) == 100);
    assert(read_device(a, 0, 0, 8) == 200);
    assert(read_device(b, 0, 0, 8) == 300);
    assert(!open_vf(pf, 0, transfer, 400, message, sizeof(message)));
    assert(!open_vf(pf, 2, transfer, 400, message, sizeof(message)));
    close_device(a);
    a = open_vf(pf, 0, transfer, 400, message, sizeof(message));
    assert(a && read_device(a, 0, 0, 8) == 400);
    assert(read_device(b, 0, 0, 8) == 300);
    close_device(a);
    close_device(b);
    reset(pf);
    assert(!ready(pf));
    write_device(pf, 0, 8, 1, 8);
    assert(ready(pf) && capacity(pf) == 1);
    assert(!open_vf(pf, 1, transfer, 200, message, sizeof(message)));
    assert(!open_vf(pf, 0, NULL, 200, message, sizeof(message)));
    close_device(pf);
    return 0;
}
