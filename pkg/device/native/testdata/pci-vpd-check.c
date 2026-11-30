/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <assert.h>
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

int main(int argc, char **argv)
{
    assert(argc == 3);
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) {
        fprintf(stderr, "%s\n", dlerror());
        return 1;
    }
    uint32_t (*abi)(void) = dlsym(library, "VMDeviceABI");
    uint64_t (*open)(char *, char *, uint32_t) = dlsym(library, "VMDeviceOpen");
    uint32_t (*vpd)(uint64_t, uint32_t) = dlsym(library, "VMDeviceReadPCIVPD");
    uint64_t (*read)(uint64_t, uint32_t, uint64_t, uint32_t) = dlsym(library, "VMDeviceRead");
    void (*write)(uint64_t, uint32_t, uint64_t, uint64_t, uint32_t) = dlsym(library, "VMDeviceWrite");
    void (*reset)(uint64_t) = dlsym(library, "VMDeviceReset");
    void (*close)(uint64_t) = dlsym(library, "VMDeviceClose");
    assert(abi && open && vpd && read && write && reset && close && abi() == 2);
    char error[1024] = {0};
    uint64_t first = open(argv[2], error, sizeof(error));
    uint64_t second = open(argv[2], error, sizeof(error));
    if (!first || !second) {
        fprintf(stderr, "open: %s\n", error);
        return 1;
    }
    uint8_t bytes[64], checksum = 0;
    for (uint32_t offset = 0; offset < sizeof(bytes); offset += 4) {
        uint32_t value = vpd(first, offset);
        assert(value == vpd(second, offset));
        for (unsigned i = 0; i < 4; i++) {
            bytes[offset + i] = value >> (8 * i);
        }
    }
    assert(bytes[0] == 0x82 && bytes[11] == 0x90 && bytes[40] == 0x78);
    assert(memcmp(bytes + 17, "PART0001", 8) == 0);
    assert(memcmp(bytes + 28, "SERIAL01", 8) == 0);
    for (unsigned i = 0; i < 40; i++) {
        checksum += bytes[i];
    }
    assert(checksum == 0);
    assert(vpd(first, 1) == UINT32_MAX && vpd(first, 64) == UINT32_MAX);
    assert(vpd(first, UINT32_MAX - 3) == UINT32_MAX);
    write(first, 0, 0, 42, 4);
    assert(read(first, 0, 0, 4) == 42 && read(second, 0, 0, 4) == 0);
    reset(first);
    assert(read(first, 0, 0, 4) == 0);
    assert(vpd(first, 28) == 0x49524553);
    close(first);
    assert(vpd(second, 28) == 0x49524553);
    close(second);
    return 0;
}
