/* SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT */
#include <assert.h>
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
int main(int argc, char **argv)
{
    assert(argc == 3);
    void *lib = dlopen(argv[1], RTLD_NOW);
    assert(lib);
    uint64_t (*open_device)(char *, char *, uint32_t) = dlsym(lib, "VMDeviceOpen");
    void (*close_device)(uint64_t) = dlsym(lib, "VMDeviceClose");
    uint32_t (*transfer)(uint64_t, uint32_t, uint8_t) = dlsym(lib, "VMDeviceI2CTransfer1");
    assert(open_device && close_device && transfer);
    char error[1024] = {0};
    uint64_t h = open_device(argv[2], error, sizeof(error));
    if (!h) { fprintf(stderr, "%s\n", error); return 1; }
    assert(transfer(h, 0, 0) == 0);    /* START write */
    assert(transfer(h, 2, 8) == 1);    /* unsupported register NACK */
    assert(transfer(h, 2, 2) == 0);    /* select register 2 */
    assert(transfer(h, 1, 0) == 0);    /* repeated START read */
    assert(transfer(h, 3, 0) == 'C');
    assert(transfer(h, 3, 0) == 'D');
    assert(transfer(h, 4, 0) == 0);    /* controller NACK */
    assert(transfer(h, 5, 0) == 0);    /* STOP */
    assert(transfer(h, 1, 0) == 1);
    uint32_t (*reply)(uint64_t, uint8_t *, uint8_t *, uint32_t) = dlsym(lib, "VMDeviceI2CReply1");
    uint8_t dest = 0, bytes[2] = {0};
    assert(reply);
    /* Rejected replies must leave caller-owned output untouched. */
    dest = 0xa5;
    bytes[0] = bytes[1] = 0xa5;
    assert(reply(h, NULL, bytes, sizeof(bytes)) == 0);
    assert(reply(h, &dest, NULL, sizeof(bytes)) == 0);
    assert(reply(h, &dest, bytes, 0) == 0);
    assert(reply(h, &dest, bytes, 1) == 0);
    assert(dest == 0xa5 && bytes[0] == 0xa5 && bytes[1] == 0xa5);
    assert(reply(h, &dest, bytes, sizeof(bytes)) == 2);
    assert(dest == 0x10 && bytes[0] == 'A' && bytes[1] == 4);
    close_device(h);
    return 0;
}
