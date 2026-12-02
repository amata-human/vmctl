/* SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights
 * reserved. SPDX-License-Identifier: MIT */
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

/* A high-speed vendor interface with only the mandatory control endpoint.
 * This fixture targets the little-endian hosts supported by native packages. */
struct endpoint {
    pthread_t thread;
    int fd;
};
struct header {
    uint32_t kind, size;
    uint64_t id;
};
static const uint8_t device[] = {18,   1,    0,    2, 0, 0, 0, 64, 0x34,
                                 0x12, 0x78, 0x56, 0, 1, 0, 0, 0,  1};
static const uint8_t config[] = {9, 2, 18, 0, 1, 1, 0, 0x80, 50, 9, 4, 0, 0, 0, 0xff, 0, 0, 0};

static int send_bytes(int fd, const void *data, size_t n)
{
    const uint8_t *p = data;
    while (n) {
        ssize_t sent = send(fd, p, n, MSG_NOSIGNAL);
        if (sent <= 0)
            return -1;
        p += sent;
        n -= sent;
    }
    return 0;
}
static int packet(int fd, uint32_t kind, uint64_t id, const void *data, uint32_t n)
{
    struct header h = {kind, n, id};
    return send_bytes(fd, &h, kind ? sizeof(h) : 12) || send_bytes(fd, data, n);
}
static int announce(int fd)
{
    uint8_t hello[68] = "vmctl USB fixture", interfaces[132] = {1}, eps[160] = {0};
    const uint8_t connect[] = {2, 0, 0, 0, 0x34, 0x12, 0x78, 0x56, 0, 1};
    hello[64] = 18 | (1 << 5) | (1 << 6);
    interfaces[36] = 255;
    memset(eps, 255, 32);
    eps[0] = eps[16] = 0;
    eps[96] = eps[128] = 64;
    return packet(fd, 0, 0, hello, sizeof(hello)) ||
           packet(fd, 4, 0, interfaces, sizeof(interfaces)) ||
           packet(fd, 5, 0, eps, sizeof(eps)) || packet(fd, 1, 0, connect, sizeof(connect));
}
static void *serve(void *arg)
{
    int fd = ((struct endpoint *)arg)->fd;
    struct header h = {0};
    size_t header_size = 12;
    uint8_t data[4096];
    while (recv(fd, &h, header_size, MSG_WAITALL) == (ssize_t)header_size &&
           h.size <= sizeof(data)) {
        if (h.size && recv(fd, data, h.size, MSG_WAITALL) != (ssize_t)h.size)
            break;
        if (h.kind == 0) {
            if (announce(fd))
                break;
            header_size = sizeof(h);
        }
        if (h.kind == 100 && h.size >= 10) {
            uint32_t n = 0;
            const uint8_t *desc = NULL;
            if (data[1] == 6 && data[5] == 1) {
                desc = device;
                n = sizeof(device);
            }
            if (data[1] == 6 && data[5] == 2) {
                desc = config;
                n = sizeof(config);
            }
            uint32_t limit = data[8] | (data[9] << 8);
            if (n > limit)
                n = limit;
            data[3] = desc ? 0 : 4;
            data[8] = n;
            data[9] = 0;
            if (desc)
                memcpy(data + 10, desc, n);
            if (packet(fd, 100, h.id, data, 10 + n))
                break;
        }
        if ((h.kind == 6 || h.kind == 7) && (h.kind == 7 || h.size >= 1)) {
            uint8_t reply[2] = {0, h.kind == 6 ? data[0] : 1};
            if (packet(fd, 8, h.id, reply, sizeof(reply)))
                break;
            if (h.kind == 6 && reply[1] == 1) {
                puts("USB fixture configured by guest");
                fflush(stdout);
            }
        }
    }
    return NULL;
}
uint64_t VMDeviceOpenUSB1(char *configuration, char *path, char *error, uint32_t capacity)
{
    struct sockaddr_un addr = {.sun_family = AF_UNIX};
    struct endpoint *e = calloc(1, sizeof(*e));
    if (!e)
        return 0;
    e->fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (!configuration || access(configuration, R_OK) ||
        strlen(path) >= sizeof(addr.sun_path) || e->fd < 0)
        goto fail;
    strcpy(addr.sun_path, path);
    if (connect(e->fd, (struct sockaddr *)&addr, sizeof(addr)) ||
        pthread_create(&e->thread, NULL, serve, e))
        goto fail;
    return (uintptr_t)e;
fail:
    snprintf(error, capacity, "cannot start fixture USB endpoint");
    if (e->fd >= 0)
        close(e->fd);
    free(e);
    return 0;
}
void VMDeviceCloseUSB1(uint64_t handle)
{
    struct endpoint *e = (void *)(uintptr_t)handle;
    shutdown(e->fd, SHUT_RDWR);
    pthread_join(e->thread, NULL);
    close(e->fd);
    free(e);
}
