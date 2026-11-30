/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

typedef uint32_t (*transfer_fn)(uintptr_t, uint64_t, void *, uint32_t, uint32_t);
typedef uint64_t (*open_fn)(char *, char *, uint32_t);
typedef uint64_t (*open_dma_fn)(char *, transfer_fn, uintptr_t, char *, uint32_t);
typedef uint64_t (*read_fn)(uint64_t, uint32_t, uint64_t, uint32_t);
typedef void (*write_fn)(uint64_t, uint32_t, uint64_t, uint64_t, uint32_t);
typedef void (*handle_fn)(uint64_t);
typedef uint32_t (*irq_fn)(uint64_t);

typedef struct Memory { unsigned char bytes[128]; unsigned calls; } Memory;
static __thread Memory *active;

static uint32_t transfer(uintptr_t opaque, uint64_t address, void *buffer,
                         uint32_t length, uint32_t write)
{
    Memory *memory = (Memory *)opaque;
    if (active != memory) { return 2; }
    memory->calls++;
    if (!length) { return 0; }
    if (address > sizeof(memory->bytes) || length > sizeof(memory->bytes) - address) { return 8; }
    if (write) { memcpy(memory->bytes + address, buffer, length); }
    else { memcpy(buffer, memory->bytes + address, length); }
    return 0;
}

#define LOAD(symbol, type) type symbol = (type)dlsym(library, #symbol); \
    if (!symbol) { fprintf(stderr, "missing %s\n", #symbol); return 1; }
#define CHECK(condition) do { if (!(condition)) { \
    fprintf(stderr, "DMA assertion at line %d: %s\n", __LINE__, #condition); return 1; } } while (0)

int main(int argc, char **argv)
{
    if (argc != 3) { return 2; }
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr, "%s\n", dlerror()); return 1; }
    LOAD(VMDeviceOpen, open_fn);
    LOAD(VMDeviceOpenDMA, open_dma_fn);
    LOAD(VMDeviceRead, read_fn);
    LOAD(VMDeviceWrite, write_fn);
    LOAD(VMDeviceReset, handle_fn);
    LOAD(VMDeviceIRQ, irq_fn);
    LOAD(VMDeviceClose, handle_fn);
    char message[1024] = {0};
    CHECK(!VMDeviceOpen(argv[2], message, sizeof(message)) && strstr(message, "native device cannot access guest memory"));
    CHECK(!VMDeviceOpenDMA(argv[2], NULL, 0, message, sizeof(message)) && strstr(message, "native device cannot access guest memory"));
    Memory a = {0}, b = {0};
    uint64_t first = VMDeviceOpenDMA(argv[2], transfer, (uintptr_t)&a, message, sizeof(message));
    uint64_t second = VMDeviceOpenDMA(argv[2], transfer, (uintptr_t)&b, message, sizeof(message));
    if (!first || !second) { fprintf(stderr, "%s\n", message); return 1; }
    active = &a;
    VMDeviceWrite(first, 0, 0, UINT64_C(0x123456789abcdef0), 8);
    CHECK(VMDeviceRead(first, 0, 0, 8) == UINT64_C(0x123456789abcdef0));
    CHECK(VMDeviceIRQ(first));
    VMDeviceWrite(first, 0, 8, 0, 8);  /* unmapped address */
    VMDeviceWrite(first, 0, 16, 0, 8); /* worker */
    VMDeviceWrite(first, 0, 24, 0, 8); /* address overflow */
    VMDeviceWrite(first, 0, 32, 0, 8); /* oversized transfer */
    VMDeviceWrite(first, 0, 40, 0, 8); /* empty buffers */
    CHECK(a.calls == 6);
    active = &b;
    CHECK(VMDeviceRead(second, 0, 0, 8) == 0);
    VMDeviceWrite(second, 0, 48, 0, 8); /* foreign capability */
    VMDeviceWrite(second, 0, 0, 456, 8);
    active = &a;
    CHECK(VMDeviceRead(first, 0, 0, 8) == UINT64_C(0x123456789abcdef0));
    VMDeviceReset(first);
    CHECK(!VMDeviceIRQ(first));
    active = NULL;
    VMDeviceWrite(first, 0, 56, 0, 8); /* no callback */
    VMDeviceClose(first);
    active = &a;
    unsigned closed_calls = a.calls;
    VMDeviceWrite(second, 0, 48, 0, 8); /* closed capability, even with its old context active */
    CHECK(a.calls == closed_calls);
    active = &b;
    CHECK(VMDeviceRead(second, 0, 0, 8) == 456);
    active = NULL;
    VMDeviceClose(second);
    CHECK(b.calls == 3);
    puts("native DMA copies, isolation, faults, bounds, thread and lifetime checks passed");
    return 0;
}
