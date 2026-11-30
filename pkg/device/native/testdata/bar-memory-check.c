/* SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT */
#include <assert.h>
#include <stdint.h>
#include <stdlib.h>
#include <stdio.h>
#include <dlfcn.h>
#include <endian.h>
int main(int argc, char **argv) {
    assert(argc == 3);
    void *lib = dlopen(argv[1], RTLD_NOW); assert(lib);
#define LOAD(name, result, args) result (*name) args = dlsym(lib, #name); assert(name)
    LOAD(VMDeviceOpen, uint64_t, (char *, char *, uint32_t));
    LOAD(VMDeviceBARMemory, uint32_t, (uint64_t, uint32_t, uint32_t *, uint64_t *, uint64_t *));
    LOAD(VMDeviceBindBARMemory, void, (uint64_t, uint32_t, void *));
    LOAD(VMDeviceRead, uint64_t, (uint64_t, uint32_t, uint64_t, uint32_t));
    LOAD(VMDeviceWrite, void, (uint64_t, uint32_t, uint64_t, uint64_t, uint32_t));
    LOAD(VMDeviceReset, void, (uint64_t));
    LOAD(VMDeviceClose, void, (uint64_t));
    char error[4096] = {0};
    uint64_t handle = VMDeviceOpen(argv[2], error, sizeof(error));
    if (!handle) { fprintf(stderr, "%s\n", error); return 1; }
    uint32_t bar; uint64_t offset, size;
    assert(VMDeviceBARMemory(handle, 0, &bar, &offset, &size) == 1);
    assert(bar == 0 && offset == 4096 && size == 4096);
    assert(VMDeviceBARMemory(handle, 1, &bar, &offset, &size) == 0);
    uint32_t *memory = calloc(1, size); assert(memory);
    VMDeviceBindBARMemory(handle, 0, memory);
    assert(le32toh(memory[0]) == 0x12345678);
    VMDeviceWrite(handle, 0, 4096, 55, 4);
    assert(le32toh(memory[0]) == 56 && VMDeviceRead(handle, 0, 4096, 4) == 56);
    VMDeviceWrite(handle, 0, 4100, 99, 4);
    assert(memory[1] == 0);
    VMDeviceReset(handle);
    assert(le32toh(memory[0]) == 7);
    VMDeviceClose(handle);
    free(memory);
    return 0;
}
