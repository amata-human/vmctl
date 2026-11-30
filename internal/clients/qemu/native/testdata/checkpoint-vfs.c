/*
 * SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
 * SPDX-License-Identifier: MIT
 */
int sriov_fixture_main(void);
#define main sriov_fixture_main
#include "sriov.c"
#undef main

static unsigned actions[12], action_count;
static char last_error[512];
bool runstate_is_running(void) { return false; }
void error_setg_internal(Error **errp, const char *src, int line,
                         const char *func, const char *fmt, ...)
{
    va_list ap;
    va_start(ap, fmt);
    vsnprintf(last_error, sizeof(last_error), fmt, ap);
    va_end(ap);
    *errp = (Error *)1;
}
void error_prepend(Error *const *errp, const char *fmt, ...) { assert(*errp); }
void error_propagate(Error **dst, Error *err) { if (dst) { *dst = err; } }
void error_report_err(Error *err) { abort(); }
static uint32_t checkpoint_model(uint64_t handle, uint32_t action, char *data,
                                  uint32_t *length, char *message, uint32_t size)
{
    assert(action == 0 || action == 4);
    assert(action_count < ARRAY_SIZE(actions));
    actions[action_count++] = 10 * handle + action;
    return 0;
}
int main(void)
{
    VMCTLPCI pf = {0}, vf[2] = {0};
    PCIDevice *children[] = {&vf[0].parent_obj, &vf[1].parent_obj};
    uint8_t config[PCIE_CONFIG_SPACE_SIZE] = {0};
    pf.parent_obj.config = config;
    pf.parent_obj.exp.sriov_pf.vf = children;
    pf.sriov_vfs = 2;
    pf.handle = 1;
    pf.checkpoint_enabled = true;
    pf.checkpoint = checkpoint_model;
    /* Non-null capability marker; capture never invokes the restore factory. */
    /* Locate the extension through a build-time marker, preserving the same
     * behavioral regression against the pre-extension frontend. */
#ifdef VMCTL_CHECKPOINT_VFS
    pf.open_vf_frozen = (void *)1;
    assert(vmctl_vf_vmstate.priority < MIG_PRI_DEFAULT);
#endif
    for (unsigned i = 0; i < 2; i++) {
        vf[i].handle = i + 2;
        vf[i].checkpoint_enabled = true;
        vf[i].checkpoint = checkpoint_model;
    }
    pci_set_word(config + 0x100 + PCI_SRIOV_CTRL, PCI_SRIOV_CTRL_VFE);
    active_vfs = 2;
    Error *err = NULL;
    vmctl_set_checkpoint_frozen(OBJECT(&pf), true, &err);
    assert(!err);
    assert(pf.checkpoint_frozen && vf[0].checkpoint_frozen && vf[1].checkpoint_frozen);
    assert(action_count == 3 && actions[0] == 20 && actions[1] == 30 && actions[2] == 10);
    vmctl_set_checkpoint_frozen(OBJECT(&pf), false, &err);
    assert(!err);
    assert(!pf.checkpoint_frozen && !vf[0].checkpoint_frozen && !vf[1].checkpoint_frozen);
    assert(action_count == 6 && actions[3] == 14 && actions[4] == 24 && actions[5] == 34);
#ifdef VMCTL_CHECKPOINT_VFS
    pf.open_vf_frozen = NULL;
    vmctl_set_checkpoint_frozen(OBJECT(&pf), true, &err);
    assert(err && !strcmp(last_error,
        "native VF checkpoint requires the frozen-VF factory; rebuild the device package"));
    assert(action_count == 6);
#endif
    return 0;
}
