/* SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT */
#include <assert.h>
#include <dlfcn.h>
#include <pthread.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <time.h>

typedef uint32_t (*dma_fn)(uintptr_t,uint64_t,void *,uint32_t,uint32_t);
typedef void (*notify_fn)(uintptr_t);
struct frontend {
    pthread_mutex_t mutex;
    pthread_cond_t ready;
    unsigned scheduled;
    bool closed;
    uint8_t value;
};
static _Thread_local struct frontend *owner;
static void notify(uintptr_t opaque) {
    struct frontend *f = (void *)opaque;
    assert(pthread_mutex_lock(&f->mutex) == 0);
    assert(!f->closed);
    f->scheduled++;
    assert(pthread_cond_signal(&f->ready) == 0);
    assert(pthread_mutex_unlock(&f->mutex) == 0);
}
static void await_notify(struct frontend *f) {
    struct timespec deadline;
    assert(clock_gettime(CLOCK_REALTIME, &deadline) == 0);
    deadline.tv_sec += 5;
    assert(pthread_mutex_lock(&f->mutex) == 0);
    while (!f->scheduled) {
        assert(pthread_cond_timedwait(&f->ready, &f->mutex, &deadline) == 0);
    }
    f->scheduled--;
    assert(pthread_mutex_unlock(&f->mutex) == 0);
}
static uint32_t transfer(uintptr_t opaque,uint64_t address,void *buffer,uint32_t size,uint32_t write) {
    struct frontend *f = (void *)opaque;
    assert(owner == f && !f->closed);
    assert(address == 0x100 && size == 1 && write == 1);
    f->value = *(uint8_t *)buffer;
    return 0;
}
static uint32_t (*dispatch)(uint64_t,char *,uint32_t);
static uint64_t (*pending)(uint64_t);
static void complete(struct frontend *f, uint64_t handle, uint8_t expected) {
    char message[1024] = {0};
    while (f->value != expected) {
        await_notify(f);
        owner = f;
        uint32_t result = dispatch(handle,message,sizeof(message));
        if (result) fprintf(stderr,"%s\n",message);
        assert(result == 0);
        owner = NULL;
    }
    assert(pending(handle) == 1);
    assert(pending(handle) == 0);
}
int main(int argc,char **argv) {
    assert(argc == 3);
    void *library = dlopen(argv[1],RTLD_NOW | RTLD_LOCAL);
    if (!library) { fprintf(stderr,"%s\n",dlerror()); return 1; }
    uint64_t (*open_device)(char *,dma_fn,notify_fn,uintptr_t,char *,uint32_t)=dlsym(library,"VMDeviceOpenEvents");
    uint64_t (*open_vf)(uint64_t,uint16_t,dma_fn,notify_fn,uintptr_t,char *,uint32_t)=dlsym(library,"VMDeviceOpenVFEvents");
    void (*write_device)(uint64_t,uint32_t,uint64_t,uint64_t,uint32_t)=dlsym(library,"VMDeviceWrite");
    void (*close_device)(uint64_t)=dlsym(library,"VMDeviceClose");
    dispatch=dlsym(library,"VMDeviceHandleEvents");
    pending=dlsym(library,"VMDeviceMSIXPending");
    assert(open_device && open_vf && write_device && close_device && dispatch && pending);
    struct frontend pf={.mutex=PTHREAD_MUTEX_INITIALIZER,.ready=PTHREAD_COND_INITIALIZER};
    struct frontend vf={.mutex=PTHREAD_MUTEX_INITIALIZER,.ready=PTHREAD_COND_INITIALIZER};
    char message[1024] = {0};
    uint64_t a=open_device(argv[2],transfer,notify,(uintptr_t)&pf,message,sizeof(message));
    if (!a) { fprintf(stderr,"%s\n",message); return 1; }
    uint64_t b=open_vf(a,0,transfer,notify,(uintptr_t)&vf,message,sizeof(message));
    if (!b) { fprintf(stderr,"%s\n",message); return 1; }
    write_device(a,0,0,17,8);
    write_device(b,0,0,23,8);
    complete(&vf,b,23);
    assert(pf.value == 0); /* A VF cannot DMA into its PF's address space. */
    complete(&pf,a,17);
    close_device(b);
    vf.closed=true;
    write_device(a,0,0,42,8);
    complete(&pf,a,42);
    vf.closed=false;
    b=open_vf(a,0,transfer,notify,(uintptr_t)&vf,message,sizeof(message));
    assert(b);
    write_device(b,0,0,99,8);
    complete(&vf,b,99);
    write_device(a,0,0,255,8);
    uint32_t result;
    do {
        await_notify(&pf);
        owner=&pf;
        result=dispatch(a,message,sizeof(message));
        owner=NULL;
    } while (!result);
    assert(strcmp(message,"native device event handler failed\n  system error: fixture event failed") == 0);
    assert(dispatch(a,message,sizeof(message)) == 0); /* Error reported once. */
    close_device(a);
    pf.closed=true;
    /* Parent cleanup revokes the live child's notifier before its frontend. */
    assert(dispatch(b,message,sizeof(message)) == 0);
    close_device(b);
    vf.closed=true;
    assert(pthread_cond_destroy(&pf.ready) == 0 && pthread_cond_destroy(&vf.ready) == 0);
    assert(pthread_mutex_destroy(&pf.mutex) == 0 && pthread_mutex_destroy(&vf.mutex) == 0);
    return 0;
}
