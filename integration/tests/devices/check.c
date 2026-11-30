/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 * Test-only PCI BAR and real guest INTx observer, using Linux uio_pci_generic.
 */
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>

static void fail(const char *message)
{
    fprintf(stderr, "%s: %s\n", message, strerror(errno));
    exit(1);
}

static void require(int condition, const char *message)
{
    if (!condition) {
        fprintf(stderr, "%s\n", message);
        exit(1);
    }
}

static int open_resource(const char *device, const char *resource, int flags)
{
    char path[4096];
    int length = snprintf(path, sizeof(path), "%s/%s", device, resource);
    require(length > 0 && (size_t)length < sizeof(path), "PCI resource path too long");
    int fd = open(path, flags | O_CLOEXEC);
    if (fd < 0) fail("open PCI resource");
    return fd;
}

static void enable_interrupt(int config)
{
    uint8_t command;
    if (pread(config, &command, 1, 5) != 1) fail("read PCI command");
    command &= ~4u; /* PCI_COMMAND_INTX_DISABLE, high byte. */
    if (pwrite(config, &command, 1, 5) != 1) fail("enable PCI INTx");
}

/* Expected interfaces are intentionally independent of the manifest/model. */
static void check_layout(const char *device)
{
    int config = open_resource(device, "config", O_RDONLY);
    uint8_t identity[12];
    if (pread(config, identity, sizeof(identity), 0) != sizeof(identity)) fail("read PCI identity");
    if (close(config) != 0) fail("close PCI config");
    require(identity[0] == 0x34 && identity[1] == 0x12 && identity[3] == 0x11,
            "wrong PCI vendor/device identity");
    unsigned count;
    uint64_t sizes[6] = {4096};
    switch (identity[2]) {
    case 0xf1:
        count = 1;
        require(identity[8] == 1 && identity[10] == 0x80 && identity[11] == 8,
                "wrong host class/revision");
        break;
    case 0xf2:
        count = 2; sizes[0] = 8192; sizes[1] = 4096;
        require(identity[8] == 2 && identity[10] == 0 && identity[11] == 2,
                "wrong DPU client class/revision");
        break;
    case 0xf3:
        count = 6;
        for (unsigned i = 0; i < count; i++) sizes[i] = 4096u << i;
        require(identity[8] == 3 && identity[10] == 0 && identity[11] == 0xff,
                "wrong server class/revision");
        break;
    default: require(0, "wrong membership PCI device ID"); return;
    }
    require(identity[9] == 0, "unexpected PCI programming interface");
    int resources_fd = open_resource(device, "resource", O_RDONLY);
    FILE *resources = fdopen(resources_fd, "r");
    if (!resources) fail("read PCI resource layout");
    volatile uint64_t *bars[6] = {0};
    for (unsigned i = 0; i < 6; i++) {
        unsigned long long start, end, flags;
        require(fscanf(resources, "%llx %llx %llx", &start, &end, &flags) == 3,
                "invalid PCI resource layout");
        if (i >= count) {
            require(start == 0 && end == 0 && flags == 0, "undeclared BAR exposed");
            continue;
        }
        require(start != 0 && end - start + 1 == sizes[i], "wrong BAR size");
        require((flags & 0x200) != 0 && (flags & 0x100) == 0, "BAR is not memory");
        char name[32];
        int length = snprintf(name, sizeof(name), "resource%u", i);
        require(length > 0 && (size_t)length < sizeof(name), "invalid resource name");
        int fd = open_resource(device, name, O_RDWR);
        bars[i] = mmap(NULL, sizes[i], PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
        if (bars[i] == MAP_FAILED) fail("map test BAR");
        if (close(fd) != 0) fail("close BAR descriptor");
        bars[i][4] = 0x12340000 + i;
        bars[i][sizes[i]/8 - 1] = 0x56780000 + i;
    }
    if (fclose(resources) != 0) fail("close PCI resource layout");
    for (unsigned i = 0; i < count; i++) {
        require(bars[i][4] == 0x12340000 + i, "BAR writes aliased another BAR");
        require(bars[i][sizes[i]/8 - 1] == 0x56780000 + i, "BAR end offset was misrouted");
        if (munmap((void *)bars[i], sizes[i]) != 0) fail("unmap test BAR");
    }
    printf("PCI identity and %u independent BARs verified\n", count);
}

int main(int argc, char **argv)
{
    require(argc == 6 || argc == 7, "usage: doorbell-check PCI-SYSFS UIO-DEVICE OPERATION READY-FILE BAR [single|regions]");
    if (strcmp(argv[3], "layout") == 0) {
        check_layout(argv[1]);
        return 0;
    }
    require(strlen(argv[5]) == 1 && argv[5][0] >= '0' && argv[5][0] <= '5', "invalid doorbell BAR");
    char resource_name[] = "resource0";
    resource_name[8] = argv[5][0];
    int resource = open_resource(argv[1], resource_name, O_RDWR);
    volatile uint64_t *bar = mmap(NULL, 4096, PROT_READ | PROT_WRITE, MAP_SHARED, resource, 0);
    if (bar == MAP_FAILED) fail("map doorbell BAR");
    if (close(resource) != 0) fail("close doorbell BAR descriptor");

    const char *layout = argc == 7 ? argv[6] : "single";
    volatile uint64_t *receive = bar + 1;
    void *second_bar = MAP_FAILED;
    if (strcmp(layout, "regions") == 0) {
        resource = open_resource(argv[1], "resource1", O_RDWR);
        second_bar = mmap(NULL, 8192, PROT_READ | PROT_WRITE, MAP_SHARED, resource, 0);
        if (second_bar == MAP_FAILED) fail("map BAR1");
        if (close(resource) != 0) fail("close BAR1 descriptor");
        receive = second_bar;
        int config = open_resource(argv[1], "config", O_RDWR);
        uint8_t identity[4];
        if (pread(config, identity, sizeof(identity), 8) != sizeof(identity)) fail("read PCI identity");
        require(identity[0] == 2 && identity[2] == 1 && identity[3] == 8,
                "ABI 2 PCI class or revision does not match its descriptor");
        if (close(config) != 0) fail("close PCI identity descriptor");
    } else {
        require(strcmp(layout, "single") == 0, "unknown register layout");
    }

    if (strcmp(argv[3], "send") == 0) {
        unsigned attempt;
        for (attempt = 0; attempt < 200; attempt++) {
            bar[0] = 1;
            if (bar[0] == 1) break;
            if (usleep(100000) != 0) fail("wait for peer");
        }
        require(attempt < 200, "broadcast was not queued to the peer");
        puts("Broadcast queued to one peer");
    } else if (strcmp(argv[3], "send-two") == 0) {
        bar[0] = 1;
        require(bar[0] == 2, "broadcast was not queued to both peers");
        puts("Broadcast queued to two peers");
    } else if (strcmp(argv[3], "wait-one") == 0 || strcmp(argv[3], "wait-two") == 0) {
        uint64_t expected = strcmp(argv[3], "wait-two") == 0 ? 2 : 1;
        unsigned attempt;
        for (attempt = 0; attempt < 200 && bar[2] != expected; attempt++) {
            if (usleep(100000) != 0) fail("wait for membership");
        }
        require(attempt < 200, "expected peers did not connect");
        printf("Membership has %llu connected peers\n", (unsigned long long)expected);
    } else if (strcmp(argv[3], "quiet") == 0) {
        int config = open_resource(argv[1], "config", O_RDWR);
        int uio = open(argv[2], O_RDONLY | O_CLOEXEC);
        if (uio < 0) fail("open UIO interrupt descriptor");
        require(*receive == 0, "another pair delivered a notification to this endpoint");
        enable_interrupt(config);
        struct pollfd event = { .fd = uio, .events = POLLIN };
        int result = poll(&event, 1, 250);
        if (result < 0) fail("check isolated interrupt");
        require(result == 0, "another pair asserted this endpoint's interrupt");
        puts("Independent endpoint has no notification or interrupt");
        if (close(uio) != 0) fail("close UIO descriptor");
        if (close(config) != 0) fail("close PCI config");
    } else if (strcmp(argv[3], "receive") == 0) {
        int config = open_resource(argv[1], "config", O_RDWR);
        int uio = open(argv[2], O_RDONLY | O_CLOEXEC);
        if (uio < 0) fail("open UIO interrupt descriptor");
        require(*receive == 0, "unexpected pending notification before send");
        enable_interrupt(config);
        int ready = open(argv[4], O_WRONLY | O_CREAT | O_EXCL, 0600);
        if (ready < 0) fail("create receiver readiness marker");
        if (close(ready) != 0) fail("close readiness marker");
        struct pollfd event = { .fd = uio, .events = POLLIN };
        int result = poll(&event, 1, 30000);
        if (result < 0) fail("wait for PCI interrupt");
        require(result == 1 && event.revents == POLLIN, "guest did not receive a PCI interrupt");
        uint32_t count;
        if (read(uio, &count, sizeof(count)) != sizeof(count)) fail("read interrupt count");
        require(*receive == 1, "interrupt had no pending notification");
        require(*receive == 0, "RECEIVE did not acknowledge notification");
        enable_interrupt(config);
        result = poll(&event, 1, 250);
        if (result < 0) fail("check acknowledged interrupt");
        require(result == 0, "interrupt remained asserted after acknowledgement");
        printf("Guest PCI interrupt received and acknowledged (UIO count %u)\n", count);
        if (close(uio) != 0) fail("close UIO descriptor");
        if (close(config) != 0) fail("close PCI config");
    } else {
        require(0, "unknown probe operation");
    }
    if (munmap((void *)bar, 4096) != 0) fail("unmap doorbell BAR");
    if (second_bar != MAP_FAILED && munmap(second_bar, 8192) != 0) fail("unmap BAR1");
    return 0;
}
