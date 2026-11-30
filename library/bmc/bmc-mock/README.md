<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Pinned NICo `bmc-mock`

This directory builds NVIDIA's public [`infra-controller`](https://github.com/NVIDIA/infra-controller)
`bmc-mock` at [`5bd234db9575ebb88bcc0b12a37c1c7c1e072575`](https://github.com/NVIDIA/infra-controller/tree/5bd234db9575ebb88bcc0b12a37c1c7c1e072575/crates/bmc-mock).
[`source.env`](source.env) pins the commit, immutable archive URL, and SHA-256.
This pin is independent of any controller revision a consumer deploys.

Upstream now supplies all five DPU firmware CLI options and account persistence.
The former `configurable-dpu-firmware.patch` and `persistent-accounts.patch` have
been removed. Five downstream patches remain:

| Patch | Behavior retained | Regression |
|---|---|---|
| [`persistent-libvirt-boot-order.patch`](persistent-libvirt-boot-order.patch) | Reapply boot selection before resets as well as cold starts on `vm:///system` | Consecutive network-first resets |
| [`once-libvirt-boot-override.patch`](once-libvirt-boot-override.patch) | Consume a one-time override after a successful VM reset/reboot and restore persistent order | All boot actions, following disk boot, continuous overrides, failed reset, and power-off |
| [`dpu-config-media.patch`](dpu-config-media.patch) | Expose the DPU's read-only `ConfigCd` with the libvirt backend | Generated DPU media selection |
| [`boot-once-virtual-media.patch`](boot-once-virtual-media.patch) | Boot an exact inserted medium through the VM adapter | Identity checks, retry states, cancellation and boot failures, and Redfish-to-actor completion |
| [`hpe-warm-reset.patch`](hpe-warm-reset.patch) | Translate HPE `GracefulRestart` to backend `ForceRestart` | HPE host, Dell host, and BlueField-in-HPE reset/shutdown semantics |

The boot-order adaptations are scoped to `vm:///system`. Native libvirt retains
upstream's reset/reboot behavior. The mock's asynchronous actor owns backend
operations; the explicit media action awaits its result so a failed media boot
is not acknowledged as successful.

## Explicit media boot

With `vm:///system`, an inserted read-only `ConfigCd` reports its opaque identity
under `Oem.VM.MediaId`. `VirtualMedia/ConfigCd/Actions/Oem/VM.BootOnce` requires
both `Image` and `MediaId`, selects that exact medium, and starts or resets the
target without changing ordinary Redfish boot policy. It cancels a pending
network-once request; a different pending medium is rejected. A retry of a
matching reserved or started attempt does not reset again. An uncertain attempt
requires operator inspection.

The operation runs through upstream's sequential libvirt actor. Identity reads
reconcile the requested media before returning, preserve identical content on
retry, and propagate backend failures to the HTTP caller. Other libvirt backends
do not gain the VM-specific action's behavior.

## Upstream firmware and persistence

The launcher uses these upstream options:

```text
--dpu-bmc-firmware VERSION
--dpu-uefi-firmware VERSION
--dpu-bsp-firmware VERSION
--dpu-cec-firmware VERSION
--dpu-nic-firmware VERSION
--state-file /var/lib/vm-bmc-mock/accounts.json
```

The guest directory remains mode 0700 and is mounted into each replacement
container. Upstream reads the old patch's version-1 account document, including
previously renamed usernames, without conversion. A regression loads that
legacy document and verifies that its contents survive an upstream save.
Deploy the new launcher and new mock image together: `--account-state-file` is
no longer supported.

Password updates persist asynchronously, with retries after failed saves and a
final save during orderly shutdown. A successful Redfish PATCH does not promise
that storage is already durable. Invalid or unreadable state fails startup.
The state file contains plaintext simulator credentials and belongs to the
guest disk; deleting the VM deletes that state.

New username updates are not supported. Upstream rejects a username-only PATCH;
when a password is also supplied, it updates the password and ignores the
username. Do not rely on the retired patch's username or strict-field validation.

For a reboot check, copy [`probe.py`](../tests/account-persistence/probe.py) into
a disposable host BMC guest. Run `sudo python3 probe.py prepare`, reboot with
`vm restart <bmc>`, then run `sudo python3 probe.py verify`. Preparation waits for
the changed password to appear in the saved snapshot. Verification checks a
changed guest boot ID and uses session creation to check the new and old
credentials. Remove the disposable VM after testing; the probe leaves its
password changed.

## Build and test

[`build.sh`](build.sh) verifies the archive digest, applies the five patches with
fuzz disabled, and builds the OCI image. [`image-reference.sh`](image-reference.sh)
derives the default tag from the commit with a fixed `-vm` suffix:

```sh
./library/bmc/bmc-mock/image-reference.sh localhost:32000/nico
./library/bmc/bmc-mock/test.sh
```

The test runner applies the same patches and compiles the library-owned Rust
regressions in [`tests/`](tests/) inside the upstream crate, alongside upstream's
own tests. This permits testing private backend behavior without adding public
production APIs. It skips only the real-IPMI integration when `ipmitool` is
unavailable. No VM or OCI publication is needed for these tests.

To advance the pin, update its commit, URL, and digest together, port the patches,
and run the regressions. The library build derives its local container reference from this pin. Rebuild the
parent image that packages the BMC, then its children; building a child does not
rebuild changed parent source. Patch-only changes retain the same tag, so
existing guests may still hold an older locally cached image.


The BMC VM build uses `build.sh IMAGE_REFERENCE --archive OUTPUT.tar`. This
verifies the same source pin and applies the same patches, loads the result
locally, and saves a Docker archive without a registry push. The original
one-argument registry build remains available for existing controller builds.
