---
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
name: deploy-vmctl-vm
description: Deploy and clean up the native AMD64 or ARM64 vmctl development image for testing checkout-built vmctl with real nested KVM. Use when a feature test may restart or replace the daemon under test, changes setup or state migration, requires build/bin/vm, or cannot run with the installed development-host vm. Ordinary library and example development should use the matching vm from the host PATH instead. Each image has a doctor-verified vm build, Go, just, ripgrep, image-build dependencies, and at least 200 GiB of root space.
---

# Deploy a vmctl test VM

Use `library/vmctl-dev-amd64:latest` for a disposable AMD64 test host or
`library/vmctl-dev-arm64:latest` for ARM64. The outer VM's installed
`vm` is bootstrap infrastructure; after transferring the checkout, the
checkout-built `build/bin/vm` inside it is the product under test.

## Choose the host or nested workflow

Do not launch an outer VM for ordinary library or example development that uses
behavior already supported by the development host's installed `vm`. Confirm
that `vm` from the host `PATH` matches the already-running daemon, then use the
repository's normal library or example build and test workflows directly. Clean
up every VM those workflows create, including after failures.

Use this skill when testing vmctl itself with the checkout-built binary,
especially when the work may restart or replace the daemon under test, changes
host setup or dependencies, exercises state/schema migration, or implements
behavior absent from the installed host `vm`. Use it for library or example
work only when that work depends on such an unmerged vmctl change. The outer VM
keeps daemon and host mutations away from the development host.

## Resolve the host client

1. Read the repository `AGENTS.md` before running this workflow.
2. Inspect the already-running user daemon without changing it:

   ```sh
   systemctl --user show vm-daemon.service -p MainPID -p ExecStart
   ```

3. Select the exact `vm` executable matching that daemon. Do not substitute an
   installed or checkout-built client when its state schema or protocol differs.
4. Pass that executable and the daemon's absolute state directory explicitly to
   `scripts/deploy.sh`. The launcher deliberately has no implicit client or
   state-directory fallback.

## Launch the outer VM

Run from this skill directory, or use absolute paths:

```sh
scripts/deploy.sh up \
  --client /absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state \
  --name agent-vmctl-nested \
  --cpus 8 \
  --memory-mib 16384
```

The launcher selects the development image for the host's native architecture.
Use `--image-tag` for a custom tag of the same architecture. If the selected
image is absent from the host daemon's catalog, report the missing tag.
Keep the repository image build off the development host unless the user
explicitly authorizes it.

The generated deployment uses stack format 0.3 and its `vms` field.
Format 1.0 supports `vm stack validate` and `vm stack config`. Deployment
requires a 0.x manifest.

The image uses a 220 GiB virtual disk so the root filesystem reliably has
at least 200 GiB.
Image construction uses 4 vCPUs and 8 GiB RAM; those builder resources are
independent of the outer VM's runtime resources. The launcher defaults the
outer VM to 8 vCPUs and 16 GiB RAM, but agents must select explicit `--cpus`
and `--memory-mib` values for the intended nested workload. It starts the VM
with KVM, host CPU passthrough, egress, and readiness waiting enabled. Never
change `wait_ready` to false to bypass a failure. Inspect the config drive,
cloud-init datasource, and readiness service instead.

The launcher verifies Ubuntu 26.04, at least 200 GiB in the root filesystem,
the installed Go, `just`, `ripgrep`, and `vm` tools, the baked doctor-success
marker, a fresh successful `vm doctor`, and read/write access to `/dev/kvm`
and `/dev/vhost-vsock` inside the guest. On AMD64 it also checks for VMX or
SVM. On ARM64 the host kernel and hardware must expose nested virtualization
at EL2. The launcher requests `virt,virtualization=on`, `host,sve=off`, and
the managed AArch64 firmware used by the ARM64 image. Stop if the host cannot
provide nested KVM.

### Size the outer VM

Count every inner VM that may run concurrently. Set outer memory to the sum of
their `memory_mib` values plus the larger of 8 GiB or 25 percent of that sum.
The margin belongs to the outer OS, Codex, builds, QEMU overhead, and filesystem
cache. Do not count swap as workload capacity; sustained swap use means that the
outer VM is undersized.

Set outer CPUs to the concurrent inner-vCPU demand plus at least two CPUs for
Codex and build work. CPU oversubscription can be reasonable for mostly idle
guests, but reduce parallelism or run the heavy sessions sequentially when the
inner VMs are continuously busy.

Across all running VMs in the selected host daemon, keep configured memory
below 70 percent of host physical memory and configured vCPUs below about 75
percent of host logical CPUs. Stop unused outer VMs before a memory-heavy
acceptance run. The launcher requests `name`, `status`, `cpus`, and `memory`
explicitly from `vm ps`, which lists running and frozen VMs. Use `vm ps -a`
when an inventory should include stopped VMs. With an older matching host
client that predates selectable columns, it recognizes that client's fixed
legacy table instead. It serializes concurrent admission checks, prints the
resulting resource plan, and refuses a new start when any of these conditions
is true:

- configured running-VM memory plus the request exceeds 70 percent of host
  physical memory;
- available host memory cannot fit the request and the host reserve;
- the host filesystem containing the state directory has less than 50 GiB
  available.

CPU oversubscription emits a warning because it affects latency rather than
making allocation intrinsically unsafe. `--allow-resource-pressure` bypasses
the memory and disk refusal only when a deliberate exceptional test requires
it; it does not add capacity. If a running VM with the requested name has
different CPU or memory values, run `deploy.sh down` before recreating it with
the new allocation.

## Put the checkout inside the VM

Stream a clean working-tree snapshot without repository state, build output, or
Git metadata. Preserve the user's uncommitted source edits:

```sh
tar -C /absolute/path/to/vmctl \
  --exclude='./.git' \
  --exclude='./.state' \
  --exclude='./build' \
  --exclude='./integration/.work' \
  --exclude='*/build/output' \
  -czf - . \
| /absolute/path/to/matching/vm \
    --state-dir /absolute/path/to/host-daemon-state \
    shell agent-vmctl-nested -- \
    sh -ceu 'install -d -m 0755 "$HOME/src/vmctl"; tar -xzf - -C "$HOME/src/vmctl"'
```

All subsequent commands in this section run through host-client `vm shell`, but
operate on the checkout inside the outer VM:

```sh
cd "$HOME/src/vmctl"
just build
sudo build/bin/vm host setup --apply --development --skip-deps --user-id "$(id -u)"
build/bin/vm --state-dir .state setup
test -r /dev/kvm && test -w /dev/kvm
build/bin/vm doctor
```

The image's installed `vm` passed doctor when the image was built, but repeat
host setup and doctor with the newly built checkout executable so uncommitted
changes are the code under test. Require the nested KVM and vsock checks to
pass. The image already contains the full runtime and image-build dependency
set; do not reinstall host packages during ordinary deployment.

Native PCI device tests also need the managed QEMU frontend. The development
images include its build dependencies. Add `--native-devices` to the checkout's
host setup command to install the frontend. Include `--device-builds` when
building device packages from source.

## Run real tests

Use only the checkout-built inner CLI for image builds and VM operations:

```sh
build/bin/vm --state-dir .state image list
build/bin/vm --state-dir .state stack up -f path/to/vm.yaml
bash library/run-test.sh roots/ubuntu-26.04-amd64/boots
```

When an inner test needs an image already held by the host daemon, stream it
through the supported CLIs. This AMD64 example uses `export` for compatibility
with older host clients and the `load` alias in the checkout. On ARM64, use
`library/ubuntu-26.04-arm64` at both ends.

```sh
/absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state \
  image export --output - library/ubuntu-26.04-amd64:latest \
| /absolute/path/to/matching/vm \
    --state-dir /absolute/path/to/host-daemon-state \
    shell agent-vmctl-nested -- \
    sh -ceu 'cd "$HOME/src/vmctl"
      exec build/bin/vm --state-dir .state image load --tag library/ubuntu-26.04-amd64 -'
```

Never invoke Packer, QEMU, `qemu-img`, or another underlying tool directly.
If `vm` cannot perform the operation, report that limitation.

## Diagnose an unresponsive or frozen VM

An unresponsive guest is not necessarily a CPU deadlock. Check host pressure
first with read-only commands:

```sh
free -h
df -hT /absolute/path/to/host-daemon-state
/absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state ps
/absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state inspect agent-vmctl-nested
```

Then inspect the outer VM without bypassing the supported CLI:

```sh
/absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state \
  shell agent-vmctl-nested -- free -h
/absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state \
  shell agent-vmctl-nested -- df -hT /
```

High swap use with little available memory indicates outer-VM thrashing; stop
other workloads or recreate the outer VM with enough headroom. A full host
filesystem is a separate pause cause: QEMU's default `werror=enospc` policy
pauses a guest when its writable disk cannot grow. The 220 GiB QCOW disk is
sparse, so its virtual size does not reserve 220 GiB of physical host space.

Do not repeatedly unpause or restart a VM while the backing filesystem remains
full, and never remove an active machine disk to make space. Free unrelated,
recoverable host space first. If the supported lifecycle still reports the VM
as running but it remains unresponsive after an ENOSPC event, report the
runtime-observation limitation instead of connecting to QMP or invoking QEMU
directly. Use only supported `vm` lifecycle commands for recovery.

## Clean up

Always remove the disposable outer VM after the test, including after a failed
acceptance run:

```sh
scripts/deploy.sh down \
  --client /absolute/path/to/matching/vm \
  --state-dir /absolute/path/to/host-daemon-state \
  --name agent-vmctl-nested
```

The launcher retains its small stack YAML under the host state directory for
repeatable cleanup. It does not delete images or repository files.
