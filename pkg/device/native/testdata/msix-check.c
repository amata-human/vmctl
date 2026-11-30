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
    void (*write_device)(uint64_t,uint32_t,uint64_t,uint64_t,uint32_t) = dlsym(library, "VMDeviceWrite");
    uint64_t (*pending)(uint64_t) = dlsym(library, "VMDeviceMSIXPending");
    void (*reset)(uint64_t) = dlsym(library, "VMDeviceReset");
    void (*close_device)(uint64_t) = dlsym(library, "VMDeviceClose");
    assert(open_device && write_device && pending && reset && close_device);
    char message[1024] = {0};
    uint64_t a = open_device(argv[2], message, sizeof(message));
    if (!a) { fprintf(stderr, "%s\n", message); return 1; }
    uint64_t b = open_device(argv[2], message, sizeof(message));
    assert(b && a != b);
    const uint64_t vectors = (UINT64_C(1) << 63) | 5;
    write_device(a, 0, 0, vectors, 8);
    assert(pending(b) == 0);
    assert(pending(a) == vectors);
    assert(pending(a) == 0);
    write_device(a, 0, 0, vectors, 8);
    reset(a);
    assert(pending(a) == 0);
    close_device(a);
    write_device(b, 0, 0, 2, 8);
    assert(pending(b) == 2);
    close_device(b);
    return 0;
}
