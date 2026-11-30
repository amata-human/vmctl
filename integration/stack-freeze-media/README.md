<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->
# BMC virtual-media execution checkpoint

Run in the disposable nested KVM development VM from the deploy-vmctl-vm skill.
Install the Core in PATH, select the inner daemon
with VM_STATE_DIR, and import library/ubuntu-26.04-amd64:latest.

```sh
VM_CHECKPOINT_TEST_OUTPUT=/private/new-evidence-directory \
  bash integration/stack-freeze-media/test.sh
```

The fixture imports three immutable payloads through the authenticated BMC media protocol from the bound guest,
inserts two, leaves one ejected, and restarts the target normally to apply its media attachments.
It captures both guests, removes the stack, restores it, and verifies unchanged
boot ID/RAM, both guest block-device serials, bytes and read-only access, plus
the BMC's inserted/ejected media catalog. Cleanup removes both guests on every exit.

Before capture, the fixture reverses the inserted media without restarting and
checks that snapshot rejects the changed order without pausing the target. It
then restores the original desired order to match the running launch.
