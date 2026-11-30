<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Standalone BMC images

`library/bmc-amd64` and `library/bmc-arm64` contain the pinned, patched
`bmc-mock` application, Podman, the VM power/media adapter, and their startup
service. A fresh VM with a declared power target starts Redfish without another
image layer, a registry, or internet access. Readiness checks the running service
and its Redfish endpoint.

The default simulator is a `generic_ami` host, instance 1, with no DPUs. Firmware
metadata defaults are explicitly `mock-*`. These defaults live in
`/etc/vm/bmc-defaults`; deployment values in `/etc/vm/environment` override them.
The application image ID is recorded in `/etc/vm/bmc-image-id`. Persistent account
state lives in `/var/lib/vm-bmc-mock`, independently of container replacement.
The virsh shim's record of which medium backs each virtual media drive lives in
the named Podman volume `vm-bmc-virsh-media`, mounted at `/var/lib/vm-bmc-virsh`,
so it also survives container replacement.

Declare `power_target` in the stack to authorize control of one target VM. This
runtime binding is required by the upstream libvirt backend: without it, startup
is rejected. No application download or derived image is needed. DPU deployments
set `BMC_MACHINE_ROLE=dpu`, their hardware profile,
DPU count/index, and instance/firmware metadata. NICo-derived BMCs retain their
SMBIOS and DHCP setup and inherit this application. Rebuild parents before
children; existing VM disks are not upgraded by rebuilding an image.

Runtime container downloads are disabled. An explicit `BMC_MOCK_IMAGE` override
must name a container already present in the image; otherwise startup fails with
a rebuild instruction. Custom child images can preload another application.

A minimal amd64 deployment uses the library image directly:

```yaml
version: '0.6'
name: standalone-bmc
vms:
  target:
    image: library/ubuntu-26.04-amd64:latest
  bmc:
    image: library/bmc-amd64:latest
    power_target: target
    depends_on: [target]
```

Select the corresponding ARM64 images and firmware when deploying on ARM64.
There is no NICo controller or application-image environment variable required.

## Build

Use the matching source-staging hook before the normal image build. It copies
only the adapter sources, their local Go dependencies, pinned toolchain metadata,
and the mock application's source pin and patches into the recipe's `inputs/`.
The host needs Python 3; compilation and container builds run inside the image
builder after the image cache check. Native builds avoid cross-build emulation.

```sh
./library/bmc/arm64/build-inputs.sh
vm image build -t library/bmc-arm64:latest \
  --arg bmc_accelerator=kvm --arg bmc_cpu_model=host \
  "$(realpath library/bmc/arm64/build)"

# On an amd64 build host:
./library/bmc/build-inputs.sh
vm image build -t library/bmc-amd64:latest "$(realpath library/bmc/build)"
```

Omit the ARM64 accelerator/CPU overrides when deliberately building under TCG.
The existing emulation defaults remain available.

The image builder compiles the adapter with the Go toolchain pinned by `go.mod`
and builds the checksum-verified, patched mock application using Podman. The
upstream Dockerfile pins its Rust and runtime images by digest. Builders use
4 CPUs, 16 GiB RAM, and an 80 GiB disk; runtime defaults remain 1 CPU and 1 GiB
RAM. Generated binaries and container archives are not host cache inputs.
Nothing is published to a registry by these commands. First boot starts the
service after loading deployment configuration; it does not download software.

## Verification

```sh
python3 -m unittest discover -s library/bmc/tests/unit
python3 library/bmc/tests/standalone/run.py --arch arm64
```

The live test checks startup rejection for an unbound BMC, then host/DPU BMCs
controlling separate declared targets. All five VMs have no network interfaces
or external egress;
Redfish is probed through guest-local HTTPS. It checks container identity and
actual isolated power transitions, then removes every fixture VM. Use `--image`
to test a newly built candidate without replacing the library tag. Existing
power/media adapter and account-persistence suites remain applicable.

`just test-library bmc/companion-media` checks companion virtual media at the
firmware level. Through Redfish it inserts a UEFI Shell CD as `Cd` and a marker
CD as `ConfigCd`, sets a one-time `Cd` boot override and restarts the target.
The shell's startup script runs only `map` (no `connect -r`), so it sees only
what firmware connected, and prints `COMPANION-CD-VISIBLE` or
`COMPANION-CD-MISSING` to the serial console before any operating system
starts. The test requires `COMPANION-CD-VISIBLE`. The target boots
`/usr/share/ovmf/OVMF.fd`, so the host needs Ubuntu's `ovmf` package; the BMC
fixture installs `efi-shell-x64`, `mtools` and `dosfstools` at image build.

`just test-library bmc/media-container-recreation` inserts media into `Cd` and
`ConfigCd` through Redfish, recreates the `vm-bmc-mock` container, and checks
that the shim still lists each medium at its own drive and that replacing and
then ejecting `ConfigCd` leaves the `Cd` medium inserted.


## Qualification on spark2 (2026-10-14)

The ARM64 image was built from the Ubuntu library parent and tagged locally as
`library/bmc-arm64:latest`:
`sha256:dc774747785c90081c5617628d66a65c8d37e961115f103ca569046f1d12b055`.
The baked application ID is
`18790a1c3db3c126ca465e1212ce4baf93c8220c07f51c753a3156c2dfc72839`.

The offline live test passed unbound-startup rejection, host and DPU Redfish,
and isolated ForceOff/On against actual target VM states. All five fixtures were
removed. Logs remain on spark2 at
`~/.local/state/codex-tmux/vm-bmc-standalone-native-20261014.log` and
`~/.local/state/codex-tmux/vm-bmc-standalone-live-20261014-v3.log`.

An initial live run exposed the launcher's invalid combination of zero DPUs and
DPU firmware flags. Firmware arguments are now conditional on a positive DPU
count, with regressions in both the launcher and the older power-test fixture.
Eight Python regressions, the Go power-fixture tests, NICo architecture and
self-hosted-control-plane checks, library planning, and workflow-contract checks
passed. The amd64 recipe uses the same provisioner and launcher, but an amd64 VM
build/live acceptance was not run in this qualification. NICo child images must
be rebuilt to consume the updated parent; existing deployments were not changed.
