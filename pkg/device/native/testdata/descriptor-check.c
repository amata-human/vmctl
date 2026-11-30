/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

typedef uint64_t (*open_fn)(char *, char *, uint32_t);
typedef void (*close_fn)(uint64_t);

int main(int argc, char **argv)
{
    if (argc != 5) { return 2; }
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr, "%s\n", dlerror()); return 1; }
    open_fn open_device = (open_fn)dlsym(library, "VMDeviceOpen");
    close_fn close_device = (close_fn)dlsym(library, "VMDeviceClose");
    if (!open_device || !close_device) { return 3; }
    char message[1024] = {0};
    uint64_t handle = open_device(argv[2], message, sizeof(message));
    if (handle) {
        close_device(handle);
        fprintf(stderr, "device accepted a missing or mismatched interface\n");
        return 4;
    }
    if (strcmp(message, argv[4])) {
        fprintf(stderr, "unexpected diagnostic: %s\n", message);
        return 5;
    }
    handle = open_device(argv[3], message, sizeof(message));
    if (!handle) { fprintf(stderr, "valid retry failed: %s\n", message); return 6; }
    close_device(handle);
    return 0;
}
