/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>

#define LOAD(name, type) api[i].name = (type)dlsym(library, #name); \
    if (!api[i].name) { fprintf(stderr, "missing %s: %s\n", #name, dlerror()); return 1; }
typedef uint32_t (*abi_fn)(void);
typedef uint64_t (*open_fn)(char *, char *, uint32_t);
typedef uint64_t (*read_fn)(uint64_t, uint32_t, uint64_t, uint32_t);
typedef void (*write_fn)(uint64_t, uint32_t, uint64_t, uint64_t, uint32_t);
typedef void (*handle_fn)(uint64_t);
typedef uint32_t (*irq_fn)(uint64_t);

struct device_api {
    abi_fn VMDeviceABI;
    open_fn VMDeviceOpen;
    read_fn VMDeviceRead;
    write_fn VMDeviceWrite;
    handle_fn VMDeviceReset, VMDeviceClose;
    irq_fn VMDeviceIRQ;
};

int main(int argc, char **argv)
{
    if (argc != 4) { return 2; }
    struct device_api api[2];
    uint64_t handle[2];
    for (int i = 0; i < 2; i++) {
        void *library = dlopen(argv[i + 1], RTLD_NOW | RTLD_LOCAL);
        if (!library) { fprintf(stderr, "load: %s\n", dlerror()); return 1; }
        LOAD(VMDeviceABI, abi_fn);
        LOAD(VMDeviceOpen, open_fn);
        LOAD(VMDeviceRead, read_fn);
        LOAD(VMDeviceWrite, write_fn);
        LOAD(VMDeviceReset, handle_fn);
        LOAD(VMDeviceIRQ, irq_fn);
        LOAD(VMDeviceClose, handle_fn);
        if (api[i].VMDeviceABI() != 2) { return 3; }
        char error[1024] = {0};
        handle[i] = api[i].VMDeviceOpen(argv[3], error, sizeof(error));
        if (!handle[i]) { fprintf(stderr, "open %d: %s\n", i, error); return 1; }
    }
    api[0].VMDeviceWrite(handle[0], 0, 0, UINT64_C(0x123456789abcdef0), 8);
    if (api[0].VMDeviceRead(handle[0], 0, 0, 8) != UINT64_C(0x123456789abcdef0) || !api[0].VMDeviceIRQ(handle[0])) { return 4; }
    if (api[1].VMDeviceRead(handle[1], 0, 0, 8) != 0 || api[1].VMDeviceIRQ(handle[1])) { return 5; }
    api[0].VMDeviceWrite(handle[0], 1, 0, 123, 8);
    api[0].VMDeviceWrite(handle[0], 5, 0, 789, 8);
    if (api[0].VMDeviceRead(handle[0], 0, 0, 8) != UINT64_C(0x123456789abcdef0) ||
        api[0].VMDeviceRead(handle[0], 1, 0, 8) != 123 ||
        api[0].VMDeviceRead(handle[0], 5, 0, 8) != 789 ||
        api[1].VMDeviceRead(handle[1], 1, 0, 8) != 0) { return 9; }
    api[1].VMDeviceWrite(handle[1], 0, 0, 456, 8);
    api[0].VMDeviceReset(handle[0]);
    if (api[0].VMDeviceRead(handle[0], 0, 0, 8) != 0 || api[0].VMDeviceIRQ(handle[0])) { return 6; }
    if (api[1].VMDeviceRead(handle[1], 0, 0, 8) != 456 || !api[1].VMDeviceIRQ(handle[1])) { return 7; }
    for (uint32_t bar = 0; bar < 6; bar++) {
        if (api[0].VMDeviceRead(handle[0], bar, 0, 8) != 0) { return 10; }
    }
    api[0].VMDeviceClose(handle[0]);
    api[1].VMDeviceWrite(handle[1], 0, 0, 789, 8);
    if (api[1].VMDeviceRead(handle[1], 0, 0, 8) != 789 || !api[1].VMDeviceIRQ(handle[1])) { return 8; }
    api[1].VMDeviceClose(handle[1]);
    /* Go shared libraries remain resident until process exit, as in QEMU. */
    puts("native ABI callbacks passed");
    return 0;
}
