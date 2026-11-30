/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <assert.h>
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
int main(int argc, char **argv) {
    assert(argc == 3);
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr, "%s\n", dlerror()); return 1; }
    uint64_t (*open_device)(char *, char *, uint32_t) = dlsym(library, "VMDeviceOpen");
    void (*write_vendor)(uint64_t,uint64_t,uint64_t,uint32_t) = dlsym(library, "VMDeviceWritePCIVendor");
    uint64_t (*read_vendor)(uint64_t,uint64_t,uint32_t) = dlsym(library, "VMDeviceReadPCIVendor");
    void (*reset)(uint64_t) = dlsym(library, "VMDeviceReset");
    void (*close_device)(uint64_t) = dlsym(library, "VMDeviceClose");
    assert(open_device && write_vendor && read_vendor && reset && close_device);
    char message[1024] = {0};
    uint64_t a = open_device(argv[2], message, sizeof(message));
    if (!a) { fprintf(stderr, "%s\n", message); return 1; }
    uint64_t b = open_device(argv[2], message, sizeof(message));
    assert(b && a != b);
    write_vendor(a, 4, UINT64_C(0x1abcdef01), 4);
    assert(read_vendor(a, 4, 4) == 0xabcdef01);
    assert(read_vendor(a, 6, 2) == 0xabcd);
    assert(read_vendor(b, 4, 4) == 0);
    write_vendor(a, 0, UINT32_MAX, 4);
    assert(read_vendor(a, 0, 4) == 0);
    write_vendor(a, 3, 0x1ff, 1);
    assert(read_vendor(a, 0, 4) == UINT32_C(0xff000000));
    write_vendor(a, 24, 99, 4);
    assert(read_vendor(a, 24, 4) == 0);
    reset(a);
    assert(read_vendor(a, 4, 4) == 0);
    close_device(a);
    write_vendor(b, 4, 7, 4);
    assert(read_vendor(b, 4, 4) == 7);
    close_device(b);
    return 0;
}
