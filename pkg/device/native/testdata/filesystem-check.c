/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
#include <dlfcn.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <sys/stat.h>
#include <unistd.h>

typedef uint64_t (*open_fn)(char *, char *, uint32_t);
typedef uint64_t (*read_fn)(uint64_t, uint32_t, uint64_t, uint32_t);
typedef void (*close_fn)(uint64_t);

static int check_worker_failure(open_fn open_device, close_fn close_device,
                                char *config, char *log_path)
{
    int log_fd = open(log_path, O_CREAT | O_TRUNC | O_RDWR, 0600);
    if (log_fd < 0) { perror("open worker log"); return 6; }
    int saved_stderr = dup(STDERR_FILENO);
    if (saved_stderr < 0 || dup2(log_fd, STDERR_FILENO) < 0) {
        perror("redirect worker log");
        return 6;
    }
    char error[1024] = {0};
    uint64_t handle = open_device(config, error, sizeof(error));
    int reported = 0;
    if (handle) {
        for (int attempt = 0; attempt < 200; attempt++) {
            struct stat info;
            if (fstat(log_fd, &info) < 0) { perror("inspect worker log"); break; }
            if (info.st_size > 0) { reported = 1; break; }
            usleep(10000);
        }
        /* Join cleanup before the caller verifies that only one error was
         * logged. Reporting only from VMDeviceClose is too late. */
        close_device(handle);
    }
    if (dup2(saved_stderr, STDERR_FILENO) < 0) {
        perror("restore worker log");
        return 6;
    }
    int saved_close = close(saved_stderr);
    int log_close = close(log_fd);
    if (saved_close < 0 || log_close < 0) { perror("close worker log"); return 6; }
    if (!handle) { fprintf(stderr, "worker fixture did not attach: %s\n", error); return 6; }
    if (!reported) { fprintf(stderr, "worker failure was not reported before close\n"); return 6; }
    return 0;
}

int main(int argc, char **argv)
{
    if (argc != 7) { return 2; }
    void *library = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr, "%s\n", dlerror()); return 1; }
    open_fn open_device = (open_fn)dlsym(library, "VMDeviceOpen");
    read_fn read_device = (read_fn)dlsym(library, "VMDeviceRead");
    close_fn close_device = (close_fn)dlsym(library, "VMDeviceClose");
    if (!open_device || !read_device || !close_device) { return 3; }
    /* Same identity on two ports, then an independent identity. */
    for (int i = 0; i < 3; i++) {
        char error[1024] = {0};
        uint64_t handle = open_device(argv[i + 2], error, sizeof(error));
        if (!handle) { fprintf(stderr, "%s\n", error); return 4; }
        uint64_t value = 0;
        for (int attempt = 0; attempt < 1000; attempt++) {
            value = read_device(handle, 0, 0, 8);
            if (value) { break; }
            usleep(10000);
        }
        close_device(handle);
        uint64_t expected = i == 1 ? 2 : 1;
        if (value != expected) {
            fprintf(stderr, "instance %d: got %lu expected %lu\n", i,
                    (unsigned long)value, (unsigned long)expected);
            return 5;
        }
    }
    int result = check_worker_failure(open_device, close_device, argv[5], argv[6]);
    if (result) { return result; }
    puts("device filesystem ABI persistence passed");
    return 0;
}
